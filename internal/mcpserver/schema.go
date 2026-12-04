package mcpserver

import (
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

// inputSchema derives a tool's input schema from In (docs/design/mvp.md
// § 2 D1) and adjusts each property for agents. An optional input is a
// pointer field, so the handler can tell 0 from omitted; its derived type
// also admits null, which only means omitted, so null is dropped and an
// omitted property stays the one way to leave it out. tweak then adds what
// a struct tag cannot say, such as enums and formats.
//
// Range and length limits stay out of the schema: the service checks them
// and names the limit in its isError message, which a schema failure,
// worded by the SDK, would not.
func inputSchema[In any](tweak func(props map[string]*jsonschema.Schema)) *jsonschema.Schema {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: input schema: %v", err))
	}
	for _, p := range s.Properties {
		if len(p.Types) == 2 && slices.Contains(p.Types, "null") {
			i := slices.Index(p.Types, "null")
			p.Type, p.Types = p.Types[1-i], nil
		}
	}
	if tweak != nil {
		tweak(s.Properties)
	}
	return s
}

// enum returns the values of an enum, for a schema's Enum.
func enum[T ~string](values []T) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}
