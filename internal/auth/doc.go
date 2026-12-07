// Package auth makes the server an OAuth 2.1 resource server, as the MCP
// authorization specification requires of an HTTP MCP server
// (docs/design/mvp.md § 8.1): it discovers the authorization server's
// metadata, verifies JWT access tokens against the issuer's JWKS, and builds
// the protected resource metadata (RFC 9728) that points clients at the
// issuer. Within the module it depends only on internal/config.
package auth
