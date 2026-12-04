//go:build integration

package mcpserver_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
	"github.com/tgrunnagle/papercuts-mcp/internal/embed"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/redact"
	"github.com/tgrunnagle/papercuts-mcp/internal/search"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
	"github.com/tgrunnagle/papercuts-mcp/internal/testdb"
)

var ctx = context.Background()

const (
	testModel = "test-model"
	// testDims is testdb's default column dimension.
	testDims = 768
	// ghToken matches the GitHub token pattern (redaction kind github_token).
	ghToken = "ghp_1234567890abcdefghijklmnopqrstuvwxyzAB"
)

// readEnv is a fresh migrated database, the service that seeds it (the way
// production writes), and a go-sdk client of a server over it.
type readEnv struct {
	pool *pgxpool.Pool
	svc  *papercuts.Service
	cs   *mcp.ClientSession
	// emb is the server's query embedder, a working fake unless the test
	// gave its own.
	emb *embed.Fake
}

// newReadEnv returns a readEnv whose server embeds queries with a working
// fake embedder.
func newReadEnv(t *testing.T) *readEnv {
	t.Helper()
	pool := testdb.New(t, migrations.Options{EmbeddingDimensions: testDims})
	e := &readEnv{
		pool: pool,
		svc:  papercuts.NewService(store.New(pool), redact.New(true), nil, papercuts.ServiceOptions{}),
		emb:  embed.NewFake(testModel, testDims),
	}
	e.cs = e.connect(t, e.emb)
	return e
}

// connect returns a client of another server over e's database, whose
// searches embed queries with qe and whose writes embed reports with e.emb.
func (e *readEnv) connect(t *testing.T, qe papercuts.QueryEmbedder) *mcp.ClientSession {
	t.Helper()
	lists, err := search.New(e.pool, 0.3)
	if err != nil {
		t.Fatal(err)
	}
	svc := papercuts.NewService(store.New(e.pool), redact.New(true), e.emb, papercuts.ServiceOptions{})
	cs, _ := connectWith(t, mcpserver.Options{
		Searcher: papercuts.NewSearcher(search.NewEngine(lists, testDims), redact.New(true), qe, papercuts.SearcherOptions{}),
		Getter:   svc,
		Writer:   svc,
	})
	return cs
}

// report creates a papercut and returns its id.
func (e *readEnv) report(t *testing.T, r papercuts.Report) int64 {
	t.Helper()
	if r.Description == "" {
		r.Description = "description of " + r.Title
	}
	res, err := e.svc.Create(ctx, r, nil)
	if err != nil {
		t.Fatalf("create %q: %v", r.Title, err)
	}
	return res.Record.Papercut.ID
}

func (e *readEnv) titled(t *testing.T, title string) int64 {
	t.Helper()
	return e.report(t, papercuts.Report{Title: title})
}

func (e *readEnv) addendum(t *testing.T, id int64, kind papercuts.AddendumKind, body string) int64 {
	t.Helper()
	res, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: kind, Body: body})
	if err != nil {
		t.Fatalf("add %s to %d: %v", kind, id, err)
	}
	return res.Addendum.ID
}

func (e *readEnv) occurrence(t *testing.T, id int64, reopen bool) papercuts.OccurrenceResult {
	t.Helper()
	res, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: reopen})
	if err != nil {
		t.Fatalf("record occurrence on %d: %v", id, err)
	}
	return res
}

func (e *readEnv) update(t *testing.T, r papercuts.UpdateRequest) papercuts.UpdateResult {
	t.Helper()
	res, err := e.svc.Update(ctx, r)
	if err != nil {
		t.Fatalf("update %d: %v", r.ID, err)
	}
	return res
}

func (e *readEnv) resolve(t *testing.T, id int64, res papercuts.Resolution) papercuts.UpdateResult {
	t.Helper()
	return e.update(t, papercuts.UpdateRequest{
		ID: id, Active: papercuts.Some(false), Resolution: papercuts.Some(res), ResolutionNote: papercuts.Some("closed in a test"),
	})
}

// call calls a tool and fails the test on a protocol error.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s %v: protocol error %v; want a tool result", tool, args, err)
	}
	return res
}

// ok calls a tool, fails the test on an isError result, and decodes its
// structuredContent into out.
func ok(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, out any) {
	t.Helper()
	res := call(t, cs, tool, args)
	if res.IsError {
		t.Fatalf("%s %v: isError %q", tool, args, resultText(res))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("%s structuredContent %s: %v", tool, b, err)
	}
}

