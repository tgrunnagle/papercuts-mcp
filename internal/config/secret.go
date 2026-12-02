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
func (c Config) String() string {
	attrs := c.attrs()
	parts := make([]string, len(attrs))
	for i, a := range attrs {
		parts[i] = a.String()
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// GoString keeps %#v on the same redacted listing as String.
func (c Config) GoString() string { return "config.Config" + c.String() }

// LogValue logs the configuration as a group, with secrets redacted.
func (c Config) LogValue() slog.Value { return slog.GroupValue(c.attrs()...) }

func (c Config) attrs() []slog.Attr {
	publish := ""
	if c.PublishHost.IsValid() {
		publish = c.PublishHost.String()
	}
	baseURL := ""
	if c.Embedding.BaseURL != nil {
		baseURL = c.Embedding.BaseURL.Redacted()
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
		slog.Group("embedding",
			slog.Bool("enabled", c.Embedding.Enabled),
			slog.String("base_url", baseURL),
			slog.String("model", c.Embedding.Model),
			slog.Int("dimensions", c.Embedding.Dimensions),
			slog.Bool("request_dimensions", c.Embedding.RequestDimensions),
			slog.String("api_key", c.Embedding.APIKey.String()),
			slog.String("document_prefix", c.Embedding.DocumentPrefix),
			slog.String("query_prefix", c.Embedding.QueryPrefix),
			slog.Duration("timeout", c.Embedding.Timeout),
			slog.Duration("backfill_interval", c.Embedding.BackfillInterval),
		),
		slog.Float64("search_trigram_threshold", c.SearchTrigramThreshold),
		slog.Float64("dedup_vector_threshold", c.DedupVectorThreshold),
		slog.Float64("dedup_trigram_threshold", c.DedupTrigramThreshold),
		slog.Int("dedup_regression_window_days", c.DedupRegressionWindowDays),
	}
}

func isURLForm(s string) bool {
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// validDatabaseURL accepts what pgx accepts in shape: a postgres:// or
// postgresql:// URL, or a libpq keyword/value connection string.
func validDatabaseURL(s string) bool {
	if isURLForm(s) {
		u, err := url.Parse(s)
		if err != nil {
			return false
		}
		// url.Parse does not check the query, and pgx drops a pair it cannot
		// decode, so a malformed query would lose a parameter silently.
		_, err = url.ParseQuery(u.RawQuery)
		return err == nil
	}
	pairs, ok := parseKeywordValue(s)
	return ok && len(pairs) > 0
}

// secretKeys are the connection parameters that carry credentials: the user
// password and the passphrase for the client TLS key.
var secretKeys = map[string]bool{"password": true, "sslpassword": true}

func redactDatabaseURL(s string) string {
	if s == "" {
		return ""
	}
	if isURLForm(s) {
		u, err := url.Parse(s)
		if err != nil {
			return redacted
		}
		// u.Query drops pairs it cannot decode, which would leave a secret in
		// RawQuery unmasked, so an undecodable query hides the whole value.
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return redacted
		}
		masked := false
		for k := range q {
			if secretKeys[k] {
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
		if secretKeys[kv[0]] {
			v = "xxxxx"
		}
		parts[i] = kv[0] + "=" + quoteKeywordValue(v)
	}
	return strings.Join(parts, " ")
}

// parseKeywordValue parses a libpq "key=value key='quoted value'" string.
// Keys are letters, digits, and underscores; quoted values use backslash
// escapes.
func parseKeywordValue(s string) ([][2]string, bool) {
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
	if v != "" && !strings.ContainsAny(v, " \t\n\r'\\") {
		return v
	}
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	return "'" + r.Replace(v) + "'"
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
