package papercuts

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// Service enforces the business rules (docs/design/mvp.md § 4.2, § 4.4,
// § 4.5) over a Store. Every write method redacts its inputs first, then
// validates the redacted values, then writes in one store write transaction.
// On an existing papercut the first statement after the serve lock is
// LockMetadata, and every rule is decided from that locked read, so
// concurrent writes serialize (§ 4.5, "Locking" and "Lock order").
//
// Errors are *ValidationError, *StateError, or *NotFoundError, each with the
// message the agent sees; the store's maintenance error and any other store
// error are returned unchanged.
type Service struct {
	store    Store
	redactor redact.Redactor
	embedder Embedder
	dedup    DedupThresholds
	window   int
	log      *slog.Logger
	now      func() time.Time
}

// ServiceOptions configures a Service. A zero or negative field takes its
// default.
type ServiceOptions struct {
	// DedupVectorThreshold is DEDUP_VECTOR_THRESHOLD (default 0.85).
	DedupVectorThreshold float64
	// DedupTrigramThreshold is DEDUP_TRIGRAM_THRESHOLD (default 0.6).
	DedupTrigramThreshold float64
	// DedupRegressionWindowDays is DEDUP_REGRESSION_WINDOW_DAYS (default
	// 90).
	DedupRegressionWindowDays int
	// Logger receives the info line of each confirm_new report; nil
	// discards it.
	Logger *slog.Logger
}

