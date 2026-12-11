//go:build integration

package store_test

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// scoreAll scores the pools against q in one write transaction, after the
// duplicate-check lock, and returns the scores by id.
func scoreAll(t *testing.T, s *store.Store, q papercuts.DedupQuery) map[int64]papercuts.DedupScore {
	t.Helper()
	if q.RegressionWindowDays == 0 {
		q.RegressionWindowDays = papercuts.DefaultDedupRegressionWindowDays
	}
	if q.StopWords == nil {
		q.StopWords = papercuts.DedupStopWords
	}
	var scores []papercuts.DedupScore
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		if err := s.LockDuplicateCheck(ctx, tx); err != nil {
			return err
		}
		var err error
		scores, err = s.ScoreDuplicates(ctx, tx, q)
		return err
	})
	if err != nil {
		t.Fatalf("score %q: %v", q.Title, err)
	}
	out := map[int64]papercuts.DedupScore{}
	for _, sc := range scores {
		if _, dup := out[sc.ID]; dup {
			t.Fatalf("papercut %d scored twice", sc.ID)
		}
		out[sc.ID] = sc
	}
	return out
}

// setResolved closes a papercut directly in the metadata row (no service
// rules apply in the store tests).
func setResolved(t *testing.T, s *store.Store, id int64, res papercuts.Resolution, at time.Time) {
	t.Helper()
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		var dup *int64
		if res == papercuts.ResolutionDuplicate {
			var other int64
			if err := tx.QueryRow(ctx, "SELECT min(id) FROM papercuts WHERE id <> $1", id).Scan(&other); err != nil {
				return err
			}
			dup = &other
		}
		_, err := tx.Exec(ctx, `UPDATE papercut_metadata
			SET active = false, resolution = $2::text::resolution, resolution_note = 'closed',
			    resolved_at = $3, duplicate_of = $4
			WHERE papercut_id = $1`, id, string(res), at, dup)
		return err
	})
	if err != nil {
		t.Fatalf("resolve %d as %s: %v", id, res, err)
	}
}

// TestScoreDuplicatePools: the active pool and the fixed-within-the-window
// pool are scored, each candidate once with its pool's kind; other closed
// papercuts and fixes older than the window are not candidates.
func TestScoreDuplicatePools(t *testing.T) {
	s, _ := newStore(t)
	now := time.Now()
	active := create(t, s, "go test hangs when Docker is not running", nil).Papercut.ID
	fixed := create(t, s, "go test hangs when Docker is not running", nil).Papercut.ID
	oldFix := create(t, s, "go test hangs when Docker is not running", nil).Papercut.ID
	closed := map[papercuts.Resolution]int64{}
	for _, r := range []papercuts.Resolution{papercuts.ResolutionWontFix, papercuts.ResolutionInvalid,
		papercuts.ResolutionObsolete, papercuts.ResolutionDuplicate} {
		closed[r] = create(t, s, "go test hangs when Docker is not running", nil).Papercut.ID
		setResolved(t, s, closed[r], r, now)
	}
	setResolved(t, s, fixed, papercuts.ResolutionFixed, now.Add(-89*24*time.Hour))
	setResolved(t, s, oldFix, papercuts.ResolutionFixed, now.Add(-91*24*time.Hour))

	got := scoreAll(t, s, papercuts.DedupQuery{Title: "go test hangs when Docker is not running"})
	if len(got) != 2 || got[active].Kind != papercuts.MatchDuplicate || got[fixed].Kind != papercuts.MatchRegression {
		t.Fatalf("scored %v, want only %d (duplicate) and %d (regression)", got, active, fixed)
	}

	wide := scoreAll(t, s, papercuts.DedupQuery{Title: "x", RegressionWindowDays: 120})
	if _, ok := wide[oldFix]; !ok || len(wide) != 3 {
		t.Errorf("with a 120-day window scored %v, want %d too", wide, oldFix)
	}
}