// toolErr calls a tool and returns the message of its isError result,
// failing the test unless the result is one, with no structuredContent,
// whose message contains every one of want.
func toolErr(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, want ...string) string {
	t.Helper()
	res := call(t, cs, tool, args)
	msg := resultText(res)
	if !res.IsError {
		t.Errorf("%s %v: not isError; want an isError naming %q", tool, args, want)
		return msg
	}
	if res.StructuredContent != nil {
		t.Errorf("%s %v: isError with structuredContent %v", tool, args, res.StructuredContent)
	}
	for _, w := range want {
		if !strings.Contains(msg, w) {
			t.Errorf("%s %v: message %q does not contain %q", tool, args, msg, w)
		}
	}
	return msg
}

func resultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// The decoded tool outputs.
type (
	summaryOut struct {
		ID                  int64      `json:"id"`
		Title               string     `json:"title"`
		Severity            string     `json:"severity"`
		Active              bool       `json:"active"`
		Resolution          *string    `json:"resolution"`
		ResolvedAt          *time.Time `json:"resolved_at"`
		DuplicateOf         *int64     `json:"duplicate_of"`
		CurrentWorkaround   *string    `json:"current_workaround"`
		WorkaroundTruncated bool       `json:"workaround_truncated"`
		OccurrenceCount     int        `json:"occurrence_count"`
		LastSeenAt          time.Time  `json:"last_seen_at"`
		RepoName            *string    `json:"repo_name"`
		Score               *float64   `json:"score"`
		Match               []string   `json:"match"`
	}
	searchOut struct {
		Results    []summaryOut `json:"results"`
		NextCursor *string      `json:"next_cursor"`
		Degraded   []string     `json:"degraded"`
	}
	addendumOut struct {
		ID        int64          `json:"id"`
		Kind      string         `json:"kind"`
		Body      *string        `json:"body"`
		Context   map[string]any `json:"context"`
		CreatedAt time.Time      `json:"created_at"`
	}
	papercutOut struct {
		ID     int64 `json:"id"`
		Report struct {
			Title       string         `json:"title"`
			Description string         `json:"description"`
			Workaround  *string        `json:"workaround"`
			Context     map[string]any `json:"context"`
			CreatedAt   time.Time      `json:"created_at"`
		} `json:"report"`
		Metadata           metadataOut    `json:"metadata"`
		CurrentWorkaround  *string        `json:"current_workaround"`
		OccurrenceCount    int            `json:"occurrence_count"`
		LastSeenAt         time.Time      `json:"last_seen_at"`
		Addendums          []addendumOut  `json:"addendums"`
		AddendumCounts     map[string]int `json:"addendum_counts"`
		AddendumsTruncated bool           `json:"addendums_truncated"`
	}
	metadataOut struct {
		Severity       string         `json:"severity"`
		Active         bool           `json:"active"`
		Resolution     *string        `json:"resolution"`
		ResolutionNote *string        `json:"resolution_note"`
		DuplicateOf    *int64         `json:"duplicate_of"`
		DuplicateRoot  *int64         `json:"duplicate_root"`
		ResolvedAt     *time.Time     `json:"resolved_at"`
		Context        map[string]any `json:"context"`
		UpdatedAt      time.Time      `json:"updated_at"`
	}
	getOut struct {
		Papercuts []papercutOut `json:"papercuts"`
		NotFound  []int64       `json:"not_found"`
	}
)

func doSearch(t *testing.T, cs *mcp.ClientSession, args map[string]any) searchOut {
	t.Helper()
	var out searchOut
	ok(t, cs, mcpserver.SearchToolName, args, &out)
	return out
}

func doGet(t *testing.T, cs *mcp.ClientSession, args map[string]any) getOut {
	t.Helper()
	var out getOut
	ok(t, cs, mcpserver.GetToolName, args, &out)
	return out
}