// NewService returns a Service that writes through st, redacts with r, and
// embeds new reports with e. A nil e, or a disabled one (Embedder), stores
// every report without a vector.
func NewService(st Store, r redact.Redactor, e Embedder, opts ServiceOptions) *Service {
	if opts.DedupVectorThreshold <= 0 {
		opts.DedupVectorThreshold = DefaultDedupVectorThreshold
	}
	if opts.DedupTrigramThreshold <= 0 {
		opts.DedupTrigramThreshold = DefaultDedupTrigramThreshold
	}
	if opts.DedupRegressionWindowDays <= 0 {
		opts.DedupRegressionWindowDays = DefaultDedupRegressionWindowDays
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Service{
		store: st, redactor: r, embedder: e,
		dedup:  DedupThresholds{Vector: opts.DedupVectorThreshold, Trigram: opts.DedupTrigramThreshold},
		window: opts.DedupRegressionWindowDays,
		log:    opts.Logger,
		now:    time.Now,
	}
}

// Report is a papercuts_report call.
type Report struct {
	Title       string
	Description string
	// Workaround is nil when the report gives none.
	Workaround *string
	// Type is empty when omitted; it then defaults to DefaultType.
	Type Type
	// Severity is empty when omitted; it then defaults to DefaultSeverity.
	Severity Severity
	// Context is nil when omitted.
	Context map[string]any
}

// PreInsertStep runs inside Create's write transaction, after the shared
// serve lock and before the inserts, with the redacted and validated report.
// stop true ends Create without inserting anything: Create returns result
// as CreateResult.StopResult. stop false lets the insert run, and commit, in
// the same transaction, and result is ignored. An error rolls the transaction
// back and is returned unchanged. The duplicate check of Report is such a
// step.
type PreInsertStep func(ctx context.Context, tx pgx.Tx, np NewPapercut) (stop bool, result any, err error)

// CreateResult is the outcome of Create.
type CreateResult struct {
	// Record is the stored papercut; it is zero when Stopped is true.
	Record Record
	// Summary is the stored papercut's summary, read in the create's
	// transaction; it is zero when Stopped is true.
	Summary Summary
	// Stopped is true when the pre-insert step stopped the create, which
	// then wrote nothing.
	Stopped bool
	// StopResult is the result the pre-insert step stopped with, or nil.
	StopResult any
	// Redacted lists the redaction kinds replaced in the inputs, or is nil
	// when nothing was replaced.
	Redacted []redact.Kind
}

// errStopped rolls back a create that its pre-insert step stopped.
var errStopped = errors.New("create stopped by its pre-insert step")

// Create stores a new papercut: its papercuts, papercut_metadata, and
// papercut_search rows in one write transaction, with type defaulting to
// friction and severity to medium. step may be nil.
//
// After redaction and validation, and before the transaction opens, it
// embeds the report's text, so the embedder only ever sees redacted text and
// no lock is held during the call (docs/design/mvp.md § 6.3). The vector is
// stored with the row and passed to step in np.Embedding. When embedding is
// disabled or fails, the report is stored without one, stale.
func (s *Service) Create(ctx context.Context, r Report, step PreInsertStep) (CreateResult, error) {
	var ks redact.KindSet
	np := NewPapercut{
		Title:       s.text(&ks, r.Title, redact.SingleLine),
		Description: s.text(&ks, r.Description, redact.MultiLine),
		Workaround:  s.optText(&ks, r.Workaround),
		Context:     s.context(&ks, r.Context),
	}
	typ, err := ParseType(string(r.Type))
	if err != nil {
		return CreateResult{}, err
	}
	np.Type = typ
	sev, err := ParseSeverity(string(r.Severity))
	if err != nil {
		return CreateResult{}, err
	}
	np.Severity = sev
	if err := firstErr(
		ValidateTitle(np.Title),
		ValidateDescription(np.Description),
		ValidateWorkaround(np.Workaround),
		ValidateContext(np.Context),
	); err != nil {
		return CreateResult{}, err
	}

	np.Embedding, np.EmbeddingModel = s.embedReport(ctx, np)

	res := CreateResult{Redacted: kinds(&ks)}
	err = s.store.WriteTx(ctx, func(tx pgx.Tx) error {
		if step != nil {
			stop, result, err := step(ctx, tx, np)
			if err != nil {
				return err
			}
			if stop {
				res.Stopped, res.StopResult = true, result
				return errStopped
			}
		}
		rec, err := s.store.InsertPapercut(ctx, tx, np)
		if err != nil {
			return err
		}
		res.Record = rec
		res.Summary, err = s.summaryTx(ctx, tx, rec.Papercut.ID)
		return err
	})
	if errors.Is(err, errStopped) {
		return res, nil
	}
	if err != nil {
		return CreateResult{}, err
	}
	return res, nil
}

// AddendumInput is a papercuts_add_addendum call.
type AddendumInput struct {
	ID int64
	// Kind must be note, workaround, or root_cause (AgentWritableKinds).
	Kind AddendumKind
	Body string
	// Context is nil when omitted.
	Context map[string]any
}

// AddendumResult is the outcome of AddAddendum.
type AddendumResult struct {
	Addendum Addendum
	// Summary is the papercut's summary after the call, read in its
	// transaction.
	Summary Summary
	// Redacted lists the redaction kinds replaced, or is nil.
	Redacted []redact.Kind
}

// AddAddendum appends a note, workaround, or root cause. A note and a root
// cause are accepted on an inactive papercut, and leave it inactive; a
// workaround is not (docs/design/mvp.md § 4.2).
func (s *Service) AddAddendum(ctx context.Context, in AddendumInput) (AddendumResult, error) {
	var ks redact.KindSet
	body := s.text(&ks, in.Body, redact.MultiLine)
	actx := s.context(&ks, in.Context)
	if _, err := ParseAddendumKind(string(in.Kind)); err != nil {
		// List only the kinds this call accepts, not every kind.
		return AddendumResult{}, enumError("kind", string(in.Kind), AgentWritableKinds)
	}
	if !in.Kind.AgentWritable() {
		return AddendumResult{}, &ValidationError{
			Field: "kind", Rule: RuleEnum, Allowed: kindNames(AgentWritableKinds),
			Detail: "got " + string(in.Kind) + "; record occurrences with papercuts_record_occurrence, " +
				"and state_change addendums are written only by the server",
		}
	}
	if err := firstErr(ValidateAddendumBody(in.Kind, &body), ValidateContext(actx)); err != nil {
		return AddendumResult{}, err
	}

	res := AddendumResult{Redacted: kinds(&ks)}
	err := s.store.WriteTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.lockOne(ctx, tx, in.ID)
		if err != nil {
			return err
		}
		if !cur.Active && in.Kind == AddendumWorkaround {
			return &StateError{ID: in.ID, Message: "papercut " + itoa(in.ID) + " is " + resolvedAs(cur) +
				"; reactivate it with papercuts_update (active: true) before adding a workaround, " +
				"or add a note instead"}
		}
		res.Addendum, err = s.store.AppendAddendum(ctx, tx, NewAddendum{
			PapercutID: in.ID, Kind: in.Kind, Body: &body, Context: actx,
		})
		if err != nil {
			return err
		}
		res.Summary, err = s.summaryTx(ctx, tx, in.ID)
		return err
	})
	if err != nil {
		return AddendumResult{}, err
	}
	return res, nil
}

