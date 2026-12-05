//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
)

// serverName is the name the deployed server reports in the handshake.
const serverName = "papercuts-mcp"

// baseURL returns the deployed instance's URL from PAPERCUTS_E2E_URL, and
// fails the test when it is unset. Every test calls it first.
func baseURL(t *testing.T) string {
	t.Helper()
	u := strings.TrimRight(os.Getenv("PAPERCUTS_E2E_URL"), "/")
	if u == "" {
		t.Fatal("PAPERCUTS_E2E_URL is not set: the e2e tests drive a deployed instance; run them with task test:e2e")
	}
	return u
}

func TestReadyz(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"/readyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /readyz status = %d, want 200", resp.StatusCode)
	}
}

func TestMCPHandshake(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect to %s/mcp: %v", u, err)
	}
	defer func() { _ = cs.Close() }()

	res := cs.InitializeResult()
	if res == nil || res.ServerInfo == nil {
		t.Fatalf("handshake result = %+v, want server info", res)
	}
	if res.ServerInfo.Name != serverName {
		t.Errorf("server name = %q, want %q", res.ServerInfo.Name, serverName)
	}
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Errorf("tools/list: %v", err)
	}
}

// TestReadTools calls the read tools on the deployed server: the instance's
// database is empty, so a search with a context_filter on repo_name returns
// no results, and a get of an id that does not exist is an isError naming it.
func TestReadTools(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect to %s/mcp: %v", u, err)
	}
	defer func() { _ = cs.Close() }()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	listed := map[string]bool{}
	for _, tool := range tools.Tools {
		listed[tool.Name] = true
	}
	for _, name := range []string{"papercuts_search", "papercuts_get"} {
		if !listed[name] {
			t.Errorf("tools/list has no %s", name)
		}
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "papercuts_search", Arguments: map[string]any{
		"query": "docker", "context_filter": map[string]any{"repo_name": "org/repo"},
	}})
	if err != nil {
		t.Fatalf("papercuts_search: %v", err)
	}
	out, _ := res.StructuredContent.(map[string]any)
	if res.IsError || out == nil {
		t.Fatalf("papercuts_search: isError %v, structuredContent %v", res.IsError, res.StructuredContent)
	}
	if results, ok := out["results"].([]any); !ok || len(results) != 0 {
		t.Errorf("papercuts_search results = %v, want none from an empty database", out["results"])
	}
	// The deploy targets set EMBEDDING_ENABLED=false.
	if d, _ := out["degraded"].([]any); len(d) != 1 || d[0] != "vector" {
		t.Errorf("papercuts_search degraded = %v, want [vector] with embeddings disabled", out["degraded"])
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "papercuts_get", Arguments: map[string]any{"ids": []int64{424242}}})
	if err != nil {
		t.Fatalf("papercuts_get: %v", err)
	}
	if !res.IsError || len(res.Content) != 1 {
		t.Fatalf("papercuts_get of a missing id: isError %v, %d content blocks; want an isError", res.IsError, len(res.Content))
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); !ok || !strings.Contains(tc.Text, "424242") {
		t.Errorf("papercuts_get of a missing id: %v, want a message naming 424242", res.Content[0])
	}
}

