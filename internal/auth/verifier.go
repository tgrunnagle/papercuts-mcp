package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// Leeway is the clock skew allowed on exp and nbf. The SDK's bearer
// middleware checks exp again, so its ClockSkew must be Leeway too.
const Leeway = 60 * time.Second

// RefreshInterval is the least time between two JWKS fetches. A token whose
// kid is not in the cached JWKS refreshes it only when the last fetch is at
// least this old.
const RefreshInterval = time.Minute

// fetchTimeout bounds one JWKS fetch.
const fetchTimeout = 10 * time.Second

// ErrUnavailable is the verifier's error when it could not check a token
// because the issuer's JWKS could not be fetched. It does not wrap
// mcpauth.ErrInvalidToken: the token may be valid, and the request gets 503
// rather than 401 so the client does not discard it.
var ErrUnavailable = errors.New("authorization server keys unavailable")

// allowedAlgs are the asymmetric JWS algorithms a token may use. none and the
// HMAC algorithms are refused at parse time.
var allowedAlgs = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.EdDSA,
}

// Options configures New.
type Options struct {
	// Client fetches the metadata and the JWKS. Nil means a client with a
	// 10 s timeout.
	Client *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Logger receives a warning when a JWKS fetch fails. Nil means none.
	Logger *slog.Logger
}

// Verifier checks JWT access tokens for one issuer and audience, under one
// token profile. Its Verify method is an mcpauth.TokenVerifier. It is safe
// for concurrent use.
type Verifier struct {
	issuer   string
	audience string
	// rfc9068 is true under config.TokenProfileRFC9068: typ must be at+jwt.
	rfc9068 bool
	jwksURI string
	client  *http.Client
	now     func() time.Time
	log     *slog.Logger

	// mu guards the cache below. It is never held across a fetch.
	mu        sync.RWMutex
	keys      []jose.JSONWebKey
	attempted bool      // a fetch has been tried
	lastFetch time.Time // when the last fetch was tried
	lastErr   error     // the last fetch's error, nil when it succeeded
	// fetching is closed when the fetch in flight ends; nil when none is.
	// A request that needs keys the cache lacks waits on it, or on its own
	// context, instead of starting another fetch.
	fetching chan struct{}
}

// New discovers cfg.Issuer's metadata (see Discover) within ctx and returns a
// verifier for cfg. The JWKS is fetched on the first verification.
func New(ctx context.Context, cfg config.Auth, o Options) (*Verifier, error) {
	o = o.withDefaults()
	md, err := Discover(ctx, o.Client, cfg.Issuer)
	if err != nil {
		return nil, err
	}
	return NewWithMetadata(cfg, md, o), nil
}

// NewWithMetadata returns a verifier for cfg that fetches keys from md's
// jwks_uri, without discovery.
func NewWithMetadata(cfg config.Auth, md *ServerMetadata, o Options) *Verifier {
	o = o.withDefaults()
	return &Verifier{
		issuer:   cfg.Issuer,
		audience: cfg.Audience,
		rfc9068:  cfg.TokenProfile == config.TokenProfileRFC9068,
		jwksURI:  md.JWKSURI,
		client:   o.Client,
		now:      o.Now,
		log:      o.Logger,
	}
}

