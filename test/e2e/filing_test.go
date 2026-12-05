//go:build e2e

package e2e

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The filing scenario's reports. The symptom's words are all in the
// original's text, so with embeddings off the full-text list finds it. The
// duplicate's title differs from the original's in one word, a trigram
// similarity far over DEDUP_TRIGRAM_THRESHOLD's 0.6, as the title-rule pairs
// in internal/papercuts/testdata/dedup_corpus.json do.
var (
	filingSymptom  = "pnpm install hangs"
	filingOriginal = map[string]any{
		"title":       "pnpm install hangs while resolving peer dependencies",
		"description": "In the web workspace, pnpm install stops printing output at the peer dependency step and never exits.",
	}
	filingDuplicate = map[string]any{
		"title":       "pnpm install hangs when resolving peer dependencies",
		"description": "Running pnpm install in a fresh clone freezes during peer dependency resolution.",
	}
	filingOccurrence = "Hit again in a fresh clone of the web workspace."
	filingWorkaround = "Run pnpm install --resolution-only first, then pnpm install --offline."
	filingUnrelated  = map[string]any{
		"title":       "Markdown preview drops trailing table rows",
		"description": "The docs preview renders only the first twenty rows of a long table.",
	}
)

// TestFilingFlow is the filing scenario (docs/design/mvp.md § 11): an agent
// hitting friction follows papercuts-filing. It searches for the symptom,
// reports it, then reports it again, gets possible_duplicates, and records
// an occurrence and a workaround on the candidate instead. An unrelated
// report is created without confirm_new, and a report holding a GitHub token
// is stored, and logged, without it.
func TestFilingFlow(t *testing.T) {
	c := tier.Connect(t)
	repo := harness.RepoName(t)

	calls := c.RenderedCalls(skills.Filing, map[string]string{"repo_name": repo})
	if len(calls) != 2 {
		t.Fatalf("papercuts-filing rendered %d calls, want 2: the search and the context: %v", len(calls), calls)
	}
	// The rendered search leaves the query to the agent.
	symptomSearch := harness.With(calls[0], "query", filingSymptom)
	reportCtx := harness.Object(t, calls[1], "context")
	browse := map[string]any{"context_filter": map[string]any{"repo_name": repo}}

	// AC2.1: nothing yet, then the report is created.
	if got := harness.InRepo(harness.Results(t, c.Call(mcpserver.SearchToolName, symptomSearch)), repo); len(got) != 0 {
		t.Fatalf("symptom search before any report: %v in this run's repo, want none", harness.IDs(got))
	}
	// The harness resolves earlier tests' papercuts as invalid, so both pools
	// are normally empty here; any papercut left in them, by a run whose
	// cleanup failed, is checked like the test's own.
	checkClear(t, filingOriginal["title"].(string), pools(t, c)...)
	out := c.Report(harness.With(filingOriginal, "context", reportCtx))
	if out["status"] != "created" {
		t.Fatalf("report: status %v, want created: %v", out["status"], out)
	}
	original := harness.Object(t, out, "papercut")
	if original["repo_name"] != repo {
		t.Errorf("report: the summary's repo_name = %v, want %v", original["repo_name"], repo)
	}

	// AC2.2: the duplicate is blocked, and nothing is created.
	out = c.Report(harness.With(filingDuplicate, "context", reportCtx))
	if out["status"] != "possible_duplicates" {
		t.Fatalf("duplicate report: status %v, want possible_duplicates: %v", out["status"], out)
	}
	cands, _ := out["candidates"].([]any)
	if !slices.ContainsFunc(cands, func(raw any) bool {
		cand, _ := raw.(map[string]any)
		return cand["id"] == original["id"] && cand["match_kind"] == "duplicate"
	}) {
		t.Errorf("duplicate report: candidates = %v, want papercut %v as a duplicate", cands, original["id"])
	}
	steps := harness.Object(t, out, "next_steps")
	for _, k := range []string{"duplicate", "regression", "no_match"} {
		if s, _ := steps[k].(string); s == "" {
			t.Errorf("duplicate report: next_steps.%s = %v, want a step", k, steps[k])
		}
	}
	if ids := harness.IDs(harness.Results(t, c.Call(mcpserver.SearchToolName, browse))); !slices.Equal(ids, []any{original["id"]}) {
		t.Errorf("repo browse after the duplicate report = %v, want only papercut %v", ids, original["id"])
	}

	// AC2.3: an occurrence and a workaround on the candidate.
	occ := c.Call(mcpserver.RecordOccurrenceToolName, map[string]any{"id": original["id"], "body": filingOccurrence, "context": reportCtx})
	if n := harness.Object(t, occ, "papercut")["occurrence_count"]; n != harness.Num(2) {
		t.Errorf("record_occurrence: occurrence_count = %v, want 2", n)
	}
	c.Call(mcpserver.AddAddendumToolName, map[string]any{"id": original["id"], "kind": "workaround", "body": filingWorkaround, "context": reportCtx})
	found := false
	for _, r := range harness.Results(t, c.Call(mcpserver.SearchToolName, symptomSearch)) {
		if r["id"] == original["id"] {
			found = true
			if r["current_workaround"] != filingWorkaround {
				t.Errorf("symptom search after the workaround: current_workaround = %v, want %q", r["current_workaround"], filingWorkaround)
			}
		}
	}
	if !found {
		t.Errorf("symptom search after the workaround: papercut %v not found", original["id"])
	}

	// AC2.4: an unrelated report is created without confirm_new. The only
	// papercut in either pool is the original (the harness resolves earlier
	// tests' papercuts as invalid).
	checkClear(t, filingUnrelated["title"].(string), poolEntry{
		title: filingOriginal["title"].(string),
		text: strings.Join([]string{filingOriginal["title"].(string), filingOriginal["description"].(string),
			filingOccurrence, filingWorkaround}, "\n"),
	})
	if out := c.Report(harness.With(filingUnrelated, "context", reportCtx)); out["status"] != "created" {
		t.Errorf("unrelated report: status %v, want created: %v", out["status"], out)
	}

	// AC2.5: a GitHub token is redacted on write and never logged. It is
	// built at run time, so no token-shaped literal is in the source.
	token := "ghp_" + strings.Repeat("Z9y8", 9)
	out = c.Report(map[string]any{
		"title":       "Release script echoes the registry credential",
		"description": "The publish step printed " + token + " into the job output before failing.",
		"context":     reportCtx,
		"confirm_new": true,
	})
	if out["status"] != "created" {
		t.Fatalf("token report: status %v, want created: %v", out["status"], out)
	}
	if red, _ := out["redacted"].([]any); !slices.Contains(red, any("github_token")) {
		t.Errorf("token report: redacted = %v, want github_token", out["redacted"])
	}
	stored := harness.Object(t, c.Get(harness.Object(t, out, "papercut")["id"], nil), "report")["description"].(string)
	if strings.Contains(stored, token) || !strings.Contains(stored, "[REDACTED:github_token]") {
		t.Errorf("papercuts_get: description = %q, want the token replaced by [REDACTED:github_token]", stored)
	}
	if logs := composeLogs(t); strings.Contains(logs, token) {
		t.Error("docker compose logs papercuts holds the GitHub token")
	}
}

