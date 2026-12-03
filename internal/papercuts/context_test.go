package papercuts

import (
	"encoding/json"
	"strings"
	"testing"
)

// decode parses JSON the way a handler would, keeping numbers exact.
func decode(t *testing.T, s string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return v
}

// wantContextError checks that v fails rule at path and returns the message.
func wantContextError(t *testing.T, v any, rule Rule, path string) string {
	t.Helper()
	err := ValidateContext(v)
	if err == nil {
		t.Fatalf("context %v accepted; want %s at %q", v, rule, path)
	}
	ve := asValidationError(t, err)
	if ve.Field != "context" || ve.Rule != rule || ve.Path != path {
		t.Fatalf("context %v: got field %q rule %q path %q; want rule %s path %q (%v)",
			v, ve.Field, ve.Rule, ve.Path, rule, path, err)
	}
	return err.Error()
}

func TestContextMustBeObject(t *testing.T) {
	if err := ValidateContext(map[string]any(nil)); err != nil {
		t.Errorf("omitted context: %v", err)
	}
	if err := ValidateContext(decode(t, `{}`)); err != nil {
		t.Errorf("{}: %v", err)
	}
	for _, s := range []string{`[]`, `"x"`, `1`, `true`, `null`} {
		wantContextError(t, decode(t, s), RuleObject, "")
	}
}

func TestContextKeyPattern(t *testing.T) {
	good := `{"a":1,"A-z_09":1,"` + strings.Repeat("k", 64) + `":{"nested_key-2":"v"}}`
	if err := ValidateContext(decode(t, good)); err != nil {
		t.Errorf("valid keys: %v", err)
	}
	for _, key := range []string{"a.b", "a b", "café", "", strings.Repeat("k", 65)} {
		wantContextError(t, map[string]any{key: 1}, RuleKeyPattern, key)
		nested := map[string]any{"github": map[string]any{"x": map[string]any{key: "v"}}}
		wantContextError(t, nested, RuleKeyPattern, "github.x."+key)
	}
}

func TestContextValueTypes(t *testing.T) {
	good := `{"s":"x","n":1.5,"b":false,"arr":["a",1,true],"empty":[],"obj":{"k":"v"}}`
	if err := ValidateContext(decode(t, good)); err != nil {
		t.Errorf("valid values: %v", err)
	}
	cases := []struct{ json, path string }{
		{`{"k":null}`, "k"},
		{`{"k":[{"a":1}]}`, "k[0]"},
		{`{"k":["a",["b"]]}`, "k[1]"},
		{`{"k":[null]}`, "k[0]"},
		{`{"o":{"k":null}}`, "o.k"},
	}
	for _, c := range cases {
		wantContextError(t, decode(t, c.json), RuleValueType, c.path)
	}
}

func nest(depth int) map[string]any {
	m := map[string]any{"leaf": 1}
	for i := 1; i < depth; i++ {
		m = map[string]any{"n": m}
	}
	return m
}

func TestContextDepth(t *testing.T) {
	if err := ValidateContext(decode(t, `{"a":{"b":{"c":{"d":{"e":1}}}}}`)); err != nil {
		t.Errorf("five objects deep: %v", err)
	}
	if err := ValidateContext(nest(5)); err != nil {
		t.Errorf("nest(5): %v", err)
	}
	msg := wantContextError(t, decode(t, `{"a":{"b":{"c":{"d":{"e":{"f":1}}}}}}`), RuleDepth, "a.b.c.d.e")
	if !strings.Contains(msg, "5") {
		t.Errorf("depth message %q does not name the limit of 5", msg)
	}
	// Arrays do not add depth.
	if err := ValidateContext(map[string]any{"a": []any{"x"}}); err != nil {
		t.Errorf("array: %v", err)
	}
}

// sized returns a context whose compact serialization is exactly n bytes.
func sized(t *testing.T, n int) map[string]any {
	t.Helper()
	const overhead = len(`{"k":""}`)
	m := map[string]any{"k": strings.Repeat("x", n-overhead)}
	b, _ := json.Marshal(m)
	if len(b) != n {
		t.Fatalf("setup: %d bytes, want %d", len(b), n)
	}
	return m
}

