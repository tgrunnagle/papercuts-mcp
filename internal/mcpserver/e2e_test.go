package mcpserver_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/httpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/internal/store/migrations"
)

// connect serves the papercuts server, with no tool dependencies, through
// httpserver's handler on an httptest server and connects a go-sdk client
// with default options over streamable HTTP. originHeaders counts the
// requests that carried an Origin header.
func connect(t *testing.T) (cs *mcp.ClientSession, originHeaders *atomic.Int64) {
	t.Helper()
	return connectWith(t, mcpserver.Options{})
}

// connectWith is connect for a server whose tools call opts.
func connectWith(t *testing.T, opts mcpserver.Options) (cs *mcp.ClientSession, originHeaders *atomic.Int64) {
	t.Helper()
	h, err := httpserver.NewHandler(httpserver.Options{
		MCP:            mcpserver.New("test", opts),
		AllowedOrigins: []string{"http://localhost:*", "http://127.0.0.1:*"},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Ping:           func(context.Context) error { return nil },
		Migrations:     func(context.Context) (migrations.State, error) { return migrations.State{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	originHeaders = new(atomic.Int64)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Origin"]; ok {
			originHeaders.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil)
	cs, err = client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, originHeaders
}

func TestE2EHandshakeDiscover(t *testing.T) {
	cs, originHeaders := connect(t)
	res := cs.InitializeResult()
	if res == nil {
		t.Fatal("no handshake result")
	}
	// A default go-sdk client negotiates 2026-07-28 or later through
	// server/discover and never sends initialize.
	if res.ProtocolVersion < "2026-07-28" {
		t.Errorf("protocol version %q; want 2026-07-28 or later, the server/discover path", res.ProtocolVersion)
	}
	if res.ServerInfo == nil || res.ServerInfo.Name != mcpserver.Name {
		t.Errorf("server info = %+v, want name %q", res.ServerInfo, mcpserver.Name)
	}
	if res.Instructions == "" || res.Instructions != mcpserver.Instructions {
		t.Errorf("instructions = %q, want the § 8.2 text", res.Instructions)
	}
	if n := originHeaders.Load(); n != 0 {
		t.Errorf("%d requests carried an Origin header; the go-sdk client sends none", n)
	}
}

// listTools returns the listed tools by name.
func listTools(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		tools[tool.Name] = tool
	}
	return tools
}

// readTools are the read tools of docs/design/mvp.md § 8.3.
var readTools = []string{mcpserver.SearchToolName, mcpserver.GetToolName}

// TestE2EReadToolsListed covers AC1.1.
func TestE2EReadToolsListed(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range readTools {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tools/list has no %s", name)
			continue
		}
		if tool.Description == "" {
			t.Errorf("%s has no description", name)
		}
		for what, schema := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			m, ok := schema.(map[string]any)
			if !ok || m["type"] != "object" || len(asMap(m["properties"])) == 0 {
				t.Errorf("%s %s schema = %v, want an object schema with properties", name, what, schema)
			}
		}
	}
}

// TestE2EReadToolAnnotations covers AC1.2.
func TestE2EReadToolAnnotations(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range readTools {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("tools/list has no %s", name)
		}
		a := tool.Annotations
		if a == nil {
			t.Errorf("%s has no annotations", name)
			continue
		}
		if !a.ReadOnlyHint || !a.IdempotentHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
			t.Errorf("%s annotations: readOnlyHint %v, idempotentHint %v, openWorldHint %v; want true, true, false",
				name, a.ReadOnlyHint, a.IdempotentHint, a.OpenWorldHint)
		}
	}
}

