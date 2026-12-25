//go:build integration

package mcpserver_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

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
		Type                string     `json:"type"`
		Severity            string     `json:"severity"`
		Active              bool       `json:"active"`
		Resolution          *string    `json:"resolution"`
		ResolvedAt          *time.Time `json:"resolved_at"`
		DuplicateOf         *int64     `json:"duplicate_of"`
		CurrentWorkaround   *string    `json:"current_workaround"`
		WorkaroundTruncated bool       `json:"workaround_truncated"`
		RootCause           *string    `json:"root_cause"`
		OccurrenceCount     int        `json:"occurrence_count"`
		LastSeenAt          time.Time  `json:"last_seen_at"`
		RepoName            *string    `json:"repo_name"`
		FixPRURL            *string    `json:"fix_pr_url"`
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
		CurrentRootCause   *string        `json:"current_root_cause"`
		OccurrenceCount    int            `json:"occurrence_count"`
		LastSeenAt         time.Time      `json:"last_seen_at"`
		Addendums          []addendumOut  `json:"addendums"`
		AddendumCounts     map[string]int `json:"addendum_counts"`
		AddendumsTruncated bool           `json:"addendums_truncated"`
		RecordedVersions   map[string]struct {
			Version string    `json:"version"`
			SeenAt  time.Time `json:"seen_at"`
		} `json:"recorded_versions"`
		RecordedCommits map[string]struct {
			Commit string    `json:"commit"`
			SeenAt time.Time `json:"seen_at"`
		} `json:"recorded_commits"`
	}
	metadataOut struct {
		Type           string         `json:"type"`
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

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// The decoded write tool outputs.
type (
	candidateOut struct {
		summaryOut
		MatchKind string `json:"match_kind"`
	}
	reportWriteOut struct {
		Status     string            `json:"status"`
		Papercut   *summaryOut       `json:"papercut"`
		Candidates []candidateOut    `json:"candidates"`
		NextSteps  map[string]string `json:"next_steps"`
		Redacted   []string          `json:"redacted"`
	}
	occurrenceWriteOut struct {
		Papercut summaryOut `json:"papercut"`
		Redacted []string   `json:"redacted"`
	}
	addendumWriteOut struct {
		Addendum addendumOut `json:"addendum"`
		Papercut summaryOut  `json:"papercut"`
		Redacted []string    `json:"redacted"`
	}
)

// maintenanceText is the text every write refused during maintenance holds.
const maintenanceText = "the database is under maintenance (reembed or reindex is running)"

func doReport(t *testing.T, cs *mcp.ClientSession, args map[string]any) reportWriteOut {
	t.Helper()
	var out reportWriteOut
	ok(t, cs, mcpserver.ReportToolName, args, &out)
	return out
}

// reportCreated reports a papercut through papercuts_report, fails the test
// unless it is created, and returns its id.
func reportCreated(t *testing.T, cs *mcp.ClientSession, title string) int64 {
	t.Helper()
	out := doReport(t, cs, map[string]any{"title": title, "description": "description of " + title})
	if out.Status != "created" || out.Papercut == nil {
		t.Fatalf("report %q: status %q, papercut %v; want created", title, out.Status, out.Papercut)
	}
	return out.Papercut.ID
}

func doOccurrence(t *testing.T, cs *mcp.ClientSession, args map[string]any) occurrenceWriteOut {
	t.Helper()
	var out occurrenceWriteOut
	ok(t, cs, mcpserver.RecordOccurrenceToolName, args, &out)
	return out
}

func doAddendum(t *testing.T, cs *mcp.ClientSession, args map[string]any) addendumWriteOut {
	t.Helper()
	var out addendumWriteOut
	ok(t, cs, mcpserver.AddAddendumToolName, args, &out)
	return out
}

// getOne returns one papercut through papercuts_get, with up to 200
// addendums.
func getOne(t *testing.T, cs *mcp.ClientSession, id int64) papercutOut {
	t.Helper()
	out := doGet(t, cs, map[string]any{"ids": []int64{id}, "addendum_limit": 200})
	if len(out.Papercuts) != 1 {
		t.Fatalf("get %d: %d papercuts", id, len(out.Papercuts))
	}
	return out.Papercuts[0]
}

// stateChanges returns a papercut's state_change addendums in id order.
func stateChanges(p papercutOut) []addendumOut {
	var out []addendumOut
	for _, a := range p.Addendums {
		if a.Kind == "state_change" {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b addendumOut) int { return int(a.ID - b.ID) })
	return out
}

// newestAddendum returns a papercut's newest addendum of kind.
func newestAddendum(t *testing.T, p papercutOut, kind string) addendumOut {
	t.Helper()
	for _, a := range p.Addendums { // newest first
		if a.Kind == kind {
			return a
		}
	}
	t.Fatalf("papercut %d has no %s addendum", p.ID, kind)
	return addendumOut{}
}

// papercutCount returns the number of papercuts in the database, in any state.
func papercutCount(t *testing.T, cs *mcp.ClientSession) int {
	t.Helper()
	return len(doSearch(t, cs, map[string]any{"state": "any", "limit": 50}).Results)
}

// holdServeKey takes the serve key exclusively on a connection of its own,
// as reindex and reembed do, and holds it until the test ends.
func holdServeKey(t *testing.T, e *readEnv) {
	t.Helper()
	conn, err := pgx.Connect(ctx, e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", store.ServeLockKey); err != nil {
		t.Fatal(err)
	}
}

// maintenanceErr calls a tool and fails the test unless the result is the
// maintenance error: isError, structuredContent {"code": "maintenance"},
// and the maintenance text.
func maintenanceErr(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) {
	t.Helper()
	res := call(t, cs, tool, args)
	if !res.IsError {
		t.Errorf("%s: not isError; want the maintenance error", tool)
	}
	if want := map[string]any{"code": "maintenance"}; !reflect.DeepEqual(res.StructuredContent, want) {
		t.Errorf("%s: structuredContent %v, want %v", tool, res.StructuredContent, want)
	}
	if msg := resultText(res); !strings.Contains(msg, maintenanceText) {
		t.Errorf("%s: message %q does not contain %q", tool, msg, maintenanceText)
	}
}

// checkRedacted fails the test unless redacted lists one kind, stored holds
// that kind's marker, and stored does not hold the token.
func checkRedacted(t *testing.T, redacted []string, stored string) {
	t.Helper()
	if len(redacted) != 1 {
		t.Fatalf("redacted = %v, want one kind", redacted)
	}
	if marker := "[REDACTED:" + redacted[0] + "]"; strings.Contains(stored, ghToken) || !strings.Contains(stored, marker) {
		t.Errorf("stored %q, want %s and not the token", stored, marker)
	}
}

// updateWriteOut is the decoded papercuts_update output.
type updateWriteOut struct {
	Metadata metadataOut `json:"metadata"`
	Papercut summaryOut  `json:"papercut"`
	Redacted []string    `json:"redacted"`
}

func doUpdate(t *testing.T, cs *mcp.ClientSession, args map[string]any) updateWriteOut {
	t.Helper()
	var out updateWriteOut
	ok(t, cs, mcpserver.UpdateToolName, args, &out)
	return out
}

// fixPR is the pull request URL the fix_pr_url tests link.
const fixPR = "https://github.com/org/repo/pull/8"

// linkPR sets id's metadata context github.pr_url to fixPR, as the fix skill
// does when the fixing pull request opens.
func (e *readEnv) linkPR(t *testing.T, id int64) {
	t.Helper()
	e.update(t, papercuts.UpdateRequest{
		ID: id, ContextPatch: papercuts.Some[any](map[string]any{"github": map[string]any{"pr_url": fixPR}}),
	})
}

// checkFixPRURL fails the test unless s carries want as fix_pr_url, or no
// fix_pr_url when want is empty.
func checkFixPRURL(t *testing.T, where string, s summaryOut, want string) {
	t.Helper()
	if deref(s.FixPRURL) != want || (want == "" && s.FixPRURL != nil) {
		t.Errorf("%s: fix_pr_url = %q (present %v), want %q", where, deref(s.FixPRURL), s.FixPRURL != nil, want)
	}
}

// resolveArgs are the arguments of a resolve as fixed with fix links.
func resolveArgs(id int64) map[string]any {
	return map[string]any{
		"id": id, "active": false, "resolution": "fixed", "resolution_note": "fixed by the retry wrapper",
		"context_patch": map[string]any{
			"github": map[string]any{"pr_url": "https://github.com/org/repo/pull/7"},
			"fix":    map[string]any{"kind": "test"},
		},
	}
}
