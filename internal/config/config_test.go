package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testDBURL = "postgres://papercuts@db:5432/papercuts"

func envOf(kv map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := kv[k]
		return v, ok
	}
}

func fieldErrors(t *testing.T, err error) []*FieldError {
	t.Helper()
	var es Errors
	if !errors.As(err, &es) {
		t.Fatalf("error %v (%T) is not config.Errors", err, err)
	}
	return es
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(envOf(map[string]string{EnvDatabaseURL: testDBURL}), ScopeFull)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{EnvHTTPAddr, c.HTTPAddr, "127.0.0.1:8080"},
		{EnvPublishHost, c.PublishHost, netip.Addr{}},
		{EnvDatabaseURL, c.DatabaseURL.Reveal(), testDBURL},
		{EnvAutoMigrate, c.AutoMigrate, true},
		{EnvAllowedOrigins, c.AllowedOrigins, []string{"http://localhost:*", "http://127.0.0.1:*"}},
		{EnvLogLevel, c.LogLevel, slog.LevelInfo},
		{EnvLogFormat, c.LogFormat, "json"},
		{EnvRedact, c.Redact, true},
		{EnvEmbeddingEnabled, c.Embedding.Enabled, true},
		{EnvEmbeddingBaseURL, c.Embedding.BaseURL.String(), "http://ollama:11434/v1"},
		{EnvEmbeddingModel, c.Embedding.Model, "nomic-embed-text"},
		{EnvEmbeddingDimensions, c.Embedding.Dimensions, 768},
		{EnvEmbeddingRequestDims, c.Embedding.RequestDimensions, false},
		{EnvEmbeddingAPIKey, c.Embedding.APIKey.Reveal(), ""},
		{EnvEmbeddingDocumentPrefix, c.Embedding.DocumentPrefix, "search_document: "},
		{EnvEmbeddingQueryPrefix, c.Embedding.QueryPrefix, "search_query: "},
		{EnvEmbeddingTimeout, c.Embedding.Timeout, 5 * time.Second},
		{EnvEmbeddingBackfillInterval, c.Embedding.BackfillInterval, 30 * time.Second},
		{EnvSearchTrigramThreshold, c.SearchTrigramThreshold, 0.3},
		{EnvDedupVectorThreshold, c.DedupVectorThreshold, 0.85},
		{EnvDedupTrigramThreshold, c.DedupTrigramThreshold, 0.6},
		{EnvDedupRegressionWindowDays, c.DedupRegressionWindowDays, 90},
	}
	if len(checks) != 22 {
		t.Fatalf("checks cover %d variables, want all 22 from docs/design/mvp.md § 9", len(checks))
	}
	for _, ch := range checks {
		if !reflect.DeepEqual(ch.got, ch.want) {
			t.Errorf("%s: got %#v, want %#v", ch.name, ch.got, ch.want)
		}
	}
}

func TestLoadValid(t *testing.T) {
	c, err := Load(envOf(map[string]string{
		EnvDatabaseURL:               "host=db user=papercuts password='p w' dbname=papercuts",
		EnvHTTPAddr:                  "[::]:9000",
		EnvPublishHost:               "::1",
		EnvAutoMigrate:               "false",
		EnvAllowedOrigins:            "https://tools.example, http://[::1]:8080,chrome-extension://abc,",
		EnvLogLevel:                  "debug",
		EnvLogFormat:                 "text",
		EnvEmbeddingBaseURL:          "https://api.openai.com/v1",
		EnvEmbeddingDimensions:       "2000",
		EnvEmbeddingTimeout:          "1m30s",
		EnvSearchTrigramThreshold:    "1",
		EnvDedupRegressionWindowDays: "1",
	}), ScopeFull)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"https://tools.example", "http://[::1]:8080", "chrome-extension://abc"}; !reflect.DeepEqual(c.AllowedOrigins, want) {
		t.Errorf("AllowedOrigins = %q, want %q", c.AllowedOrigins, want)
	}
	if c.PublishHost != netip.MustParseAddr("::1") || c.LogLevel != slog.LevelDebug || c.Embedding.Dimensions != 2000 ||
		c.Embedding.Timeout != 90*time.Second || c.SearchTrigramThreshold != 1 || c.DedupRegressionWindowDays != 1 || c.AutoMigrate {
		t.Errorf("unexpected config: %v", c)
	}
}

