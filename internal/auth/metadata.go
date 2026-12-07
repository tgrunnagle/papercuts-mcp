package auth

import (
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/tgrunnagle/papercuts-mcp/internal/config"
)

// ResourceName is the resource_name in the protected resource metadata.
const ResourceName = "papercuts-mcp"

// wellKnownPrefix starts every protected resource metadata path (RFC 9728
// § 3.1).
const wellKnownPrefix = "/.well-known/oauth-protected-resource"

// ResourceMetadata returns the protected resource metadata (RFC 9728) for
// cfg: the resource exactly as configured, the issuer as the one
// authorization server, the configured scopes, and header as the only bearer
// method.
func ResourceMetadata(cfg config.Auth) *oauthex.ProtectedResourceMetadata {
	return &oauthex.ProtectedResourceMetadata{
		Resource:               cfg.Resource,
		AuthorizationServers:   []string{cfg.Issuer},
		ScopesSupported:        cfg.Scopes,
		BearerMethodsSupported: []string{"header"},
		ResourceName:           ResourceName,
	}
}

// MetadataPath returns the decoded path the metadata for resource is served
// at: the well-known prefix with the resource's path inserted after it (RFC
// 9728 § 3.1), built as the go-sdk client builds it. A resource of
// https://h.example/papercuts/mcp gives
// /.well-known/oauth-protected-resource/papercuts/mcp. Clients refuse a
// document whose resource differs byte for byte from the resource the URL was
// built from, so only this path is served.
func MetadataPath(resource string) string {
	u, err := url.Parse(resource)
	if err != nil {
		return wellKnownPrefix
	}
	return wellKnownPrefix + "/" + strings.TrimLeft(u.Path, "/")
}

// MetadataURL returns the absolute URL of MetadataPath on resource's origin,
// the URL the 401 challenge names.
func MetadataURL(resource string) string {
	u, err := url.Parse(resource)
	if err != nil {
		return ""
	}
	m := url.URL{Scheme: u.Scheme, Host: u.Host, Path: MetadataPath(resource)}
	return m.String()
}