func ids(rs []summaryOut) []int64 {
	out := make([]int64, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

// TestE2EReadResultsHaveStructuredAndText covers AC1.4.
func TestE2EReadResultsHaveStructuredAndText(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "docker build cache misses")
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{mcpserver.SearchToolName, map[string]any{"query": "docker"}},
		{mcpserver.GetToolName, map[string]any{"ids": []int64{id}}},
	} {
		res := call(t, e.cs, c.tool, c.args)
		if res.IsError || res.StructuredContent == nil {
			t.Fatalf("%s: isError %v, structuredContent %v", c.tool, res.IsError, res.StructuredContent)
		}
		if len(res.Content) != 1 {
			t.Fatalf("%s: %d content blocks, want one text block", c.tool, len(res.Content))
		}
		tc, isText := res.Content[0].(*mcp.TextContent)
		if !isText {
			t.Fatalf("%s: content is %T, want text", c.tool, res.Content[0])
		}
		var fromText, fromStructured any
		if err := json.Unmarshal([]byte(tc.Text), &fromText); err != nil {
			t.Fatalf("%s: text block is not JSON: %v", c.tool, err)
		}
		b, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(b, &fromStructured)
		if !reflect.DeepEqual(fromText, fromStructured) {
			t.Errorf("%s: text block %s differs from structuredContent %s", c.tool, tc.Text, b)
		}
	}
}

// TestE2ESearchDefaults covers AC2.1.
func TestE2ESearchDefaults(t *testing.T) {
	e := newReadEnv(t)
	var active []int64
	for i := range 12 {
		active = append(active, e.titled(t, "active papercut "+strconv.Itoa(i)))
	}
	inactive := e.titled(t, "inactive papercut")
	e.resolve(t, inactive, papercuts.ResolutionFixed)
	// Seen again, the oldest active papercut is the most recently seen.
	e.occurrence(t, active[0], false)

	out := doSearch(t, e.cs, nil)
	if len(out.Results) != 10 {
		t.Fatalf("%d results, want 10", len(out.Results))
	}
	for i, r := range out.Results {
		if !r.Active || r.ID == inactive {
			t.Errorf("result %d is papercut %d, active %v; want active papercuts only", i, r.ID, r.Active)
		}
		if i > 0 && r.LastSeenAt.After(out.Results[i-1].LastSeenAt) {
			t.Errorf("result %d last seen %v after result %d (%v); want last_seen descending",
				i, r.LastSeenAt, i-1, out.Results[i-1].LastSeenAt)
		}
	}
	if out.Results[0].ID != active[0] {
		t.Errorf("first result %d, want the most recently seen, %d", out.Results[0].ID, active[0])
	}
	if out.NextCursor == nil {
		t.Error("no next_cursor with 12 active papercuts and limit 10")
	}
}

// TestE2ESearchSummaryShape covers AC2.2.
func TestE2ESearchSummaryShape(t *testing.T) {
	e := newReadEnv(t)
	long := strings.Repeat("w", 400)
	withRepo := e.report(t, papercuts.Report{
		Title: "with repo", Workaround: &long,
		Context: map[string]any{"repo_name": "org/repo", "tool": "docker"},
	})
	without := e.titled(t, "without repo")

	res := call(t, e.cs, mcpserver.SearchToolName, map[string]any{})
	var raw struct {
		Results []map[string]any `json:"results"`
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &raw); err != nil || len(raw.Results) != 2 {
		t.Fatalf("results %s: %v", b, err)
	}
	required := []string{"id", "title", "severity", "active", "current_workaround", "workaround_truncated",
		"occurrence_count", "last_seen_at", "created_at"}
	for _, r := range raw.Results {
		for _, k := range required {
			if _, has := r[k]; !has {
				t.Errorf("result %v has no %s", r["id"], k)
			}
		}
		for _, k := range []string{"context", "description", "score"} {
			if _, has := r[k]; has {
				t.Errorf("result %v has %s", r["id"], k)
			}
		}
		id := int64(r["id"].(float64))
		repo, has := r["repo_name"]
		switch id {
		case withRepo:
			if repo != "org/repo" {
				t.Errorf("repo_name = %v, want org/repo", repo)
			}
			if w, _ := r["current_workaround"].(string); len([]rune(w)) != mcpserver.MaxSummaryWorkaround || r["workaround_truncated"] != true {
				t.Errorf("current_workaround %d characters, truncated %v; want %d, true",
					len([]rune(w)), r["workaround_truncated"], mcpserver.MaxSummaryWorkaround)
			}
		case without:
			if has {
				t.Errorf("repo_name = %v on a papercut with no repo_name", repo)
			}
			if r["current_workaround"] != nil || r["workaround_truncated"] != false {
				t.Errorf("current_workaround %v, truncated %v; want null, false", r["current_workaround"], r["workaround_truncated"])
			}
		}
	}
}

