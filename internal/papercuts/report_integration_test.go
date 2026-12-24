//go:build integration

package papercuts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

const dockerTitle = "go test hangs when Docker is not running"

// withService returns e with a service over the same store that embeds with
// emb and uses opts.
func (e env) withService(emb papercuts.Embedder, opts papercuts.ServiceOptions) env {
	e.svc = papercuts.NewService(e.st, redact.New(true), emb, opts)
	return e
}

func newReport(title string) papercuts.Report {
	return papercuts.Report{Title: title, Description: "description of " + title}
}

// mustReport runs Report and fails the test on an error.
func (e env) mustReport(t *testing.T, r papercuts.Report, confirmNew bool) papercuts.ReportResult {
	t.Helper()
	res, err := e.svc.Report(ctx, r, confirmNew)
	if err != nil {
		t.Fatalf("report %q: %v", r.Title, err)
	}
	return res
}

func wantCreated(t *testing.T, res papercuts.ReportResult) int64 {
	t.Helper()
	if res.Status != papercuts.ReportCreated || res.Record.Papercut.ID == 0 || res.Candidates != nil {
		t.Fatalf("result = %s with %d candidates, want created", res.Status, len(res.Candidates))
	}
	return res.Record.Papercut.ID
}

// wantCandidate checks that res is possible_duplicates and holds id with
// kind, and returns that candidate.
func wantCandidate(t *testing.T, res papercuts.ReportResult, id int64, kind papercuts.MatchKind) papercuts.Candidate {
	t.Helper()
	if res.Status != papercuts.ReportPossibleDuplicates || res.Record.Papercut.ID != 0 {
		t.Fatalf("result = %s (record %d), want possible_duplicates", res.Status, res.Record.Papercut.ID)
	}
	for _, c := range res.Candidates {
		if c.ID == id {
			if c.MatchKind != kind {
				t.Errorf("candidate %d match_kind = %s, want %s", id, c.MatchKind, kind)
			}
			return c
		}
	}
	t.Fatalf("candidates %v do not include papercut %d", candidateIDs(res), id)
	return papercuts.Candidate{}
}

func candidateIDs(res papercuts.ReportResult) []int64 {
	ids := make([]int64, len(res.Candidates))
	for i, c := range res.Candidates {
		ids[i] = c.ID
	}
	return ids
}

// fixedAt resolves id as fixed and moves its resolved_at to at.
func (e env) fixedAt(t *testing.T, id int64, at time.Time) {
	t.Helper()
	e.resolve(t, id, papercuts.ResolutionFixed, "fixed it")
	if _, err := e.pool.Exec(ctx, "UPDATE papercut_metadata SET resolved_at = $2 WHERE papercut_id = $1", id, at); err != nil {
		t.Fatal(err)
	}
}

// rowCounts counts the papercuts, papercut_metadata, papercut_search, and
// addendums rows.
func rowCounts(t *testing.T, pool *pgxpool.Pool) [4]int {
	t.Helper()
	var c [4]int
	for i, tbl := range []string{"papercuts", "papercut_metadata", "papercut_search", "addendums"} {
		c[i] = count(t, pool, "SELECT count(*) FROM "+tbl)
	}
	return c
}

// scores returns the duplicate-check scores of every candidate against
// title, by id, as the report path would compute them without a vector.
func (e env) scores(t *testing.T, title string) map[int64]papercuts.DedupScore {
	t.Helper()
	return e.scoreQuery(t, papercuts.DedupQuery{Title: title})
}