// OccurrenceInput is a papercuts_record_occurrence call.
type OccurrenceInput struct {
	ID int64
	// Body is nil when omitted.
	Body *string
	// Context is nil when omitted.
	Context map[string]any
	// Reopen is required to record on an inactive papercut, which it
	// reactivates.
	Reopen bool
}

// OccurrenceResult is the outcome of RecordOccurrence.
type OccurrenceResult struct {
	Occurrence Addendum
	// StateChange is the state_change addendum a reopen wrote, or nil.
	StateChange *Addendum
	// Metadata is the papercut's metadata after the call.
	Metadata Metadata
	// Summary is the papercut's summary after the call, read in its
	// transaction.
	Summary Summary
	// Redacted lists the redaction kinds replaced, or is nil.
	Redacted []redact.Kind
}

// RecordOccurrence appends an occurrence. On an inactive papercut it needs
// Reopen, and then reactivates the papercut, appends the state_change
// addendum, and appends the occurrence, in that order and in one
// transaction. Reopen on an active papercut records a plain occurrence.
func (s *Service) RecordOccurrence(ctx context.Context, in OccurrenceInput) (OccurrenceResult, error) {
	var ks redact.KindSet
	body := s.optText(&ks, in.Body)
	actx := s.context(&ks, in.Context)
	if err := firstErr(ValidateAddendumBody(AddendumOccurrence, body), ValidateContext(actx)); err != nil {
		return OccurrenceResult{}, err
	}

	var res OccurrenceResult
	err := s.store.WriteTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.lockOne(ctx, tx, in.ID)
		if err != nil {
			return err
		}
		res.Metadata = cur
		if !cur.Active {
			if !in.Reopen {
				return &StateError{ID: in.ID, Message: "papercut " + itoa(in.ID) + " is " + resolvedAs(cur) +
					"; pass reopen: true to record a regression"}
			}
			t, err := ApplyUpdate(cur, UpdateRequest{ID: in.ID, Active: Some(true)}, s.now())
			if err != nil {
				return err
			}
			md, sc, err := s.write(ctx, tx, &ks, cur, t)
			if err != nil {
				return err
			}
			res.Metadata, res.StateChange = md, sc
		}
		res.Occurrence, err = s.store.AppendAddendum(ctx, tx, NewAddendum{
			PapercutID: in.ID, Kind: AddendumOccurrence, Body: body, Context: actx,
		})
		if err != nil {
			return err
		}
		res.Summary, err = s.summaryTx(ctx, tx, in.ID)
		return err
	})
	if err != nil {
		return OccurrenceResult{}, err
	}
	res.Redacted = kinds(&ks)
	return res, nil
}

