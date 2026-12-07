//go:build e2e || e2e_vector || e2e_kind

package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
)

// callTimeout bounds one request to the deployed server.
const callTimeout = 30 * time.Second

// Tier is one e2e tier: its tests drive an instance its task target deploys.
type Tier struct {
	// Target is the command that deploys the tier's instance and runs it,
	// named in the failure when PAPERCUTS_E2E_URL is unset.
	Target string
	// bearer is the access token sent as an Authorization header, or ""
	// for none. WithBearer sets it; the compose tiers leave it unset.
	bearer string
}

var (
	// Default is the embeddings-off tier under test/e2e.
	Default = Tier{Target: "task test:e2e"}
	// Vector is the tier under test/e2e/vector, against an instance running
	// the embeddings profile.
	Vector = Tier{Target: "task test:e2e:vector"}
	// Kind is the tier under test/e2e/kind, against a kind cluster whose
	// server has auth enabled. Its tests get a token and call WithBearer.
	Kind = Tier{Target: "task test:e2e:kind"}
)

// WithBearer returns a copy of tr whose requests and MCP sessions send token
// as a bearer token in the Authorization header.
func (tr Tier) WithBearer(token string) Tier {
	tr.bearer = token
	return tr
}

// EnvURL returns PAPERCUTS_E2E_URL without a trailing slash, or "" when it is
// unset.
func EnvURL() string {
	return strings.TrimRight(os.Getenv("PAPERCUTS_E2E_URL"), "/")
}

// URL returns the deployed instance's URL from PAPERCUTS_E2E_URL, and fails
// the test, naming the tier's target, when it is unset.
func (tr Tier) URL(t testing.TB) string {
	t.Helper()
	u := EnvURL()
	if u == "" {
		t.Fatalf("PAPERCUTS_E2E_URL is not set: the e2e tests drive a deployed instance; run them with %s", tr.Target)
	}
	return u
}

// Status sends a request with no body to the instance and returns the
// response's status code. With a bearer token it sends the token too, unless
// header sets Authorization.
func (tr Tier) Status(t testing.TB, method, path string, header http.Header) int {
	t.Helper()
	u := tr.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tr.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+tr.bearer)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// ConnectSession connects an MCP client to the instance at u, without
// credentials.
func ConnectSession(ctx context.Context, u string) (*mcp.ClientSession, error) {
	return ConnectSessionBearer(ctx, u, "")
}

// ConnectSessionBearer connects an MCP client to the instance at u. When
// bearer is not empty, every request of the session sends it as a bearer
// token in the Authorization header.
func ConnectSessionBearer(ctx context.Context, u, bearer string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}
	if bearer != "" {
		transport.HTTPClient = &http.Client{Transport: bearerTransport{token: bearer, base: http.DefaultTransport}}
	}
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to %s/mcp: %w", u, err)
	}
	return cs, nil
}

// bearerTransport adds a bearer token to every request it sends.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(req)
}

// Client is an MCP session with the instance, bound to one test.
type Client struct {
	t       *testing.T
	Session *mcp.ClientSession
	created []any
}

// Connect connects to the tier's instance, with its bearer token when it has
// one, failing the test when it cannot. The session closes when the test
// ends.
func (tr Tier) Connect(t *testing.T) *Client {
	t.Helper()
	u := tr.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	cs, err := ConnectSessionBearer(ctx, u, tr.bearer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &Client{t: t, Session: cs}
}

// Context returns a context for one request.
func Context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), callTimeout)
}

// CallResult calls a tool and returns its result as it came, isError
// included. It fails the test only on a protocol error.
func (c *Client) CallResult(tool string, args map[string]any) *mcp.CallToolResult {
	c.t.Helper()
	ctx, cancel := Context()
	defer cancel()
	res, err := c.Session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		c.t.Fatalf("%s: %v", tool, err)
	}
	return res
}

// Call calls a tool and returns its structuredContent. It fails the test,
// with the tool's message, when the result is an isError.
func (c *Client) Call(tool string, args map[string]any) map[string]any {
	c.t.Helper()
	res := c.CallResult(tool, args)
	if res.IsError {
		c.t.Fatalf("%s: isError: %s", tool, Text(res))
	}
	out, ok := res.StructuredContent.(map[string]any)
	if !ok {
		c.t.Fatalf("%s: structuredContent = %v, want an object", tool, res.StructuredContent)
	}
	return out
}

