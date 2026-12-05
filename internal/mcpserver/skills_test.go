package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

const repo = "tgrunnagle/papercuts-mcp"

// skillNames are the § 8.4 skills, sorted.
var skillNames = []string{"papercuts-check", "papercuts-filing", "papercuts-fix", "papercuts-overview"}

// getPrompt runs prompts/get and returns the text of its one message.
func getPrompt(t *testing.T, cs *mcp.ClientSession, name string, args map[string]string) string {
	t.Helper()
	res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("prompts/get %s %v: %v", name, args, err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Role != "user" {
		t.Fatalf("prompts/get %s: %d messages, want one user message", name, len(res.Messages))
	}
	tc, ok := res.Messages[0].Content.(*mcp.TextContent)
	if !ok {
		t.Fatalf("prompts/get %s: content %T, want text", name, res.Messages[0].Content)
	}
	return tc.Text
}

// readResource runs resources/read and returns the text of its one content.
func readResource(t *testing.T, cs *mcp.ClientSession, uri string) string {
	t.Helper()
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("resources/read %s: %v", uri, err)
	}
	if len(res.Contents) != 1 {
		t.Fatalf("resources/read %s: %d contents, want 1", uri, len(res.Contents))
	}
	c := res.Contents[0]
	if c.URI != uri || c.MIMEType != "text/markdown" || c.Blob != nil {
		t.Errorf("resources/read %s: uri %q, mimeType %q, blob %v; want the URI, text/markdown, and text", uri, c.URI, c.MIMEType, c.Blob != nil)
	}
	return c.Text
}

// stripFrontmatter removes a SKILL.md's frontmatter, through the closing
// --- line, and the blank line after it.
func stripFrontmatter(t *testing.T, text string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		t.Fatalf("no frontmatter in %.40q", text)
	}
	_, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		t.Fatalf("unclosed frontmatter in %.40q", text)
	}
	return strings.TrimPrefix(body, "\n")
}

// skillBody returns the embedded skill's body.
func skillBody(t *testing.T, name string) string {
	t.Helper()
	s, ok := skills.Get(name)
	if !ok {
		t.Fatalf("no embedded skill %s", name)
	}
	return s.Body
}

// TestPromptsList covers AC3.1.
func TestPromptsList(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListPrompts(context.Background(), nil)
	if err != nil {
		t.Fatalf("prompts/list: %v", err)
	}
	want := map[string][]string{
		"papercuts-overview": nil,
		"papercuts-check":    {"repo_name", "task"},
		"papercuts-filing":   {"repo_name"},
		"papercuts-fix":      {"repo_name", "limit"},
	}
	if len(res.Prompts) != len(want) {
		t.Errorf("prompts/list returned %d prompts, want %d", len(res.Prompts), len(want))
	}
	for _, p := range res.Prompts {
		args, ok := want[p.Name]
		if !ok {
			t.Errorf("unexpected prompt %s", p.Name)
			continue
		}
		var got []string
		for _, a := range p.Arguments {
			got = append(got, a.Name)
			if a.Required {
				t.Errorf("%s argument %s is required, want optional", p.Name, a.Name)
			}
			if a.Description == "" {
				t.Errorf("%s argument %s has no description", p.Name, a.Name)
			}
		}
		if !slices.Equal(got, args) {
			t.Errorf("%s arguments = %v, want %v", p.Name, got, args)
		}
		s, _ := skills.Get(p.Name)
		if p.Description == "" || p.Description != s.Description {
			t.Errorf("%s description = %q, want the skill's %q", p.Name, p.Description, s.Description)
		}
		delete(want, p.Name)
	}
	for name := range want {
		t.Errorf("prompts/list has no %s", name)
	}
}

// TestPromptsGetNoArguments covers AC3.2.
func TestPromptsGetNoArguments(t *testing.T) {
	cs, _ := connect(t)
	for _, name := range skillNames {
		text := getPrompt(t, cs, name, nil)
		if text != skillBody(t, name) {
			t.Errorf("%s: text differs from the skill body", name)
		}
		if strings.HasPrefix(text, "---") || strings.Contains(text, "\nname: "+name+"\n") {
			t.Errorf("%s: text holds frontmatter", name)
		}
		if strings.Contains(text, "{{") {
			t.Errorf("%s: text holds a template action", name)
		}
		if got := getPrompt(t, cs, name, map[string]string{}); got != text {
			t.Errorf("%s: an empty argument map changed the text", name)
		}
	}
}