// poolEntry is a papercut in a duplicate-check pool: its title and all of its
// text (title, description, workaround, and addendum bodies).
type poolEntry struct{ title, text string }

// checkClear fails the test unless a report titled title stays clear of the
// duplicate check's title rules against every papercut in pool
// (harness.TitleRulesClear). With embeddings off, such a report is created
// without confirm_new.
func checkClear(t *testing.T, title string, pool ...poolEntry) {
	t.Helper()
	for _, p := range pool {
		if err := harness.TitleRulesClear(title, p.title, p.text); err != nil {
			t.Fatal(err)
		}
	}
}

// pools returns every papercut in the duplicate check's pools on the
// instance: the active papercuts, and those resolved as fixed, newest first,
// which take in the 90-day window's.
func pools(t *testing.T, c *harness.Client) []poolEntry {
	t.Helper()
	const limit = 50
	var out []poolEntry
	for _, browse := range []map[string]any{
		{"limit": limit},
		{"state": "inactive", "resolution": "fixed", "sort": "resolved", "limit": limit},
	} {
		results := harness.Results(t, c.Call(mcpserver.SearchToolName, browse))
		if len(results) == limit {
			t.Fatalf("browse %v returned its limit of %d papercuts; an e2e run leaves none in either pool", browse, limit)
		}
		for _, r := range results {
			p := c.Get(r["id"], map[string]any{"addendum_limit": 200})
			report := harness.Object(t, p, "report")
			title, _ := report["title"].(string)
			text := []string{title}
			for _, k := range []string{"description", "workaround"} {
				if s, ok := report[k].(string); ok {
					text = append(text, s)
				}
			}
			for _, a := range addendumsOf(t, p, "") {
				if s, ok := a["body"].(string); ok {
					text = append(text, s)
				}
			}
			out = append(out, poolEntry{title: title, text: strings.Join(text, "\n")})
		}
	}
	return out
}

// composeLogs returns the output of docker compose logs papercuts for the
// instance under test: the compose project of the container that publishes
// PAPERCUTS_E2E_URL's port. It fails the test when docker cannot tell. At
// the default log level or below, it also fails when the logs lack the
// server's info-level startup line, so a check on them never passes on
// nothing. scripts/deploy.sh passes PAPERCUTS_LOG_LEVEL through, and above
// info the server may log nothing at all.
func composeLogs(t *testing.T) string {
	t.Helper()
	u, err := url.Parse(tier.URL(t))
	if err != nil || u.Port() == "" {
		t.Fatalf("PAPERCUTS_E2E_URL %q has no port: %v", tier.URL(t), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ps, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "publish="+u.Port(),
		"--format", `{{.Label "com.docker.compose.project"}}`).Output()
	if err != nil {
		t.Fatalf("docker ps for the instance at port %s: %v", u.Port(), err)
	}
	projects := strings.Fields(string(ps))
	if len(projects) != 1 {
		t.Fatalf("docker ps for the instance at port %s: compose projects %v, want one", u.Port(), projects)
	}
	logs, err := exec.CommandContext(ctx, "docker", "compose", "-p", projects[0], "logs", "--no-color", "papercuts").CombinedOutput()
	if err != nil {
		t.Fatalf("docker compose -p %s logs papercuts: %v: %s", projects[0], err, logs)
	}
	switch level := os.Getenv("PAPERCUTS_LOG_LEVEL"); level {
	case "", "debug", "info":
		if !strings.Contains(string(logs), "serving MCP") {
			t.Fatalf("docker compose -p %s logs papercuts has no startup line at PAPERCUTS_LOG_LEVEL %q; is it the instance under test?\n%s",
				projects[0], level, logs)
		}
	default:
		t.Logf("PAPERCUTS_LOG_LEVEL is %q, above info: the log check reads only what the server logged at that level", level)
	}
	return string(logs)
}
