package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Environment variable names, as listed in docs/design/mvp.md § 9.
const (
	EnvHTTPAddr                  = "PAPERCUTS_HTTP_ADDR"
	EnvPublishHost               = "PAPERCUTS_PUBLISH_HOST"
	EnvDatabaseURL               = "PAPERCUTS_DATABASE_URL"
	EnvAutoMigrate               = "PAPERCUTS_AUTO_MIGRATE"
	EnvAllowedOrigins            = "PAPERCUTS_ALLOWED_ORIGINS"
	EnvLogLevel                  = "PAPERCUTS_LOG_LEVEL"
	EnvLogFormat                 = "PAPERCUTS_LOG_FORMAT"
	EnvRedact                    = "PAPERCUTS_REDACT"
	EnvEmbeddingEnabled          = "EMBEDDING_ENABLED"
	EnvEmbeddingBaseURL          = "EMBEDDING_BASE_URL"
	EnvEmbeddingModel            = "EMBEDDING_MODEL"
	EnvEmbeddingDimensions       = "EMBEDDING_DIMENSIONS"
	EnvEmbeddingRequestDims      = "EMBEDDING_REQUEST_DIMENSIONS"
	EnvEmbeddingAPIKey           = "EMBEDDING_API_KEY"
	EnvEmbeddingDocumentPrefix   = "EMBEDDING_DOCUMENT_PREFIX"
	EnvEmbeddingQueryPrefix      = "EMBEDDING_QUERY_PREFIX"
	EnvEmbeddingTimeout          = "EMBEDDING_TIMEOUT"
	EnvEmbeddingBackfillInterval = "EMBEDDING_BACKFILL_INTERVAL"
	EnvSearchTrigramThreshold    = "SEARCH_TRIGRAM_THRESHOLD"
	EnvDedupVectorThreshold      = "DEDUP_VECTOR_THRESHOLD"
	EnvDedupTrigramThreshold     = "DEDUP_TRIGRAM_THRESHOLD"
	EnvDedupRegressionWindowDays = "DEDUP_REGRESSION_WINDOW_DAYS"
	EnvAuthEnabled               = "PAPERCUTS_AUTH_ENABLED"
	EnvAuthIssuer                = "PAPERCUTS_AUTH_ISSUER"
	EnvAuthResource              = "PAPERCUTS_AUTH_RESOURCE"
	EnvAuthAudience              = "PAPERCUTS_AUTH_AUDIENCE"
	EnvAuthScopes                = "PAPERCUTS_AUTH_SCOPES"
	EnvAuthTokenProfile          = "PAPERCUTS_AUTH_TOKEN_PROFILE"
)

// MaxEmbeddingDimensions is the largest vector pgvector's HNSW index supports
// on the vector type (docs/design/mvp.md § 6.4).
const MaxEmbeddingDimensions = 2000

// Token profiles accepted by PAPERCUTS_AUTH_TOKEN_PROFILE: the rules a JWT
// access token must meet (docs/design/mvp.md § 8.1).
const (
	// TokenProfileLenient is the default: a typ header, when present, of
	// at+jwt or JWT.
	TokenProfileLenient = "lenient"
	// TokenProfileRFC9068 narrows the typ rule to at+jwt, as RFC 9068 § 4
	// requires of a resource server.
	TokenProfileRFC9068 = "rfc9068"
)

// Log formats accepted by PAPERCUTS_LOG_FORMAT.
const (
	LogFormatJSON = "json"
	LogFormatText = "text"
)

// Scope selects which groups of variables a command needs. Variables outside
// the scope are neither required nor validated, and their fields stay zero.
type Scope struct {
	// Database requires and validates PAPERCUTS_DATABASE_URL.
	Database bool
	// Embedding validates the EMBEDDING_* variables and fills Config.Embedding.
	Embedding bool
	// Auth validates the PAPERCUTS_AUTH_* variables and fills Config.Auth.
	// Only serve sets it.
	Auth bool
}