func TestContextSize(t *testing.T) {
	if err := ValidateContext(sized(t, 16384)); err != nil {
		t.Errorf("16384 bytes: %v", err)
	}
	msg := wantContextError(t, sized(t, 16385), RuleSize, "")
	if !strings.Contains(msg, "16 KB") || !strings.Contains(msg, "16384") {
		t.Errorf("size message %q does not name the 16 KB limit", msg)
	}
	// The size is of the compact form, without HTML escaping: "<" is one byte.
	m := map[string]any{"k": strings.Repeat("<", 16384-len(`{"k":""}`))}
	if err := ValidateContext(m); err != nil {
		t.Errorf("16384 bytes of '<': %v", err)
	}
	// The limit is in bytes, not characters: "é" is two bytes, and a newline
	// is two (\n) once serialized. Both values have fewer than 16384
	// characters.
	room := 16384 - len(`{"k":""}`)
	for _, unit := range []string{"é", "\n"} {
		at := map[string]any{"k": strings.Repeat(unit, room/2)}
		if err := ValidateContext(at); err != nil {
			t.Errorf("16384 bytes of %q: %v", unit, err)
		}
		wantContextError(t, map[string]any{"k": strings.Repeat(unit, room/2) + "x"}, RuleSize, "")
	}
}

func TestContextWellKnownKeysValid(t *testing.T) {
	// The examples in docs/design/mvp.md § 4.3, merged into one context.
	ctx := `{
		"repo_name": "tgrunnagle/papercuts-mcp",
		"branch": "main",
		"paths": ["Makefile", "internal/store"],
		"skills": ["dev:review-pr"],
		"tools": ["go test", "docker compose"],
		"mcp_servers": ["github"],
		"agent": {"name": "claude-code", "model": "claude-opus-5-5"},
		"os": "darwin",
		"github": {"issue_url": "https://github.com/o/r/issues/1", "pr_url": "https://github.com/o/r/pull/2"},
		"session_id": "7f3c0e2a",
		"evidence": {"cmd": "go test ./...", "exit_code": 1, "error_excerpt": "panic: boom"},
		"fix": {"kind": "test"}
	}`
	if err := ValidateContext(decode(t, ctx)); err != nil {
		t.Errorf("well-known keys: %v", err)
	}
}

func TestContextRejectsNUL(t *testing.T) {
	cases := []struct {
		v    map[string]any
		path string
	}{
		{map[string]any{"evidence": map[string]any{"error_excerpt": "a\x00b"}}, "evidence.error_excerpt"},
		{map[string]any{"tools": []any{"ok", "a\x00b"}}, "tools[1]"},
		{map[string]any{"github": map[string]any{"a\x00b": "v"}}, "github.a\x00b"},
	}
	for _, c := range cases {
		msg := wantContextError(t, c.v, RuleNUL, c.path)
		if !strings.Contains(msg, "NUL") || strings.IndexByte(msg, 0) >= 0 {
			t.Errorf("message %q must name NUL and not contain a raw NUL", msg)
		}
	}
}

func TestContextErrorNamesPath(t *testing.T) {
	msg := wantContextError(t, decode(t, `{"github":{"pr-url!":"x"}}`), RuleKeyPattern, "github.pr-url!")
	if !strings.Contains(msg, "github.pr-url!") || !strings.Contains(msg, ContextKeyPattern) {
		t.Errorf("message %q does not name the path and rule", msg)
	}
	msg = wantContextError(t, decode(t, `{"evidence":{"cmd":null}}`), RuleValueType, "evidence.cmd")
	if !strings.Contains(msg, "evidence.cmd") {
		t.Errorf("message %q does not name the path", msg)
	}
	// Rules run in order over the whole value: a bad key anywhere is reported
	// before a bad value type anywhere.
	wantContextError(t, decode(t, `{"a":null,"z":{"bad key":1}}`), RuleKeyPattern, "z.bad key")
	// Value types come before depth, and depth before size.
	wantContextError(t, decode(t, `{"a":{"b":{"c":{"d":{"e":{"f":null}}}}}}`), RuleValueType, "a.b.c.d.e.f")
	big := strings.Repeat("x", 16384)
	wantContextError(t, map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{
		"d": map[string]any{"e": map[string]any{"f": big}}}}}}, RuleDepth, "a.b.c.d.e")
}
