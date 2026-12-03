package redact

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func decodeObject(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return m
}

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(b)
}

// checkContext redacts in and compares the JSON of the result with want. It
// also checks that in was not mutated.
func checkContext(t *testing.T, in, want string, wantKinds []Kind) {
	t.Helper()
	obj := decodeObject(t, in)
	before := encode(t, obj)
	got, kinds := Context(obj)
	if g, w := encode(t, got), encode(t, decodeObject(t, want)); g != w {
		t.Errorf("Context(%s)\n got: %s\nwant: %s", in, g, w)
	}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Errorf("Context(%s) kinds = %v, want %v", in, kinds, wantKinds)
	}
	if after := encode(t, obj); after != before {
		t.Errorf("input mutated: %s -> %s", before, after)
	}
}

func TestContextSensitiveKey(t *testing.T) {
	checkContext(t, `{"AWS_SECRET_KEY":"looks harmless"}`, `{"AWS_SECRET_KEY":"[REDACTED:secret]"}`, []Kind{KindSecret})
	checkContext(t,
		`{"AWS_SECRET_KEY":{"a":"x","b":[1,"y",true],"c":{"d":2.5,"e":null}}}`,
		`{"AWS_SECRET_KEY":{"a":"[REDACTED:secret]","b":["[REDACTED:secret]","[REDACTED:secret]",true],"c":{"d":"[REDACTED:secret]","e":null}}}`,
		[]Kind{KindSecret})
	checkContext(t, `{"AWS_SECRET_KEY":["x",2]}`, `{"AWS_SECRET_KEY":["[REDACTED:secret]","[REDACTED:secret]"]}`, []Kind{KindSecret})
}

func TestContextNumberUnderSensitiveKey(t *testing.T) {
	checkContext(t, `{"password":12345}`, `{"password":"[REDACTED:secret]"}`, []Kind{KindSecret})
	// A float64 from a plain json.Unmarshal is replaced too.
	got, _ := Context(map[string]any{"password": float64(12345)})
	if got["password"] != "[REDACTED:secret]" {
		t.Errorf("float64 under password = %v", got["password"])
	}
}

func TestContextKeepsBooleansAndNull(t *testing.T) {
	checkContext(t, `{"has_api_key":true,"password":null}`, `{"has_api_key":true,"password":null}`, []Kind{})
}

func TestContextStringValuesUseTextRules(t *testing.T) {
	checkContext(t,
		`{"evidence":{"cmd":"go test ./...","error_excerpt":"connect failed\npassword: correct horse battery\nretrying"}}`,
		`{"evidence":{"cmd":"go test ./...","error_excerpt":"connect failed\npassword: [REDACTED:secret]\nretrying"}}`,
		[]Kind{KindSecret})
	checkContext(t, `{"note":"key AKIAIOSFODNN7EXAMPLE"}`, `{"note":"key [REDACTED:aws_access_key]"}`, []Kind{KindAWSAccessKey})
	// Keys are never altered, even when a key looks like a secret format.
	checkContext(t, `{"AKIAIOSFODNN7EXAMPLE":"x"}`, `{"AKIAIOSFODNN7EXAMPLE":"x"}`, []Kind{})
}

func TestContextArrayStringsUseTextRules(t *testing.T) {
	checkContext(t,
		`{"tools":["go test","curl -u admin:hunter2","docker"]}`,
		`{"tools":["go test","curl -u admin:[REDACTED:password]","docker"]}`,
		[]Kind{KindPassword})
	checkContext(t,
		`{"a":{"b":{"tools":["ok",["curl -u admin:hunter2"]]}}}`,
		`{"a":{"b":{"tools":["ok",["curl -u admin:[REDACTED:password]"]]}}}`,
		[]Kind{KindPassword})
}

func TestContextIsIdempotent(t *testing.T) {
	in := decodeObject(t, `{"password":1,"AWS_SECRET_KEY":{"a":"x"},"evidence":{"error_excerpt":"token: abc"},"tools":["curl -u a:b"]}`)
	once, _ := Context(in)
	twice, kinds := Context(once)
	if encode(t, twice) != encode(t, once) || len(kinds) != 0 {
		t.Errorf("second pass: %s %v, want %s []", encode(t, twice), kinds, encode(t, once))
	}
}

func TestContextNil(t *testing.T) {
	got, kinds := Context(nil)
	if got != nil || len(kinds) != 0 {
		t.Errorf("Context(nil) = %v, %v", got, kinds)
	}
}