// Scopes used by the subcommands.
var (
	// ScopeBase is for commands that need neither the database nor the
	// embedder: healthcheck and version.
	ScopeBase = Scope{}
	// ScopeDatabase is for commands that talk to the database but not the
	// embedder: migrate down, migrate status, reindex.
	ScopeDatabase = Scope{Database: true}
	// ScopeFull is for migrate up and reembed.
	ScopeFull = Scope{Database: true, Embedding: true}
	// ScopeServe is for serve: ScopeFull plus the auth variables.
	ScopeServe = Scope{Database: true, Embedding: true, Auth: true}
)

// Config is the typed form of the environment. Its String, GoString, and
// LogValue methods never reveal the database password or the API key.
type Config struct {
	HTTPAddr string
	// PublishHost is the zero Addr when PAPERCUTS_PUBLISH_HOST is unset.
	PublishHost    netip.Addr
	DatabaseURL    Secret
	AutoMigrate    bool
	AllowedOrigins []string
	LogLevel       slog.Level
	LogFormat      string
	Redact         bool

	// Embedding is zero unless the scope includes Embedding.
	Embedding Embedding

	SearchTrigramThreshold    float64
	DedupVectorThreshold      float64
	DedupTrigramThreshold     float64
	DedupRegressionWindowDays int

	// Auth is zero unless the scope includes Auth.
	Auth Auth
}

// Auth holds the PAPERCUTS_AUTH_* variables. When Enabled is false the other
// fields are zero.
type Auth struct {
	Enabled bool
	// Issuer is the authorization server's issuer identifier, the iss claim.
	Issuer string
	// Resource is this server's canonical MCP endpoint URL.
	Resource string
	// Audience is the value a token's aud claim must contain; it defaults to
	// Resource.
	Audience string
	// Scopes are required on every request; empty when none are.
	Scopes []string
	// TokenProfile is TokenProfileLenient or TokenProfileRFC9068. Load sets
	// it; the zero value means TokenProfileLenient.
	TokenProfile string
}

// Embedding holds the EMBEDDING_* variables.
type Embedding struct {
	Enabled           bool
	BaseURL           *url.URL
	Model             string
	Dimensions        int
	RequestDimensions bool
	APIKey            Secret
	DocumentPrefix    string
	QueryPrefix       string
	Timeout           time.Duration
	BackfillInterval  time.Duration
}

// FieldError reports one invalid or missing variable.
type FieldError struct {
	Var    string
	Reason string
}

func (e *FieldError) Error() string { return e.Var + ": " + e.Reason }

// Errors is every FieldError found by one Load, in variable-table order.
// errors.As finds each *FieldError through Unwrap.
type Errors []*FieldError

func (es Errors) Error() string {
	lines := make([]string, len(es))
	for i, e := range es {
		lines[i] = e.Error()
	}
	return strings.Join(lines, "\n")
}

// Unwrap returns the individual field errors.
func (es Errors) Unwrap() []error {
	out := make([]error, len(es))
	for i, e := range es {
		out[i] = e
	}
	return out
}

