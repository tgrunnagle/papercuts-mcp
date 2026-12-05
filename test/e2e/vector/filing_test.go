//go:build e2e_vector

package vector

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The reworded duplicate pair. Their titles share no word outside the
// original's description, which holds "browser", and have trigram similarity
// about 0.08, so neither title floor of the duplicate check is met (the
// full-text floor needs two shared title lexemes, the trigram floor 0.3) and
// only the vector signal can block the report. Their cosine similarity from
// nomic-embed-text:v1.5, embedding each as the server does (title,
// description, and the search_document: prefix), measured against a
// vector-tier instance's Ollama, is 0.9167, over DEDUP_VECTOR_THRESHOLD's
// 0.85. The pair is not in internal/papercuts/testdata/dedup_corpus.json,
// whose test runs with the embedder off and could not pass it.
var (
	rewordedOriginal = map[string]any{
		"title": "Dev server ignores edits to HTML templates",
		"description": "After the first save, editing a file under web/templates no longer refreshes the page in the browser. " +
			"The dev server goes on serving the old HTML until it is restarted.",
	}
	rewordedReport = map[string]any{
		"title": "Saved changes never reach the browser without a restart",
		"description": "Once a file under web/templates has been saved once, later edits never show up in the browser: " +
			"the dev server keeps sending the old HTML until it is restarted.",
	}
)

// unembeddedOriginal is the other cause of a missed duplicate: a vector score
// exists only when both the report and the candidate have a vector, and a
// report whose embed fails or outruns EMBEDDING_TIMEOUT is stored without one.
const unembeddedOriginal = "Besides a threshold fault, the original or the report may have gone without a vector, " +
	"its embed having failed or outrun EMBEDDING_TIMEOUT: the instance's ollama and papercuts logs show which"

// TestFilingFlowReworded is the filing scenario's duplicate with the real
// embedder: a report that rewords a papercut's title, sharing too little of
// it for the title rules, is blocked as its duplicate by the vector signal.
func TestFilingFlowReworded(t *testing.T) {
	c := connect(t)
	repo := harness.RepoName(t)
	title, origTitle := rewordedReport["title"].(string), rewordedOriginal["title"].(string)
	origText := origTitle + "\n" + rewordedOriginal["description"].(string)
	if shared := harness.SharedTitleWords(title, origText); len(shared) > 1 {
		t.Fatalf("the reworded title shares %v with the original's text; at most one non-stop word, or the full-text floor can block it", shared)
	}
	if sim := harness.TitleSimilarity(title, origTitle); sim >= 0.3 {
		t.Fatalf("the titles' trigram similarity is %.3f; it must stay under the 0.3 floor", sim)
	}

	reportCtx := map[string]any{"repo_name": repo}
	original := c.Seed(withContext(rewordedOriginal, reportCtx))
	out := c.Report(withContext(rewordedReport, reportCtx))
	if out["status"] != "possible_duplicates" {
		t.Fatalf("reworded report: status %v, want possible_duplicates with papercut %v. %s", out["status"], original["id"], unembeddedOriginal)
	}
	cands, _ := out["candidates"].([]any)
	for _, raw := range cands {
		if cand, _ := raw.(map[string]any); cand["id"] == original["id"] {
			if cand["match_kind"] != "duplicate" {
				t.Errorf("reworded report: the original's match_kind = %v, want duplicate", cand["match_kind"])
			}
			return
		}
	}
	t.Errorf("reworded report: candidates = %v, want papercut %v as a duplicate", cands, original["id"])
}