// withDefaults fills in the zero fields of o.
func (o Options) withDefaults() Options {
	if o.Client == nil {
		o.Client = newClient()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// newClient is the default client for the metadata and the JWKS. It follows
// a redirect only to a URL that passes the issuer's own rule (https, or http
// with a loopback host), so a redirect cannot move a fetch to plain HTTP.
func newClient() *http.Client {
	return &http.Client{
		Timeout: fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if err := checkURL(req.URL.String()); err != nil {
				return fmt.Errorf("refusing redirect: %w", err)
			}
			return nil
		},
	}
}

// invalid returns the error for a refused token. Its text goes into the 401
// body the SDK writes, so reason is always a fixed string: never the token, a
// claim value, or a fetch error.
func invalid(reason string) error {
	return fmt.Errorf("%w: %s", mcpauth.ErrInvalidToken, reason)
}

// Verify checks token and returns its subject, scopes, and expiry. It
// accepts a token only when it is a compact JWS signed with an allowed
// algorithm by a key in the issuer's JWKS, its iss is the issuer, its aud
// contains the audience (one trailing "/" is insignificant), exp is present
// and nbf (when present) has passed, each with Leeway, sub is non-empty, and
// it does not look like an OIDC ID token: it has no nonce, at_hash, or c_hash
// claim, and its typ header passes the token profile's rule. Under the
// lenient profile (the default) typ may be missing, at+jwt, or JWT; under
// rfc9068 it must be at+jwt (RFC 9068 § 4). typ is checked before any key
// lookup, so a mistyped token never fetches the JWKS. Errors wrap
// mcpauth.ErrInvalidToken, except ErrUnavailable.
func (v *Verifier) Verify(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	jws, err := jose.ParseSignedCompact(token, allowedAlgs)
	if err != nil {
		return nil, invalid("not a JWS with an allowed algorithm")
	}
	h := jws.Signatures[0].Protected
	typ := h.ExtraHeaders[jose.HeaderType]
	if v.rfc9068 {
		if !atJWT(typ) {
			return nil, invalid("typ is not at+jwt")
		}
	} else if !accessTokenType(typ) {
		return nil, invalid("typ is not an access token type")
	}
	keys, err := v.keysFor(ctx, h.KeyID)
	if err != nil {
		return nil, err
	}
	var payload []byte
	for _, k := range keys {
		if k.Algorithm != "" && k.Algorithm != h.Algorithm {
			continue
		}
		if p, err := jws.Verify(k.Key); err == nil {
			payload = p
			break
		}
	}
	if payload == nil {
		return nil, invalid("signature does not verify")
	}
	return v.checkClaims(payload)
}

// checkClaims applies the claim rules to a verified payload.
func (v *Verifier) checkClaims(payload []byte) (*mcpauth.TokenInfo, error) {
	var c map[string]json.RawMessage
	d := json.NewDecoder(bytes.NewReader(payload))
	d.UseNumber()
	if err := d.Decode(&c); err != nil {
		return nil, invalid("claims are not a JSON object")
	}
	var iss string
	if !decodeString(c["iss"], &iss) || iss != v.issuer {
		return nil, invalid("wrong issuer")
	}
	aud, ok := stringOrList(c["aud"])
	if !ok || !oauthex.MatchesResource(aud, v.audience) {
		return nil, invalid("wrong audience")
	}
	now := v.now()
	exp, ok := numericDate(c["exp"])
	if !ok {
		return nil, invalid("no exp")
	}
	if now.After(exp.Add(Leeway)) {
		return nil, invalid("expired")
	}
	if raw, present := c["nbf"]; present {
		nbf, ok := numericDate(raw)
		if !ok {
			return nil, invalid("malformed nbf")
		}
		if nbf.Add(-Leeway).After(now) {
			return nil, invalid("not yet valid")
		}
	}
	var sub string
	if !decodeString(c["sub"], &sub) || sub == "" {
		return nil, invalid("no sub")
	}
	for _, k := range []string{"nonce", "at_hash", "c_hash"} {
		if _, present := c[k]; present {
			return nil, invalid("an ID token, not an access token")
		}
	}
	scopes, ok := tokenScopes(c)
	if !ok {
		return nil, invalid("malformed scope")
	}
	return &mcpauth.TokenInfo{Scopes: scopes, Expiration: exp, UserID: sub}, nil
}

// accessTokenType is the lenient profile's typ rule: a missing typ header,
// at+jwt, or JWT.
func accessTokenType(typ any) bool {
	if typ == nil {
		return true
	}
	s, ok := mediaType(typ)
	return ok && (s == "at+jwt" || s == "jwt")
}

// atJWT is the rfc9068 profile's typ rule: typ is present and at+jwt.
func atJWT(typ any) bool {
	s, ok := mediaType(typ)
	return ok && s == "at+jwt"
}

// mediaType returns a typ header that is a string, lowercased and without an
// application/ prefix (RFC 7515 § 4.1.9).
func mediaType(typ any) (string, bool) {
	s, ok := typ.(string)
	if !ok {
		return "", false
	}
	return strings.TrimPrefix(strings.ToLower(s), "application/"), true
}

func decodeString(raw json.RawMessage, s *string) bool {
	return raw != nil && json.Unmarshal(raw, s) == nil
}

// stringOrList decodes a claim that is a string or an array of strings.
func stringOrList(raw json.RawMessage) ([]string, bool) {
	if raw == nil {
		return nil, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}, true
	}
	var l []string
	if json.Unmarshal(raw, &l) == nil {
		return l, true
	}
	return nil, false
}