// TestScoreDuplicateSignals: trigram is whole-title similarity, full-text
// ranks every title lexeme ORed, and shared lexemes counts only non-stop
// lexemes.
func TestScoreDuplicateSignals(t *testing.T) {
	s, _ := newStore(t)
	id := create(t, s, "go test hangs when Docker is not running", nil).Papercut.ID
	other := create(t, s, "pnpm install fails behind corporate proxy", nil).Papercut.ID

	got := scoreAll(t, s, papercuts.DedupQuery{Title: "go test hangs if Docker daemon is stopped"})
	c := got[id]
	if c.SharedLexemes != 4 {
		t.Errorf("shared lexemes = %d, want 4 (go, test, hangs, docker)", c.SharedLexemes)
	}
	if c.FullText <= 0 || c.Trigram <= 0.3 || c.Vector != nil {
		t.Errorf("scores = %+v, want positive full-text, trigram above 0.3, and no vector", c)
	}
	if o := got[other]; o.FullText != 0 || o.SharedLexemes != 0 {
		t.Errorf("unrelated candidate scores %+v, want no full-text match", o)
	}

	// Stop words rank (the issue ORs every title lexeme) but share
	// nothing toward the floor.
	got = scoreAll(t, s, papercuts.DedupQuery{Title: "when is it not the"})
	if c := got[id]; c.FullText <= 0 || c.SharedLexemes != 0 {
		t.Errorf("stop-word title scores %+v, want a full-text rank and no shared lexemes", c)
	}
	// A title with no lexeme at all gives a NULL query, which ranks 0.
	got = scoreAll(t, s, papercuts.DedupQuery{Title: "!!! ???"})
	if c := got[id]; c.FullText != 0 || c.SharedLexemes != 0 {
		t.Errorf("punctuation-only title scores %+v, want no full-text match", c)
	}
	identical := scoreAll(t, s, papercuts.DedupQuery{Title: "go test hangs when Docker is not running"})
	if tg := identical[id].Trigram; tg != 1 {
		t.Errorf("identical title trigram = %v, want 1", tg)
	}
}

// TestScoreDuplicateQuoting: lexemes holding quotes, backslashes, and
// tsquery operators are matched as plain words, never parsed as syntax.
func TestScoreDuplicateQuoting(t *testing.T) {
	s, _ := newStore(t)
	title := `can't read C:\Users\me & 'quoted' | !bang (paren) path:*`
	id := create(t, s, title, nil).Papercut.ID
	got := scoreAll(t, s, papercuts.DedupQuery{Title: title})
	if c := got[id]; c.FullText <= 0 || c.SharedLexemes < 2 {
		t.Errorf("scores = %+v, want the title to match its own lexemes", c)
	}
}

