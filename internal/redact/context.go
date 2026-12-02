package redact

import "encoding/json"

// Context redacts a decoded JSON context object (docs/design/mvp.md § 4.4,
// "Key names"). It returns a redacted copy and the kinds replaced; obj is not
// mutated and keys are never altered.
//
// Under a sensitive key (IsSensitiveName), every string and number, at any
// depth, becomes the [REDACTED:secret] placeholder string; booleans and null
// are left alone, since they cannot hold a secret and a null in a
// context_patch deletes the key. Every other string, including strings in
// arrays, is redacted with Text in MultiLine mode.
func Context(obj map[string]any) (map[string]any, []Kind) {
	var ks kindSet
	out := contextObject(obj, &ks)
	return out, ks.list()
}

func contextObject(obj map[string]any, ks *kindSet) map[string]any {
	if obj == nil {
		return nil
	}
	out := make(map[string]any, len(obj))
	for k, v := range obj {
		if IsSensitiveName(k) {
			out[k] = replaceAll(v, ks)
		} else {
			out[k] = contextValue(v, ks)
		}
	}
	return out
}

func contextValue(v any, ks *kindSet) any {
	switch v := v.(type) {
	case string:
		s, kinds := Text(v, MultiLine)
		for _, k := range kinds {
			ks.add(k)
		}
		return s
	case map[string]any:
		return contextObject(v, ks)
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = contextValue(e, ks)
		}
		return out
	}
	return v
}

// replaceAll replaces every string and number in v with the secret
// placeholder, keeping booleans, nulls, and strings that already are a
// placeholder.
func replaceAll(v any, ks *kindSet) any {
	switch v := v.(type) {
	case nil, bool:
		return v
	case string:
		if isPlaceholder(v) {
			return v
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = replaceAll(e, ks)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = replaceAll(e, ks)
		}
		return out
	default:
		if !isNumber(v) {
			return v
		}
	}
	ks.add(KindSecret)
	return placeholder(KindSecret)
}

// isNumber lists the same number types as papercuts.isScalar
// (internal/papercuts/context.go); keep the two in step.
func isNumber(v any) bool {
	switch v.(type) {
	case json.Number, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	}
	return false
}