func TestLoadInvalid(t *testing.T) {
	cases := []struct {
		name, variable, value string
		unset                 bool
	}{
		{name: "database url missing", variable: EnvDatabaseURL, unset: true},
		{name: "database url empty", variable: EnvDatabaseURL, value: ""},
		{name: "database url other scheme", variable: EnvDatabaseURL, value: "mysql://u:p@h/db"},
		{name: "database url bad url", variable: EnvDatabaseURL, value: "postgres://u:p@h:bad port/db"},
		{name: "database url not keyword string", variable: EnvDatabaseURL, value: "just some words"},
		{name: "database url unterminated quote", variable: EnvDatabaseURL, value: "host='db"},
		{name: "database url query semicolon", variable: EnvDatabaseURL, value: "postgres://u@h/db?password=s3cr;et"},
		{name: "database url query bad escape", variable: EnvDatabaseURL, value: "postgres://u@h/db?password=s3cr%zzet"},
		{name: "database url hash in password", variable: EnvDatabaseURL, value: "postgres://admin:1234#abcd@db/papercuts"},
		{name: "database url question mark in password", variable: EnvDatabaseURL, value: "postgres://admin:1234?abcd@db/papercuts"},
		{name: "database url slash in password", variable: EnvDatabaseURL, value: "postgres://admin:ab/cd@db/papercuts"},
		{name: "database url control byte", variable: EnvDatabaseURL, value: "postgres://u@h/db\x00"},
		{name: "database url keyword control byte", variable: EnvDatabaseURL, value: "host=db\x00 dbname=x"},
		{name: "http addr no port", variable: EnvHTTPAddr, value: "127.0.0.1"},
		{name: "http addr bad port", variable: EnvHTTPAddr, value: "127.0.0.1:http"},
		{name: "http addr port out of range", variable: EnvHTTPAddr, value: "127.0.0.1:70000"},
		{name: "http addr empty", variable: EnvHTTPAddr, value: ""},
		{name: "publish host localhost", variable: EnvPublishHost, value: "localhost"},
		{name: "publish host hostname", variable: EnvPublishHost, value: "example.com"},
		{name: "publish host with port", variable: EnvPublishHost, value: "127.0.0.1:8080"},
		{name: "auto migrate", variable: EnvAutoMigrate, value: "yes"},
		{name: "redact", variable: EnvRedact, value: "1"},
		{name: "embedding enabled", variable: EnvEmbeddingEnabled, value: "TRUE"},
		{name: "request dimensions", variable: EnvEmbeddingRequestDims, value: "on"},
		{name: "log level", variable: EnvLogLevel, value: "loud"},
		{name: "log format", variable: EnvLogFormat, value: "xml"},
		{name: "base url scheme", variable: EnvEmbeddingBaseURL, value: "ftp://ollama/v1"},
		{name: "base url no host", variable: EnvEmbeddingBaseURL, value: "http:///v1"},
		{name: "base url relative", variable: EnvEmbeddingBaseURL, value: "ollama:11434"},
		{name: "base url at after host", variable: EnvEmbeddingBaseURL, value: "https://u:12?ab@api.example.com/v1"},
		{name: "model empty", variable: EnvEmbeddingModel, value: ""},
		{name: "dimensions not int", variable: EnvEmbeddingDimensions, value: "abc"},
		{name: "dimensions zero", variable: EnvEmbeddingDimensions, value: "0"},
		{name: "dimensions over limit", variable: EnvEmbeddingDimensions, value: "2001"},
		{name: "timeout zero", variable: EnvEmbeddingTimeout, value: "0s"},
		{name: "timeout negative", variable: EnvEmbeddingTimeout, value: "-5s"},
		{name: "timeout unitless", variable: EnvEmbeddingTimeout, value: "5"},
		{name: "backfill interval", variable: EnvEmbeddingBackfillInterval, value: "soon"},
		{name: "search trigram zero", variable: EnvSearchTrigramThreshold, value: "0"},
		{name: "dedup vector over one", variable: EnvDedupVectorThreshold, value: "1.01"},
		{name: "dedup trigram not number", variable: EnvDedupTrigramThreshold, value: "high"},
		{name: "dedup trigram NaN", variable: EnvDedupTrigramThreshold, value: "NaN"},
		{name: "regression window zero", variable: EnvDedupRegressionWindowDays, value: "0"},
		{name: "regression window float", variable: EnvDedupRegressionWindowDays, value: "7.5"},
		{name: "origin with path", variable: EnvAllowedOrigins, value: "https://tools.example/"},
		{name: "origin no scheme", variable: EnvAllowedOrigins, value: "tools.example"},
		{name: "origin bad port", variable: EnvAllowedOrigins, value: "http://localhost:abc"},
		{name: "origin wildcard host", variable: EnvAllowedOrigins, value: "http://*:8080"},
		{name: "origin userinfo", variable: EnvAllowedOrigins, value: "http://u@localhost"},
		{name: "origin one bad entry", variable: EnvAllowedOrigins, value: "http://localhost:*,https://"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{EnvDatabaseURL: testDBURL}
			if tc.unset {
				delete(env, tc.variable)
			} else {
				env[tc.variable] = tc.value
			}
			_, err := Load(envOf(env), ScopeFull)
			if err == nil {
				t.Fatalf("Load succeeded, want a FieldError for %s", tc.variable)
			}
			fes := fieldErrors(t, err)
			if len(fes) != 1 || fes[0].Var != tc.variable {
				t.Fatalf("got %v, want exactly one FieldError for %s", err, tc.variable)
			}
			if !strings.HasPrefix(fes[0].Error(), tc.variable+": ") {
				t.Errorf("message %q does not name %s", fes[0].Error(), tc.variable)
			}
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Var != tc.variable {
				t.Errorf("errors.As(*FieldError) = %v", fe)
			}
		})
	}
}

