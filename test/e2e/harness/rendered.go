package harness

import (
	"encoding/json"
	"fmt"
	"strings"
)

// preambleSeparator ends a rendered prompt's argument preamble; the skill's
// body follows it (skills.Render).
const preambleSeparator = "\n\n---\n\n"

// Preamble returns the argument preamble of a rendered prompt: the text
// before the separator skills.Render puts between it and the skill's body.
// It returns false when the text has no preamble, as a prompt rendered
// without arguments has none.
func Preamble(text string) (string, bool) {
	pre, _, ok := strings.Cut(text, preambleSeparator)
	return pre, ok
}

// JSONBlocks returns the fenced json blocks of text, in order, each decoded
// as a JSON object: the rendered calls of a prompt's argument preamble. It
// returns an error for a block that is not a JSON object or a fence that is
// never closed. Lines may end in CRLF.
func JSONBlocks(text string) ([]map[string]any, error) {
	var (
		blocks []map[string]any
		body   []string
		open   bool
	)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case !open && line == "```json":
			open, body = true, nil
		case open && line == "```":
			open = false
			var m map[string]any
			if err := json.Unmarshal([]byte(strings.Join(body, "\n")), &m); err != nil || m == nil {
				return nil, fmt.Errorf("json block %d is not a JSON object: %q", len(blocks)+1, strings.Join(body, "\n"))
			}
			blocks = append(blocks, m)
		case open:
			body = append(body, line)
		}
	}
	if open {
		return nil, fmt.Errorf("json block %d is never closed", len(blocks)+1)
	}
	return blocks, nil
}