// CallError calls a tool that must fail and returns its isError message. It
// fails the test when the call succeeds.
func (c *Client) CallError(tool string, args map[string]any) string {
	c.t.Helper()
	res := c.CallResult(tool, args)
	if !res.IsError {
		c.t.Fatalf("%s: succeeded with %v, want an isError", tool, res.StructuredContent)
	}
	return Text(res)
}

// Report calls papercuts_report with args and returns its output. A
// papercut it creates is resolved as invalid when the test ends.
func (c *Client) Report(args map[string]any) map[string]any {
	c.t.Helper()
	out := c.Call(mcpserver.ReportToolName, args)
	if out["status"] == "created" {
		p, _ := out["papercut"].(map[string]any)
		if p == nil || p["id"] == nil {
			c.t.Fatalf("%s: created with no papercut id: %v", mcpserver.ReportToolName, out)
		}
		c.Track(p["id"])
	}
	return out
}

// Seed reports a papercut with confirm_new: true, so it is created whatever
// it matches, and returns its summary. It fails the test unless the report
// is created.
func (c *Client) Seed(args map[string]any) map[string]any {
	c.t.Helper()
	a := map[string]any{"confirm_new": true}
	for k, v := range args {
		a[k] = v
	}
	out := c.Report(a)
	p, _ := out["papercut"].(map[string]any)
	if out["status"] != "created" || p == nil {
		c.t.Fatalf("seed report = %v, want created", out)
	}
	return p
}

// Track registers a papercut for resolution as invalid when the test ends,
// for one created by a call the Client did not make through Report, such as
// one of the calls Concurrently runs. The first one registers the cleanup,
// which runs before the session closes.
func (c *Client) Track(id any) {
	if len(c.created) == 0 {
		c.t.Cleanup(c.resolveCreated)
	}
	c.created = append(c.created, id)
}

// resolveCreated resolves every papercut the test created as invalid,
// whether it is still active or was resolved by the test (as fixed, for
// example). Neither duplicate-check pool holds invalid papercuts.
func (c *Client) resolveCreated() {
	for _, id := range c.created {
		ctx, cancel := Context()
		res, err := c.Session.CallTool(ctx, &mcp.CallToolParams{Name: mcpserver.UpdateToolName, Arguments: map[string]any{
			"id": id, "active": false, "resolution": "invalid",
			"resolution_note": "e2e run " + RunTag() + " cleanup: created by " + c.t.Name(),
		}})
		cancel()
		switch {
		case err != nil:
			c.t.Errorf("cleanup: resolve papercut %v as invalid: %v", id, err)
		case res.IsError:
			c.t.Errorf("cleanup: resolve papercut %v as invalid: %s", id, Text(res))
		}
	}
}

// Concurrently runs calls at once against the tier's instance, each in its
// own MCP session (with the tier's bearer token when it has one), as
// concurrent agents would. It connects every session
// first, then releases the calls together and waits for all of them, and
// returns one CallOutcome per call, in order. Each call has the per-call
// timeout. No call fails the test: the test asserts on the outcomes, and
// registers every papercut they created with Client.Track, and
// ConcurrentFailureMessage names the calls that failed. Concurrently fails
// the test only when a session cannot connect, before any call is made. The
// sessions close when the test ends.
func (tr Tier) Concurrently(t *testing.T, calls []Call) []CallOutcome {
	t.Helper()
	u := tr.URL(t)
	sessions := make([]*mcp.ClientSession, len(calls))
	for i := range calls {
		ctx, cancel := Context()
		cs, err := ConnectSessionBearer(ctx, u, tr.bearer)
		cancel()
		if err != nil {
			t.Fatalf("concurrent call %d: %v", i, err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		sessions[i] = cs
	}
	outcomes := make([]CallOutcome, len(calls))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() {
			<-start
			ctx, cancel := Context()
			defer cancel()
			res, err := sessions[i].CallTool(ctx, &mcp.CallToolParams{Name: call.Tool, Arguments: call.Args})
			outcomes[i] = CallOutcome{Index: i, Tool: call.Tool, Result: res, Err: err}
		})
	}
	close(start)
	wg.Wait()
	return outcomes
}

// runTag is unique to one run of the test binary: the UTC start time and
// random bytes, so two runs started in the same second differ.
var runTag = func() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return strings.ToLower(time.Now().UTC().Format("20060102t150405")) + "-" + hex.EncodeToString(b)
}()