// TestE2ESearchQueryMode covers AC2.4.
func TestE2ESearchQueryMode(t *testing.T) {
	e := newReadEnv(t)
	for _, title := range []string{"docker build cache misses", "docker compose port clash", "flaky npm install"} {
		e.titled(t, title)
	}
	out := doSearch(t, e.cs, map[string]any{"query": "docker", "limit": 1})
	if len(out.Results) != 1 {
		t.Fatalf("%d results, want 1 (limit 1)", len(out.Results))
	}
	if out.NextCursor != nil {
		t.Errorf("next_cursor %q in query mode", *out.NextCursor)
	}
	out = doSearch(t, e.cs, map[string]any{"query": "docker", "context_prefer": map[string]any{"repo_name": "none"}})
	if len(out.Results) < 2 {
		t.Fatalf("%d results for docker, want the two docker papercuts", len(out.Results))
	}
	reasons := []string{"fulltext", "trigram", "vector", "context"}
	for _, r := range out.Results {
		if r.Score == nil {
			t.Errorf("result %d has no score", r.ID)
		}
		if len(r.Match) == 0 {
			t.Errorf("result %d has no match reasons", r.ID)
		}
		for _, m := range r.Match {
			if !slices.Contains(reasons, m) {
				t.Errorf("result %d match %q, want one of %v", r.ID, m, reasons)
			}
		}
	}
	if out.NextCursor != nil {
		t.Errorf("next_cursor %q in query mode", *out.NextCursor)
	}
}

// TestE2ESearchBrowsePaging covers AC2.5.
func TestE2ESearchBrowsePaging(t *testing.T) {
	e := newReadEnv(t)
	var want []int64
	for i := range 25 {
		want = append(want, e.titled(t, "papercut "+strconv.Itoa(i)))
	}
	var got []int64
	args := map[string]any{"limit": 10}
	for page := 0; ; page++ {
		out := doSearch(t, e.cs, args)
		got = append(got, ids(out.Results)...)
		if out.NextCursor == nil {
			if page != 2 || len(out.Results) != 5 {
				t.Errorf("last page is page %d with %d results, want page 2 with 5", page, len(out.Results))
			}
			break
		}
		if len(out.Results) != 10 {
			t.Errorf("page %d has %d results and a next_cursor, want 10", page, len(out.Results))
		}
		if page > 3 {
			t.Fatal("paging did not end")
		}
		args = map[string]any{"limit": 10, "cursor": *out.NextCursor}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("paged ids %v, want each of %v exactly once", got, want)
	}
}

// TestE2ESearchDegraded covers AC2.6.
func TestE2ESearchDegraded(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "docker build cache misses")

	working := doSearch(t, e.cs, map[string]any{"query": "docker"})
	if working.Degraded != nil {
		t.Errorf("working embedder: degraded %v, want absent", working.Degraded)
	}
	if len(e.emb.Calls()) != 1 {
		t.Errorf("working embedder called %d times, want once", len(e.emb.Calls()))
	}

	failing := embed.NewFake(testModel, testDims)
	failing.RejectAll()
	out := doSearch(t, e.connect(t, failing), map[string]any{"query": "docker"})
	if !slices.Equal(out.Degraded, []string{"vector"}) {
		t.Errorf("failing embedder: degraded %v, want [vector]", out.Degraded)
	}
	if len(out.Results) != 1 || out.Results[0].ID != id || !slices.Contains(out.Results[0].Match, "fulltext") ||
		slices.Contains(out.Results[0].Match, "vector") {
		t.Errorf("failing embedder: results %+v, want papercut %d matched by full-text and not vector", out.Results, id)
	}

	disabled := e.connect(t, embed.New(config.Embedding{Enabled: false, Dimensions: testDims}))
	for _, args := range []map[string]any{{"query": "docker"}, {}} {
		out := doSearch(t, disabled, args)
		if !slices.Equal(out.Degraded, []string{"vector"}) {
			t.Errorf("embeddings disabled, %v: degraded %v, want [vector]", args, out.Degraded)
		}
		if len(out.Results) != 1 {
			t.Errorf("embeddings disabled, %v: %d results, want 1", args, len(out.Results))
		}
	}
}