func TestLoadValidOrigins(t *testing.T) {
	for _, o := range []string{
		"https://tools.example",
		"http://localhost:*",
		"http://127.0.0.1:8080",
		"http://[::1]",
		"http://[::1]:*",
		"moz-extension://abc-123",
	} {
		_, err := Load(envOf(map[string]string{EnvDatabaseURL: testDBURL, EnvAllowedOrigins: o}), ScopeFull)
		if err != nil {
			t.Errorf("origin %q rejected: %v", o, err)
		}
	}
}

func TestLoadEmptyOriginsMeansNone(t *testing.T) {
	c, err := Load(envOf(map[string]string{EnvDatabaseURL: testDBURL, EnvAllowedOrigins: ""}), ScopeFull)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.AllowedOrigins) != 0 {
		t.Errorf("AllowedOrigins = %q, want none", c.AllowedOrigins)
	}
}

func TestLoadDimensionsOverLimit(t *testing.T) {
	_, err := Load(envOf(map[string]string{EnvDatabaseURL: testDBURL, EnvEmbeddingDimensions: "3072"}), ScopeFull)
	fes := fieldErrors(t, err)
	if len(fes) != 1 || fes[0].Var != EnvEmbeddingDimensions {
		t.Fatalf("got %v", err)
	}
	msg := fes[0].Error()
	for _, want := range []string{"2000", EnvEmbeddingRequestDims} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
}

