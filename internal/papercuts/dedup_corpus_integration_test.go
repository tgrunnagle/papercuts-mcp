//go:build integration

package papercuts_test

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// TestDedupFixtureCorpus covers AC1.8: with the embedder disabled, so only
// the title signals decide, the default trigram and full-text rules flag
// every duplicate pair of the fixture corpus and no distinct pair. Every
// existing papercut is in the active pool at once, so ranks are computed
// over the whole corpus. A distinct report that is created is closed as
// invalid afterwards, so it does not join the pool of the next pair.
//
// It logs each pair's outcome and its title scores; run it with -v to see
// them.
func TestDedupFixtureCorpus(t *testing.T) {
	pairs := loadCorpus(t)
	e := newEnv(t)
	existing := make([]int64, len(pairs))
	for i, p := range pairs {
		res, err := e.svc.Create(ctx, papercuts.Report{Title: p.Existing.Title, Description: p.Existing.Description}, nil)
		if err != nil {
			t.Fatal(err)
		}
		existing[i] = res.Record.Papercut.ID
	}

	for i, p := range pairs {
		sc := e.scores(t, p.Report.Title)[existing[i]]
		res := e.mustReport(t, papercuts.Report{Title: p.Report.Title, Description: p.Report.Description}, false)
		outcome := string(res.Status)
		switch p.Kind {
		case "duplicate":
			found := false
			for _, c := range res.Candidates {
				found = found || c.ID == existing[i]
			}
			if !found {
				t.Errorf("duplicate pair %q / %q: %s with candidates %v, want papercut %d",
					p.Existing.Title, p.Report.Title, res.Status, candidateIDs(res), existing[i])
				outcome = "MISSED"
			}
		case "distinct":
			if res.Status != papercuts.ReportCreated {
				t.Errorf("distinct pair %q / %q: %s with candidates %v, want created",
					p.Existing.Title, p.Report.Title, res.Status, candidateIDs(res))
				outcome = "FLAGGED"
			} else {
				e.resolve(t, res.Record.Papercut.ID, papercuts.ResolutionInvalid, "corpus run")
			}
		}
		t.Logf("%-9s  trigram %.3f  fulltext %.3f  shared %d  -> %-19s  %s (%s)",
			p.Kind, sc.Trigram, sc.FullText, sc.SharedLexemes, outcome, p.Report.Title, p.Existing.Title)
	}
}
