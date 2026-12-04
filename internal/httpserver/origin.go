package httpserver

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// origin is one parsed scheme://host[:port] value. port is empty when the
// value names none, and "*" in an allow-list entry that accepts any port.
type origin struct {
	scheme, host, port string
}

// parseOrigin splits s, an Origin header value or a PAPERCUTS_ALLOWED_ORIGINS
// entry, into its parts. It accepts exactly scheme://host with an optional
// :port, and :* only when wildcard is true. Scheme and host are lowercased,
// because both compare case-insensitively.
func parseOrigin(s string, wildcard bool) (origin, bool) {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || scheme == "" || rest == "" || strings.ContainsAny(rest, "/?#@") {
		return origin{}, false
	}
	o := origin{scheme: strings.ToLower(scheme), host: rest}
	if h, p, err := net.SplitHostPort(rest); err == nil {
		o.host, o.port = h, p
		if !validPort(p) && (p != "*" || !wildcard) {
			return origin{}, false
		}
	} else if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
		o.host = rest[1 : len(rest)-1]
	} else if strings.ContainsAny(rest, ":[]") {
		return origin{}, false
	}
	if o.host == "" || strings.Contains(o.host, "*") {
		return origin{}, false
	}
	o.host = strings.ToLower(o.host)
	return o, true
}

func validPort(p string) bool {
	if p == "" || len(p) > 5 {
		return false
	}
	n := 0
	for _, c := range p {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n >= 1 && n <= 65535
}

// effectivePort is the port a browser connects to: the explicit one, or the
// scheme's default, which browsers leave out of the Origin header.
func (o origin) effectivePort() string {
	if o.port != "" {
		return o.port
	}
	switch o.scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// originPolicy is the parsed PAPERCUTS_ALLOWED_ORIGINS list.
type originPolicy []origin

// newOriginPolicy parses the allow list. Matching is exact on scheme and host.
// An entry without a port matches the origin without one and the origin with
// the scheme's default port; an entry with :* matches any port or none.
func newOriginPolicy(entries []string) (originPolicy, error) {
	p := make(originPolicy, 0, len(entries))
	for _, e := range entries {
		o, ok := parseOrigin(e, true)
		if !ok {
			return nil, fmt.Errorf("allowed origin %q: must be scheme://host with an optional :port or :*", e)
		}
		p = append(p, o)
	}
	return p, nil
}

// allows reports whether the Origin header value h is in the list. "null",
// and anything else that does not parse as an origin, is refused.
func (p originPolicy) allows(h string) bool {
	o, ok := parseOrigin(h, false)
	if !ok {
		return false
	}
	for _, a := range p {
		if a.scheme != o.scheme || a.host != o.host {
			continue
		}
		if a.port == "*" || a.effectivePort() == o.effectivePort() {
			return true
		}
	}
	return false
}

// checkOrigin refuses, with 403 and without calling next, a request whose
// Origin header is not in p. This is the DNS-rebinding defence the MCP spec
// requires of local servers (docs/design/mvp.md § 8.1). A request without an
// Origin header, which is what CLI clients send, is let through; that is safe
// only because /mcp answers nothing but POST.
func checkOrigin(p originPolicy, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if vs, ok := r.Header["Origin"]; ok && (len(vs) != 1 || !p.allows(vs[0])) {
			markError(r.Context(), "forbidden_origin")
			http.Error(w, "Forbidden: origin not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