// TestE2ESearchSchema covers AC1.3.
func TestE2ESearchSchema(t *testing.T) {
	cs, _ := connect(t)
	tool, ok := listTools(t, cs)[mcpserver.SearchToolName]
	if !ok {
		t.Fatalf("tools/list has no %s", mcpserver.SearchToolName)
	}
	schema := asMap(tool.InputSchema)
	props := asMap(schema["properties"])
	want := []string{"query", "state", "type", "resolution", "context_filter", "context_prefer", "severity_min",
		"seen_since", "resolved_since", "sort", "limit", "cursor"}
	var got []string
	for k := range props {
		got = append(got, k)
	}
	slices.Sort(got)
	sorted := slices.Sorted(slices.Values(want))
	if !slices.Equal(got, sorted) {
		t.Errorf("input properties = %v, want %v", got, sorted)
	}
	if req, ok := schema["required"]; ok && len(req.([]any)) > 0 {
		t.Errorf("required = %v, want none", req)
	}
	for prop, values := range map[string][]any{
		"state": {"active", "inactive", "any"},
		"type":  {"friction", "bug"},
		"sort":  {"last_seen", "occurrences", "severity", "created", "resolved"},
	} {
		if got := asMap(props[prop])["enum"]; !reflect.DeepEqual(got, values) {
			t.Errorf("%s enum = %v, want %v", prop, got, values)
		}
	}
	for _, prop := range []string{"seen_since", "resolved_since"} {
		p := asMap(props[prop])
		if p["type"] != "string" || p["format"] != "date-time" {
			t.Errorf("%s = %v, want a string with format date-time", prop, p)
		}
	}
	for _, prop := range []string{"context_filter", "context_prefer"} {
		if typ := asMap(props[prop])["type"]; typ != "object" {
			t.Errorf("%s type = %v, want object", prop, typ)
		}
	}
	if typ := asMap(props["limit"])["type"]; typ != "integer" {
		t.Errorf("limit type = %v, want integer", typ)
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// appendTools are the append-only write tools of docs/design/mvp.md § 8.3.
var appendTools = []string{mcpserver.ReportToolName, mcpserver.RecordOccurrenceToolName, mcpserver.AddAddendumToolName}

// writeTools are every write tool: the append-only ones and the metadata tool.
var writeTools = append(slices.Clone(appendTools), mcpserver.UpdateToolName)

// TestE2EWriteToolsListed covers AC1.1.
func TestE2EWriteToolsListed(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range appendTools {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tools/list has no %s", name)
			continue
		}
		if tool.Description == "" {
			t.Errorf("%s has no description", name)
		}
		for what, schema := range map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			m, ok := schema.(map[string]any)
			if !ok || m["type"] != "object" || len(asMap(m["properties"])) == 0 {
				t.Errorf("%s %s schema = %v, want an object schema with properties", name, what, schema)
			}
		}
	}
}

// TestE2EWriteToolAnnotations covers AC1.2.
func TestE2EWriteToolAnnotations(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range appendTools {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("tools/list has no %s", name)
		}
		a := tool.Annotations
		if a == nil {
			t.Errorf("%s has no annotations", name)
			continue
		}
		if a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.IdempotentHint ||
			a.OpenWorldHint == nil || *a.OpenWorldHint {
			t.Errorf("%s annotations: readOnlyHint %v, destructiveHint %v, idempotentHint %v, openWorldHint %v; "+
				"want false, false, false, false", name, a.ReadOnlyHint, a.DestructiveHint, a.IdempotentHint, a.OpenWorldHint)
		}
	}
}

// resolveSchema resolves a listed schema so an instance can be validated
// against it.
func resolveSchema(t *testing.T, listed any) *jsonschema.Resolved {
	t.Helper()
	b, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("schema %s: %v", b, err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("resolve %s: %v", b, err)
	}
	return r
}

// TestE2EWriteOutputSchemasAdmitCode covers AC1.3.
func TestE2EWriteOutputSchemasAdmitCode(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for _, name := range writeTools {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("tools/list has no %s", name)
		}
		schema := asMap(tool.OutputSchema)
		if req, ok := schema["required"]; ok && len(req.([]any)) > 0 {
			t.Errorf("%s output required = %v, want none", name, req)
		}
		if typ := asMap(asMap(schema["properties"])["code"])["type"]; typ != "string" {
			t.Errorf("%s output code type = %v, want an optional string", name, typ)
		}
		if err := resolveSchema(t, tool.OutputSchema).Validate(map[string]any{"code": "maintenance"}); err != nil {
			t.Errorf("%s: {\"code\": \"maintenance\"} does not validate against the output schema: %v", name, err)
		}
	}
}