// TestE2ESearchQueryRedacted covers AC2.7.
func TestE2ESearchQueryRedacted(t *testing.T) {
	e := newReadEnv(t)
	e.titled(t, "build fails without a token")
	doSearch(t, e.cs, map[string]any{"query": "build fails GITHUB_TOKEN=" + ghToken})
	texts := e.emb.Texts()
	if len(texts) != 1 {
		t.Fatalf("embedder got %d texts, want 1", len(texts))
	}
	if strings.Contains(texts[0], ghToken) || !strings.Contains(texts[0], "[REDACTED:") {
		t.Errorf("embedder got %q, want the token replaced by a [REDACTED:<kind>] marker", texts[0])
	}
}

// TestE2ESearchLimitBounds covers AC3.1.
func TestE2ESearchLimitBounds(t *testing.T) {
	e := newReadEnv(t)
	for _, limit := range []int{51, 0} {
		toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"limit": limit}, "limit", "1 to 50")
	}
}

// TestE2ESearchQueryRejectsSortAndCursor covers AC3.2.
func TestE2ESearchQueryRejectsSortAndCursor(t *testing.T) {
	e := newReadEnv(t)
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"query": "docker", "sort": "created"}, "sort", "query")
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"query": "docker", "cursor": "abc"}, "cursor", "query")
}

// TestE2ESearchStateRules covers AC3.3.
func TestE2ESearchStateRules(t *testing.T) {
	e := newReadEnv(t)
	e.titled(t, "still active")
	fixed := e.titled(t, "fixed one")
	e.resolve(t, fixed, papercuts.ResolutionFixed)
	obsolete := e.titled(t, "obsolete one")
	e.resolve(t, obsolete, papercuts.ResolutionObsolete)

	since := "2026-01-01T00:00:00Z"
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"state": "active", "resolution": "fixed"}, "resolution", "state: active")
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"state": "active", "resolved_since": since}, "resolved_since", "state: active")
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"state": "active", "sort": "resolved"}, "sort: resolved", "state: active")
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"state": "any", "sort": "resolved"}, "sort: resolved", "state: any")

	out := doSearch(t, e.cs, map[string]any{"resolution": "fixed"})
	if got := ids(out.Results); !slices.Equal(got, []int64{fixed}) {
		t.Errorf("resolution fixed with no state: ids %v, want [%d]", got, fixed)
	}
	if len(out.Results) == 1 && (out.Results[0].Active || out.Results[0].Resolution == nil || *out.Results[0].Resolution != "fixed") {
		t.Errorf("result %+v, want an inactive papercut resolved fixed", out.Results[0])
	}
}

// TestE2ESearchCursorBinding covers AC3.4.
func TestE2ESearchCursorBinding(t *testing.T) {
	e := newReadEnv(t)
	for i := range 3 {
		e.titled(t, "papercut "+strconv.Itoa(i))
	}
	first := doSearch(t, e.cs, map[string]any{"limit": 1})
	if first.NextCursor == nil {
		t.Fatal("no next_cursor")
	}
	cursor := *first.NextCursor
	// The cursor is valid for its own search, with any limit.
	doSearch(t, e.cs, map[string]any{"limit": 2, "cursor": cursor})
	for _, changed := range []map[string]any{
		{"severity_min": "high"},
		{"context_prefer": map[string]any{"repo_name": "org/repo"}},
		{"sort": "created"},
	} {
		changed["cursor"] = cursor
		msg := toolErr(t, e.cs, mcpserver.SearchToolName, changed)
		if msg != papercuts.ErrCursorMismatch {
			t.Errorf("cursor reused with %v: message %q, want %q", changed, msg, papercuts.ErrCursorMismatch)
		}
	}
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"cursor": "not a cursor!"}, "cursor")
}

// TestE2ESearchContextFilterMustBeObject covers AC3.5.
func TestE2ESearchContextFilterMustBeObject(t *testing.T) {
	e := newReadEnv(t)
	toolErr(t, e.cs, mcpserver.SearchToolName, map[string]any{"context_filter": []any{"repo_name", "org/repo"}}, "context_filter")
}