// preambleOf splits a rendered prompt into its argument preamble and the
// rest, which must be the unchanged skill body.
func preambleOf(t *testing.T, name, text string) string {
	t.Helper()
	preamble, body, ok := strings.Cut(text, "\n\n---\n\n")
	if !ok {
		t.Fatalf("%s: no argument preamble in %.80q", name, text)
	}
	if body != skillBody(t, name) {
		t.Errorf("%s: the text after the preamble is not the unchanged skill body", name)
	}
	return preamble
}

// TestPromptsGetRendersArguments covers AC3.3.
func TestPromptsGetRendersArguments(t *testing.T) {
	cs, _ := connect(t)
	preamble := preambleOf(t, "papercuts-check", getPrompt(t, cs, "papercuts-check", map[string]string{"repo_name": repo}))
	for _, want := range []string{
		`{"context_filter": {"repo_name": "` + repo + `"}, "sort": "occurrences", "limit": 5}`,
		`"context_prefer": {"repo_name": "` + repo + `"}`,
	} {
		if !strings.Contains(preamble, want) {
			t.Errorf("preamble does not contain %s:\n%s", want, preamble)
		}
	}
	// Each JSON block in the preamble is a ready-to-use argument object.
	for _, block := range jsonBlocks(preamble) {
		var v map[string]any
		if err := json.Unmarshal([]byte(block), &v); err != nil {
			t.Errorf("preamble block %s is not a JSON object: %v", block, err)
		}
	}
}

var jsonBlock = regexp.MustCompile("(?s)```json\n(.*?)\n```")

func jsonBlocks(text string) []string {
	var out []string
	for _, m := range jsonBlock.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// TestPromptsGetRendersEachArgument covers AC3.4.
func TestPromptsGetRendersEachArgument(t *testing.T) {
	cs, _ := connect(t)
	task := "fix the flaky docker test"
	preamble := preambleOf(t, "papercuts-check", getPrompt(t, cs, "papercuts-check", map[string]string{"task": task}))
	if want := `{"query": "` + task + `"}`; !strings.Contains(preamble, want) {
		t.Errorf("papercuts-check preamble does not suggest %s:\n%s", want, preamble)
	}
	for name, want := range map[string]string{
		"papercuts-filing": `{"context": {"repo_name": "` + repo + `"}}`,
		"papercuts-fix":    `"context_filter": {"repo_name": "` + repo + `"}`,
	} {
		preamble := preambleOf(t, name, getPrompt(t, cs, name, map[string]string{"repo_name": repo}))
		if !strings.Contains(preamble, want) {
			t.Errorf("%s preamble does not suggest %s:\n%s", name, want, preamble)
		}
	}
	// Every argument object in the rendered preambles parses as JSON.
	for _, c := range []struct {
		name string
		args map[string]string
	}{
		{"papercuts-check", map[string]string{"repo_name": repo, "task": task}},
		{"papercuts-filing", map[string]string{"repo_name": repo}},
		{"papercuts-fix", map[string]string{"repo_name": repo, "limit": "20"}},
	} {
		blocks := jsonBlocks(preambleOf(t, c.name, getPrompt(t, cs, c.name, c.args)))
		if len(blocks) == 0 {
			t.Errorf("%s: no JSON blocks in the preamble", c.name)
		}
		for _, b := range blocks {
			var v map[string]any
			if err := json.Unmarshal([]byte(b), &v); err != nil {
				t.Errorf("%s: block %s is not a JSON object: %v", c.name, b, err)
			}
		}
	}
}

// TestPromptsGetFixLimitValidation covers AC3.5.
func TestPromptsGetFixLimitValidation(t *testing.T) {
	cs, _ := connect(t)
	for limit, want := range map[string]string{"": `"limit": 10}`, "1": `"limit": 1}`, "50": `"limit": 50}`, "25": `"limit": 25}`} {
		preamble := preambleOf(t, "papercuts-fix", getPrompt(t, cs, "papercuts-fix", map[string]string{"repo_name": repo, "limit": limit}))
		if n := strings.Count(preamble, want); n != 3 {
			t.Errorf("limit %q: %d browse calls with %s, want 3", limit, n, want)
		}
	}
	for _, limit := range []string{"abc", "0", "51"} {
		_, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "papercuts-fix", Arguments: map[string]string{"limit": limit}})
		var we *jsonrpc.Error
		if !errors.As(err, &we) || we.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("limit %q: err = %v, want an invalid-params error", limit, err)
			continue
		}
		if !strings.Contains(we.Message, "limit") || !strings.Contains(we.Message, "1 to 50") {
			t.Errorf("limit %q: %q does not name limit and its range", limit, we.Message)
		}
	}
}

