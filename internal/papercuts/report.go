package papercuts

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
)

// ReportStatus is the outcome of a report (docs/design/mvp.md § 7.4).
type ReportStatus string

// Report statuses.
const (
	// ReportCreated means the papercut was stored.
	ReportCreated ReportStatus = "created"
	// ReportPossibleDuplicates means the report matched existing papercuts
	// and nothing was written.
	ReportPossibleDuplicates ReportStatus = "possible_duplicates"
)

// Candidate is a papercut that a blocked report likely duplicates: its
// summary, with the full current workaround, and the pool it matched in.
// The MCP layer applies the 300-character summary cut on the wire.
type Candidate struct {
	Summary
	MatchKind MatchKind `json:"match_kind"`
}

// ReportResult is the outcome of Report.
type ReportResult struct {
	Status ReportStatus
	// Record is the stored papercut when Status is created, and zero
	// otherwise.
	Record Record
	// Candidates holds up to MaxDuplicateCandidates matches when Status is
	// possible_duplicates, active-pool candidates first, and is nil
	// otherwise.
	Candidates []Candidate
	// Redacted lists the redaction kinds replaced in the inputs, or is nil.
	// It is set whatever the status, since redaction runs first.
	Redacted []redact.Kind
}

// Report is papercuts_report without its MCP encoding: Create with the
// duplicate check of docs/design/mvp.md § 7.4 as its pre-insert step.
//
// The order is: redact, validate, embed (before any transaction, so no lock
// is held during the call), then one write transaction that takes the
// shared serve lock, then the global duplicate-check lock, then scores both
// pools against the redacted report and applies MatchDuplicates. Every
// report takes the duplicate-check lock, confirmNew or not, so a check
// always sees every report committed before it.
//
// Without confirmNew, any match stops the create: nothing is written and
// the result is possible_duplicates with up to MaxDuplicateCandidates
// candidates. With confirmNew the papercut is created whatever matched, and
// one info-level line records the top match's scores, or that nothing
// matched, for tuning the thresholds; it never holds report text.
func (s *Service) Report(ctx context.Context, r Report, confirmNew bool) (ReportResult, error) {
	var top *DedupScore
	matched := 0
	step := func(ctx context.Context, tx pgx.Tx, np NewPapercut) (bool, any, error) {
		if err := s.store.LockDuplicateCheck(ctx, tx); err != nil {
			return false, nil, err
		}
		scores, err := s.store.ScoreDuplicates(ctx, tx, DedupQuery{
			Title:                np.Title,
			Embedding:            np.Embedding,
			EmbeddingModel:       np.EmbeddingModel,
			RegressionWindowDays: s.window,
			StopWords:            DedupStopWords,
		})
		if err != nil {
			return false, nil, err
		}
		matches := MatchDuplicates(scores, s.dedup)
		matched = len(matches)
		if len(matches) == 0 {
			return false, nil, nil
		}
		if confirmNew {
			top = &matches[0]
			return false, nil, nil
		}
		cands, err := s.candidates(ctx, tx, matches[:min(len(matches), MaxDuplicateCandidates)])
		if err != nil {
			return false, nil, err
		}
		return true, cands, nil
	}

	res, err := s.Create(ctx, r, step)
	if err != nil {
		return ReportResult{}, err
	}
	if res.Stopped {
		cands, _ := res.StopResult.([]Candidate)
		return ReportResult{Status: ReportPossibleDuplicates, Candidates: cands, Redacted: res.Redacted}, nil
	}
	if confirmNew {
		s.logConfirmNew(ctx, res.Record.Papercut.ID, top, matched)
	}
	return ReportResult{Status: ReportCreated, Record: res.Record, Redacted: res.Redacted}, nil
}

// RecordSummary returns the summary of a stored record, as the store's
// summary read builds it: repo_name is the report context's repo_name when
// it is a string.
func RecordSummary(r Record) Summary {
	pc, md, pr := r.Papercut, r.Metadata, r.Projection
	sm := Summary{
		ID: pc.ID, Title: pc.Title, Severity: md.Severity, Active: md.Active,
		Resolution: md.Resolution, ResolvedAt: md.ResolvedAt, DuplicateOf: md.DuplicateOf,
		CurrentWorkaround: pr.CurrentWorkaround, OccurrenceCount: pr.OccurrenceCount,
		LastSeenAt: pr.LastSeenAt, CreatedAt: pc.CreatedAt,
	}
	if name, ok := pc.Context["repo_name"].(string); ok {
		sm.RepoName = &name
	}
	return sm
}

// candidates reads the summaries of matches inside tx and returns them as
// candidates, in the order of matches.
func (s *Service) candidates(ctx context.Context, tx pgx.Tx, matches []DedupScore) ([]Candidate, error) {
	ids := make([]int64, len(matches))
	for i, m := range matches {
		ids[i] = m.ID
	}
	sums, err := s.store.SummariesTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Summary, len(sums))
	for _, sm := range sums {
		byID[sm.ID] = sm
	}
	out := make([]Candidate, 0, len(matches))
	for _, m := range matches {
		// Every match was scored in this transaction, under the lock, and
		// hard deletes are not exposed, so its summary is always there.
		if sm, ok := byID[m.ID]; ok {
			out = append(out, Candidate{Summary: sm, MatchKind: m.Kind})
		}
	}
	return out, nil
}

// logConfirmNew writes the one info line of a confirm_new report
// (docs/design/mvp.md § 7.4): the new papercut's id, the number of matches,
// and the top match's id, kind, scores, and shared lexemes, or matched=false
// when nothing matched. It holds no
// report text.
func (s *Service) logConfirmNew(ctx context.Context, id int64, top *DedupScore, matched int) {
	attrs := []slog.Attr{slog.Int64("papercut_id", id), slog.Bool("matched", top != nil)}
	if top != nil {
		vector := slog.Any("vector", nil)
		if top.Vector != nil {
			vector = slog.Float64("vector", *top.Vector)
		}
		attrs = append(attrs,
			slog.Int("matches", matched),
			slog.Int64("top_candidate_id", top.ID),
			slog.String("match_kind", string(top.Kind)),
			vector,
			slog.Float64("trigram", top.Trigram),
			slog.Float64("fulltext", top.FullText),
			slog.Int("shared_lexemes", top.SharedLexemes),
		)
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, "report created with confirm_new", attrs...)
}
