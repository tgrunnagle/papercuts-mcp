//go:build e2e

package e2e

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// The workaround-mode papercuts. The target's text holds every word of
// workaroundTask, so the full-text list, which needs all of a query's words
// with embeddings off, finds it; the other two hold no "integration", so it
// finds neither. The target's workaround is over the summary's 300
// characters.
var (
	workaroundTask   = "run the integration tests with docker"
	workaroundTarget = map[string]any{
		"title":       "Integration tests time out when Docker Desktop is paused",
		"description": "Run the integration tests with Docker Desktop paused and every test waits for its Postgres container until the 15 minute timeout.",
		"workaround": "Resume Docker Desktop from its tray menu before you run the integration tests, then check that the daemon answers with " +
			"docker info. If Docker Desktop was paused by its resource saver, turn the resource saver off under Settings, Resources, " +
			"so it does not pause again in the middle of a run. A run that already timed out leaves its containers behind: " +
			"remove them with docker container prune before the next run, or the next one fails on a port that is still taken.",
	}
	workaroundOthers = []map[string]any{
		{
			"title":       "Lint target needs the pinned golangci-lint build",
			"description": "task lint fails on a fresh clone until the pinned golangci-lint binary has been built.",
			"workaround":  "Run task setup once on a fresh clone.",
		},
		{
			"title":       "Generated mocks go stale after interface edits",
			"description": "Editing an interface leaves its generated mock with the old method set, and the build fails.",
			"workaround":  "Run go generate in the package after editing the interface.",
		},
	}
)

