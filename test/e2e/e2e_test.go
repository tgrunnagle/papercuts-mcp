//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/skills"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// tier is this package's tier: the embeddings-off one task test:e2e deploys.
var tier = harness.Default

func TestReadyz(t *testing.T) {
	if got := tier.Status(t, http.MethodGet, "/readyz", nil); got != http.StatusOK {
		t.Errorf("GET /readyz status = %d, want 200", got)
	}
}

func TestMCPHandshake(t *testing.T) {
	c := tier.Connect(t)
	res := c.Session.InitializeResult()
	if res == nil || res.ServerInfo == nil {
		t.Fatalf("handshake result = %+v, want server info", res)
	}
	if res.ServerInfo.Name != mcpserver.Name {
		t.Errorf("server name = %q, want %q", res.ServerInfo.Name, mcpserver.Name)
	}
	ctx, cancel := harness.Context()
	defer cancel()
	if _, err := c.Session.ListTools(ctx, nil); err != nil {
		t.Errorf("tools/list: %v", err)
	}
}

// annotations are the § 8.3 annotations of one tool.
type annotations struct {
	readOnly, destructive, idempotent bool
}

// wantTools are the six tools of docs/design/mvp.md § 8.3 with their
// annotations. Every tool also sets openWorldHint false.
var wantTools = map[string]annotations{
	mcpserver.SearchToolName:           {readOnly: true, idempotent: true},
	mcpserver.GetToolName:              {readOnly: true, idempotent: true},
	mcpserver.ReportToolName:           {},
	mcpserver.RecordOccurrenceToolName: {},
	mcpserver.AddAddendumToolName:      {},
	mcpserver.UpdateToolName:           {destructive: true, idempotent: true},
}

// TestProtocolSurface checks what the deployed server lists and how its HTTP
// endpoints answer, one subtest each: the handshake's instructions, the six
// tools with their annotations, the skill prompts and resources, origin
// validation, the POST-only /mcp, /healthz, and the isError of a get of a
// missing id.
func TestProtocolSurface(t *testing.T) {
	c := tier.Connect(t)

	t.Run("instructions", func(t *testing.T) {
		res := c.Session.InitializeResult()
		if res == nil {
			t.Fatal("no handshake result")
		}
		if res.Instructions != mcpserver.Instructions {
			t.Errorf("handshake instructions = %q, want the server's instructions", res.Instructions)
		}
	})

	t.Run("tools", func(t *testing.T) {
		ctx, cancel := harness.Context()
		defer cancel()
		tools, err := c.Session.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("tools/list: %v", err)
		}
		var toolNames []string
		for _, tool := range tools.Tools {
			toolNames = append(toolNames, tool.Name)
			want, ok := wantTools[tool.Name]
			if !ok {
				continue
			}
			a := tool.Annotations
			if a == nil {
				t.Errorf("%s has no annotations", tool.Name)
				continue
			}
			if !annotationsMatch(a, want) {
				t.Errorf("%s annotations: readOnlyHint %v, destructiveHint %v, idempotentHint %v, openWorldHint %v; "+
					"want %v, %v, %v, false", tool.Name, a.ReadOnlyHint, ptrString(a.DestructiveHint), a.IdempotentHint,
					ptrString(a.OpenWorldHint), want.readOnly, want.destructive, want.idempotent)
			}
		}
		slices.Sort(toolNames)
		if want := sortedKeys(wantTools); !slices.Equal(toolNames, want) {
			t.Errorf("tools/list = %v, want exactly %v", toolNames, want)
		}
	})

	t.Run("prompts", func(t *testing.T) {
		ctx, cancel := harness.Context()
		defer cancel()
		prompts, err := c.Session.ListPrompts(ctx, nil)
		if err != nil {
			t.Fatalf("prompts/list: %v", err)
		}
		var promptNames []string
		for _, p := range prompts.Prompts {
			promptNames = append(promptNames, p.Name)
		}
		slices.Sort(promptNames)
		if want := slices.Sorted(slices.Values(skills.Names)); !slices.Equal(promptNames, want) {
			t.Errorf("prompts/list = %v, want exactly %v", promptNames, want)
		}
	})

	t.Run("resources", func(t *testing.T) {
		ctx, cancel := harness.Context()
		defer cancel()
		resources, err := c.Session.ListResources(ctx, nil)
		if err != nil {
			t.Fatalf("resources/list: %v", err)
		}
		var uris []string
		for _, r := range resources.Resources {
			uris = append(uris, r.URI)
		}
		slices.Sort(uris)
		wantURIs := []string{mcpserver.ContextKeysURI}
		for _, name := range skills.Names {
			wantURIs = append(wantURIs, mcpserver.SkillURI(name))
		}
		slices.Sort(wantURIs)
		if !slices.Equal(uris, wantURIs) {
			t.Errorf("resources/list = %v, want exactly %v", uris, wantURIs)
		}
	})

	t.Run("http", func(t *testing.T) {
		if got := tier.Status(t, http.MethodPost, "/mcp", http.Header{"Origin": {"http://evil.example"}}); got != http.StatusForbidden {
			t.Errorf("POST /mcp with Origin http://evil.example: status %d, want 403", got)
		}
		if got := tier.Status(t, http.MethodGet, "/mcp", nil); got != http.StatusMethodNotAllowed {
			t.Errorf("GET /mcp: status %d, want 405", got)
		}
		if got := tier.Status(t, http.MethodGet, "/healthz", nil); got != http.StatusOK {
			t.Errorf("GET /healthz: status %d, want 200", got)
		}
	})

	t.Run("missing id", func(t *testing.T) {
		// A Client fails the test it was connected for, so this subtest
		// connects its own.
		c := tier.Connect(t)
		// The largest id a JSON number carries exactly; no instance reaches it.
		const missing int64 = 1<<53 - 1
		msg := c.CallError(mcpserver.GetToolName, map[string]any{"ids": []int64{missing}})
		if !strings.Contains(msg, strconv.FormatInt(missing, 10)) {
			t.Errorf("papercuts_get of a missing id: %q, want a message naming %d", msg, missing)
		}
	})
}

