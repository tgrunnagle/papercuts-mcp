//go:build e2e_vector

package vector

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The embedder outage's service, and the bound on the wait for the backfill.
const (
	// ollamaService is the compose service the instance embeds with.
	ollamaService = "ollama"
	// backfillInterval is EMBEDDING_BACKFILL_INTERVAL's default, which the
	// tier runs.
	backfillInterval = 30 * time.Second
	// backfillBound bounds the wait for the backfill worker to embed the
	// papercuts reported during the outage: its backoff cap plus one cycle.
	// The outage lasts a few failed cycles at most, so the worker's wait when
	// the embedder returns is usually at most 240 s, after three backoffs
	// (30 s doubled three times).
	backfillBound = embed.MaxBackoff + backfillInterval
	// backfillPoll is the wait between two polls of the backfill.
	backfillPoll = 2 * time.Second
)

// TestEmbedderOutage stops the instance's ollama mid-run (docs/design/mvp.md
// § 6.3): search falls back to its word lists and says so, and reports are
// created without a vector. Once ollama is back, the backfill worker embeds
// them, so a paraphrase finds one through the vector list again, and the
// vector signal of the duplicate check blocks a reworded report of the
// other. A cleanup registered before the stop starts ollama again and
// repeats the warm-up, so the instance is whole for the tests after this one
// whether it passes or fails.
func TestEmbedderOutage(t *testing.T) {
	c := connect(t)
	u := tier.URL(t)
	project := tier.ComposeProject(t)
	repo := harness.RepoName(t)
	for _, field := range []string{"title", "description", "workaround"} {
		seedWords := harness.Words(seed[field].(string))
		for _, w := range harness.Words(paraphrase) {
			if slices.Contains(seedWords, w) {
				t.Fatalf("the paraphrase shares %q with the seed's %s; it must share no word", w, field)
			}
		}
	}
	title, origTitle := rewordedReport["title"].(string), rewordedOriginal["title"].(string)
	origText := origTitle + "\n" + rewordedOriginal["description"].(string)
	// Clear of the title rules, the reworded report can be blocked only by the
	// vector signal.
	if err := harness.TitleRulesClear(title, origTitle, origText); err != nil {
		t.Fatal(err)
	}

	// The distractor is reported, and embedded, before the outage. Nothing
	// the paraphrase could match is.
	reportCtx := map[string]any{"repo_name": repo}
	other := c.Seed(harness.With(distractor, "context", reportCtx))

	t.Cleanup(func() {
		if err := harness.StartService(project, ollamaService); err != nil {
			t.Errorf("cleanup: %v", err)
			return
		}
		if err := warmUp(u); err != nil {
			t.Errorf("cleanup: warm-up after starting %s again: %v", ollamaService, err)
		}
	})
	if err := harness.StopService(project, ollamaService); err != nil {
		t.Fatal(err)
	}

	// AC1.1: search falls back to the word lists and says so.
	out := c.Call(mcpserver.SearchToolName, map[string]any{"query": distractor["title"], "context_filter": reportCtx})
	if degraded, _ := out["degraded"].([]any); !slices.Equal(degraded, []any{"vector"}) {
		t.Errorf("search during the outage: degraded = %v, want [vector]", out["degraded"])
	}
	found := false
	for _, r := range harness.Results(t, out) {
		if r["id"] == other["id"] {
			found = true
			if match, _ := r["match"].([]any); !slices.Contains(match, any("fulltext")) {
				t.Errorf("search during the outage: the distractor's match = %v, want fulltext in it", r["match"])
			}
		}
	}
	if !found {
		t.Errorf("search during the outage for the distractor's title: ids %v, want papercut %v",
			harness.IDs(harness.Results(t, out)), other["id"])
	}

	// AC1.2: reports are created, without a vector.
	target := c.Seed(harness.With(seed, "context", reportCtx))
	original := c.Seed(harness.With(rewordedOriginal, "context", reportCtx))

	// AC1.3: ollama is back, and the backfill worker embeds both papercuts.
	if err := harness.StartService(project, ollamaService); err != nil {
		t.Fatal(err)
	}
	if err := warmUp(u); err != nil {
		t.Fatalf("warm-up after starting %s again: %v", ollamaService, err)
	}
	waitForBackfill(t, c, project, reportCtx, target, original)

	query := search(t, c, "paraphrase search after the backfill", map[string]any{"query": paraphrase, "context_filter": reportCtx})
	results := harness.Results(t, query)
	if len(results) == 0 {
		t.Fatalf("paraphrase search after the backfill returned nothing, want papercut %v first", target["id"])
	}
	if results[0]["id"] != target["id"] {
		t.Errorf("paraphrase search after the backfill: first result %v (%v), want papercut %v (%v)",
			results[0]["id"], results[0]["title"], target["id"], target["title"])
	}
	if match, _ := results[0]["match"].([]any); !slices.Contains(match, any("vector")) {
		t.Errorf("paraphrase search after the backfill: first result's match = %v, want vector in it", results[0]["match"])
	}

	// AC1.4: the original's backfilled vector blocks the reworded report.
	out = c.Report(harness.With(rewordedReport, "context", reportCtx))
	if out["status"] != "possible_duplicates" {
		t.Fatalf("reworded report after the backfill: status %v, want possible_duplicates with papercut %v", out["status"], original["id"])
	}
	cands, _ := out["candidates"].([]any)
	for _, raw := range cands {
		if cand, _ := raw.(map[string]any); cand["id"] == original["id"] {
			if cand["match_kind"] != "duplicate" {
				t.Errorf("reworded report after the backfill: the original's match_kind = %v, want duplicate", cand["match_kind"])
			}
			return
		}
	}
	t.Errorf("reworded report after the backfill: candidates = %v, want papercut %v as a duplicate", cands, original["id"])
}

