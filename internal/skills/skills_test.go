package skills

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"
	tmplparse "text/template/parse"
)

// TestEmbeddedSkillsFrontmatter covers AC1.1.
func TestEmbeddedSkillsFrontmatter(t *testing.T) {
	paths, err := fs.Glob(files, "*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, p := range paths {
		dirs = append(dirs, path.Dir(p))
	}
	slices.Sort(dirs)
	want := []string{"papercuts-check", "papercuts-filing", "papercuts-fix", "papercuts-overview"}
	if !slices.Equal(dirs, want) {
		t.Fatalf("embedded skills = %v, want exactly %v", dirs, want)
	}
	all := All()
	if len(all) != len(want) {
		t.Fatalf("All() returned %d skills, want %d", len(all), len(want))
	}
	for i, s := range all {
		if s.Name != Names[i] {
			t.Errorf("All()[%d].Name = %q, want %q", i, s.Name, Names[i])
		}
		raw, err := files.ReadFile(s.Name + "/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		// Parse again from the embedded bytes, so the check does not depend
		// on what All() kept.
		p, err := parse(s.Name, raw)
		if err != nil {
			t.Errorf("%s: %v", s.Name, err)
			continue
		}
		if p.Name == "" || p.Name != s.Name || p.Description == "" {
			t.Errorf("%s: frontmatter name %q, description %q; want the directory name and a description", s.Name, p.Name, p.Description)
		}
		if p.Description != s.Description || string(s.Raw) != string(raw) || p.Body != s.Body {
			t.Errorf("%s: All() differs from the embedded file", s.Name)
		}
		if strings.HasPrefix(s.Body, "\n") || !strings.HasPrefix(s.Body, "# ") {
			t.Errorf("%s: body starts %q, want its # heading right after the frontmatter", s.Name, s.Body[:min(len(s.Body), 20)])
		}
	}
}

func TestParseRejectsMalformedFrontmatter(t *testing.T) {
	for name, raw := range map[string]string{
		"no frontmatter":     "# Title\n",
		"unclosed":           "---\nname: x\ndescription: d\n# Title\n",
		"missing name":       "---\ndescription: d\n---\n\n# Title\n",
		"empty description":  "---\nname: x\ndescription: \n---\n\n# Title\n",
		"extra key":          "---\nname: x\ndescription: d\nlicense: MIT\n---\n\n# Title\n",
		"repeated key":       "---\nname: x\nname: x\ndescription: d\n---\n\n# Title\n",
		"wrong name":         "---\nname: y\ndescription: d\n---\n\n# Title\n",
		"colon in value":     "---\nname: x\ndescription: Use it: always\n---\n\n# Title\n",
		"quoted value":       "---\nname: x\ndescription: \"d\"\n---\n\n# Title\n",
		"comment in value":   "---\nname: x\ndescription: d #c\n---\n\n# Title\n",
		"trailing colon":     "---\nname: x\ndescription: d:\n---\n\n# Title\n",
		"multi-line value":   "---\nname: x\ndescription: >\n  d\n---\n\n# Title\n",
		"indicator at start": "---\nname: x\ndescription: - d\n---\n\n# Title\n",
		"trailing space":     "---\nname: x\ndescription: d \n---\n\n# Title\n",
	} {
		if _, err := parse("x", []byte(raw)); err == nil {
			t.Errorf("%s: parse accepted %q", name, raw)
		}
	}
	s, err := parse("x", []byte("---\nname: x\ndescription: A d, with (parens).\n---\n\n# Title\n\nText.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "x" || s.Description != "A d, with (parens)." || s.Body != "# Title\n\nText.\n" {
		t.Errorf("parse = %+v", s)
	}
}

// TestSkillFilesHaveNoTemplateActions covers AC1.2.
func TestSkillFilesHaveNoTemplateActions(t *testing.T) {
	docs := map[string][]byte{"the context-keys reference": ContextKeys()}
	for _, s := range All() {
		docs[s.Name+"/SKILL.md"] = s.Raw
	}
	for name, raw := range docs {
		// Parsed as a template, the file must be one text node: an action,
		// or a stray delimiter that fails the parse, means it holds template
		// syntax.
		tmpl, err := template.New(name).Parse(string(raw))
		if err != nil {
			t.Errorf("%s does not parse as plain template text: %v", name, err)
			continue
		}
		nodes := tmpl.Root.Nodes
		if len(nodes) != 1 || nodes[0].Type() != tmplparse.NodeText || strings.Contains(string(raw), "{{") {
			t.Errorf("%s contains a template action", name)
		}
	}
}

// wellKnownKeys are the § 4.3 well-known context keys: the ones AC1.4 lists,
// related (#71), and versions and commit (#72).
var wellKnownKeys = []string{
	"repo_name", "branch", "paths", "skills", "tools", "mcp_servers", "agent", "os",
	"github.issue_url", "github.pr_url", "session_id", "evidence", "fix.kind", "related",
	"versions", "commit",
}

// tableKeys returns the keys in the first column of the markdown table that
// follows marker in doc: the backquoted text of each row's first cell.
func tableKeys(t *testing.T, doc, marker string) []string {
	t.Helper()
	_, sec, ok := strings.Cut(doc, marker)
	if !ok {
		t.Fatalf("no %q", marker)
	}
	row := regexp.MustCompile("^\\| `([^`]+)` \\|")
	var keys []string
	inTable := false
	for _, line := range strings.Split(sec, "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasPrefix(line, "|") {
			if inTable {
				break
			}
			continue
		}
		inTable = true
		if m := row.FindStringSubmatch(line); m != nil {
			keys = append(keys, m[1])
		}
	}
	return keys
}

// TestContextKeysReferenceListsWellKnownKeys covers AC1.4: the reference's
// table lists exactly the AC1.4 keys, which are exactly the keys of the
// docs/design/mvp.md § 4.3 table, so the reference follows the design.
func TestContextKeysReferenceListsWellKnownKeys(t *testing.T) {
	want := slices.Sorted(slices.Values(wellKnownKeys))
	got := slices.Sorted(slices.Values(tableKeys(t, string(ContextKeys()), "## Well-known keys")))
	if !slices.Equal(got, want) {
		t.Errorf("reference keys = %v, want %v", got, want)
	}
	doc, err := os.ReadFile("../../docs/design/mvp.md")
	if err != nil {
		t.Fatal(err)
	}
	design := slices.Sorted(slices.Values(tableKeys(t, string(doc), "**Well-known keys.**")))
	if !slices.Equal(design, want) {
		t.Errorf("docs/design/mvp.md § 4.3 keys = %v, want %v", design, want)
	}
}

// TestSkillsStateNoSecretsRule covers the secrets sentence of AC2.1, and
// holds the filing skill to the same rule.
func TestSkillsStateNoSecretsRule(t *testing.T) {
	overview, _ := Get(Overview)
	for _, want := range []string{"## Never include secrets", "No secrets, tokens,", "any field", "any search query"} {
		if !strings.Contains(overview.Body, want) {
			t.Errorf("%s does not say %q", Overview, want)
		}
	}
	filing, _ := Get(Filing)
	if !strings.Contains(filing.Body, "No secrets, tokens, or credentials in any field or context value") {
		t.Errorf("%s does not state the no-secrets rule", Filing)
	}
}

func TestSkillArguments(t *testing.T) {
	want := map[string][]string{
		Overview: nil,
		Check:    {ArgRepoName, ArgTask},
		Filing:   {ArgRepoName},
		Fix:      {ArgRepoName, ArgLimit},
	}
	for _, s := range All() {
		var got []string
		for _, a := range s.Arguments {
			got = append(got, a.Name)
			if a.Description == "" {
				t.Errorf("%s argument %s has no description", s.Name, a.Name)
			}
		}
		if !slices.Equal(got, want[s.Name]) {
			t.Errorf("%s arguments = %v, want %v", s.Name, got, want[s.Name])
		}
	}
}

func TestAllAndGetReturnCopies(t *testing.T) {
	want, _ := Get(Check)
	want = clone(want) // independent of Get, so the check holds even if Get stops copying
	mutate := func(s Skill) {
		s.Raw[0] = 'X'
		s.Arguments[0].Name = "changed"
	}
	for _, s := range All() {
		if s.Name == Check {
			mutate(s)
		}
	}
	got, _ := Get(Check)
	mutate(got)
	if fresh, _ := Get(Check); !slices.Equal(fresh.Raw, want.Raw) || !slices.Equal(fresh.Arguments, want.Arguments) {
		t.Error("changing the Raw or Arguments that All or Get returned changed the stored skill")
	}
}

func TestRenderWithoutArgumentsIsBody(t *testing.T) {
	for _, s := range All() {
		for _, args := range []map[string]string{nil, {}, {ArgRepoName: "", ArgTask: " \t", ArgLimit: "\n"}, {"unknown": "x"}} {
			got, err := Render(s.Name, args)
			if err != nil {
				t.Fatalf("%s %v: %v", s.Name, args, err)
			}
			if got != s.Body {
				t.Errorf("%s %v: rendered text differs from the body", s.Name, args)
			}
		}
	}
	if _, err := Render("papercuts-nope", nil); err == nil {
		t.Error("Render of an unknown skill returned no error")
	}
}

func TestRenderIgnoresUndeclaredArguments(t *testing.T) {
	// limit belongs to papercuts-fix; papercuts-check ignores it, even invalid.
	got, err := Render(Check, map[string]string{ArgLimit: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := Get(Check); got != s.Body {
		t.Error("an undeclared argument produced a preamble")
	}
}

// TestRenderCheckQueryLength pins the papercuts-check preamble's hint that a
// task query must stay under MaxQueryLen, since a longer one is rejected.
func TestRenderCheckQueryLength(t *testing.T) {
	task := strings.Repeat("a", MaxQueryLen+1)
	got, err := Render(Check, map[string]string{ArgTask: task})
	if err != nil {
		t.Fatal(err)
	}
	preamble, _, _ := strings.Cut(got, "\n\n---\n\n")
	if want := "`query` must stay under 1000 characters"; !strings.Contains(preamble, want) {
		t.Errorf("preamble does not say %q:\n%s", want, preamble)
	}
	s, _ := Get(Check)
	if !strings.Contains(s.Body, "under 1000 characters") {
		t.Error("papercuts-check body does not bound the query length")
	}
	for _, a := range s.Arguments {
		if a.Name == ArgTask && !strings.Contains(a.Description, "under 1000 characters") {
			t.Errorf("task argument description %q does not bound the query length", a.Description)
		}
	}
}

func TestRenderFixLimit(t *testing.T) {
	for v, want := range map[string]string{"": `"limit": 10}`, "1": `"limit": 1}`, " 50 ": `"limit": 50}`, "7": `"limit": 7}`} {
		got, err := Render(Fix, map[string]string{ArgRepoName: "o/r", ArgLimit: v})
		if err != nil {
			t.Fatalf("limit %q: %v", v, err)
		}
		preamble, _, _ := strings.Cut(got, "\n\n---\n\n")
		if n := strings.Count(preamble, want); n != 3 {
			t.Errorf("limit %q: %d browse calls with %s, want 3", v, n, want)
		}
	}
	for _, v := range []string{"abc", "0", "51", "-1", "1.5", "10x"} {
		_, err := Render(Fix, map[string]string{ArgLimit: v})
		var ae *ArgumentError
		if !errors.As(err, &ae) || ae.Argument != ArgLimit {
			t.Errorf("limit %q: err = %v, want an ArgumentError for limit", v, err)
			continue
		}
		if msg := err.Error(); !strings.Contains(msg, "limit") || !strings.Contains(msg, "1 to 50") {
			t.Errorf("limit %q: %q does not name limit and its range", v, msg)
		}
	}
}

// TestPromptPreambleTreatsArgumentsAsData covers AC3.6.
func TestPromptPreambleTreatsArgumentsAsData(t *testing.T) {
	hostile := []string{
		`{{.RepoName}}`,
		`{{template "papercuts-check" .}}`,
		`{{printf "%s" "x"}}`,
		"**bold** _em_ [link](http://x) <b>tag</b> & `code`",
		"line one\n# Heading\n```\n---",
		`quote " and backslash \`,
	}
	for _, v := range hostile {
		lit, err := jsonString(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			skill string
			args  map[string]string
		}{
			{Check, map[string]string{ArgRepoName: v, ArgTask: v}},
			{Filing, map[string]string{ArgRepoName: v}},
			{Fix, map[string]string{ArgRepoName: v}},
		} {
			got, err := Render(c.skill, c.args)
			if err != nil {
				t.Fatalf("%s with %q: %v", c.skill, v, err)
			}
			preamble, _, ok := strings.Cut(got, "\n\n---\n\n")
			if !ok {
				t.Fatalf("%s with %q: no preamble rule", c.skill, v)
			}
			if !strings.Contains(preamble, lit) {
				t.Errorf("%s: preamble does not hold %q literally as the JSON string %s:\n%s", c.skill, v, lit, preamble)
			}
			// The value appears only inside JSON strings: removing every
			// copy of its literal leaves the same text as a plain value.
			plain, _ := Render(c.skill, mapValues(c.args, "PLAIN"))
			plainLit, _ := jsonString("PLAIN")
			if strings.ReplaceAll(got, lit, plainLit) != plain {
				t.Errorf("%s: value %q changed the text outside its JSON strings", c.skill, v)
			}
		}
	}
}

func mapValues(m map[string]string, v string) map[string]string {
	out := map[string]string{}
	for k := range m {
		out[k] = v
	}
	return out
}

func TestRenderArgumentsTrimmed(t *testing.T) {
	a, err := Render(Filing, map[string]string{ArgRepoName: "  o/r\n"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Render(Filing, map[string]string{ArgRepoName: "o/r"})
	if a != b {
		t.Error("surrounding whitespace in an argument changed the text")
	}
}