// Load reads the configuration through lookup (os.LookupEnv in production)
// and validates the variables scope selects. A variable that is set, even to
// the empty string, is validated as given; only an unset variable takes its
// default. On failure the returned error is an Errors holding every problem.
func Load(lookup func(string) (string, bool), scope Scope) (*Config, error) {
	p := parser{lookup: lookup}
	c := &Config{}
	// Parse in the order of the § 9 table, so errors come out in that order.
	c.HTTPAddr = p.hostPort(EnvHTTPAddr, DefaultHTTPAddr)
	c.PublishHost = p.publishHost()
	if scope.Database {
		c.DatabaseURL = p.databaseURL()
	}
	c.AutoMigrate = p.boolean(EnvAutoMigrate, true)
	c.AllowedOrigins = p.origins(EnvAllowedOrigins, "http://localhost:*,http://127.0.0.1:*")
	c.LogLevel = p.logLevel()
	c.LogFormat = p.oneOf(EnvLogFormat, LogFormatJSON, LogFormatJSON, LogFormatText)
	if scope.Embedding {
		c.Embedding = Embedding{
			Enabled:           p.boolean(EnvEmbeddingEnabled, true),
			BaseURL:           p.httpURL(EnvEmbeddingBaseURL, "http://ollama:11434/v1"),
			Model:             p.nonEmpty(EnvEmbeddingModel, "nomic-embed-text"),
			Dimensions:        p.dimensions(),
			RequestDimensions: p.boolean(EnvEmbeddingRequestDims, false),
			APIKey:            NewSecret(p.str(EnvEmbeddingAPIKey, "")),
			DocumentPrefix:    p.str(EnvEmbeddingDocumentPrefix, "search_document: "),
			QueryPrefix:       p.str(EnvEmbeddingQueryPrefix, "search_query: "),
			Timeout:           p.positiveDuration(EnvEmbeddingTimeout, 5*time.Second),
			BackfillInterval:  p.positiveDuration(EnvEmbeddingBackfillInterval, 30*time.Second),
		}
	}
	c.SearchTrigramThreshold = p.unitInterval(EnvSearchTrigramThreshold, 0.3)
	c.DedupVectorThreshold = p.unitInterval(EnvDedupVectorThreshold, 0.85)
	c.DedupTrigramThreshold = p.unitInterval(EnvDedupTrigramThreshold, 0.6)
	c.DedupRegressionWindowDays = p.minInt(EnvDedupRegressionWindowDays, 90, 1)
	c.Redact = p.boolean(EnvRedact, true)
	if scope.Auth {
		c.Auth = p.auth()
	}
	if len(p.errs) > 0 {
		return nil, p.errs
	}
	return c, nil
}

// DefaultHTTPAddr is PAPERCUTS_HTTP_ADDR's default, for Load and LoadHTTPAddr.
const DefaultHTTPAddr = "127.0.0.1:8080"

// LoadHTTPAddr reads and validates PAPERCUTS_HTTP_ADDR alone, with the same
// default and rule as Load. It is for the healthcheck subcommand, which must
// not fail on any other variable (docs/design/mvp.md § 10). On failure the
// error is an Errors naming the variable.
func LoadHTTPAddr(lookup func(string) (string, bool)) (string, error) {
	p := parser{lookup: lookup}
	addr := p.hostPort(EnvHTTPAddr, DefaultHTTPAddr)
	if len(p.errs) > 0 {
		return "", p.errs
	}
	return addr, nil
}

type parser struct {
	lookup func(string) (string, bool)
	errs   Errors
}

func (p *parser) fail(name, format string, args ...any) {
	p.errs = append(p.errs, &FieldError{Var: name, Reason: fmt.Sprintf(format, args...)})
}

func (p *parser) str(name, def string) string {
	if v, ok := p.lookup(name); ok {
		return v
	}
	return def
}

func (p *parser) nonEmpty(name, def string) string {
	v := p.str(name, def)
	if v == "" {
		p.fail(name, "must not be empty")
	}
	return v
}

func (p *parser) boolean(name string, def bool) bool {
	v, ok := p.lookup(name)
	if !ok {
		return def
	}
	switch v {
	case "true":
		return true
	case "false":
		return false
	}
	p.fail(name, "must be true or false, got %q", v)
	return def
}

func (p *parser) oneOf(name, def string, allowed ...string) string {
	v := p.str(name, def)
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	p.fail(name, "must be one of %s, got %q", strings.Join(allowed, ", "), v)
	return def
}