// UpdateResult is the outcome of Update.
type UpdateResult struct {
	// Metadata is the papercut's metadata after the call; for a no-op, the
	// current metadata.
	Metadata Metadata
	// DuplicateRoot is the end of Metadata's duplicate_of chain, read in the
	// call's transaction, and nil when the papercut is not a duplicate.
	DuplicateRoot *int64
	// Summary is the papercut's summary after the call, read in its
	// transaction.
	Summary Summary
	// Changed is false for a no-op, which wrote nothing.
	Changed bool
	// StateChange is the state_change addendum the call wrote, or nil.
	StateChange *Addendum
	// Redacted lists the redaction kinds replaced, or is nil.
	Redacted []redact.Kind
}

// Update edits a papercut's metadata under the papercuts_update semantics
// (docs/design/mvp.md § 4.5). A call that changes nothing returns the
// current metadata and writes nothing; any change to active, resolution, or
// duplicate_of also appends a state_change addendum.
func (s *Service) Update(ctx context.Context, req UpdateRequest) (UpdateResult, error) {
	var ks redact.KindSet
	if req.ResolutionNote.HasValue() {
		req.ResolutionNote.Value = s.text(&ks, req.ResolutionNote.Value, redact.MultiLine)
	}
	if patch, ok := req.ContextPatch.Value.(map[string]any); ok && req.ContextPatch.HasValue() {
		req.ContextPatch.Value = s.context(&ks, patch)
	}
	// The checks that need no metadata row run before the transaction, so a
	// malformed call takes no lock.
	if err := CheckUpdateRequest(req); err != nil {
		return UpdateResult{}, err
	}

	var res UpdateResult
	err := s.store.WriteTx(ctx, func(tx pgx.Tx) error {
		ids := []int64{req.ID}
		if req.DuplicateOf.HasValue() && req.DuplicateOf.Value != req.ID {
			ids = append(ids, req.DuplicateOf.Value)
		}
		rows, err := s.store.LockMetadata(ctx, tx, ids...)
		if err != nil {
			return err
		}
		cur, ok := find(rows, req.ID)
		if !ok {
			return &NotFoundError{Field: "id", ID: req.ID}
		}
		t, err := ApplyUpdate(cur, req, s.now())
		if err != nil {
			return err
		}
		if !t.Changed {
			res.Metadata = cur
		} else {
			if dup := t.Metadata.DuplicateOf; dup != nil && !equalPtr(dup, cur.DuplicateOf) {
				if err := s.checkDuplicateTarget(ctx, tx, rows, cur.PapercutID, *dup); err != nil {
					return err
				}
			}
			res.Changed = true
			if res.Metadata, res.StateChange, err = s.write(ctx, tx, &ks, cur, t); err != nil {
				return err
			}
		}
		if res.Metadata.DuplicateOf != nil {
			root, found, err := s.store.DuplicateRootTx(ctx, tx, req.ID)
			if err != nil {
				return err
			}
			if !found {
				return &NotFoundError{Field: "id", ID: req.ID}
			}
			res.DuplicateRoot = &root
		}
		res.Summary, err = s.summaryTx(ctx, tx, req.ID)
		return err
	})
	if err != nil {
		return UpdateResult{}, err
	}
	res.Redacted = kinds(&ks)
	return res, nil
}

// checkDuplicateTarget checks a new duplicate_of target from its locked row:
// it must exist and must not itself be a duplicate (docs/design/mvp.md
// § 4.5, "State rules").
func (s *Service) checkDuplicateTarget(ctx context.Context, tx pgx.Tx, rows []Metadata, id, target int64) error {
	t, ok := find(rows, target)
	if !ok {
		return &NotFoundError{Field: "duplicate_of", ID: target}
	}
	if t.DuplicateOf == nil {
		return nil
	}
	root, found, err := s.store.DuplicateRootTx(ctx, tx, target)
	if err != nil {
		return err
	}
	if !found {
		return &NotFoundError{Field: "duplicate_of", ID: target}
	}
	if root == id {
		return &StateError{ID: id, Message: "papercut " + itoa(target) + " is itself a duplicate, and its duplicate root is papercut " +
			itoa(id) + " (this papercut); a papercut cannot be a duplicate of its own duplicate"}
	}
	return &StateError{ID: id, Message: "papercut " + itoa(target) + " is itself a duplicate (of papercut " +
		itoa(*t.DuplicateOf) + "); its duplicate root is papercut " + itoa(root) + ": retry with duplicate_of: " + itoa(root)}
}