// scoreQuery returns the duplicate-check scores of every candidate against
// q, by id, with the default window and stop words.
func (e env) scoreQuery(t *testing.T, q papercuts.DedupQuery) map[int64]papercuts.DedupScore {
	t.Helper()
	q.RegressionWindowDays = papercuts.DefaultDedupRegressionWindowDays
	q.StopWords = papercuts.DedupStopWords
	out := map[int64]papercuts.DedupScore{}
	err := e.st.WriteTx(ctx, func(tx pgx.Tx) error {
		scores, err := e.st.ScoreDuplicates(ctx, tx, q)
		for _, s := range scores {
			out[s.ID] = s
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestReportUnrelatedWithOneRowPools covers AC1.3: with one active and one
// recently fixed papercut, each the only row of its pool, an unrelated report
// is created. Each row ranks first in its pool on trigram and full-text (it
// shares one word with the report), so only the floors stop a match.
func TestReportUnrelatedWithOneRowPools(t *testing.T) {
	f := embed.NewFake("fake-model", 768)
	e := newEmbedEnv(t, f)
	active := e.report(t, dockerTitle)
	fixed := e.report(t, "pnpm install fails behind corporate proxy")
	e.fixedAt(t, fixed, time.Now().Add(-10*24*time.Hour))

	r := newReport("terraform plan hangs on every run for proxy tags")
	vs, err := f.EmbedDocuments(ctx, []string{papercuts.EmbeddedText(r.Title, r.Description, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	sc := e.scoreQuery(t, papercuts.DedupQuery{Title: r.Title, Embedding: vs[0], EmbeddingModel: f.Model()})
	for _, id := range []int64{active, fixed} {
		s := sc[id]
		if s.Trigram <= 0 || s.Trigram >= papercuts.DedupTrigramFloor ||
			s.FullText <= 0 || s.SharedLexemes != 1 ||
			s.Vector == nil || *s.Vector >= papercuts.DedupVectorFloor {
			t.Fatalf("papercut %d scores %+v: want positive trigram and full-text below their floors, and a vector below its floor", id, s)
		}
	}
	wantCreated(t, e.mustReport(t, r, false))
}

// TestReportDuplicateEmbedderDown covers AC1.4: with the embedder failing, a
// close restatement of an active papercut's title matches through the
// two-of-three rule (trigram and full-text), not an outright threshold.
func TestReportDuplicateEmbedderDown(t *testing.T) {
	f := embed.NewFake("fake-model", 768)
	e := newEmbedEnv(t, f)
	id := e.report(t, dockerTitle)
	e.report(t, "pnpm install fails behind corporate proxy")
	f.RejectAll()

	title := "go test hangs if Docker daemon is stopped"
	if sc := e.scores(t, title)[id]; sc.Trigram >= papercuts.DefaultDedupTrigramThreshold || sc.Trigram < papercuts.DedupTrigramFloor ||
		sc.SharedLexemes < papercuts.DedupSharedLexemesFloor {
		t.Fatalf("scores %+v do not exercise the two-of-three rule", sc)
	}
	res := e.mustReport(t, newReport(title), false)
	wantCandidate(t, res, id, papercuts.MatchDuplicate)
	if n := len(f.Calls()); n != 3 {
		t.Errorf("embedder called %d times, want 3 (two setup reports and the failed one)", n)
	}
}

// TestDedupRanksPerPool covers AC1.5: a regression candidate that ranks
// first in its own pool on two counted signals matches although an active
// candidate outscores it on both.
func TestDedupRanksPerPool(t *testing.T) {
	e := newEnv(t)
	title := dockerTitle
	active := e.report(t, "go test hangs when Docker is not running on macOS")
	fixed := e.report(t, "go test hangs while Docker starts")
	e.fixedAt(t, fixed, time.Now().Add(-5*24*time.Hour))

	sc := e.scores(t, title)
	a, r := sc[active], sc[fixed]
	if a.Trigram <= r.Trigram || a.FullText <= r.FullText {
		t.Fatalf("active %+v does not outscore regression %+v on both signals", a, r)
	}
	if r.Trigram >= papercuts.DefaultDedupTrigramThreshold || r.Trigram < papercuts.DedupTrigramFloor || r.SharedLexemes < papercuts.DedupSharedLexemesFloor {
		t.Fatalf("regression scores %+v do not exercise the two-of-three rule", r)
	}
	res := e.mustReport(t, newReport(title), false)
	wantCandidate(t, res, fixed, papercuts.MatchRegression)
}

// TestRegressionWindow covers AC1.6: a papercut fixed 91 days ago is outside
// the default window and inside a 120-day one.
func TestRegressionWindow(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, dockerTitle)
	e.fixedAt(t, id, time.Now().Add(-91*24*time.Hour))

	wide := e.withService(nil, papercuts.ServiceOptions{DedupRegressionWindowDays: 120})
	wantCandidate(t, wide.mustReport(t, newReport(dockerTitle), false), id, papercuts.MatchRegression)
	wantCreated(t, e.mustReport(t, newReport(dockerTitle), false))
}

// TestClosedResolutionsNotChecked covers AC1.7: a report that matches only a
// papercut closed as wont_fix, invalid, obsolete, or duplicate is created.
func TestClosedResolutionsNotChecked(t *testing.T) {
	for _, r := range []papercuts.Resolution{papercuts.ResolutionWontFix, papercuts.ResolutionInvalid,
		papercuts.ResolutionObsolete, papercuts.ResolutionDuplicate} {
		t.Run(string(r), func(t *testing.T) {
			e := newEnv(t)
			id := e.report(t, dockerTitle)
			if r == papercuts.ResolutionDuplicate {
				root := e.report(t, "pnpm install fails behind corporate proxy")
				e.update(t, duplicateReq(id, root))
			} else {
				e.resolve(t, id, r, "closed")
			}
			wantCreated(t, e.mustReport(t, newReport(dockerTitle), false))
		})
	}
}

// TestReportPossibleDuplicateWritesNothing covers AC2.1.
func TestReportPossibleDuplicateWritesNothing(t *testing.T) {
	e := newEmbedEnv(t, embed.NewFake("fake-model", 768))
	w := "start Docker Desktop first"
	created, err := e.svc.Report(ctx, papercuts.Report{Title: dockerTitle, Description: "d", Workaround: &w}, false)
	if err != nil {
		t.Fatal(err)
	}
	id := wantCreated(t, created)
	if _, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: "run colima start"}); err != nil {
		t.Fatal(err)
	}
	before := rowCounts(t, e.pool)

	res := e.mustReport(t, newReport(dockerTitle), false)
	c := wantCandidate(t, res, id, papercuts.MatchDuplicate)
	if c.CurrentWorkaround == nil || *c.CurrentWorkaround != "run colima start" || c.Title != dockerTitle || !c.Active {
		t.Errorf("candidate = %+v, want the papercut's summary with its current workaround", c.Summary)
	}
	if after := rowCounts(t, e.pool); after != before {
		t.Errorf("row counts %v, want %v unchanged", after, before)
	}
}

// TestReportRegressionCandidate covers AC2.2.
func TestReportRegressionCandidate(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, dockerTitle)
	e.fixedAt(t, id, time.Now().Add(-10*24*time.Hour))
	c := wantCandidate(t, e.mustReport(t, newReport(dockerTitle), false), id, papercuts.MatchRegression)
	if c.Active || c.Resolution == nil || *c.Resolution != papercuts.ResolutionFixed {
		t.Errorf("candidate = %+v, want the fixed papercut", c.Summary)
	}
}

// TestReportIgnoresType covers #88 AC1.6: the duplicate check matches the
// same problem filed under the other type, in both pools, and the
// candidate's summary shows its own type.
func TestReportIgnoresType(t *testing.T) {
	for _, tc := range []struct{ filed, reported papercuts.Type }{
		{papercuts.TypeFriction, papercuts.TypeBug},
		{papercuts.TypeBug, papercuts.TypeFriction},
	} {
		t.Run(string(tc.reported)+" matches "+string(tc.filed), func(t *testing.T) {
			e := newEnv(t)
			first, again := newReport(dockerTitle), newReport(dockerTitle)
			first.Type, again.Type = tc.filed, tc.reported
			id := wantCreated(t, e.mustReport(t, first, false))

			for _, kind := range []papercuts.MatchKind{papercuts.MatchDuplicate, papercuts.MatchRegression} {
				if kind == papercuts.MatchRegression {
					e.fixedAt(t, id, time.Now().Add(-10*24*time.Hour))
				}
				before := rowCounts(t, e.pool)
				c := wantCandidate(t, e.mustReport(t, again, false), id, kind)
				if c.Type != tc.filed {
					t.Errorf("%s candidate type = %q, want %q", kind, c.Type, tc.filed)
				}
				if after := rowCounts(t, e.pool); after != before {
					t.Errorf("%s: row counts %v, want %v unchanged", kind, after, before)
				}
			}
		})
	}
}

// TestReportCandidateCapAndOrder covers AC2.3: 8 matches, 6 active and 2
// recently fixed, give 5 candidates, active ones first.
func TestReportCandidateCapAndOrder(t *testing.T) {
	e := newEnv(t)
	var ids []int64
	for range 8 {
		ids = append(ids, e.report(t, dockerTitle))
	}
	// Fix the two highest ids: id order alone would put them first, so only
	// the pool order keeps them out of the five.
	for _, id := range ids[6:] {
		e.fixedAt(t, id, time.Now().Add(-24*time.Hour))
	}
	res := e.mustReport(t, newReport(dockerTitle), false)
	if res.Status != papercuts.ReportPossibleDuplicates || len(res.Candidates) != papercuts.MaxDuplicateCandidates {
		t.Fatalf("result = %s with %d candidates, want 5", res.Status, len(res.Candidates))
	}
	// Every score ties, so the active candidates come by id descending.
	want := []int64{ids[5], ids[4], ids[3], ids[2], ids[1]}
	for i, c := range res.Candidates {
		if c.ID != want[i] || c.MatchKind != papercuts.MatchDuplicate {
			t.Errorf("candidate %d = %d (%s), want %d (duplicate)", i, c.ID, c.MatchKind, want[i])
		}
	}

	// With only 3 active matches, the regression candidates follow them.
	for _, id := range ids[:3] {
		e.resolve(t, id, papercuts.ResolutionInvalid, "noise")
	}
	res = e.mustReport(t, newReport(dockerTitle), false)
	want = []int64{ids[5], ids[4], ids[3], ids[7], ids[6]}
	if res.Status != papercuts.ReportPossibleDuplicates || len(res.Candidates) != len(want) {
		t.Fatalf("result = %s with %d candidates, want %d", res.Status, len(res.Candidates), len(want))
	}
	for i, c := range res.Candidates {
		kind := papercuts.MatchDuplicate
		if i >= 3 {
			kind = papercuts.MatchRegression
		}
		if c.ID != want[i] || c.MatchKind != kind {
			t.Errorf("candidate %d = %d (%s), want %d (%s)", i, c.ID, c.MatchKind, want[i], kind)
		}
	}
}

// TestReportConfirmNewCreates covers AC2.4.
func TestReportConfirmNewCreates(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, dockerTitle)
	wantCandidate(t, e.mustReport(t, newReport(dockerTitle), false), id, papercuts.MatchDuplicate)
	res := e.mustReport(t, newReport(dockerTitle), true)
	newID := wantCreated(t, res)
	if newID == id || res.Record.Papercut.Title != dockerTitle || !res.Record.Metadata.Active {
		t.Errorf("record = %+v, want a new active papercut", res.Record.Papercut)
	}
	if n := count(t, e.pool, "SELECT count(*) FROM papercuts"); n != 2 {
		t.Errorf("%d papercuts, want 2", n)
	}
}

// TestReportConcurrentDuplicates covers AC2.5: two identical reports
// released together produce one papercut, and the other call names it.
func TestReportConcurrentDuplicates(t *testing.T) {
	e := newEnv(t)
	for i := range 20 {
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]papercuts.ReportResult, 2)
		errs := make([]error, 2)
		for j := range 2 {
			wg.Go(func() {
				<-start
				results[j], errs[j] = e.svc.Report(ctx, newReport(dockerTitle), false)
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: %v", i, err)
			}
		}
		created, blocked := results[0], results[1]
		if created.Status != papercuts.ReportCreated {
			created, blocked = blocked, created
		}
		id := wantCreated(t, created)
		wantCandidate(t, blocked, id, papercuts.MatchDuplicate)
		if len(blocked.Candidates) != 1 {
			t.Errorf("iteration %d: candidates %v, want only %d", i, candidateIDs(blocked), id)
		}
		// Close it as noise so the next iteration starts from empty pools.
		e.resolve(t, id, papercuts.ResolutionInvalid, "test iteration")
	}
	if n := count(t, e.pool, "SELECT count(*) FROM papercuts"); n != 20 {
		t.Errorf("%d papercuts after 20 iterations, want 20", n)
	}
}

// gatedEmbedder blocks the embed of any text containing "blocked" until
// release is closed, and signals entered when it starts waiting.
type gatedEmbedder struct {
	*embed.Fake
	entered chan struct{}
	release chan struct{}
}

func (g gatedEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if strings.Contains(texts[0], "blocked") {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.Fake.EmbedDocuments(ctx, texts)
}

// TestReportEmbedOutsideLock covers AC2.6: the embed runs before the
// transaction, so a report whose embed is blocked holds no lock, and another
// report completes meanwhile.
func TestReportEmbedOutsideLock(t *testing.T) {
	g := gatedEmbedder{Fake: embed.NewFake("fake-model", 768), entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(g.release) }) }
	defer release() // unblock the first report if the test fails early
	e := newEmbedEnv(t, g)
	done := make(chan papercuts.ReportResult, 1)
	go func() {
		res, err := e.svc.Report(ctx, newReport("blocked report: pnpm install fails behind corporate proxy"), false)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	<-g.entered

	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := e.svc.Report(cctx, newReport(dockerTitle), false)
	if err != nil {
		t.Fatalf("second report while the first embed is blocked: %v", err)
	}
	wantCreated(t, res)
	select {
	case <-done:
		t.Fatal("the blocked report finished before its embed was released")
	default:
	}
	release()
	wantCreated(t, <-done)
}

// TestReportMaintenanceBeforeDedupLock covers AC2.7: while the serve key is
// held exclusively, a report returns the maintenance error at once, though
// another session holds the duplicate-check lock, and writes nothing.
func TestReportMaintenanceBeforeDedupLock(t *testing.T) {
	e := newEnv(t)
	for _, key := range []int64{store.ServeLockKey, store.DuplicateCheckLockKey} {
		conn, err := pgx.Connect(ctx, e.pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(ctx) })
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
			t.Fatal(err)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := e.svc.Report(cctx, newReport(dockerTitle), false)
	if err != store.ErrMaintenance { // returned unchanged, so ==, not errors.Is
		t.Fatalf("error = %v, want store.ErrMaintenance itself", err)
	}
	if c := rowCounts(t, e.pool); c != [4]int{} {
		t.Errorf("row counts %v, want nothing written", c)
	}
}

// lockedWriter serializes writes to a buffer shared with the test.
type lockedWriter struct {
	buf *bytes.Buffer
	mu  *sync.Mutex
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// slogJSON returns a logger that writes JSON lines at debug and above to buf.
func slogJSON(buf *bytes.Buffer, mu *sync.Mutex) *slog.Logger {
	return slog.New(slog.NewJSONHandler(lockedWriter{buf, mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// argSpy is a pgx query tracer that records every query's arguments.
type argSpy struct {
	mu   sync.Mutex
	sql  []string
	args []string
}

func (s *argSpy) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, d.SQL)
	for _, a := range d.Args {
		// Format what a pointer points to, not its address.
		if v := reflect.ValueOf(a); v.Kind() == reflect.Pointer {
			if v.IsNil() {
				continue
			}
			a = v.Elem().Interface()
		}
		if b, ok := a.([]byte); ok {
			a = string(b)
		}
		s.args = append(s.args, fmt.Sprint(a))
	}
	return ctx
}

func (s *argSpy) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *argSpy) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql, s.args = nil, nil
}

// TestReportDuplicateRedactsFirst covers AC2.8: the raw token never reaches
// the embedder or any query argument, neither when the report is created
// nor when it returns possible_duplicates.
func TestReportDuplicateRedactsFirst(t *testing.T) {
	base := newEnv(t)
	spy := &argSpy{}
	cfg, err := pgxpool.ParseConfig(base.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = spy
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f := embed.NewFake("fake-model", 768)
	st := store.New(pool)
	e := env{svc: papercuts.NewService(st, redact.New(true), f, papercuts.ServiceOptions{}), st: st, pool: pool}

	w := "unset GITHUB_TOKEN=" + ghToken + " before pushing"
	r := papercuts.Report{
		Title:       "push fails with token " + ghToken,
		Description: "CI exports GITHUB_TOKEN=" + ghToken + " and git push still asks for a password",
		Workaround:  &w,
	}
	check := func(phase string) {
		t.Helper()
		spy.mu.Lock()
		defer spy.mu.Unlock()
		scored := false
		for _, q := range spy.sql {
			scored = scored || strings.Contains(q, "regression_pool")
		}
		if !scored {
			t.Errorf("%s: the duplicate-check query did not run", phase)
		}
		for _, a := range spy.args {
			if strings.Contains(a, ghToken) {
				t.Errorf("%s: a query argument holds the raw token: %.80s", phase, a)
			}
		}
		for _, txt := range f.Texts() {
			if strings.Contains(txt, ghToken) {
				t.Errorf("%s: the embedder received the raw token", phase)
			}
		}
	}

	res := e.mustReport(t, r, false)
	id := wantCreated(t, res)
	if len(res.Redacted) == 0 {
		t.Error("created: redacted is empty")
	}
	check("created")

	spy.reset()
	res = e.mustReport(t, r, false)
	wantCandidate(t, res, id, papercuts.MatchDuplicate)
	if len(res.Redacted) == 0 {
		t.Error("possible_duplicates: redacted is empty")
	}
	check("possible_duplicates")
}

// TestConfirmNewLoggedOnce covers AC2.9: one info line per confirm_new
// report, with the top match's scores or a no-match marker, none without
// confirm_new, and never the report's text.
func TestConfirmNewLoggedOnce(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	log := slogJSON(&buf, &mu)
	e := newEnv(t).withService(embed.NewFake("fake-model", 768), papercuts.ServiceOptions{Logger: log})
	lines := func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		var out []map[string]any
		for l := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
			if l == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("log line %q: %v", l, err)
			}
			out = append(out, m)
		}
		buf.Reset()
		return out
	}
	desc := "the integration suite never finishes"
	r := papercuts.Report{Title: dockerTitle, Description: desc}

	id := wantCreated(t, e.mustReport(t, r, false))
	wantCandidate(t, e.mustReport(t, r, false), id, papercuts.MatchDuplicate)
	if l := lines(); len(l) != 0 {
		t.Fatalf("reports without confirm_new logged %v", l)
	}

	newID := wantCreated(t, e.mustReport(t, r, true))
	l := lines()
	if len(l) != 1 {
		t.Fatalf("confirm_new report logged %d lines, want 1: %v", len(l), l)
	}
	got := l[0]
	if got["level"] != "INFO" || got["papercut_id"] != float64(newID) || got["matched"] != true ||
		got["top_candidate_id"] != float64(id) || got["match_kind"] != "duplicate" ||
		got["trigram"] != float64(1) || got["vector"] == nil || got["fulltext"] == nil {
		t.Errorf("log line = %v", got)
	}

	wantCreated(t, e.mustReport(t, papercuts.Report{Title: "terraform plan shows drift for tags", Description: desc}, true))
	l = append(l, lines()...)
	if len(l) != 2 || l[1]["matched"] != false || l[1]["top_candidate_id"] != nil {
		t.Errorf("confirm_new with no match logged %v, want one matched=false line", l[1:])
	}
	for _, line := range l {
		raw, _ := json.Marshal(line)
		if strings.Contains(string(raw), "Docker") || strings.Contains(string(raw), "terraform") || strings.Contains(string(raw), desc) {
			t.Errorf("log line holds report text: %s", raw)
		}
	}
}