func TestLoadReportsAllErrors(t *testing.T) {
	_, err := Load(envOf(map[string]string{
		EnvDatabaseURL: testDBURL,
		EnvLogLevel:    "loud",
		EnvRedact:      "maybe",
	}), ScopeFull)
	fes := fieldErrors(t, err)
	got := []string{}
	for _, fe := range fes {
		got = append(got, fe.Var)
	}
	if want := []string{EnvLogLevel, EnvRedact}; !reflect.DeepEqual(got, want) {
		t.Errorf("FieldError variables = %q, want %q", got, want)
	}
	if n := strings.Count(err.Error(), "\n") + 1; n != 2 {
		t.Errorf("Error() has %d lines, want 2: %q", n, err.Error())
	}
}

func TestLoadEmptyPrefixIsNotDefault(t *testing.T) {
	c, err := Load(envOf(map[string]string{
		EnvDatabaseURL:             testDBURL,
		EnvEmbeddingQueryPrefix:    "",
		EnvEmbeddingDocumentPrefix: "",
	}), ScopeFull)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Embedding.QueryPrefix != "" || c.Embedding.DocumentPrefix != "" {
		t.Errorf("set-but-empty prefixes = %q, %q; want empty", c.Embedding.QueryPrefix, c.Embedding.DocumentPrefix)
	}

	c, err = Load(envOf(map[string]string{EnvDatabaseURL: testDBURL}), ScopeFull)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Embedding.QueryPrefix != "search_query: " {
		t.Errorf("unset query prefix = %q, want %q", c.Embedding.QueryPrefix, "search_query: ")
	}
}

func TestLoadScopedByCommand(t *testing.T) {
	env := envOf(map[string]string{EnvDatabaseURL: testDBURL, EnvEmbeddingDimensions: "abc"})

	// migrate down, migrate status, and reindex.
	c, err := Load(env, ScopeDatabase)
	if err != nil {
		t.Fatalf("Load(ScopeDatabase) for migrate status: %v", err)
	}
	if c.Embedding != (Embedding{}) {
		t.Errorf("Embedding filled outside its scope: %+v", c.Embedding)
	}

	// serve, migrate up, and reembed.
	_, err = Load(env, ScopeFull)
	if fes := fieldErrors(t, err); len(fes) != 1 || fes[0].Var != EnvEmbeddingDimensions {
		t.Errorf("Load(ScopeFull) for serve and migrate up: %v", err)
	}

	// healthcheck needs no database URL.
	if _, err := Load(envOf(nil), ScopeBase); err != nil {
		t.Errorf("Load(ScopeBase) with empty env: %v", err)
	}
	if _, err := Load(envOf(nil), ScopeDatabase); err == nil {
		t.Error("Load(ScopeDatabase) without a database URL succeeded")
	}
}