// TestE2ESearchBadFormatsAndEnums covers AC3.6.
func TestE2ESearchBadFormatsAndEnums(t *testing.T) {
	e := newReadEnv(t)
	e.titled(t, "docker build cache misses")
	for _, bad := range []map[string]any{
		{"seen_since": "yesterday"},
		{"resolved_since": "2026-13-40"},
		{"state": "open"},
		{"resolution": "done"},
		{"severity_min": "critical"},
		{"sort": "newest"},
	} {
		var field string
		for k := range bad {
			field = k
		}
		// The query would make a search embed it, so an embedder call
		// shows that a search ran.
		bad["query"] = "docker"
		toolErr(t, e.cs, mcpserver.SearchToolName, bad, field)
	}
	if n := len(e.emb.Calls()); n != 0 {
		t.Errorf("embedder called %d times for rejected searches, want none", n)
	}
	out := doSearch(t, e.cs, map[string]any{"query": "docker", "seen_since": "2026-11-01T00:00:00Z"})
	if len(e.emb.Calls()) != 1 || len(out.Results) != 1 {
		t.Errorf("accepted seen_since: %d embedder calls, %d results; want 1, 1", len(e.emb.Calls()), len(out.Results))
	}
}

// TestE2EGetFullPapercut covers AC4.1.
func TestE2EGetFullPapercut(t *testing.T) {
	e := newReadEnv(t)
	reported := "restart the daemon"
	id := e.report(t, papercuts.Report{
		Title: "docker daemon hangs", Description: "the daemon stops answering", Workaround: &reported,
		Severity: papercuts.SeverityHigh, Context: map[string]any{"repo_name": "org/repo"},
	})
	long := strings.Repeat("x", 400)
	note := e.addendum(t, id, papercuts.AddendumNote, "happens after sleep")
	wa := e.addendum(t, id, papercuts.AddendumWorkaround, long)
	occ := e.occurrence(t, id, false).Occurrence.ID
	e.update(t, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](map[string]any{"owner": "infra"})})
	sc := e.resolve(t, id, papercuts.ResolutionFixed).StateChange.ID

	out := doGet(t, e.cs, map[string]any{"ids": []int64{id}})
	if len(out.Papercuts) != 1 || out.NotFound != nil {
		t.Fatalf("got %d papercuts, not_found %v; want 1, absent", len(out.Papercuts), out.NotFound)
	}
	p := out.Papercuts[0]
	r := p.Report
	if p.ID != id || r.Title != "docker daemon hangs" || r.Description != "the daemon stops answering" ||
		r.Workaround == nil || *r.Workaround != reported || r.Context["repo_name"] != "org/repo" || r.CreatedAt.IsZero() {
		t.Errorf("report = %+v", r)
	}
	m := p.Metadata
	if m.Severity != "high" || m.Active || m.Resolution == nil || *m.Resolution != "fixed" || m.Context["owner"] != "infra" {
		t.Errorf("metadata = %+v", m)
	}
	if m.DuplicateRoot != nil {
		t.Errorf("duplicate_root %d on a papercut that is not a duplicate", *m.DuplicateRoot)
	}
	if p.CurrentWorkaround == nil || *p.CurrentWorkaround != long || p.OccurrenceCount != 2 || p.LastSeenAt.IsZero() {
		t.Errorf("projection: current_workaround %d characters, occurrence_count %d, last_seen_at %v; want 400, 2, set",
			len(deref(p.CurrentWorkaround)), p.OccurrenceCount, p.LastSeenAt)
	}
	var gotIDs []int64
	var gotKinds []string
	for _, a := range p.Addendums {
		gotIDs, gotKinds = append(gotIDs, a.ID), append(gotKinds, a.Kind)
	}
	if !slices.Equal(gotIDs, []int64{sc, occ, wa, note}) ||
		!slices.Equal(gotKinds, []string{"state_change", "occurrence", "workaround", "note"}) {
		t.Errorf("addendums %v %v, want ids %v by id descending", gotIDs, gotKinds, []int64{sc, occ, wa, note})
	}
	if len(p.Addendums) == 4 && p.Addendums[0].Context["to"] == nil {
		t.Errorf("state_change context = %v, want from and to", p.Addendums[0].Context)
	}
	if p.AddendumsTruncated {
		t.Error("addendums_truncated with 4 addendums and the default limit")
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TestE2EGetIDBounds covers AC4.2.
func TestE2EGetIDBounds(t *testing.T) {
	e := newReadEnv(t)
	many := make([]int64, 21)
	for i := range many {
		many[i] = int64(i + 1)
	}
	for _, list := range [][]int64{{}, many} {
		toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": list}, "ids", "1 to 20")
	}
}

// TestE2EGetAddendumLimitCaps covers AC4.3.
func TestE2EGetAddendumLimitCaps(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "many notes")
	other := e.titled(t, "another")
	for i := range 25 {
		e.addendum(t, id, papercuts.AddendumNote, "note "+strconv.Itoa(i))
	}

	def := doGet(t, e.cs, map[string]any{"ids": []int64{id}})
	if n := len(def.Papercuts[0].Addendums); n != 20 || !def.Papercuts[0].AddendumsTruncated {
		t.Errorf("default: %d addendums, truncated %v; want 20, true", n, def.Papercuts[0].AddendumsTruncated)
	}
	all := doGet(t, e.cs, map[string]any{"ids": []int64{id}, "addendum_limit": 200})
	if n := len(all.Papercuts[0].Addendums); n != 25 || all.Papercuts[0].AddendumsTruncated {
		t.Errorf("limit 200: %d addendums, truncated %v; want 25, false", n, all.Papercuts[0].AddendumsTruncated)
	}
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{id}, "addendum_limit": 201}, "addendum_limit", "200")
	two := doGet(t, e.cs, map[string]any{"ids": []int64{id, other}, "addendum_limit": 50})
	if len(two.Papercuts) != 2 || len(two.Papercuts[0].Addendums) != 25 {
		t.Errorf("two ids at 50: %d papercuts", len(two.Papercuts))
	}
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{id, other}, "addendum_limit": 51}, "addendum_limit", "50")
}

