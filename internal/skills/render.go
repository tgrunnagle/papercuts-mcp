package skills

import (
	"embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"text/template"
)

// The papercuts-fix prompt's limit argument: the browse limit of
// papercuts_search (docs/design/mvp.md § 7.3).
const (
	DefaultLimit = 10
	MaxLimit     = 50
)

// MaxQueryLen is the longest query papercuts_search accepts, in characters
// (§ 8.3). The papercuts-check preamble tells the agent to keep a task query
// under it.
const MaxQueryLen = 1000

// preambleFiles holds one argument preamble template per skill that takes
// arguments, named <skill>.tmpl.
//
//go:embed preambles/*.tmpl
var preambleFiles embed.FS

// preambles are the parsed argument preamble templates, by skill name. A
// skill without arguments has none.
var preambles = mustParsePreambles()

func mustParsePreambles() map[string]*template.Template {
	out := map[string]*template.Template{}
	for _, name := range Names {
		if len(arguments[name]) == 0 {
			continue
		}
		src, err := preambleFiles.ReadFile("preambles/" + name + ".tmpl")
		if err != nil {
			panic(fmt.Sprintf("skills: %v", err))
		}
		t, err := template.New(name).Option("missingkey=error").Funcs(template.FuncMap{"json": jsonString}).Parse(string(src))
		if err != nil {
			panic(fmt.Sprintf("skills: preamble %s: %v", name, err))
		}
		out[name] = t
	}
	return out
}

// preambleData is what a preamble template sees: the prompt's arguments,
// normalized and parsed.
type preambleData struct {
	RepoName    string
	Task        string
	Limit       int
	MaxQueryLen int
}

// ArgumentError reports a prompt argument whose value is not valid.
type ArgumentError struct {
	Argument string
	Reason   string
}

func (e *ArgumentError) Error() string {
	return fmt.Sprintf("invalid argument %s: %s", e.Argument, e.Reason)
}

// Render returns the prompt text of the named skill: the argument preamble,
// then the skill's Body.
//
// Every argument is optional. A value that is empty or only whitespace counts
// as absent, and an argument the skill does not declare is ignored. With no
// argument present the preamble is empty and the text is the Body alone.
// Otherwise the preamble holds ready-to-use tool arguments built from the
// values, followed by a horizontal rule.
//
// Argument values are data. They reach the text only as JSON strings, through
// the template's json function, and are never parsed as template text, so
// template syntax and markdown in a value come out literally and a newline in
// one cannot start a markdown block.
//
// A limit that is not an integer from 1 to MaxLimit returns an
// *ArgumentError; an unknown skill name returns an error.
func Render(name string, args map[string]string) (string, error) {
	s, ok := Get(name)
	if !ok {
		return "", fmt.Errorf("unknown skill %q", name)
	}
	present := map[string]string{}
	for _, a := range s.Arguments {
		if v := strings.TrimSpace(args[a.Name]); v != "" {
			present[a.Name] = v
		}
	}
	if len(present) == 0 {
		return s.Body, nil
	}
	data := preambleData{RepoName: present[ArgRepoName], Task: present[ArgTask], Limit: DefaultLimit, MaxQueryLen: MaxQueryLen}
	if v, ok := present[ArgLimit]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxLimit {
			return "", &ArgumentError{Argument: ArgLimit,
				Reason: fmt.Sprintf("limit must be an integer from 1 to %d (default %d)", MaxLimit, DefaultLimit)}
		}
		data.Limit = n
	}
	var b strings.Builder
	if err := preambles[name].Execute(&b, data); err != nil {
		return "", fmt.Errorf("render %s preamble: %w", name, err)
	}
	return strings.TrimRight(b.String(), "\n") + "\n\n---\n\n" + s.Body, nil
}

// jsonString writes s as a JSON string literal, leaving <, >, and & as they
// are so the text reads as given.
func jsonString(s string) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