// annotationsMatch reports whether a tool's annotations are want, with
// openWorldHint false. destructiveHint counts only for a tool that is not
// read-only, and an unset one means true, the spec's default.
func annotationsMatch(a *mcp.ToolAnnotations, want annotations) bool {
	destructive := a.DestructiveHint == nil || *a.DestructiveHint
	return a.ReadOnlyHint == want.readOnly &&
		a.IdempotentHint == want.idempotent &&
		(want.readOnly || destructive == want.destructive) &&
		a.OpenWorldHint != nil && !*a.OpenWorldHint
}

// TestDeployedStack checks that the stack task test:e2e deploys runs with
// embeddings off: a seeded papercut is found by its title words, and every
// search, in query mode and in browse mode, reports degraded ["vector"].
func TestDeployedStack(t *testing.T) {
	c := tier.Connect(t)
	repo := harness.RepoName(t)
	seed := c.Seed(map[string]any{
		"title":       "Compose stack starts without the embedder",
		"description": "Seeded by the e2e suite to check that the deployed stack searches without vectors.",
		"context":     map[string]any{"repo_name": repo},
	})
	filter := map[string]any{"repo_name": repo}

	query := c.Call(mcpserver.SearchToolName, map[string]any{"query": "compose embedder", "context_filter": filter})
	checkDegraded(t, "query-mode search", query)
	results := harness.Results(t, query)
	if len(results) != 1 || results[0]["id"] != seed["id"] {
		t.Fatalf("query-mode search results = %v, want only papercut %v", results, seed["id"])
	}
	if match, _ := results[0]["match"].([]any); slices.Contains(match, any("vector")) || !slices.Contains(match, any("fulltext")) {
		t.Errorf("query-mode search match = %v, want fulltext and no vector", results[0]["match"])
	}

	browse := c.Call(mcpserver.SearchToolName, map[string]any{"context_filter": filter})
	checkDegraded(t, "browse-mode search", browse)
	if results := harness.Results(t, browse); len(results) != 1 || results[0]["id"] != seed["id"] {
		t.Errorf("browse-mode search results = %v, want only papercut %v", results, seed["id"])
	}
}

// checkDegraded fails the test unless a search output says the vector list
// is off, as it is on every search when EMBEDDING_ENABLED=false.
func checkDegraded(t *testing.T, what string, out map[string]any) {
	t.Helper()
	if d, _ := out["degraded"].([]any); len(d) != 1 || d[0] != "vector" {
		t.Errorf("%s degraded = %v, want [vector]: task test:e2e deploys with EMBEDDING_ENABLED=false", what, out["degraded"])
	}
}

// TestSkills gets the papercuts-check prompt rendered with a repo_name from
// the deployed server, and reads skill://papercuts-check/SKILL.md back byte
// for byte against the SKILL.md this checkout embeds.
func TestSkills(t *testing.T) {
	c := tier.Connect(t)
	ctx, cancel := harness.Context()
	defer cancel()

	check, ok := skills.Get(skills.Check)
	if !ok {
		t.Fatal("no embedded papercuts-check skill")
	}
	const repo = "tgrunnagle/papercuts-mcp"
	prompt, err := c.Session.GetPrompt(ctx, &mcp.GetPromptParams{Name: skills.Check, Arguments: map[string]string{"repo_name": repo}})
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

	uri := mcpserver.SkillURI(skills.Check)
	res, err := c.Session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("resources/read %s: %v", uri, err)
	}
	if len(res.Contents) != 1 || res.Contents[0].MIMEType != "text/markdown" || res.Contents[0].Text != string(check.Raw) {
		t.Errorf("resources/read %s: want the embedded SKILL.md byte for byte, as text/markdown", uri)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func ptrString(b *bool) string {
	if b == nil {
		return "unset"
	}
	return strconv.FormatBool(*b)
}
