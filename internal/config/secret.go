package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

const redacted = "[REDACTED]"

// Secret is a string that formats, logs, and marshals as [REDACTED]. Call
// Reveal to get the value. The value sits behind a pointer because fmt
// prints a nested string field for verbs such as %d without calling String,
// but never follows a nested pointer.
type Secret struct{ v *string }

// NewSecret wraps s.
func NewSecret(s string) Secret { return Secret{v: &s} }

// Reveal returns the secret value, or "" for the zero Secret.
func (s Secret) Reveal() string {
	if s.v == nil {
		return ""
	}
	return *s.v
}

func (s Secret) String() string {
	if s.Reveal() == "" {
		return ""
	}
	return redacted
}

// GoString keeps %#v from printing the value.
func (s Secret) GoString() string { return fmt.Sprintf("config.Secret(%q)", s.String()) }

// LogValue keeps slog handlers from printing the value.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText keeps encoding/json and similar encoders from printing the value.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// RedactedDatabaseURL returns the database URL with any password replaced, so
// the host and database can be logged.
func (c Config) RedactedDatabaseURL() string { return redactDatabaseURL(c.DatabaseURL.Reveal()) }

// String lists every field, with secrets redacted.
func (c Config) String() string { return listAttrs(c.attrs()) }

// GoString keeps %#v on the same redacted listing as String.
func (c Config) GoString() string { return "config.Config" + c.String() }

// LogValue logs the configuration as a group, with secrets redacted.
func (c Config) LogValue() slog.Value { return slog.GroupValue(c.attrs()...) }

func (c Config) attrs() []slog.Attr {
	publish := ""
	if c.PublishHost.IsValid() {
		publish = c.PublishHost.String()
	}
	return []slog.Attr{
		slog.String("http_addr", c.HTTPAddr),
		slog.String("publish_host", publish),
		slog.String("database_url", c.RedactedDatabaseURL()),
		slog.Bool("auto_migrate", c.AutoMigrate),
		slog.String("allowed_origins", strings.Join(c.AllowedOrigins, ",")),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("log_format", c.LogFormat),
		slog.Bool("redact", c.Redact),
		{Key: "embedding", Value: c.Embedding.LogValue()},
		slog.Float64("search_trigram_threshold", c.SearchTrigramThreshold),
		slog.Float64("dedup_vector_threshold", c.DedupVectorThreshold),
		slog.Float64("dedup_trigram_threshold", c.DedupTrigramThreshold),
		slog.Int("dedup_regression_window_days", c.DedupRegressionWindowDays),
		{Key: "auth", Value: c.Auth.LogValue()},
	}
}

// String lists every auth setting; none is secret.
func (a Auth) String() string { return listAttrs(a.attrs()) }

// LogValue logs the auth settings as a group.
func (a Auth) LogValue() slog.Value { return slog.GroupValue(a.attrs()...) }

func (a Auth) attrs() []slog.Attr {
	return []slog.Attr{
		slog.Bool("enabled", a.Enabled),
		slog.String("issuer", a.Issuer),
		slog.String("resource", a.Resource),
		slog.String("audience", a.Audience),
		slog.String("scopes", strings.Join(a.Scopes, " ")),
		slog.String("token_profile", a.TokenProfile),
	}
}

// String lists every field, with the API key and any base URL password
// redacted.
func (e Embedding) String() string { return listAttrs(e.attrs()) }

// GoString keeps %#v on the same redacted listing as String.
func (e Embedding) GoString() string { return "config.Embedding" + e.String() }

// LogValue logs the embedding settings as a group, with secrets redacted.
func (e Embedding) LogValue() slog.Value { return slog.GroupValue(e.attrs()...) }

func (e Embedding) attrs() []slog.Attr {
	return []slog.Attr{
		slog.Bool("enabled", e.Enabled),
		slog.String("base_url", redactURL(e.BaseURL)),
		slog.String("model", e.Model),
		slog.Int("dimensions", e.Dimensions),
		slog.Bool("request_dimensions", e.RequestDimensions),
		slog.String("api_key", e.APIKey.String()),
		slog.String("document_prefix", e.DocumentPrefix),
		slog.String("query_prefix", e.QueryPrefix),
		slog.Duration("timeout", e.Timeout),
		slog.Duration("backfill_interval", e.BackfillInterval),
	}
}

