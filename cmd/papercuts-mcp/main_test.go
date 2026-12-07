package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// testDBURL names a database nothing listens for (port 1 on loopback), so
// commands that connect fail fast with a connection error.
const testDBURL = "postgres://papercuts@127.0.0.1:1/papercuts"

func lookupOf(kv map[string]string) env {
	return func(k string) (string, bool) {
		v, ok := kv[k]
		return v, ok
	}
}

func validEnv() map[string]string {
	return map[string]string{"PAPERCUTS_DATABASE_URL": testDBURL}
}

func runWith(args []string, kv map[string]string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, lookupOf(kv), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestVersion(t *testing.T) {
	code, stdout, stderr := runWith([]string{"version"}, nil)
	if code != 0 || stdout != "papercuts-mcp "+version+"\n" || stderr != "" {
		t.Errorf("version = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestVersionValidatesConfig(t *testing.T) {
	code, stdout, stderr := runWith([]string{"version"}, map[string]string{"PAPERCUTS_LOG_LEVEL": "loud"})
	if code != 1 || stdout != "" || !strings.Contains(stderr, "PAPERCUTS_LOG_LEVEL") || strings.Contains(stderr, "PAPERCUTS_DATABASE_URL") {
		t.Errorf("version with a bad log level = %d, stdout %q, stderr %q; want exit 1 naming only PAPERCUTS_LOG_LEVEL", code, stdout, stderr)
	}
}

func TestDispatchDefaultsToServe(t *testing.T) {
	for _, kv := range []map[string]string{
		validEnv(),
		{"PAPERCUTS_LOG_LEVEL": "loud"},
	} {
		code0, out0, err0 := runWith(nil, kv)
		code1, out1, err1 := runWith([]string{"serve"}, kv)
		if code0 != code1 || out0 != out1 || stripTimes(err0) != stripTimes(err1) {
			t.Errorf("no args = (%d, %q, %q), serve = (%d, %q, %q)", code0, out0, err0, code1, out1, err1)
		}
	}
	if code, _, stderr := runWith(nil, validEnv()); code != 1 || !strings.Contains(stderr, "serve: cannot connect to the database") {
		t.Errorf("no args = %d, stderr %q; want serve's connection error", code, stderr)
	}
}

// stripTimes drops the JSON log lines' time field so two runs compare equal.
func stripTimes(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			delete(m, "time")
			b, _ := json.Marshal(m)
			line = string(b)
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func TestHelp(t *testing.T) {
	for _, arg := range []string{"help", "-h", "-help", "--help"} {
		code, stdout, stderr := runWith([]string{arg}, nil)
		if code != 0 || !strings.HasPrefix(stdout, "usage: papercuts-mcp") || stderr != "" {
			t.Errorf("%s = %d, stdout %q, stderr %q; want exit 0 with usage on stdout", arg, code, stdout, stderr)
		}
	}
	// A subcommand's -h prints its flags on stderr and exits 0.
	code, stdout, stderr := runWith([]string{"reembed", "-h"}, nil)
	if code != 0 || stdout != "" || !strings.Contains(stderr, "-dims") {
		t.Errorf("reembed -h = %d, stdout %q, stderr %q; want exit 0 listing -dims", code, stdout, stderr)
	}
}

func TestDispatchUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"frobnicate"},
		{"--serve"},
		{"migrate"},
		{"migrate", "sideways"},
		{"migrate", "up", "extra"},
		{"reembed", "--dims", "0"},
		{"reembed", "--dims", "2001"},
		{"reembed", "--dims", "many"},
		{"reembed", "--bogus"},
		{"reindex", "now"},
		{"serve", "extra"},
		{"version", "extra"},
	} {
		code, stdout, stderr := runWith(args, validEnv())
		if code != 2 {
			t.Errorf("%q exited %d, want 2", args, code)
		}
		if !strings.Contains(stderr, "usage: papercuts-mcp") || stdout != "" {
			t.Errorf("%q: stdout %q, stderr %q; want usage on stderr only", args, stdout, stderr)
		}
	}
}

func TestConfigErrorsOneLinePerVariable(t *testing.T) {
	code, stdout, stderr := runWith([]string{"serve"}, map[string]string{"PAPERCUTS_LOG_LEVEL": "loud"})
	if code != 1 || stdout != "" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "PAPERCUTS_DATABASE_URL") || !strings.Contains(lines[1], "PAPERCUTS_LOG_LEVEL") {
		t.Errorf("stderr = %q; want one line each for PAPERCUTS_DATABASE_URL and PAPERCUTS_LOG_LEVEL", stderr)
	}
}