// RunTag returns the tag of this run of the suite.
func RunTag() string { return runTag }

// RepoName returns the repo_name the test writes under and filters on: the
// run tag and the test's name, so no other run's or test's papercuts match.
func RepoName(t testing.TB) string {
	return RepoNameFor(t.Name())
}

// RepoNameFor returns the repo_name of this run for name, for code outside a
// test, such as a TestMain: the run tag and name, lowercased, with every
// character outside a-z, 0-9, and - replaced by -.
func RepoNameFor(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r - 'A' + 'a'
		}
		return '-'
	}, name)
	return "papercuts-e2e/" + runTag + "-" + name
}

// Results returns a search output's results as objects.
func Results(t testing.TB, out map[string]any) []map[string]any {
	t.Helper()
	raw, ok := out["results"].([]any)
	if !ok {
		t.Fatalf("search output has no results array: %v", out)
	}
	rs := make([]map[string]any, len(raw))
	for i, r := range raw {
		if rs[i], ok = r.(map[string]any); !ok {
			t.Fatalf("search result %d = %v, want an object", i, r)
		}
	}
	return rs
}

// RenderedCalls gets the named prompt with args from the instance and
// returns the rendered calls of its argument preamble: each fenced json
// block, decoded, in order. It fails the test when the prompt has no
// preamble or a block does not decode.
func (c *Client) RenderedCalls(prompt string, args map[string]string) []map[string]any {
	c.t.Helper()
	ctx, cancel := Context()
	defer cancel()
	res, err := c.Session.GetPrompt(ctx, &mcp.GetPromptParams{Name: prompt, Arguments: args})
	if err != nil {
		c.t.Fatalf("prompts/get %s: %v", prompt, err)
	}
	if len(res.Messages) != 1 {
		c.t.Fatalf("prompts/get %s: %d messages, want 1", prompt, len(res.Messages))
	}
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	if text == nil {
		c.t.Fatalf("prompts/get %s: content = %v, want text", prompt, res.Messages[0].Content)
	}
	pre, ok := Preamble(text.Text)
	if !ok {
		c.t.Fatalf("prompts/get %s with %v: no argument preamble", prompt, args)
	}
	calls, err := JSONBlocks(pre)
	if err != nil {
		c.t.Fatalf("prompts/get %s: %v", prompt, err)
	}
	return calls
}

// Get calls papercuts_get for one id, with the extra arguments given, and
// returns that papercut.
func (c *Client) Get(id any, extra map[string]any) map[string]any {
	c.t.Helper()
	args := map[string]any{"ids": []any{id}}
	for k, v := range extra {
		args[k] = v
	}
	out := c.Call(mcpserver.GetToolName, args)
	ps, _ := out["papercuts"].([]any)
	if len(ps) != 1 {
		c.t.Fatalf("%s %v: papercuts = %v, want one", mcpserver.GetToolName, id, out["papercuts"])
	}
	p, ok := ps[0].(map[string]any)
	if !ok {
		c.t.Fatalf("%s %v: papercut = %v, want an object", mcpserver.GetToolName, id, ps[0])
	}
	return p
}

// IDs returns the ids of search results, in order.
func IDs(results []map[string]any) []any {
	ids := make([]any, len(results))
	for i, r := range results {
		ids[i] = r["id"]
	}
	return ids
}

// InRepo returns the search results whose summary carries repo_name repo, in
// order: the papercuts reported in that repo.
func InRepo(results []map[string]any, repo string) []map[string]any {
	var out []map[string]any
	for _, r := range results {
		if r["repo_name"] == repo {
			out = append(out, r)
		}
	}
	return out
}

// Object returns m[key] as an object, failing the test when it is not one.
func Object(t testing.TB, m map[string]any, key string) map[string]any {
	t.Helper()
	o, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%s = %v, want an object", key, m[key])
	}
	return o
}

// Num returns n as the go-sdk decodes a number in structuredContent, a
// json.Number, so a test can compare an output's count with ==.
func Num(n int) json.Number {
	return json.Number(strconv.Itoa(n))
}

// With returns a copy of args with key set to v.
func With(args map[string]any, key string, v any) map[string]any {
	out := maps.Clone(args)
	out[key] = v
	return out
}
