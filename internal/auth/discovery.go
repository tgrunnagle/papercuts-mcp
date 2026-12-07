package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// maxDocumentSize bounds a metadata document or JWKS read from the issuer.
const maxDocumentSize = 1 << 20

// ServerMetadata is the part of the authorization server's metadata (RFC
// 8414, OpenID Connect Discovery) the verifier uses.
type ServerMetadata struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
}

// DiscoveryURLs returns the metadata URLs tried for issuer, in the order the
// MCP authorization specification gives. For an issuer with a path, such as
// https://idp.example/realms/x: the RFC 8414 § 3.1 path-inserted
// oauth-authorization-server document, the path-inserted openid-configuration
// document, then the openid-configuration document appended to the issuer.
// For an issuer without a path: oauth-authorization-server, then
// openid-configuration.
func DiscoveryURLs(issuer string) ([]string, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("issuer %q is not an absolute URL", issuer)
	}
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if path == "" {
		return []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}, nil
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + path,
		origin + "/.well-known/openid-configuration" + path,
		origin + path + "/.well-known/openid-configuration",
	}, nil
}

// Discover fetches issuer's metadata from the first of DiscoveryURLs that
// serves a document. A URL that answers anything but 200 with a JSON object
// moves on to the next. A document whose issuer differs from issuer, or that
// has no usable jwks_uri, fails at once: the issuer is misconfigured, and a
// later URL must not override what an earlier one said. ctx bounds the whole
// discovery.
func Discover(ctx context.Context, client *http.Client, issuer string) (*ServerMetadata, error) {
	urls, err := DiscoveryURLs(issuer)
	if err != nil {
		return nil, err
	}
	var tried []string
	for _, u := range urls {
		md, status, err := fetchMetadata(ctx, client, u)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("no metadata within the discovery budget (tried %s): %w", strings.Join(append(tried, u), ", "), ctxErr)
			}
			tried = append(tried, fmt.Sprintf("%s (%s)", u, status))
			continue
		}
		if md.Issuer != issuer {
			return nil, fmt.Errorf("the metadata at %s names issuer %q, not %q", u, md.Issuer, issuer)
		}
		if err := checkURL(md.JWKSURI); err != nil {
			return nil, fmt.Errorf("the metadata at %s has no usable jwks_uri: %w", u, err)
		}
		return md, nil
	}
	return nil, fmt.Errorf("no authorization server metadata found; tried %s", strings.Join(tried, ", "))
}

// fetchMetadata GETs one metadata URL. On failure status says what came back,
// for the error message.
func fetchMetadata(ctx context.Context, client *http.Client, u string) (_ *ServerMetadata, status string, _ error) {
	body, status, err := get(ctx, client, u)
	if err != nil {
		return nil, status, err
	}
	var md ServerMetadata
	if err := json.Unmarshal(body, &md); err != nil {
		return nil, "not a JSON metadata document", err
	}
	return &md, "", nil
}

// get GETs u and returns its body when the status is 200. On failure status
// names the HTTP status or the transport failure, never the body.
func get(ctx context.Context, client *http.Client, u string) (body []byte, status string, _ error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "bad URL", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "request failed", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDocumentSize))
		return nil, resp.Status, errors.New(resp.Status)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxDocumentSize+1))
	if err != nil {
		return nil, "read failed", err
	}
	if len(body) > maxDocumentSize {
		return nil, "larger than 1 MiB", errors.New("document larger than 1 MiB")
	}
	return body, "", nil
}

// checkURL applies the issuer's rule to a URL the issuer published: https, or
// http with a loopback host.
func checkURL(s string) error {
	u, err := url.Parse(s)
	switch {
	case s == "":
		return errors.New("it is missing")
	case err != nil || u.Host == "":
		return fmt.Errorf("%q is not an absolute URL", s)
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && config.IsLoopbackHost(u.Hostname()):
		return nil
	}
	return fmt.Errorf("%q is not https, or http with a loopback host", s)
}