// TestWorkaroundMode is the workaround-mode scenario (docs/design/mvp.md
// § 11): an agent starting a task runs the papercuts-check prompt's rendered
// calls, a repo browse and a task query, then gets the full workaround of the
// papercut the query found. It seeds three papercuts with workarounds in this
// run's repo, records occurrences with the prompt's rendered context to set
// their order, and seeds a twin of the target, the same text in another repo,
// so the task query's context_prefer boost is the only thing between them.
// The target's report and its occurrence record versions and a commit, and
// papercuts_get returns the latest of each as recorded_versions and
// recorded_commits.
func TestWorkaroundMode(t *testing.T) {
	c := tier.Connect(t)
	repo := harness.RepoName(t)
	otherRepo := harness.RepoNameFor(t.Name() + "-other")

	calls := c.RenderedCalls(skills.Check, map[string]string{"repo_name": repo, "task": workaroundTask})
	if len(calls) != 3 {
		t.Fatalf("papercuts-check rendered %d calls, want 3: the repo browse, the task query, and the context: %v", len(calls), calls)
	}
	browse, query, contextBlock := calls[0], calls[1], calls[2]
	reportCtx, ok := contextBlock["context"].(map[string]any)
	if !ok || len(contextBlock) != 1 {
		t.Fatalf("papercuts-check's third block = %v, want {\"context\": {…}}", contextBlock)
	}

	// The most-hit papercut, the target, and one never hit again: 3, 2, and
	// 1 occurrences, counting the report's own.
	// The target's report also records the versions and commit it was seen
	// with (#72 AC2.9).
	targetCtx := maps.Clone(reportCtx)
	targetCtx["versions"] = map[string]any{"gh": "2.80.0", "docker": "28.5.1"}
	targetCtx["commit"] = workaroundReportCommit
	most := c.Seed(harness.With(workaroundOthers[0], "context", reportCtx))
	target := c.Seed(harness.With(workaroundTarget, "context", targetCtx))
	least := c.Seed(harness.With(workaroundOthers[1], "context", reportCtx))
	// The twin is seeded after the target, so it has the higher id and would
	// win every tie between the two: only the boost puts the target first.
	twin := c.Seed(harness.With(workaroundTarget, "context", map[string]any{"repo_name": otherRepo}))

	// AC1.1: the rendered context is accepted as an occurrence's context.
	for _, id := range []any{most["id"], most["id"]} {
		c.Call(mcpserver.RecordOccurrenceToolName, map[string]any{"id": id, "context": reportCtx})
	}
	// The target is seen again with a newer gh, at a later commit.
	occurrenceCtx := maps.Clone(reportCtx)
	occurrenceCtx["versions"] = map[string]any{"gh": "2.106.1"}
	occurrenceCtx["commit"] = workaroundOccurrenceCommit
	c.Call(mcpserver.RecordOccurrenceToolName, map[string]any{"id": target["id"], "context": occurrenceCtx})

	// AC1.1 and AC1.2: the repo browse.
	got := harness.Results(t, c.Call(mcpserver.SearchToolName, browse))
	if ids, want := harness.IDs(got), []any{most["id"], target["id"], least["id"]}; !slices.Equal(ids, want) {
		t.Errorf("repo browse ids = %v, want %v: this run's three papercuts in the repo, by occurrence_count", ids, want)
	}
	for i, r := range got {
		if want := harness.Num(3 - i); r["occurrence_count"] != want {
			t.Errorf("repo browse result %d (%v): occurrence_count = %v, want %v", i, r["id"], r["occurrence_count"], want)
		}
	}

	// AC1.1 and AC1.3: the task query.
	results := harness.Results(t, c.Call(mcpserver.SearchToolName, query))
	byID := map[any]map[string]any{}
	pos := map[any]int{}
	for i, r := range results {
		byID[r["id"]], pos[r["id"]] = r, i
	}
	hit, twinHit := byID[target["id"]], byID[twin["id"]]
	if hit == nil || twinHit == nil {
		t.Fatalf("task query ids = %v, want the target %v and its twin %v", harness.IDs(results), target["id"], twin["id"])
	}
	if pos[target["id"]] > pos[twin["id"]] {
		t.Errorf("task query ids = %v: the target %v ranks below its other-repo twin %v", harness.IDs(results), target["id"], twin["id"])
	}
	targetMatch, twinMatch := matchReasons(hit), matchReasons(twinHit)
	if !slices.Contains(targetMatch, "context") {
		t.Errorf("task query: the target's match = %v, want context", targetMatch)
	}
	for _, r := range results {
		if r["id"] != target["id"] && slices.Contains(matchReasons(r), "context") {
			t.Errorf("task query: papercut %v (%v) has match %v; only the target should carry context", r["id"], r["title"], r["match"])
		}
	}
	if lists := slices.DeleteFunc(slices.Clone(targetMatch), func(m string) bool { return m == "context" }); len(lists) == 0 || !slices.Equal(lists, twinMatch) {
		t.Errorf("task query: the target's match %v and the twin's %v differ by more than context", targetMatch, twinMatch)
	}

	// AC1.4: the summary cuts the long workaround; papercuts_get has it whole.
	full := workaroundTarget["workaround"].(string)
	cut, _ := hit["current_workaround"].(string)
	if hit["workaround_truncated"] != true || utf8.RuneCountInString(cut) != mcpserver.MaxSummaryWorkaround || !strings.HasPrefix(full, cut) {
		t.Errorf("task query: the target's current_workaround = %q (workaround_truncated %v), want the first %d characters of its workaround, truncated",
			cut, hit["workaround_truncated"], mcpserver.MaxSummaryWorkaround)
	}
	p := c.Get(target["id"], nil)
	report := harness.Object(t, p, "report")
	if p["current_workaround"] != full || report["workaround"] != full {
		t.Errorf("papercuts_get: current_workaround = %q, report workaround = %q; want the whole workaround", p["current_workaround"], report["workaround"])
	}
	if rc := harness.Object(t, report, "context"); !reflect.DeepEqual(rc, targetCtx) {
		t.Errorf("papercuts_get: report context = %v, want %v", rc, targetCtx)
	}

	// #72 AC2.9: the recorded versions and commit, each from the latest
	// report or occurrence context that holds it.
	occurrence := newestAddendum(t, p, "occurrence")
	wantVersions := map[string]any{
		"gh":     map[string]any{"version": "2.106.1", "seen_at": occurrence["created_at"]},
		"docker": map[string]any{"version": "28.5.1", "seen_at": report["created_at"]},
	}
	if got := harness.Object(t, p, "recorded_versions"); !reflect.DeepEqual(got, wantVersions) {
		t.Errorf("papercuts_get: recorded_versions = %v, want %v", got, wantVersions)
	}
	wantCommits := map[string]any{repo: map[string]any{"commit": workaroundOccurrenceCommit, "seen_at": occurrence["created_at"]}}
	if got := harness.Object(t, p, "recorded_commits"); !reflect.DeepEqual(got, wantCommits) {
		t.Errorf("papercuts_get: recorded_commits = %v, want %v", got, wantCommits)
	}
}

// The commits the workaround-mode target is reported and seen again at.
const (
	workaroundReportCommit     = "5ccaf3247176aec103f6271fcf12c0da3c3024a9"
	workaroundOccurrenceCommit = "1d906727f3a0c2b9e8d4f5a6b7c8d9e0f1a2b3c4"
)

// newestAddendum returns the newest addendum of kind in a papercuts_get
// papercut, failing the test when it has none.
func newestAddendum(t *testing.T, p map[string]any, kind string) map[string]any {
	t.Helper()
	as, _ := p["addendums"].([]any)
	for _, a := range as {
		if m, ok := a.(map[string]any); ok && m["kind"] == kind {
			return m
		}
	}
	t.Fatalf("papercuts_get: no %s addendum in %v", kind, p["addendums"])
	return nil
}

// matchReasons returns a search result's match reasons.
func matchReasons(r map[string]any) []string {
	raw, _ := r["match"].([]any)
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		s, _ := m.(string)
		out = append(out, s)
	}
	return out
}