// TestWriteTools drives the write tools on the deployed server: a report is
// created, a repeat is steered to it as a possible duplicate, an occurrence
// is recorded on the candidate, and papercuts_update, listed as destructive
// so clients confirm it, resolves it with a PR link.
func TestWriteTools(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect to %s/mcp: %v", u, err)
	}
	defer func() { _ = cs.Close() }()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	var update *mcp.Tool
	for _, tool := range tools.Tools {
		if tool.Name == "papercuts_update" {
			update = tool
		}
	}
	if update == nil || update.Annotations == nil || update.Annotations.DestructiveHint == nil || !*update.Annotations.DestructiveHint {
		t.Fatalf("papercuts_update = %+v, want it listed with destructiveHint true", update)
	}

	callOK := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		out, _ := res.StructuredContent.(map[string]any)
		if res.IsError || out == nil {
			t.Fatalf("%s: isError %v, content %v", tool, res.IsError, res.Content)
		}
		return out
	}
	report := map[string]any{
		"title":       "e2e write tools " + time.Now().UTC().Format(time.RFC3339Nano),
		"description": "reported by the e2e suite",
	}

	// confirm_new creates the first report even when the instance is kept
	// from an earlier run, whose papercut it would otherwise match.
	first := callOK("papercuts_report", map[string]any{
		"title": report["title"], "description": report["description"], "confirm_new": true,
	})
	papercut, _ := first["papercut"].(map[string]any)
	if first["status"] != "created" || papercut == nil {
		t.Fatalf("first report = %v, want created", first)
	}
	id := papercut["id"]

	repeat := callOK("papercuts_report", report)
	cands, _ := repeat["candidates"].([]any)
	if repeat["status"] != "possible_duplicates" || len(cands) == 0 {
		t.Fatalf("repeat report = %v, want possible_duplicates", repeat)
	}
	found := false
	for _, c := range cands {
		if c, _ := c.(map[string]any); c["id"] == id && c["match_kind"] == "duplicate" {
			found = true
		}
	}
	if !found {
		t.Fatalf("candidates = %v, want papercut %v as a duplicate", cands, id)
	}

	occ := callOK("papercuts_record_occurrence", map[string]any{"id": id})
	if p, _ := occ["papercut"].(map[string]any); fmt.Sprint(p["occurrence_count"]) != "2" {
		t.Errorf("after an occurrence: %v, want occurrence_count 2", occ)
	}

	upd := callOK("papercuts_update", map[string]any{
		"id": id, "active": false, "resolution": "fixed", "resolution_note": "fixed in the e2e suite",
		"context_patch": map[string]any{"github": map[string]any{"pr_url": "https://github.com/org/repo/pull/1"}},
	})
	md, _ := upd["metadata"].(map[string]any)
	gh, _ := asObject(md["context"])["github"].(map[string]any)
	if md["active"] != false || md["resolution"] != "fixed" || gh["pr_url"] != "https://github.com/org/repo/pull/1" {
		t.Errorf("update = %v, want resolved as fixed with the PR link", upd)
	}
}

// TestSkills gets the papercuts-check prompt rendered with a repo_name from
// the deployed server, and reads skill://papercuts-check/SKILL.md back byte
// for byte against the SKILL.md this checkout embeds.
func TestSkills(t *testing.T) {
	u := baseURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := mcp.NewClient(&mcp.Implementation{Name: "papercuts-e2e", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: u + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect to %s/mcp: %v", u, err)
	}
	defer func() { _ = cs.Close() }()

	check, ok := skills.Get(skills.Check)
	if !ok {
		t.Fatal("no embedded papercuts-check skill")
	}
	const repo = "tgrunnagle/papercuts-mcp"
	prompt, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: skills.Check, Arguments: map[string]string{"repo_name": repo}})
	if err != nil {
		t.Fatalf("prompts/get %s: %v", skills.Check, err)
	}
	if len(prompt.Messages) != 1 {
		t.Fatalf("prompts/get %s: %d messages, want 1", skills.Check, len(prompt.Messages))
	}
	text, _ := prompt.Messages[0].Content.(*mcp.TextContent)
	if text == nil || !strings.Contains(text.Text, `"context_filter": {"repo_name": "`+repo+`"}`) ||
		!strings.HasSuffix(text.Text, "\n\n---\n\n"+check.Body) {
		t.Errorf("prompts/get %s = %v, want a preamble with the repo's context_filter, then the skill body", skills.Check, prompt.Messages[0].Content)
	}

	uri := "skill://" + skills.Check + "/SKILL.md"
	res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("resources/read %s: %v", uri, err)
	}
	if len(res.Contents) != 1 || res.Contents[0].MIMEType != "text/markdown" || res.Contents[0].Text != string(check.Raw) {
		t.Errorf("resources/read %s: want the embedded SKILL.md byte for byte, as text/markdown", uri)
	}
}

func asObject(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