// TestE2EGetAddendumKindsAndCounts covers AC4.4.
func TestE2EGetAddendumKindsAndCounts(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "mixed kinds")
	e.addendum(t, id, papercuts.AddendumNote, "a note")
	e.addendum(t, id, papercuts.AddendumNote, "another note")
	w1 := e.addendum(t, id, papercuts.AddendumWorkaround, "first workaround")
	w2 := e.addendum(t, id, papercuts.AddendumWorkaround, "better workaround")
	e.occurrence(t, id, false)
	e.resolve(t, id, papercuts.ResolutionFixed)
	e.occurrence(t, id, true) // a reopen: a state_change and an occurrence

	out := doGet(t, e.cs, map[string]any{"ids": []int64{id}, "addendum_kinds": []string{"workaround"}})
	p := out.Papercuts[0]
	var got []int64
	for _, a := range p.Addendums {
		if a.Kind != "workaround" {
			t.Errorf("addendum %d is a %s, want only workarounds", a.ID, a.Kind)
		}
		got = append(got, a.ID)
	}
	if !slices.Equal(got, []int64{w2, w1}) {
		t.Errorf("workarounds %v, want %v", got, []int64{w2, w1})
	}
	want := map[string]int{"note": 2, "workaround": 2, "occurrence": 2, "state_change": 2}
	if !reflect.DeepEqual(p.AddendumCounts, want) {
		t.Errorf("addendum_counts = %v, want %v", p.AddendumCounts, want)
	}
	if p.AddendumsTruncated {
		t.Error("addendums_truncated with every workaround returned")
	}
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{id}, "addendum_kinds": []string{"comment"}}, "addendum_kinds")
}

// TestE2EGetAddendumPaging covers AC4.5.
func TestE2EGetAddendumPaging(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "regressed")
	var want []int64
	want = append(want, e.addendum(t, id, papercuts.AddendumNote, "first note"))
	want = append(want, e.occurrence(t, id, false).Occurrence.ID)
	want = append(want, e.resolve(t, id, papercuts.ResolutionFixed).StateChange.ID)
	reopen := e.occurrence(t, id, true)
	want = append(want, reopen.StateChange.ID, reopen.Occurrence.ID)
	want = append(want, e.addendum(t, id, papercuts.AddendumNote, "last note"))
	slices.Reverse(want)

	var pages [][]addendumOut
	args := map[string]any{"ids": []int64{id}, "addendum_limit": 1}
	for {
		out := doGet(t, e.cs, args)
		p := out.Papercuts[0]
		pages = append(pages, p.Addendums)
		if !p.AddendumsTruncated {
			break
		}
		if len(p.Addendums) == 0 || len(pages) > len(want) {
			t.Fatalf("page %d: %d addendums, truncated; paging does not end", len(pages), len(p.Addendums))
		}
		args = map[string]any{"ids": []int64{id}, "addendum_limit": 1, "addendum_before": p.Addendums[len(p.Addendums)-1].ID}
	}
	var got []int64
	for _, page := range pages {
		for _, a := range page {
			got = append(got, a.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("paged ids %v, want each of %v exactly once, newest first", got, want)
	}
	// The reopen's occurrence and state_change share created_at and fall on
	// consecutive pages, the occurrence first.
	i := slices.Index(got, reopen.Occurrence.ID)
	occ, sc := pages[i][0], pages[i+1][0]
	if occ.Kind != "occurrence" || sc.Kind != "state_change" || sc.ID != reopen.StateChange.ID || !occ.CreatedAt.Equal(sc.CreatedAt) {
		t.Errorf("reopen pages: %+v then %+v; want the occurrence, then the state_change with the same created_at", occ, sc)
	}
}

// TestE2EGetAddendumBeforeRules covers AC4.6.
func TestE2EGetAddendumBeforeRules(t *testing.T) {
	e := newReadEnv(t)
	a := e.titled(t, "first")
	b := e.titled(t, "second")
	e.addendum(t, a, papercuts.AddendumNote, "on a")
	onB := e.addendum(t, b, papercuts.AddendumNote, "on b")
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{a, b}, "addendum_before": onB}, "addendum_before", "one id")
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{a}, "addendum_before": onB}, "addendum_before",
		"papercut "+strconv.FormatInt(a, 10))
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{a}, "addendum_before": 999999}, "addendum_before")
}