// required returns a listed schema's required properties, sorted.
func required(schema map[string]any) []string {
	var out []string
	for _, r := range asSlice(schema["required"]) {
		out = append(out, r.(string))
	}
	slices.Sort(out)
	return out
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// TestE2EWriteToolSchemas covers AC1.4, and #73 AC1.10: root_cause is an
// add_addendum kind and an addendum_kinds value of papercuts_get.
func TestE2EWriteToolSchemas(t *testing.T) {
	cs, _ := connect(t)
	tools := listTools(t, cs)
	for name, want := range map[string][]string{
		mcpserver.ReportToolName:           {"description", "title"},
		mcpserver.RecordOccurrenceToolName: {"id"},
		mcpserver.AddAddendumToolName:      {"body", "id", "kind"},
	} {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("tools/list has no %s", name)
		}
		if got := required(asMap(tool.InputSchema)); !slices.Equal(got, want) {
			t.Errorf("%s required = %v, want %v", name, got, want)
		}
	}
	kind := asMap(asMap(asMap(tools[mcpserver.AddAddendumToolName].InputSchema)["properties"])["kind"])
	if got, want := kind["enum"], []any{"note", "workaround", "root_cause"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%s kind enum = %v, want %v", mcpserver.AddAddendumToolName, got, want)
	}
	kinds := asMap(asMap(asMap(asMap(tools[mcpserver.GetToolName].InputSchema)["properties"])["addendum_kinds"])["items"])
	if enum := asSlice(kinds["enum"]); !slices.Contains(enum, any("root_cause")) {
		t.Errorf("%s addendum_kinds items enum = %v, want it to include root_cause", mcpserver.GetToolName, enum)
	}
	report := asMap(asMap(tools[mcpserver.ReportToolName].InputSchema)["properties"])
	for _, prop := range []string{"title", "description", "workaround", "type", "severity", "context", "confirm_new"} {
		if _, ok := report[prop]; !ok {
			t.Errorf("%s has no %s property", mcpserver.ReportToolName, prop)
		}
	}
	typ := asMap(report["type"])
	if want := []any{"friction", "bug"}; typ["type"] != "string" || !reflect.DeepEqual(typ["enum"], want) {
		t.Errorf("%s type = %v, want a string with enum %v", mcpserver.ReportToolName, typ, want)
	}
}

// TestE2EUpdateToolAnnotations covers AC6.1.
func TestE2EUpdateToolAnnotations(t *testing.T) {
	cs, _ := connect(t)
	tool, ok := listTools(t, cs)[mcpserver.UpdateToolName]
	if !ok {
		t.Fatalf("tools/list has no %s", mcpserver.UpdateToolName)
	}
	a := tool.Annotations
	if a == nil {
		t.Fatalf("%s has no annotations", mcpserver.UpdateToolName)
	}
	if a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint || !a.IdempotentHint ||
		a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Errorf("annotations: readOnlyHint %v, destructiveHint %v, idempotentHint %v, openWorldHint %v; "+
			"want false, true, true, false", a.ReadOnlyHint, a.DestructiveHint, a.IdempotentHint, a.OpenWorldHint)
	}
}

// updateFields are papercuts_update's optional fields.
var updateFields = []string{"type", "severity", "active", "resolution", "resolution_note", "duplicate_of", "context_patch"}

// TestE2EUpdateSchema covers AC6.2.
func TestE2EUpdateSchema(t *testing.T) {
	cs, _ := connect(t)
	tool, ok := listTools(t, cs)[mcpserver.UpdateToolName]
	if !ok {
		t.Fatalf("tools/list has no %s", mcpserver.UpdateToolName)
	}
	schema := asMap(tool.InputSchema)
	if got := required(schema); !slices.Equal(got, []string{"id"}) {
		t.Errorf("required = %v, want [id]", got)
	}
	props := asMap(schema["properties"])
	var got []string
	for k := range props {
		got = append(got, k)
	}
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(append([]string{"id"}, updateFields...))); !slices.Equal(got, want) {
		t.Errorf("properties = %v, want %v", got, want)
	}
	for prop, want := range map[string]any{
		"id": "integer", "type": "string", "severity": "string", "active": "boolean", "resolution": "string",
		"resolution_note": "string", "duplicate_of": "integer", "context_patch": "object",
	} {
		if typ := asMap(props[prop])["type"]; typ != want {
			t.Errorf("%s type = %v, want %v", prop, typ, want)
		}
	}
	for prop, values := range map[string][]any{
		"type":       {"friction", "bug"},
		"severity":   {"low", "medium", "high"},
		"resolution": {"fixed", "obsolete", "duplicate", "wont_fix", "invalid"},
	} {
		if got := asMap(props[prop])["enum"]; !reflect.DeepEqual(got, values) {
			t.Errorf("%s enum = %v, want %v", prop, got, values)
		}
	}
}

// TestE2ESixTools covers AC6.3.
func TestE2ESixTools(t *testing.T) {
	cs, _ := connect(t)
	var got []string
	for name := range listTools(t, cs) {
		if !strings.HasPrefix(name, "papercuts_") {
			t.Errorf("tool %s is not prefixed papercuts_", name)
		}
		got = append(got, name)
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(append(slices.Clone(readTools), writeTools...)))
	if !slices.Equal(got, want) {
		t.Errorf("tools = %v, want exactly %v", got, want)
	}
}