// waitForBackfill polls a query-mode search filtered on reportCtx every
// backfillPoll until every one of papercuts carries vector in its match, and
// fails the test when backfillBound runs out first. The vector list has no
// score threshold (docs/design/mvp.md § 7.1), so a papercut is in it exactly
// when it holds a vector, and the worker writes each row back on its own, so
// every one is waited for.
func waitForBackfill(t *testing.T, c *harness.Client, project string, reportCtx map[string]any, papercuts ...map[string]any) {
	t.Helper()
	start := time.Now()
	args := map[string]any{"query": paraphrase, "context_filter": reportCtx}
	for {
		var missing []string
		embedded := map[any]bool{}
		out := c.Call(mcpserver.SearchToolName, args)
		if out["degraded"] == nil {
			for _, r := range harness.Results(t, out) {
				if match, _ := r["match"].([]any); slices.Contains(match, any("vector")) {
					embedded[r["id"]] = true
				}
			}
		}
		for _, p := range papercuts {
			if !embedded[p["id"]] {
				missing = append(missing, fmt.Sprintf("%v (%q)", p["id"], p["title"]))
			}
		}
		if len(missing) == 0 {
			t.Logf("backfill: the papercuts reported during the outage hold a vector after %s", time.Since(start).Round(time.Second))
			return
		}
		if time.Since(start) >= backfillBound {
			unobserved := ""
			if out["degraded"] != nil {
				unobserved = fmt.Sprintf(" (the last search carried degraded %v, so it could not show their vectors: "+
					"the query embed failed, not necessarily the backfill)", out["degraded"])
			}
			t.Fatalf("backfill: after %s, the bound (the backfill worker's %s backoff cap plus one %s cycle, "+
				"which covers its 240 s wait once it has backed off three times), papercuts %s still lack a vector%s; "+
				"see docker compose -p %s logs papercuts %s",
				backfillBound, embed.MaxBackoff, backfillInterval, strings.Join(missing, ", "), unobserved, project, ollamaService)
		}
		time.Sleep(backfillPoll)
	}
}