// numericDate decodes a JWT NumericDate: seconds since the epoch, possibly
// fractional.
func numericDate(raw json.RawMessage) (time.Time, bool) {
	if raw == nil {
		return time.Time{}, false
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return time.Time{}, false
	}
	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e12 {
		return time.Time{}, false
	}
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(frac*1e9)), true
}

// tokenScopes collects the scopes from scope (a space-separated string) and
// scp (an array, or a space-separated string as Entra sends it).
func tokenScopes(c map[string]json.RawMessage) ([]string, bool) {
	var out []string
	if raw, present := c["scope"]; present {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, false
		}
		out = append(out, strings.Fields(s)...)
	}
	if raw, present := c["scp"]; present {
		var s string
		var l []string
		switch {
		case json.Unmarshal(raw, &s) == nil:
			out = append(out, strings.Fields(s)...)
		case json.Unmarshal(raw, &l) == nil:
			out = append(out, l...)
		default:
			return nil, false
		}
	}
	return out, true
}

// keysFor returns the cached keys that may have signed a token with kid: the
// key with that kid, or every key when kid is empty. When there is none, it
// refreshes the JWKS, at most once per RefreshInterval, or waits for the
// fetch already in flight; a request whose context ends while it waits
// returns ErrUnavailable. A kid still unknown afterwards is an invalid
// token, unless the last fetch failed, when the verifier cannot tell and
// returns ErrUnavailable.
func (v *Verifier) keysFor(ctx context.Context, kid string) ([]jose.JSONWebKey, error) {
	v.mu.RLock()
	ks := match(v.keys, kid)
	v.mu.RUnlock()
	if len(ks) > 0 {
		return ks, nil
	}
	for {
		v.mu.Lock()
		// A fetch that ended while this request waited may have brought the
		// key, or used up this interval's fetch.
		if ks := match(v.keys, kid); len(ks) > 0 {
			v.mu.Unlock()
			return ks, nil
		}
		if wait := v.fetching; wait != nil {
			v.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ErrUnavailable
			}
		}
		if v.attempted && v.now().Sub(v.lastFetch) < RefreshInterval {
			lastErr := v.lastErr
			v.mu.Unlock()
			if lastErr != nil {
				return nil, ErrUnavailable
			}
			return nil, invalid("signing key not in the issuer's JWKS")
		}
		done := make(chan struct{})
		v.fetching = done
		v.attempted = true
		v.lastFetch = v.now()
		v.mu.Unlock()
		v.refresh(ctx, done)
	}
}

func match(keys []jose.JSONWebKey, kid string) []jose.JSONWebKey {
	if kid == "" {
		return keys
	}
	for _, k := range keys {
		if k.KeyID == kid {
			return []jose.JSONWebKey{k}
		}
	}
	return nil
}

// refresh fetches the JWKS for the fetch keysFor started, and closes done
// when it ends. The fetch outlives a cancelled request, so a client that hangs
// up does not cost every other request the refresh. On failure the cached
// keys stay.
func (v *Verifier) refresh(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	defer cancel()
	keys, err := v.fetchKeys(ctx)
	v.mu.Lock()
	v.lastErr = err
	if err == nil {
		v.keys = keys
	}
	v.fetching = nil
	close(done)
	v.mu.Unlock()
	if err != nil && v.log != nil {
		v.log.WarnContext(ctx, "cannot fetch the authorization server's JWKS; tokens signed by keys not cached get 503",
			slog.String("jwks_uri", v.jwksURI), slog.String("error", err.Error()))
	}
}

// fetchKeys GETs the JWKS and keeps its public signature keys. A key that does
// not parse, a private or symmetric key, and an encryption key are skipped.
func (v *Verifier) fetchKeys(ctx context.Context) ([]jose.JSONWebKey, error) {
	body, _, err := get(ctx, v.client, v.jwksURI)
	if err != nil {
		return nil, fmt.Errorf("GET jwks_uri: %w", err)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, errors.New("the JWKS is not a JSON object with keys")
	}
	var keys []jose.JSONWebKey
	for _, raw := range set.Keys {
		var k jose.JSONWebKey
		if k.UnmarshalJSON(raw) != nil || !k.Valid() || !k.IsPublic() || (k.Use != "" && k.Use != "sig") {
			continue
		}
		keys = append(keys, k)
	}
	return keys, nil
}