func TestConfigNeverPrintsSecrets(t *testing.T) {
	const password = "s3cretPassw0rd"
	const apiKey = "sk-live-abcdef123456"

	for _, dbURL := range []string{
		"postgres://papercuts:" + password + "@db:5432/papercuts?sslmode=disable",
		"postgresql://papercuts@db/papercuts?password=" + password,
		"host=db user=papercuts password=" + password + " dbname=papercuts",
		"host=db password='" + password + " x' dbname=papercuts",
		"postgres://papercuts@db/papercuts?sslmode=verify-full&sslpassword=" + password,
		"host=db user=papercuts sslpassword=" + password + " dbname=papercuts",
		"host=db\vpassword=" + password + " dbname=papercuts",
		"host=db\fpassword=" + password + " dbname=papercuts",
		"host=db PASSWORD=" + password + " dbname=papercuts",
		"postgres://papercuts@db/papercuts?Password=" + password,
	} {
		t.Run(dbURL[:10], func(t *testing.T) {
			c, err := Load(envOf(map[string]string{
				EnvDatabaseURL:      dbURL,
				EnvEmbeddingAPIKey:  apiKey,
				EnvEmbeddingBaseURL: "https://embed:" + password + "@api.example.com/v1",
			}), ScopeFull)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.DatabaseURL.Reveal() != dbURL || c.Embedding.APIKey.Reveal() != apiKey {
				t.Fatal("Reveal does not return the configured secrets")
			}

			var outputs []string
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
				outputs = append(outputs, fmt.Sprintf(verb, c), fmt.Sprintf(verb, *c),
					fmt.Sprintf(verb, c.DatabaseURL), fmt.Sprintf(verb, c.Embedding))
			}
			outputs = append(outputs, c.String(), c.RedactedDatabaseURL())
			for _, h := range []func(*bytes.Buffer) slog.Handler{
				func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
				func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
			} {
				var buf bytes.Buffer
				slog.New(h(&buf)).Info("config", "config", c, "embedding", c.Embedding, "db", c.DatabaseURL)
				outputs = append(outputs, buf.String())
			}
			j, err := json.Marshal(c)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			outputs = append(outputs, string(j))

			for _, out := range outputs {
				if strings.Contains(out, password) || strings.Contains(out, apiKey) {
					t.Errorf("output reveals a secret: %s", out)
				}
			}
			if !strings.Contains(c.String(), "db") {
				t.Errorf("String() lost the non-secret database host: %s", c.String())
			}
		})
	}

	t.Run("unclean url", func(t *testing.T) {
		for _, raw := range []string{
			"postgres://papercuts@db/papercuts?password=" + password + ";x",
			"postgres://papercuts@db/papercuts?password=" + password + "%zz",
			"postgres://admin:1234#" + password + "@db/papercuts",
			"postgres://admin:1234?" + password + "@db/papercuts",
			"postgres://admin:" + password + "/x@db/papercuts",
		} {
			c := Config{DatabaseURL: NewSecret(raw)}
			for _, out := range []string{c.RedactedDatabaseURL(), c.String()} {
				if strings.Contains(out, password) {
					t.Errorf("output reveals a secret: %s", out)
				}
			}
		}
	})

	t.Run("error messages", func(t *testing.T) {
		for _, bad := range []string{
			"postgres://papercuts:" + password + "@db:bad port/papercuts",
			"host=db password='" + password,
			"mysql://papercuts:" + password + "@db/papercuts",
			"postgres://papercuts@db/papercuts?password=" + password + ";x",
			"postgres://papercuts@db/papercuts?sslpassword=" + password + "%zz",
			"postgres://admin:1234#" + password + "@db/papercuts",
			"postgres://admin:1234?" + password + "@db/papercuts",
		} {
			_, err := Load(envOf(map[string]string{EnvDatabaseURL: bad, EnvEmbeddingAPIKey: apiKey, EnvLogLevel: "loud"}), ScopeFull)
			if err == nil {
				t.Fatalf("Load(%q) succeeded", bad)
			}
			if strings.Contains(err.Error(), password) || strings.Contains(err.Error(), apiKey) {
				t.Errorf("error reveals a secret: %v", err)
			}
		}
	})
}