// TestPromptsGetUnknownName covers AC3.7.
func TestPromptsGetUnknownName(t *testing.T) {
	cs, _ := connect(t)
	_, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: "papercuts-nope"})
	var we *jsonrpc.Error
	if !errors.As(err, &we) || we.Code != jsonrpc.CodeInvalidParams || !strings.Contains(we.Message, "papercuts-nope") {
		t.Errorf("prompts/get of an unknown name: err = %v, want an invalid-params error naming it", err)
	}
	if getPrompt(t, cs, "papercuts-overview", nil) == "" {
		t.Error("the server stopped serving prompts after the error")
	}
}

// resourceURIs are the § 8.4 resources, sorted.
var resourceURIs = []string{
	"papercuts://reference/context-keys",
	"skill://papercuts-check/SKILL.md",
	"skill://papercuts-filing/SKILL.md",
	"skill://papercuts-fix/SKILL.md",
	"skill://papercuts-overview/SKILL.md",
}

// TestResourcesList covers AC4.1.
func TestResourcesList(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatalf("resources/list: %v", err)
	}
	var got []string
	for _, r := range res.Resources {
		got = append(got, r.URI)
		if r.MIMEType != "text/markdown" {
			t.Errorf("%s mimeType = %q, want text/markdown", r.URI, r.MIMEType)
		}
		if r.Name == "" || r.Description == "" {
			t.Errorf("%s: name %q, description %q; want both", r.URI, r.Name, r.Description)
		}
		if name, ok := strings.CutPrefix(r.URI, "skill://"); ok {
			name = strings.TrimSuffix(name, "/SKILL.md")
			s, _ := skills.Get(name)
			if r.Name != s.Name || r.Description != s.Description || r.Size != int64(len(s.Raw)) {
				t.Errorf("%s: name %q, description %q, size %d; want the frontmatter's and %d bytes", r.URI, r.Name, r.Description, r.Size, len(s.Raw))
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, resourceURIs) {
		t.Errorf("resources = %v, want exactly %v", got, resourceURIs)
	}
}

// TestSkillResourcesMatchEmbeddedFiles covers AC4.2.
func TestSkillResourcesMatchEmbeddedFiles(t *testing.T) {
	cs, _ := connect(t)
	for _, name := range skillNames {
		s, _ := skills.Get(name)
		text := readResource(t, cs, mcpserver.SkillURI(name))
		if text != string(s.Raw) {
			t.Errorf("%s: resource text differs from the embedded SKILL.md", name)
		}
		if !strings.HasPrefix(text, "---\nname: "+name+"\ndescription: "+s.Description+"\n---\n") {
			t.Errorf("%s: resource does not start with its name and description frontmatter", name)
		}
	}
}

// TestContextKeysResource covers AC4.3.
func TestContextKeysResource(t *testing.T) {
	cs, _ := connect(t)
	text := readResource(t, cs, mcpserver.ContextKeysURI)
	if text != string(skills.ContextKeys()) {
		t.Error("the context-keys resource differs from the embedded reference")
	}
	for _, key := range []string{"`repo_name`", "`github.pr_url`"} {
		if !strings.Contains(text, key) {
			t.Errorf("the context-keys reference does not list %s", key)
		}
	}
}

// TestSkillResourcesAreStatic covers AC4.4: reads in separate requests, from
// separate sessions, return the same bytes, whatever the prompts were asked
// to render in between.
func TestSkillResourcesAreStatic(t *testing.T) {
	a, _ := connect(t)
	b, _ := connect(t)
	for _, name := range skillNames {
		uri := mcpserver.SkillURI(name)
		first := readResource(t, a, uri)
		getPrompt(t, a, name, map[string]string{"repo_name": "other/repo", "task": "something else"})
		if second := readResource(t, a, uri); second != first {
			t.Errorf("%s: a second read returned different bytes", uri)
		}
		if third := readResource(t, b, uri); third != first {
			t.Errorf("%s: a read from another session returned different bytes", uri)
		}
		if strings.Contains(first, "other/repo") {
			t.Errorf("%s: a prompt argument reached the resource", uri)
		}
	}
}

// TestResourceReadUnknownURI covers AC4.5.
func TestResourceReadUnknownURI(t *testing.T) {
	cs, _ := connect(t)
	for _, uri := range []string{"skill://nope/SKILL.md", "papercuts://reference/nope", "skill://papercuts-check/other.md"} {
		_, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
		var we *jsonrpc.Error
		// go-sdk v1.9.0 sends resource-not-found as -32602 (SEP-2164).
		if !errors.As(err, &we) || we.Code != jsonrpc.CodeInvalidParams || we.Message != "Resource not found" {
			t.Errorf("resources/read %s: err = %v, want resource not found", uri, err)
		}
	}
	if readResource(t, cs, mcpserver.ContextKeysURI) == "" {
		t.Error("the server stopped serving resources after the error")
	}
}

// TestNoResourceTemplates covers AC4.6.
func TestNoResourceTemplates(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListResourceTemplates(context.Background(), nil)
	if err != nil {
		t.Fatalf("resources/templates/list: %v", err)
	}
	if len(res.ResourceTemplates) != 0 {
		t.Errorf("resource templates = %v, want none", res.ResourceTemplates)
	}
	caps := cs.InitializeResult().Capabilities
	if caps == nil || caps.Resources == nil || caps.Prompts == nil {
		t.Fatalf("capabilities = %+v, want prompts and resources", caps)
	}
	if caps.Resources.Subscribe || caps.Resources.ListChanged || caps.Prompts.ListChanged {
		t.Errorf("resources %+v, prompts %+v; want no subscriptions and no list-changed notifications", caps.Resources, caps.Prompts)
	}
}

// skillsExtension is the Skills extension's capability key (SEP-2640).
const skillsExtension = "io.modelcontextprotocol/skills"

// rawServer serves the papercuts server on httptest for raw JSON-RPC posts.
func rawServer(t *testing.T) string {
	t.Helper()
	h, err := httpserver.NewHandler(httpserver.Options{
		MCP:        mcpserver.New("test", mcpserver.Options{}),
		Logger:     slog.New(slog.DiscardHandler),
		Ping:       func(context.Context) error { return nil },
		Migrations: func(context.Context) (migrations.State, error) { return migrations.State{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts.URL + "/mcp"
}

// postRaw posts one JSON-RPC message, with protocolVersion as the
// MCP-Protocol-Version header when it is set, and returns the status,
// content type, and body.
func postRaw(t *testing.T, endpoint, protocolVersion, body string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

// TestSkillsExtensionAbsent covers AC5.7 (Outcome C, § 8.4).
func TestSkillsExtensionAbsent(t *testing.T) {
	// server/discover, the path a go-sdk v1.9.0 client takes.
	cs, _ := connect(t)
	res := cs.InitializeResult()
	if res.ProtocolVersion < "2026-07-28" {
		t.Fatalf("protocol %q, want the server/discover path", res.ProtocolVersion)
	}
	if _, ok := res.Capabilities.Extensions[skillsExtension]; ok {
		t.Errorf("server/discover advertises %s", skillsExtension)
	}

	endpoint := rawServer(t)
	// initialize on an earlier revision.
	status, _, body := postRaw(t, endpoint, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"legacy","version":"1"}}}`)
	if status != http.StatusOK {
		t.Fatalf("initialize: status %d, body %s", status, body)
	}
	var init struct {
		Result struct {
			ProtocolVersion string         `json:"protocolVersion"`
			Capabilities    map[string]any `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(sseData(body)), &init); err != nil {
		t.Fatalf("initialize result %s: %v", body, err)
	}
	if init.Result.ProtocolVersion != "2025-11-25" || init.Result.Capabilities == nil {
		t.Fatalf("initialize result = %+v, want 2025-11-25 with capabilities", init.Result)
	}
	if _, ok := init.Result.Capabilities["extensions"]; ok {
		t.Errorf("initialize advertises extensions: %v", init.Result.Capabilities)
	}
	for _, c := range []string{"prompts", "resources", "tools"} {
		if _, ok := init.Result.Capabilities[c]; !ok {
			t.Errorf("initialize does not advertise %s", c)
		}
	}

	// skills/list on 2026-07-28: method not found, HTTP 404.
	status, _, body = postRaw(t, endpoint, "2026-07-28",
		`{"jsonrpc":"2.0","id":2,"method":"skills/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	var rpc struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(sseData(body)), &rpc); err != nil {
		t.Fatalf("skills/list on 2026-07-28: body %s: %v", body, err)
	}
	if status != http.StatusNotFound || rpc.Error == nil || rpc.Error.Code != jsonrpc.CodeMethodNotFound {
		t.Errorf("skills/list on 2026-07-28: status %d, body %s; want 404 with error %d", status, body, jsonrpc.CodeMethodNotFound)
	}

	// skills/list on 2025-11-25: go-sdk v1.9.0 refuses it with HTTP 400 and
	// a plain-text body, as #24 observed.
	status, contentType, body := postRaw(t, endpoint, "2025-11-25", `{"jsonrpc":"2.0","id":3,"method":"skills/list","params":{}}`)
	if status != http.StatusBadRequest || !strings.HasPrefix(contentType, "text/plain") || !strings.Contains(body, "skills/list") {
		t.Errorf("skills/list on 2025-11-25: status %d, content type %q, body %q; want 400 with a plain-text body", status, contentType, body)
	}
}

// sseData returns the data of a one-event text/event-stream body, or the
// body itself when it is plain JSON.
func sseData(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			return data
		}
	}
	return body
}

// TestPromptAndSkillResourceShareContent covers AC6.1.
func TestPromptAndSkillResourceShareContent(t *testing.T) {
	cs, _ := connect(t)
	for _, name := range skillNames {
		resource := readResource(t, cs, mcpserver.SkillURI(name))
		if prompt := getPrompt(t, cs, name, nil); prompt != stripFrontmatter(t, resource) {
			t.Errorf("%s: the prompt differs from the resource without its frontmatter", name)
		}
	}
}

// TestSkillLimitsMatchSearch checks that the limits the skills and prompt
// preambles state are the ones papercuts_search enforces.
func TestSkillLimitsMatchSearch(t *testing.T) {
	if skills.MaxQueryLen != papercuts.MaxSearchQueryLen {
		t.Errorf("skills.MaxQueryLen = %d, papercuts_search allows %d", skills.MaxQueryLen, papercuts.MaxSearchQueryLen)
	}
	if skills.MaxLimit != papercuts.MaxSearchLimit {
		t.Errorf("skills.MaxLimit = %d, papercuts_search allows %d", skills.MaxLimit, papercuts.MaxSearchLimit)
	}
}

// TestSkillNameSetsAgree covers AC6.2.
func TestSkillNameSetsAgree(t *testing.T) {
	cs, _ := connect(t)
	prompts, err := cs.ListPrompts(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var fromPrompts []string
	for _, p := range prompts.Prompts {
		fromPrompts = append(fromPrompts, p.Name)
	}
	resources, err := cs.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var fromResources []string
	for _, r := range resources.Resources {
		if rest, ok := strings.CutPrefix(r.URI, "skill://"); ok {
			name, file, _ := strings.Cut(rest, "/")
			if file != "SKILL.md" || name != r.Name {
				t.Errorf("skill resource %s: name %q; want skill://<name>/SKILL.md named <name>", r.URI, r.Name)
			}
			fromResources = append(fromResources, name)
		}
	}
	slices.Sort(fromPrompts)
	slices.Sort(fromResources)
	if !slices.Equal(fromPrompts, skillNames) || !slices.Equal(fromResources, skillNames) {
		t.Errorf("prompts %v, skill resources %v; want both %v", fromPrompts, fromResources, skillNames)
	}
}

// toolMention matches anything that looks like a tool name.
var toolMention = regexp.MustCompile(`\bpapercuts_[A-Za-z0-9_]*`)

// TestSkillsReferenceOnlyRegisteredTools covers AC1.3: every tool name in the
// skills, their prompt preambles, and the context-keys reference is a
// registered tool, and no skill shares a tool's name.
func TestSkillsReferenceOnlyRegisteredTools(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	if len(tools) != 6 {
		t.Fatalf("%d tools registered, want 6", len(tools))
	}
	texts := map[string]string{"context-keys": string(skills.ContextKeys())}
	for _, s := range skills.All() {
		if _, ok := tools[s.Name]; ok {
			t.Errorf("skill %s shares a tool's name", s.Name)
		}
		texts[s.Name] = string(s.Raw)
		full := map[string]string{"repo_name": repo, "task": "t", "limit": "5"}
		rendered, err := skills.Render(s.Name, full)
		if err != nil {
			t.Fatal(err)
		}
		texts[s.Name+" prompt"] = rendered
	}
	for where, text := range texts {
		for _, m := range toolMention.FindAllString(text, -1) {
			if _, ok := tools[m]; !ok {
				t.Errorf("%s mentions %q, which is not a registered tool", where, m)
			}
		}
	}
	// The overview maps every tool.
	for name := range tools {
		if !strings.Contains(texts["papercuts-overview"], "`"+name+"`") {
			t.Errorf("papercuts-overview does not map %s", name)
		}
	}
}
