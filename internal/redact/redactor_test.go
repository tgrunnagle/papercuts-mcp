package redact

import (
	"reflect"
	"testing"
)

func TestRedactorAccumulatesKinds(t *testing.T) {
	r := New(true)
	var acc KindSet

	title, k := r.Text("GITHUB_TOKEN: not forwarded", SingleLine)
	acc.Add(k...)
	desc, k := r.Text("curl -u admin:hunter2\nAuthorization: Bearer x\nPGPASSWORD=y", MultiLine)
	acc.Add(k...)
	ctx, k := r.Context(map[string]any{"password": "z", "tools": []any{"curl -u a:b"}})
	acc.Add(k...)

	if title != "GITHUB_TOKEN: [REDACTED:secret] forwarded" {
		t.Errorf("title = %q", title)
	}
	if desc != "curl -u admin:[REDACTED:password]\nAuthorization: [REDACTED:authorization]\nPGPASSWORD=[REDACTED:secret]" {
		t.Errorf("description = %q", desc)
	}
	if ctx["password"] != "[REDACTED:secret]" {
		t.Errorf("context = %v", ctx)
	}
	want := []Kind{KindAuthorization, KindPassword, KindSecret}
	if got := acc.List(); !reflect.DeepEqual(got, want) {
		t.Errorf("accumulated kinds = %v, want %v (deduplicated, sorted)", got, want)
	}

	var none KindSet
	_, k = r.Text("nothing to see", MultiLine)
	none.Add(k...)
	if got := none.List(); got == nil || len(got) != 0 {
		t.Errorf("no replacements: List() = %#v, want an empty list", got)
	}
}

func TestRedactorDisabled(t *testing.T) {
	r := New(false)
	var acc KindSet
	for _, s := range []string{"PGPASSWORD=hunter2", "Authorization: Bearer x", "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"} {
		for _, mode := range []Mode{SingleLine, MultiLine} {
			got, k := r.Text(s, mode)
			acc.Add(k...)
			if got != s {
				t.Errorf("disabled Text(%q) = %q", s, got)
			}
		}
	}
	in := map[string]any{"password": "x", "n": []any{"curl -u a:b"}}
	got, k := r.Context(in)
	acc.Add(k...)
	if !reflect.DeepEqual(got, in) {
		t.Errorf("disabled Context = %v", got)
	}
	if l := acc.List(); len(l) != 0 {
		t.Errorf("disabled kinds = %v", l)
	}
}

func TestZeroRedactorRedacts(t *testing.T) {
	var zero Redactor
	if s, k := zero.Text("PGPASSWORD=x", MultiLine); s != "PGPASSWORD=[REDACTED:secret]" || len(k) != 1 {
		t.Errorf("zero Redactor Text = %q, %v; want it to redact", s, k)
	}
	if got, _ := zero.Context(map[string]any{"password": "x"}); got["password"] != "[REDACTED:secret]" {
		t.Errorf("zero Redactor Context = %v; want it to redact", got)
	}
}