func listAttrs(attrs []slog.Attr) string {
	parts := make([]string, len(attrs))
	for i, a := range attrs {
		parts[i] = a.String()
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// redactURL masks the whole userinfo (a token can be passed as the user
// name) and every query value (some gateways take keys there), and hides the
// whole URL when part of a password may sit outside the userinfo or the
// query does not decode.
func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	// Check the shape before rewriting: re-encoding the query would turn a
	// stray '@' into %40 and hide it from atAfterHost. An opaque URL (a
	// scheme without "//", such as "https:user:pw@host" or "user:pw@host")
	// and any '@' outside a parsed userinfo carry credentials Redacted does
	// not mask.
	s := u.Redacted()
	if u.Opaque != "" || (u.User == nil && strings.Contains(s, "@")) ||
		atAfterHost(s) || strings.Contains(s, "#") {
		return redacted
	}
	c := *u
	if c.User != nil {
		c.User = url.User("xxxxx")
	}
	if c.RawQuery != "" {
		q, err := url.ParseQuery(c.RawQuery)
		if err != nil {
			return redacted
		}
		for k := range q {
			q.Set(k, "xxxxx")
		}
		c.RawQuery = q.Encode()
	}
	return c.String()
}

// atAfterHost reports whether the URL s has an '@' after its host. An
// unencoded '/', '?', or '#' in a password moves the '@' that ends the
// userinfo, and the password with it, into the path, query, or fragment,
// where url.URL.Redacted does not mask it.
func atAfterHost(s string) bool {
	_, rest, ok := strings.Cut(s, "://")
	if !ok {
		rest = s
	}
	i := strings.IndexAny(rest, "/?#")
	return i >= 0 && strings.Contains(rest[i:], "@")
}

func isURLForm(s string) bool {
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// validDatabaseURL accepts what pgx accepts in shape: a postgres:// or
// postgresql:// URL, or a libpq keyword/value connection string.
func validDatabaseURL(s string) bool {
	if isURLForm(s) {
		_, _, ok := parseDatabaseURL(s)
		return ok
	}
	pairs, ok := parseKeywordValue(s)
	return ok && len(pairs) > 0
}

// parseDatabaseURL parses the URL form and its query. It fails closed: any
// shape where the redactor could misplace the password fails, so callers
// reject or fully hide it. That is a control byte, a '#', an '@' after the
// host (see atAfterHost), or a query that does not decode (pgx drops such a
// pair, and url.URL.Query would leave it unmasked in RawQuery).
func parseDatabaseURL(s string) (*url.URL, url.Values, bool) {
	if hasControl(s) || strings.Contains(s, "#") || atAfterHost(s) {
		return nil, nil, false
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, nil, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, nil, false
	}
	return u, q, true
}

// secretKeys are the connection parameters that carry credentials: the user
// password and the passphrase for the client TLS key. Keys are matched
// case-insensitively: pgx would not read "PASSWORD", but its value is still
// the operator's credential.
var secretKeys = map[string]bool{"password": true, "sslpassword": true}

func isSecretKey(k string) bool { return secretKeys[strings.ToLower(k)] }

func redactDatabaseURL(s string) string {
	if s == "" {
		return ""
	}
	if isURLForm(s) {
		u, q, ok := parseDatabaseURL(s)
		if !ok {
			return redacted
		}
		masked := false
		for k := range q {
			if isSecretKey(k) {
				q.Set(k, "xxxxx")
				masked = true
			}
		}
		if masked {
			u.RawQuery = q.Encode()
		}
		return u.Redacted()
	}
	pairs, ok := parseKeywordValue(s)
	if !ok {
		return redacted
	}
	parts := make([]string, len(pairs))
	for i, kv := range pairs {
		v := kv[1]
		if isSecretKey(kv[0]) {
			v = "xxxxx"
		}
		parts[i] = kv[0] + "=" + quoteKeywordValue(v)
	}
	return strings.Join(parts, " ")
}

// parseKeywordValue parses a libpq "key=value key='quoted value'" string.
// Keys are letters, digits, and underscores; quoted values use backslash
// escapes. A control byte other than the whitespace pgx splits on fails the
// parse.
func parseKeywordValue(s string) ([][2]string, bool) {
	for i := 0; i < len(s); i++ {
		if isControl(s[i]) && !isSpace(s[i]) {
			return nil, false
		}
	}
	var pairs [][2]string
	i := 0
	skipSpace := func() {
		for i < len(s) && isSpace(s[i]) {
			i++
		}
	}
	for {
		skipSpace()
		if i == len(s) {
			return pairs, true
		}
		start := i
		for i < len(s) && (isLetter(s[i]) || isDigit(s[i]) || s[i] == '_') {
			i++
		}
		key := s[start:i]
		skipSpace()
		if key == "" || i == len(s) || s[i] != '=' {
			return nil, false
		}
		i++
		skipSpace()
		var val strings.Builder
		if i < len(s) && s[i] == '\'' {
			i++
			closed := false
			for i < len(s) {
				c := s[i]
				i++
				if c == '\\' && i < len(s) {
					val.WriteByte(s[i])
					i++
					continue
				}
				if c == '\'' {
					closed = true
					break
				}
				val.WriteByte(c)
			}
			if !closed {
				return nil, false
			}
		} else {
			for i < len(s) && !isSpace(s[i]) {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				val.WriteByte(s[i])
				i++
			}
		}
		pairs = append(pairs, [2]string{key, val.String()})
	}
}

func quoteKeywordValue(v string) string {
	if v != "" && !strings.ContainsFunc(v, func(r rune) bool {
		return r < 0x80 && isSpace(byte(r)) || r == '\'' || r == '\\'
	}) {
		return v
	}
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	return "'" + r.Replace(v) + "'"
}

// isSpace matches pgx's keyword/value separators.
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

func isControl(c byte) bool { return c < 0x20 || c == 0x7f }

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if isControl(s[i]) {
			return true
		}
	}
	return false
}