// write stores a changed metadata row and, for a state change, appends the
// redacted state_change addendum built from the locked row and the stored
// one.
func (s *Service) write(ctx context.Context, tx pgx.Tx, ks *redact.KindSet, cur Metadata, t Transition) (Metadata, *Addendum, error) {
	md, err := s.store.UpdateMetadata(ctx, tx, t.Metadata)
	if err != nil {
		return Metadata{}, nil, err
	}
	if !t.StateChange {
		return md, nil, nil
	}
	sc, err := s.store.AppendAddendum(ctx, tx, NewAddendum{
		PapercutID: cur.PapercutID,
		Kind:       AddendumStateChange,
		Context:    s.context(ks, StateChangeContext(cur, md, t.Cleared)),
	})
	if err != nil {
		return Metadata{}, nil, err
	}
	return md, &sc, nil
}

// DuplicateRoot follows duplicate_of from id to the first papercut that is
// not a duplicate, and returns id itself when it is not a duplicate.
func (s *Service) DuplicateRoot(ctx context.Context, id int64) (int64, error) {
	root, found, err := s.store.DuplicateRoot(ctx, id)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, &NotFoundError{Field: "id", ID: id}
	}
	return root, nil
}

// summaryTx reads id's summary inside tx, so it reflects the call's own
// writes. id's metadata row is locked by then, so it exists.
func (s *Service) summaryTx(ctx context.Context, tx pgx.Tx, id int64) (Summary, error) {
	sums, err := s.store.SummariesTx(ctx, tx, []int64{id})
	if err != nil {
		return Summary{}, err
	}
	if len(sums) != 1 {
		return Summary{}, &NotFoundError{Field: "id", ID: id}
	}
	return sums[0], nil
}

// lockOne locks one papercut's metadata row, or returns a *NotFoundError.
func (s *Service) lockOne(ctx context.Context, tx pgx.Tx, id int64) (Metadata, error) {
	rows, err := s.store.LockMetadata(ctx, tx, id)
	if err != nil {
		return Metadata{}, err
	}
	md, ok := find(rows, id)
	if !ok {
		return Metadata{}, &NotFoundError{Field: "id", ID: id}
	}
	return md, nil
}

func find(rows []Metadata, id int64) (Metadata, bool) {
	for _, md := range rows {
		if md.PapercutID == id {
			return md, true
		}
	}
	return Metadata{}, false
}

// resolvedAs describes an inactive papercut's resolution, such as
// "resolved (fixed)" or "resolved (duplicate of papercut 7)".
func resolvedAs(md Metadata) string {
	if md.Resolution == nil {
		return "inactive"
	}
	if *md.Resolution == ResolutionDuplicate && md.DuplicateOf != nil {
		return "resolved (duplicate of papercut " + itoa(*md.DuplicateOf) + ")"
	}
	return "resolved (" + string(*md.Resolution) + ")"
}

func (s *Service) text(ks *redact.KindSet, v string, mode redact.Mode) string {
	out, k := s.redactor.Text(v, mode)
	ks.Add(k...)
	return out
}

func (s *Service) optText(ks *redact.KindSet, v *string) *string {
	if v == nil {
		return nil
	}
	return new(s.text(ks, *v, redact.MultiLine))
}

func (s *Service) context(ks *redact.KindSet, v map[string]any) map[string]any {
	if v == nil {
		return nil
	}
	out, k := s.redactor.Context(v)
	ks.Add(k...)
	return out
}

// kinds returns the kinds replaced, or nil when none were, so a response
// omits its redacted field.
func kinds(ks *redact.KindSet) []redact.Kind {
	if l := ks.List(); len(l) > 0 {
		return l
	}
	return nil
}

func kindNames(ks []AddendumKind) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
