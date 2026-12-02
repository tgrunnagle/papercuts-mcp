package papercuts

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Context limits (docs/design/mvp.md § 4.3).
const (
	// ContextKeyPattern is the pattern every context key must match. Keys
	// contain no dots, so a dotted path such as github.pr_url always means
	// nesting.
	ContextKeyPattern = `^[A-Za-z0-9_-]{1,64}$`
	// MaxContextDepth is the deepest nesting of objects; the top-level object
	// is depth 1. Arrays do not add depth, because they hold only scalars.
	MaxContextDepth = 5
	// MaxContextBytes is the limit on the compact JSON serialization (16 KB).
	MaxContextBytes = 16384
)

var contextKeyRE = regexp.MustCompile(ContextKeyPattern)

// ValidateContext checks an agent-supplied context, given as a decoded JSON
// value (encoding/json's map[string]any, []any, string, float64 or
// json.Number, bool, and nil). A nil map[string]any stands for an omitted
// context and is accepted; an untyped nil is a JSON null and is rejected.
//
// The rules run in this order, each over the whole value: object at the top
// level, key pattern, value types, depth, serialized size. The first failure
// is returned as a *ValidationError naming the rule and the dotted path.
func ValidateContext(v any) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return &ValidationError{Field: "context", Rule: RuleObject, Detail: "got " + jsonKind(v)}
	}
	if obj == nil {
		return nil
	}
	if err := checkKeys(obj, ""); err != nil {
		return err
	}
	if err := checkValueTypes(obj, ""); err != nil {
		return err
	}
	if err := checkDepth(obj, "", 1); err != nil {
		return err
	}
	n, err := compactSize(obj)
	if err != nil {
		return &ValidationError{Field: "context", Rule: RuleValueType, Detail: "it cannot be serialized as JSON"}
	}
	if n > MaxContextBytes {
		return &ValidationError{
			Field:  "context",
			Rule:   RuleSize,
			Limit:  strconv.Itoa(MaxContextBytes) + " bytes (16 KB) of compact JSON",
			Detail: "got " + strconv.Itoa(n) + " bytes",
		}
	}
	return nil
}

// ValidateContextJSON decodes raw and validates it with ValidateContext. Empty
// raw input (after trimming whitespace) stands for an omitted context and is
// accepted; "null" is rejected.
func ValidateContextJSON(raw json.RawMessage) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return &ValidationError{Field: "context", Rule: RuleObject, Detail: "it is not valid JSON"}
	}
	return ValidateContext(v)
}

// sortedKeys gives a deterministic walk, so the same input always reports
// the same first error.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func checkKeys(obj map[string]any, path string) error {
	for _, k := range sortedKeys(obj) {
		p := join(path, k)
		if strings.IndexByte(k, 0) >= 0 {
			return &ValidationError{Field: "context", Path: p, Rule: RuleNUL}
		}
		if !contextKeyRE.MatchString(k) {
			return &ValidationError{Field: "context", Path: p, Rule: RuleKeyPattern}
		}
		if child, ok := obj[k].(map[string]any); ok {
			if err := checkKeys(child, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkValueTypes(obj map[string]any, path string) error {
	for _, k := range sortedKeys(obj) {
		p := join(path, k)
		switch v := obj[k].(type) {
		case map[string]any:
			if err := checkValueTypes(v, p); err != nil {
				return err
			}
		case []any:
			for i, e := range v {
				ep := p + "[" + strconv.Itoa(i) + "]"
				if !isScalar(e) {
					return &ValidationError{
						Field: "context", Path: ep, Rule: RuleValueType,
						Detail: "arrays hold only strings, numbers, and booleans; got " + jsonKind(e),
					}
				}
				if s, ok := e.(string); ok && strings.IndexByte(s, 0) >= 0 {
					return &ValidationError{Field: "context", Path: ep, Rule: RuleNUL}
				}
			}
		case string:
			if strings.IndexByte(v, 0) >= 0 {
				return &ValidationError{Field: "context", Path: p, Rule: RuleNUL}
			}
		default:
			if !isScalar(v) {
				return &ValidationError{Field: "context", Path: p, Rule: RuleValueType, Detail: "got " + jsonKind(v)}
			}
		}
	}
	return nil
}

func checkDepth(obj map[string]any, path string, depth int) error {
	if depth > MaxContextDepth {
		return &ValidationError{
			Field: "context", Path: path, Rule: RuleDepth,
			Limit: "objects nested at most " + strconv.Itoa(MaxContextDepth) + " deep, counting the top level",
		}
	}
	for _, k := range sortedKeys(obj) {
		if child, ok := obj[k].(map[string]any); ok {
			if err := checkDepth(child, join(path, k), depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func compactSize(obj map[string]any) (int, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return 0, err
	}
	return buf.Len() - 1, nil // Encode appends a newline.
}

func isScalar(v any) bool {
	switch v.(type) {
	case string, bool, float64, float32, json.Number,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	}
	return false
}

// jsonKind names a decoded value's JSON type for an error message.
func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	}
	if isScalar(v) {
		return "a number"
	}
	return "an unsupported value"
}