func TestCommandScopes(t *testing.T) {
	// migrate down/status and reindex ignore embedding config; serve,
	// migrate up, and reembed validate it.
	kv := validEnv()
	kv["EMBEDDING_DIMENSIONS"] = "abc"
	for args, wantConfigErr := range map[string]bool{
		"migrate status": false, "migrate down": false, "reindex": false,
		"migrate up": true, "serve": true, "reembed": true,
	} {
		_, _, stderr := runWith(strings.Fields(args), kv)
		if got := strings.Contains(stderr, "EMBEDDING_DIMENSIONS"); got != wantConfigErr {
			t.Errorf("%s: config error on EMBEDDING_DIMENSIONS = %v, want %v (stderr %q)", args, got, wantConfigErr, stderr)
		}
	}
	// Only serve validates the auth variables.
	kv = validEnv()
	kv["PAPERCUTS_AUTH_ENABLED"] = "true"
	kv["PAPERCUTS_AUTH_ISSUER"] = "ftp://idp.example"
	for args, wantConfigErr := range map[string]bool{
		"migrate status": false, "migrate down": false, "reindex": false,
		"migrate up": false, "reembed": false, "version": false, "serve": true,
	} {
		_, _, stderr := runWith(strings.Fields(args), kv)
		if got := strings.Contains(stderr, "PAPERCUTS_AUTH_ISSUER"); got != wantConfigErr {
			t.Errorf("%s: config error on PAPERCUTS_AUTH_ISSUER = %v, want %v (stderr %q)", args, got, wantConfigErr, stderr)
		}
	}
	// version needs no database URL; TestHealthcheckNeedsOnlyHTTPAddr covers
	// healthcheck.
	for _, args := range []string{"version"} {
		_, _, stderr := runWith(strings.Fields(args), nil)
		if strings.Contains(stderr, "invalid configuration") {
			t.Errorf("%s with an empty environment: %q", args, stderr)
		}
	}
}

func TestServeBindNotice(t *testing.T) {
	kv := validEnv()
	kv["PAPERCUTS_HTTP_ADDR"] = "0.0.0.0:8080"
	_, _, stderr := runWith([]string{"serve"}, kv)
	if n := strings.Count(stderr, `"level":"WARN"`); n != 1 {
		t.Errorf("got %d warn lines, want 1: %q", n, stderr)
	}

	// A non-loopback bind published only on loopback logs one INFO notice.
	kv["PAPERCUTS_PUBLISH_HOST"] = "127.0.0.1"
	_, _, stderr = runWith([]string{"serve"}, kv)
	if strings.Contains(stderr, `"level":"WARN"`) || strings.Count(stderr, `"level":"INFO"`) != 1 {
		t.Errorf("want one INFO line and no WARN: %q", stderr)
	}

	_, _, stderr = runWith([]string{"serve"}, validEnv())
	if strings.Contains(stderr, `"level":"WARN"`) || strings.Contains(stderr, `"level":"INFO"`) {
		t.Errorf("loopback bind logged a notice: %q", stderr)
	}
}

// TestReembedChecksBeforeConnecting: reembed refuses a --dims that differs
// from EMBEDDING_DIMENSIONS, and disabled embeddings, before it connects, and
// otherwise reaches the database.
func TestReembedChecksBeforeConnecting(t *testing.T) {
	with := func(kv map[string]string) map[string]string {
		env := validEnv()
		for k, v := range kv {
			env[k] = v
		}
		return env
	}
	cases := []struct {
		args []string
		env  map[string]string
		want string
	}{
		{[]string{"reembed", "--dims", "1024"}, validEnv(), "--dims 1024 differs from EMBEDDING_DIMENSIONS=768"},
		{[]string{"reembed", "--dims", "2000"}, with(map[string]string{"EMBEDDING_DIMENSIONS": "1024"}), "--dims 2000 differs from EMBEDDING_DIMENSIONS=1024"},
		{[]string{"reembed"}, with(map[string]string{"EMBEDDING_ENABLED": "false"}), "embeddings are disabled"},
		{[]string{"reembed", "--all"}, validEnv(), "cannot connect to the database"},
		{[]string{"reembed", "--dims", "768"}, validEnv(), "cannot connect to the database"},
	}
	for _, tc := range cases {
		code, stdout, stderr := runWith(tc.args, tc.env)
		if code != 1 || stdout != "" || !strings.Contains(stderr, tc.want) {
			t.Errorf("%q = %d, stdout %q, stderr %q; want exit 1 with %q", tc.args, code, stdout, stderr, tc.want)
		}
	}
}
