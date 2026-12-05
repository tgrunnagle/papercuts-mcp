package skills

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// files holds every skill and the context-keys reference. The preamble
// templates are embedded separately (render.go): they are not skill text.
//
//go:embed */SKILL.md reference/context-keys.md
var files embed.FS

// The skill names of docs/design/mvp.md § 8.4. Each is also the skill's
// directory, its prompt's name, and the <name> of its skill:// resource.
const (
	Overview = "papercuts-overview"
	Check    = "papercuts-check"
	Filing   = "papercuts-filing"
	Fix      = "papercuts-fix"
)

// Names lists the skills in the order prompts/list and resources/list give them.
var Names = []string{Overview, Check, Filing, Fix}

// The prompt arguments every skill accepts (§ 8.4). All are optional, and
// MCP prompt arguments are always strings.
const (
	ArgRepoName = "repo_name"
	ArgTask     = "task"
	ArgLimit    = "limit"
)

// Argument is one optional prompt argument.
type Argument struct {
	Name        string
	Description string
}

var arguments = map[string][]Argument{
	Overview: nil,
	Check: {
		{ArgRepoName, "The repo's owner/name, e.g. tgrunnagle/papercuts-mcp. Fills in the repo browse and context_prefer."},
		{ArgTask, fmt.Sprintf("The task you are about to start. Becomes the search query, which must stay under %d characters.", MaxQueryLen)},
	},
	Filing: {
		{ArgRepoName, "The repo's owner/name, e.g. tgrunnagle/papercuts-mcp. Fills in the context of searches, reports, and occurrences."},
	},
	Fix: {
		{ArgRepoName, "The repo's owner/name, e.g. tgrunnagle/papercuts-mcp. Scopes the browse calls to that repo."},
		{ArgLimit, fmt.Sprintf("Results per browse call, an integer from 1 to %d (default %d).", MaxLimit, DefaultLimit)},
	},
}

// Skill is one embedded skill.
type Skill struct {
	// Name is the frontmatter name, equal to the skill's directory name.
	Name string
	// Description is the frontmatter description.
	Description string
	// Arguments are the skill prompt's arguments, all optional.
	Arguments []Argument
	// Body is the file after its frontmatter and the blank line that
	// follows it: the text a prompt renders after its argument preamble.
	Body string
	// Raw is the whole embedded file, frontmatter included: the bytes a
	// skill resource serves.
	Raw []byte
}

// loaded is every skill, parsed once. Malformed embedded files are a build
// defect, so they panic at startup, and the unit tests catch them first.
var loaded = mustLoad()

func mustLoad() []Skill {
	out := make([]Skill, 0, len(Names))
	for _, name := range Names {
		raw, err := files.ReadFile(name + "/SKILL.md")
		if err != nil {
			panic(fmt.Sprintf("skills: %v", err))
		}
		s, err := parse(name, raw)
		if err != nil {
			panic(fmt.Sprintf("skills: %s/SKILL.md: %v", name, err))
		}
		s.Arguments = arguments[name]
		out = append(out, s)
	}
	return out
}

// All returns every skill, in the order of Names. The caller owns the result.
func All() []Skill {
	out := make([]Skill, len(loaded))
	for i, s := range loaded {
		out[i] = clone(s)
	}
	return out
}

// Get returns the named skill.
func Get(name string) (Skill, bool) {
	for _, s := range loaded {
		if s.Name == name {
			return clone(s), true
		}
	}
	return Skill{}, false
}

func clone(s Skill) Skill {
	s.Arguments = slices.Clone(s.Arguments)
	s.Raw = slices.Clone(s.Raw)
	return s
}

// ContextKeys returns the context-keys reference: the markdown of the
// papercuts://reference/context-keys resource, which lists the well-known
// context keys of docs/design/mvp.md § 4.3.
func ContextKeys() []byte {
	b, err := files.ReadFile("reference/context-keys.md")
	if err != nil {
		panic(fmt.Sprintf("skills: %v", err))
	}
	return b
}

// parse splits a SKILL.md into its frontmatter and body. The frontmatter is
// the block between a first line "---" and the next "---" line. It must hold
// exactly name and description, one "key: value" line each, and each value
// must be a plain one-line YAML scalar, so any YAML parser reads the same
// strings this one does.
func parse(dir string, raw []byte) (Skill, error) {
	rest, ok := strings.CutPrefix(string(raw), "---\n")
	if !ok {
		return Skill{}, errors.New("the file must start with a --- frontmatter line")
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return Skill{}, errors.New("the frontmatter is not closed by a --- line")
	}
	fields := map[string]string{}
	for _, line := range strings.Split(front, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok || !plainScalar(value) {
			return Skill{}, fmt.Errorf("frontmatter line %q is not \"key: value\" with a plain one-line value", line)
		}
		if _, dup := fields[key]; dup {
			return Skill{}, fmt.Errorf("frontmatter repeats %s", key)
		}
		fields[key] = value
	}
	name, description := fields["name"], fields["description"]
	if len(fields) != 2 || name == "" || description == "" {
		return Skill{}, errors.New("the frontmatter must hold exactly name and description")
	}
	if name != dir {
		return Skill{}, fmt.Errorf("name %q differs from the directory name %q", name, dir)
	}
	return Skill{Name: name, Description: description, Body: strings.TrimPrefix(body, "\n"), Raw: raw}, nil
}

// plainScalar reports whether v reads as the same string when YAML parses it
// as an unquoted value: no leading indicator character, no ": " or " #"
// inside, no trailing colon, and no surrounding space.
func plainScalar(v string) bool {
	if v == "" || strings.TrimSpace(v) != v {
		return false
	}
	if strings.ContainsAny(v[:1], "-?:,[]{}#&*!|>'\"%@`") {
		return false
	}
	return !strings.Contains(v, ": ") && !strings.Contains(v, " #") && !strings.HasSuffix(v, ":")
}