func TestLoadBaseURLErrorHidesPassword(t *testing.T) {
	const password = "s3cretPassw0rd"
	for _, tc := range []struct{ in, want string }{
		{"ftp://user:" + password + "@proxy/v1", `got "ftp://xxxxx@proxy/v1"`},
		{"https://user:" + password + "@", `got "https://xxxxx@"`},
		{"ftp://proxy/v1?key=" + password, `got "ftp://proxy/v1?key=xxxxx"`},
		{"ftp://host/v1", `got "ftp://host/v1"`},
		{"https://user:12?" + password + "@api.example.com/v1", "percent-encode"},
		{"https://api.example.com/v1/@org", "percent-encode"},
		{"https://user:" + password + "@host:bad port/v1", "does not parse"},
		{"https:user:" + password + "@api.example.com", `got "[REDACTED]"`},
		{"admin:" + password + "@gateway.example.com", `got "[REDACTED]"`},
		{password + "@gateway.example.com/v1", `got "[REDACTED]"`},
		{"https:" + password, `got "[REDACTED]"`},
	} {
		_, err := Load(envOf(map[string]string{EnvDatabaseURL: "host=db", EnvEmbeddingBaseURL: tc.in}), ScopeFull)
		var errs Errors
		if !errors.As(err, &errs) || len(errs) != 1 || errs[0].Var != EnvEmbeddingBaseURL {
			t.Errorf("Load(%q) = %v, want one %s error", tc.in, err, EnvEmbeddingBaseURL)
			continue
		}
		if msg := errs[0].Error(); strings.Contains(msg, password) || !strings.Contains(msg, tc.want) {
			t.Errorf("Load(%q) error = %q, want it to contain %q and not the password", tc.in, msg, tc.want)
		}
	}
}

func TestRedactURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:pw@h/v1", "https://xxxxx@h/v1"},
		{"https://sk-proj-abc123@proxy.example/v1", "https://xxxxx@proxy.example/v1"},
		{"https://h/v1?key=sk-abc&api-version=1", "https://h/v1?api-version=xxxxx&key=xxxxx"},
		{"http://[::1]:11434/v1", "http://[::1]:11434/v1"},
		{"https://h/v1", "https://h/v1"},
		{"https://u:12#pw@h/v1", redacted},
		{"https://u:12?pw@h/v1", redacted},
		{"https://h/v1#frag", redacted},
		{"https://h/v1?key=a;b", redacted},
		{"https:user:pw@host", redacted},
		{"user:pw@host", redacted},
		{"sk-abc@host/v1", redacted},
		{"https:sk-abc", redacted},
	} {
		u, err := url.Parse(tc.in)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", tc.in, err)
		}
		if got := redactURL(u); got != tc.want {
			t.Errorf("redactURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := redactURL(nil); got != "" {
		t.Errorf("redactURL(nil) = %q, want \"\"", got)
	}
}

func TestEmbeddingFormatting(t *testing.T) {
	c, err := Load(envOf(map[string]string{
		EnvDatabaseURL:      "host=db",
		EnvEmbeddingBaseURL: "https://embed:pw@api.example.com/v1",
		EnvEmbeddingModel:   "text-embedding-3-small",
		EnvEmbeddingAPIKey:  "sk-abc",
	}), ScopeFull)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	e := c.Embedding
	for _, want := range []string{"base_url=https://xxxxx@api.example.com/v1", "model=text-embedding-3-small", "api_key=[REDACTED]"} {
		if !strings.Contains(e.String(), want) {
			t.Errorf("String() = %q, want it to contain %q", e.String(), want)
		}
	}
	if g := e.GoString(); !strings.HasPrefix(g, "config.Embedding{") {
		t.Errorf("GoString() = %q, want the config.Embedding{ prefix", g)
	}
	if k := e.LogValue().Kind(); k != slog.KindGroup {
		t.Errorf("LogValue().Kind() = %v, want group", k)
	}
}

func TestLoadAcceptsEncodedAndUnusualURLs(t *testing.T) {
	for _, tc := range []struct{ db, base string }{
		{"postgres://u:pw@[::1]:5432/x", "http://[::1]:11434/v1"},
		{"postgres://u:pw@h1:5432,h2:5432/x", "https://api.example.com/v1?api-version=1"},
		{"postgres://db", "https://u:pw@api.example.com/v1"},
		{"postgres://u:p%40ss%23w%3Fd@db/x", "https://api.example.com/v1/%40org"},
		{"postgres://u@db/x?application_name=me%40host", "http://ollama:11434/v1"},
		{"host=db\tdbname=x\nuser=u", "http://ollama:11434/v1"},
	} {
		if _, err := Load(envOf(map[string]string{EnvDatabaseURL: tc.db, EnvEmbeddingBaseURL: tc.base}), ScopeFull); err != nil {
			t.Errorf("Load(%q, %q): %v", tc.db, tc.base, err)
		}
	}
}

func TestRedactDatabaseURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"postgres://u:pw@db:5432/x?sslmode=disable", "postgres://u:xxxxx@db:5432/x?sslmode=disable"},
		{"postgres://u@db/x?sslmode=verify-full&sslpassword=pw", "postgres://u@db/x?sslmode=verify-full&sslpassword=xxxxx"},
		{"postgres://u@db/x?Password=pw", "postgres://u@db/x?Password=xxxxx"},
		{"postgres://u@db/x", "postgres://u@db/x"},
		{"host=db user=u sslpassword=pw dbname=x", "host=db user=u sslpassword=xxxxx dbname=x"},
		{"host=db PASSWORD='p w' dbname=x", "host=db PASSWORD=xxxxx dbname=x"},
		{"host=db\vpassword=pw", "host=db password=xxxxx"},
		{"host='my db' dbname=x", "host='my db' dbname=x"},
		{"host=db application_name='a\vb' password=pw", "host=db application_name='a\vb' password=xxxxx"},
		{"host=db\tdbname=x\nuser=u", "host=db dbname=x user=u"},
		{"postgres://u:pw@[::1]:5432/x", "postgres://u:xxxxx@[::1]:5432/x"},
		{"postgres://u:pw@h1:5432,h2:5432/x", "postgres://u:xxxxx@h1:5432,h2:5432/x"},
		{"postgres://db", "postgres://db"},
		{"postgres://u:p%40ss@db/x", "postgres://u:xxxxx@db/x"},
		{"postgres://u@db/x?password=pw;x", redacted},
		{"postgres://u@db/x?password=pw%zz", redacted},
		{"postgres://u:12#pw@db/x", redacted},
		{"postgres://u:12?pw@db/x", redacted},
		{"postgres://u:p/w@db/x", redacted},
		{"postgres://u@db/x\x00", redacted},
		{"host='db", redacted},
		{"host=db\x00password=pw", redacted},
	} {
		if got := redactDatabaseURL(tc.in); got != tc.want {
			t.Errorf("redactDatabaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLoadHTTPAddr(t *testing.T) {
	addr, err := LoadHTTPAddr(envOf(nil))
	if err != nil || addr != "127.0.0.1:8080" {
		t.Errorf("LoadHTTPAddr with the variable unset = %q, %v; want 127.0.0.1:8080", addr, err)
	}

	// The same value Load gives, for valid and invalid inputs alike.
	for _, v := range []string{"0.0.0.0:8080", ":9000", "[::1]:9000", "localhost:1234", "nope", "127.0.0.1", "127.0.0.1:0", ""} {
		addr, err := LoadHTTPAddr(envOf(map[string]string{EnvHTTPAddr: v}))
		c, loadErr := Load(envOf(map[string]string{EnvHTTPAddr: v, EnvDatabaseURL: testDBURL}), ScopeFull)
		if loadErr != nil {
			if err == nil {
				t.Errorf("%s=%q: Load fails (%v) but LoadHTTPAddr returns %q", EnvHTTPAddr, v, loadErr, addr)
				continue
			}
			fes := fieldErrors(t, err)
			if len(fes) != 1 || fes[0].Var != EnvHTTPAddr || addr != "" {
				t.Errorf("%s=%q: LoadHTTPAddr = %q, %v; want no address and one error naming %s", EnvHTTPAddr, v, addr, err, EnvHTTPAddr)
			}
			continue
		}
		if err != nil || addr != c.HTTPAddr {
			t.Errorf("%s=%q: LoadHTTPAddr = %q, %v; Load gives %q", EnvHTTPAddr, v, addr, err, c.HTTPAddr)
		}
	}
}