// TestScoreDuplicateVector: the vector score is the cosine similarity to the
// new report's vector, only for candidates embedded by the same model, and
// absent when the new report has no vector or a zero vector.
func TestScoreDuplicateVector(t *testing.T) {
	s, _ := newStore(t)
	v := make([]float32, 768)
	v[0] = 1
	mk := func(title string, emb []float32, model string) int64 {
		rec, err := s.Create(ctx, store.NewPapercut{
			Title: title, Description: "d", Severity: papercuts.SeverityMedium, Embedding: emb, EmbeddingModel: model,
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec.Papercut.ID
	}
	same := mk("one", v, "m1")
	otherModel := mk("two", v, "m2")
	stale := mk("three", nil, "")

	q := make([]float32, 768)
	q[0], q[1] = 1, 1
	got := scoreAll(t, s, papercuts.DedupQuery{Title: "x", Embedding: q, EmbeddingModel: "m1"})
	if c := got[same]; c.Vector == nil || math.Abs(*c.Vector-1/math.Sqrt2) > 1e-6 {
		t.Errorf("same-model vector = %v, want %v", c.Vector, 1/math.Sqrt2)
	}
	for _, id := range []int64{otherModel, stale} {
		if got[id].Vector != nil {
			t.Errorf("papercut %d vector = %v, want none", id, *got[id].Vector)
		}
	}
	for _, q := range [][]float32{nil, make([]float32, 768)} {
		if c := scoreAll(t, s, papercuts.DedupQuery{Title: "x", Embedding: q, EmbeddingModel: "m1"})[same]; c.Vector != nil {
			t.Errorf("query vector %v: candidate vector = %v, want none", q == nil, *c.Vector)
		}
	}
}

// TestLockDuplicateCheckSerializes: a second transaction waits for the
// duplicate-check lock until the first commits.
func TestLockDuplicateCheckSerializes(t *testing.T) {
	s, pool := newStore(t)
	held := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unlock := func() { once.Do(func() { close(release) }) }
	defer unlock() // let the first transaction finish if the test fails
	done := make(chan error, 1)
	go func() {
		done <- s.WriteTx(ctx, func(tx pgx.Tx) error {
			if err := s.LockDuplicateCheck(ctx, tx); err != nil {
				return err
			}
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("the first transaction ended before taking the lock: %v", err)
	}
	acquired := make(chan struct{})
	second := make(chan error, 1)
	go func() {
		second <- s.WriteTx(ctx, func(tx pgx.Tx) error {
			err := s.LockDuplicateCheck(ctx, tx)
			close(acquired)
			return err
		})
	}()

	// Wait until the second backend is queued on the advisory lock, so the
	// wait is observed rather than inferred from a timing window.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-acquired:
			t.Fatal("the second transaction took the lock while the first held it")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the second transaction never waited on the lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	unlock()
	if err := errors.Join(<-done, <-second); err != nil {
		t.Fatal(err)
	}
}

// TestSummariesTx reads candidate summaries with the full workaround.
func TestSummariesTx(t *testing.T) {
	s, pool := newStore(t)
	w := "restart Docker Desktop"
	id := create(t, s, "go test hangs", &w).Papercut.ID
	sums := summariesTx(t, s, id, id+100)
	if len(sums) != 1 || sums[0].ID != id || sums[0].CurrentWorkaround == nil || *sums[0].CurrentWorkaround != w ||
		sums[0].RepoName == nil || *sums[0].RepoName != "papercuts-mcp" || !sums[0].Active || sums[0].FixPRURL != nil {
		t.Errorf("summaries = %+v", sums)
	}

	// fix_pr_url (#71 AC1.4): set while the papercut is active and its metadata
	// context's github.pr_url is a pull request URL, and absent once it is
	// resolved or when the value is not one.
	const url = "https://github.com/o/r/pull/8"
	setPR := func(id int64, v string) {
		exec(t, pool, `UPDATE papercut_metadata SET context = jsonb_build_object('github', jsonb_build_object('pr_url', $2::text))
			WHERE papercut_id = $1`, id, v)
	}
	setPR(id, url)
	notPR := create(t, s, "go vet is slow", nil).Papercut.ID
	setPR(notPR, "https://github.com/o/r/issues/8")
	if sums := summariesTx(t, s, id, notPR); len(sums) != 2 {
		t.Fatalf("summaries = %+v, want 2", sums)
	} else {
		for _, sm := range sums {
			switch {
			case sm.ID == id && (sm.FixPRURL == nil || *sm.FixPRURL != url):
				t.Errorf("active papercut with a pull request: fix_pr_url = %v, want %s", sm.FixPRURL, url)
			case sm.ID == notPR && sm.FixPRURL != nil:
				t.Errorf("github.pr_url not a pull request: fix_pr_url = %s, want none", *sm.FixPRURL)
			}
		}
	}
	setResolved(t, s, id, papercuts.ResolutionFixed, time.Now())
	if sums := summariesTx(t, s, id); len(sums) != 1 || sums[0].FixPRURL != nil {
		t.Errorf("resolved papercut: summaries = %+v, want no fix_pr_url", sums)
	}
}

// summariesTx reads the summaries of ids through SummariesTx.
func summariesTx(t *testing.T, s *store.Store, ids ...int64) []papercuts.Summary {
	t.Helper()
	var sums []papercuts.Summary
	err := s.WriteTx(ctx, func(tx pgx.Tx) error {
		var err error
		sums, err = s.SummariesTx(ctx, tx, ids)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sums
}