// TestE2EGetDuplicateRoot covers AC4.7.
func TestE2EGetDuplicateRoot(t *testing.T) {
	e := newReadEnv(t)
	a := e.titled(t, "duplicate of a duplicate")
	b := e.titled(t, "middle")
	c := e.titled(t, "root")
	dup := func(id, of int64) {
		e.update(t, papercuts.UpdateRequest{
			ID: id, Active: papercuts.Some(false),
			Resolution: papercuts.Some(papercuts.ResolutionDuplicate), DuplicateOf: papercuts.Some(of),
			ResolutionNote: papercuts.Some("same friction"),
		})
	}
	dup(a, b)
	dup(b, c)

	out := doGet(t, e.cs, map[string]any{"ids": []int64{a, c}})
	if len(out.Papercuts) != 2 {
		t.Fatalf("%d papercuts, want 2", len(out.Papercuts))
	}
	pa, pc := out.Papercuts[0].Metadata, out.Papercuts[1].Metadata
	if pa.DuplicateOf == nil || *pa.DuplicateOf != b || pa.DuplicateRoot == nil || *pa.DuplicateRoot != c {
		t.Errorf("papercut A: duplicate_of %v, duplicate_root %v; want %d, %d", pa.DuplicateOf, pa.DuplicateRoot, b, c)
	}
	if pc.DuplicateRoot != nil {
		t.Errorf("papercut C: duplicate_root %d, want absent", *pc.DuplicateRoot)
	}
}

// TestE2EGetMissingIDs covers AC4.8.
func TestE2EGetMissingIDs(t *testing.T) {
	e := newReadEnv(t)
	id := e.titled(t, "exists")
	out := doGet(t, e.cs, map[string]any{"ids": []int64{id, 999999}})
	if len(out.Papercuts) != 1 || out.Papercuts[0].ID != id || !slices.Equal(out.NotFound, []int64{999999}) {
		t.Errorf("got %d papercuts, not_found %v; want papercut %d and not_found [999999]", len(out.Papercuts), out.NotFound, id)
	}
	toolErr(t, e.cs, mcpserver.GetToolName, map[string]any{"ids": []int64{999998, 999999}}, "999998", "999999", "not found")
}

// TestE2ESearchThenGet is the issue's smallest proof: a client searches a
// seeded database with a context_filter on repo_name and fetches a hit.
func TestE2ESearchThenGet(t *testing.T) {
	e := newReadEnv(t)
	want := e.report(t, papercuts.Report{Title: "go test cache is stale", Context: map[string]any{"repo_name": "org/a"}})
	e.report(t, papercuts.Report{Title: "go test is flaky", Context: map[string]any{"repo_name": "org/b"}})

	out := doSearch(t, e.cs, map[string]any{"query": "go test", "context_filter": map[string]any{"repo_name": "org/a"}})
	if got := ids(out.Results); !slices.Equal(got, []int64{want}) {
		t.Fatalf("search with context_filter repo_name org/a: ids %v, want [%d]", got, want)
	}
	got := doGet(t, e.cs, map[string]any{"ids": []int64{out.Results[0].ID}})
	if len(got.Papercuts) != 1 || got.Papercuts[0].Report.Context["repo_name"] != "org/a" {
		t.Errorf("get of the hit = %+v", got.Papercuts)
	}
}
