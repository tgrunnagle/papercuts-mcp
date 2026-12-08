// Package kind holds the e2e kind tier (build tag e2e_kind): tests that drive
// the server with auth enabled against a real OIDC issuer, run by
// task test:e2e:kind (docs/design/mvp.md § 11). scripts/e2e-kind.sh creates a
// kind cluster running Postgres, the server, and Keycloak served over TLS with
// a certificate from a test CA the run generates, and forwards the server and
// Keycloak to loopback ports. The compose tiers, under test/e2e, run with
// auth off.
//
// The server's PAPERCUTS_AUTH_RESOURCE is the URL these tests dial, and its
// audience is the Keycloak client papercuts. The tests get tokens from
// Keycloak with the password grant, through its port forward, as the realm's
// static user and with the client papercuts-e2e, whose audience mapper puts
// papercuts in the aud of both the access token and the ID token:
//
//   - TestKindUnauthenticated: a request without a token gets 401 naming the
//     protected resource metadata, which names the dialed URL and the issuer.
//   - TestKindKeycloakToken: the access token's header typ is at+jwt (the
//     client turns on Keycloak's access.token.header.type.rfc9068); with it,
//     the harness completes the MCP handshake, files a papercut, and finds it;
//     the server's startup line names the lenient token profile, its request
//     log line for that call carries the token's sub, and no log line holds
//     the token.
//   - TestKindIDTokenRefused: the ID token of the same grant gets 401 with
//     error="invalid_token": the server's ID-token guard refuses its at_hash.
//   - TestKindTamperedToken: an access token with one byte of its signature
//     changed gets 401 with error="invalid_token".
//
// The script passes the server's URL as PAPERCUTS_E2E_URL, the issuer
// identifier as PAPERCUTS_E2E_ISSUER, Keycloak's forwarded realm URL as
// PAPERCUTS_E2E_ISSUER_URL, the test CA's certificate file as
// PAPERCUTS_E2E_CA, and the cluster's kubeconfig as KUBECONFIG, which the
// tests' kubectl reads. Without them every test fails rather than skips,
// naming task test:e2e:kind.
package kind