func (p *parser) logLevel() slog.Level {
	switch p.oneOf(EnvLogLevel, "info", "debug", "info", "warn", "error") {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func (p *parser) hostPort(name, def string) string {
	v := p.str(name, def)
	if _, port, err := net.SplitHostPort(v); err != nil || !validPort(port) {
		p.fail(name, "must be host:port with a port from 1 to 65535, got %q", v)
	}
	return v
}

func (p *parser) publishHost() netip.Addr {
	v, ok := p.lookup(EnvPublishHost)
	if !ok {
		return netip.Addr{}
	}
	a, err := netip.ParseAddr(v)
	if err != nil {
		p.fail(EnvPublishHost, "must be an IP address such as 127.0.0.1 (not a hostname such as localhost), got %q", v)
	}
	return a
}

func (p *parser) databaseURL() Secret {
	v, ok := p.lookup(EnvDatabaseURL)
	if !ok || v == "" {
		p.fail(EnvDatabaseURL, "is required")
		return Secret{}
	}
	// The value can hold a password, so no reason below quotes it.
	if !validDatabaseURL(v) {
		p.fail(EnvDatabaseURL, "must be a postgres:// or postgresql:// URL or a libpq keyword/value string such as \"host=db dbname=papercuts\"; in a URL, percent-encode any '#', '?', '/', or '@' in the user name, password, or parameters")
	}
	return NewSecret(v)
}

func (p *parser) httpURL(name, def string) *url.URL {
	v := p.str(name, def)
	u, err := url.Parse(v)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && !atAfterHost(v) {
		return u
	}
	// The value can carry credentials, so a reason quotes only its redacted
	// form, and never err, which embeds the input.
	switch {
	case err != nil:
		p.fail(name, "must be an http:// or https:// URL; the value does not parse")
	case atAfterHost(v):
		p.fail(name, "must not contain an '@' after the host; percent-encode any '/', '?', '#', or '@' anywhere in the URL, including its user name, password, path, and query")
	default:
		p.fail(name, "must be an http:// or https:// URL with a host, got %q", redactURL(u))
	}
	return nil
}

// auth parses the PAPERCUTS_AUTH_* variables. With auth disabled only
// PAPERCUTS_AUTH_ENABLED is read.
func (p *parser) auth() Auth {
	if !p.boolean(EnvAuthEnabled, false) {
		return Auth{}
	}
	a := Auth{
		Enabled:  true,
		Issuer:   p.authURL(EnvAuthIssuer, false),
		Resource: p.authURL(EnvAuthResource, true),
	}
	a.Audience = a.Resource
	if v, ok := p.lookup(EnvAuthAudience); ok {
		if v == "" {
			p.fail(EnvAuthAudience, "must not be empty; unset it to use %s", EnvAuthResource)
		}
		a.Audience = v
	}
	a.Scopes = p.scopes(EnvAuthScopes)
	a.TokenProfile = p.oneOf(EnvAuthTokenProfile, TokenProfileLenient, TokenProfileLenient, TokenProfileRFC9068)
	return a
}

// authURL reads a required issuer or resource URL: https, or http with a
// loopback host, with a host and no userinfo, query, or fragment. needPath
// also requires a path other than "/".
func (p *parser) authURL(name string, needPath bool) string {
	v, ok := p.lookup(name)
	if !ok || v == "" {
		p.fail(name, "is required when %s=true", EnvAuthEnabled)
		return ""
	}
	const want = "must be an https:// URL, or an http:// URL with a loopback host"
	// A userinfo can hold a password, so that reason does not quote the value.
	if strings.Contains(v, "@") {
		p.fail(name, "must not contain userinfo ('@')")
		return ""
	}
	u, err := url.Parse(v)
	switch {
	case err != nil:
		p.fail(name, "%s, got %q, which does not parse", want, v)
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		p.fail(name, "%s with a host, got %q", want, v)
	case u.Scheme != "https" && (u.Scheme != "http" || !IsLoopbackHost(u.Hostname())):
		p.fail(name, "%s, got %q", want, v)
	case u.RawQuery != "" || u.ForceQuery:
		p.fail(name, "must not have a query, got %q", v)
	case strings.Contains(v, "#"):
		p.fail(name, "must not have a fragment, got %q", v)
	case needPath && (u.Path == "" || u.Path == "/"):
		p.fail(name, "must have a path, such as https://papercuts.example/mcp, got %q", v)
	default:
		return v
	}
	return ""
}

// IsLoopbackHost reports whether h, a host without its port, is "localhost"
// (in any case) or a loopback IP literal. It is the one loopback rule for
// binds and for the auth URLs.
func IsLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.Unmap().IsLoopback()
}

// scopes reads a space- or comma-separated list of OAuth scope names (RFC 6749
// § 3.3), dropping empty entries and repeats.
func (p *parser) scopes(name string) []string {
	v := p.str(name, "")
	var out []string
	for _, s := range strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' }) {
		if !validScopeToken(s) {
			p.fail(name, "entry %q: a scope name is printable ASCII without spaces, '\"', or '\\'", s)
			continue
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// validScopeToken accepts RFC 6749's scope-token: %x21 / %x23-5B / %x5D-7E.
func validScopeToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return s != ""
}

func (p *parser) dimensions() int {
	const name = EnvEmbeddingDimensions
	v := p.str(name, "768")
	n, err := strconv.Atoi(v)
	switch {
	case err != nil || n < 1:
		p.fail(name, "must be an integer from 1 to %d, got %q", MaxEmbeddingDimensions, v)
	case n > MaxEmbeddingDimensions:
		p.fail(name, "must be at most %d, pgvector's HNSW index limit, got %d; for a model with larger output, set a supported size here and %s=true so the embedder shortens its vectors",
			MaxEmbeddingDimensions, n, EnvEmbeddingRequestDims)
	}
	return n
}

func (p *parser) minInt(name string, def, lo int) int {
	v, ok := p.lookup(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo {
		p.fail(name, "must be an integer of at least %d, got %q", lo, v)
		return def
	}
	return n
}

func (p *parser) positiveDuration(name string, def time.Duration) time.Duration {
	v, ok := p.lookup(name)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		p.fail(name, "must be a positive duration such as 5s or 1m, got %q", v)
		return def
	}
	return d
}

func (p *parser) unitInterval(name string, def float64) float64 {
	v, ok := p.lookup(name)
	if !ok {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || f <= 0 || f > 1 {
		p.fail(name, "must be a number greater than 0 and at most 1, got %q", v)
		return def
	}
	return f
}

func (p *parser) origins(name, def string) []string {
	v := p.str(name, def)
	var out []string
	for _, o := range strings.Split(v, ",") {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if err := validOrigin(o); err != nil {
			p.fail(name, "entry %q: %v", o, err)
			continue
		}
		out = append(out, o)
	}
	return out
}

func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// validOrigin accepts scheme://host, scheme://host:port, and scheme://host:*.
func validOrigin(o string) error {
	const want = "must be scheme://host with an optional :port or :*"
	scheme, rest, ok := strings.Cut(o, "://")
	if !ok || !validScheme(scheme) || rest == "" || strings.ContainsAny(rest, "/?#@") {
		return errors.New(want)
	}
	host, port := rest, ""
	if h, p, err := net.SplitHostPort(rest); err == nil {
		host, port = h, p
		if port != "*" && !validPort(port) {
			return errors.New(want)
		}
	} else if strings.HasPrefix(rest, "[") {
		// A bare bracketed IPv6 literal without a port.
		if !strings.HasSuffix(rest, "]") {
			return errors.New(want)
		}
		host = rest[1 : len(rest)-1]
	} else if strings.Contains(rest, ":") {
		return errors.New(want)
	}
	if host == "" {
		return errors.New(want)
	}
	if strings.Contains(rest, "[") {
		if _, err := netip.ParseAddr(host); err != nil {
			return errors.New(want)
		}
		return nil
	}
	if !validHostname(host) {
		return errors.New(want)
	}
	return nil
}

func validScheme(s string) bool {
	if s == "" || !isLetter(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !isLetter(c) && !isDigit(c) && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// validHostname accepts DNS names and IPv4 literals: dot-separated labels of
// letters, digits, and inner hyphens.
func validHostname(h string) bool {
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !isLetter(c) && !isDigit(c) && c != '-' {
				return false
			}
		}
	}
	return true
}

func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
