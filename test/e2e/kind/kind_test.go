//go:build e2e_kind

package kind

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// logTimeout bounds the wait for the server's log line of a call to show in
// kubectl logs.
const logTimeout = 30 * time.Second

// TestKindUnauthenticated checks the challenge a request without a token
// gets: 401, with a WWW-Authenticate naming the protected resource metadata,
// whose resource is the URL the test dials and whose one authorization server
// is Keycloak's issuer.
func TestKindUnauthenticated(t *testing.T) {
	u := tier.URL(t)
	issuer := env(t, "PAPERCUTS_E2E_ISSUER")
	status, challenge := post(t, "")
	if status != http.StatusUnauthorized {
		t.Fatalf("POST /mcp without a token: status = %d, want 401", status)
	}
	if e := challengeParam(challenge, "error"); e != "" {
		t.Errorf("WWW-Authenticate = %q: a request without a token gets no error code (RFC 6750 § 3.1), got %q", challenge, e)
	}
	metadataURL := challengeParam(challenge, "resource_metadata")
	if metadataURL == "" {
		t.Fatalf("WWW-Authenticate = %q, want a resource_metadata URL", challenge)
	}
	if !strings.HasPrefix(metadataURL, u+"/") {
		t.Errorf("resource_metadata = %q, want a URL on %s", metadataURL, u)
	}

	ctx, cancel := harness.Context()
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", metadataURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s: %s", metadataURL, resp.Status, body)
	}
	var md struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := json.Unmarshal(body, &md); err != nil {
		t.Fatalf("GET %s: decode: %v: %s", metadataURL, err, body)
	}
	if want := u + "/mcp"; md.Resource != want {
		t.Errorf("metadata resource = %q, want the URL the test dials, %q", md.Resource, want)
	}
	if !slices.Equal(md.AuthorizationServers, []string{issuer}) {
		t.Errorf("metadata authorization_servers = %q, want [%q]", md.AuthorizationServers, issuer)
	}
}

// TestKindKeycloakToken drives the server with a Keycloak access token typed
// at+jwt: the harness completes the MCP handshake, files a papercut with
// papercuts_report, and finds it with papercuts_search. The server's startup
// line names the lenient token profile, its request log line for that
// papercuts_report call carries the token's sub as subject, and no log line
// holds the token.
func TestKindKeycloakToken(t *testing.T) {
	tk := passwordGrant(t)
	// The realm's client types its access tokens (keycloak.yaml), so the
	// tier backs the README's claim that Keycloak issues at+jwt tokens.
	if h := header(t, tk.Access); h["typ"] != "at+jwt" {
		t.Fatalf("the access token's typ is not at+jwt, so the realm's client does not type its tokens: %s", describeHeader(h))
	}
	c := claims(t, tk.Access)
	sub, _ := c["sub"].(string)
	if sub == "" {
		t.Fatalf("the access token has no sub: %s", describe(c))
	}
	if !hasAudience(c, audience) {
		t.Fatalf("the access token's aud lacks %q: %s", audience, describe(c))
	}

	client := tier.WithBearer(tk.Access).Connect(t)
	if res := client.Session.InitializeResult(); res == nil || res.ServerInfo == nil || res.ServerInfo.Name != mcpserver.Name {
		t.Fatalf("handshake result = %+v, want server %q", res, mcpserver.Name)
	}
	repo := harness.RepoName(t)
	seed := client.Seed(map[string]any{
		"title":       "Kind tier files a papercut with a Keycloak token",
		"description": "Seeded by the e2e kind tier to check that a real issuer's access token authorizes MCP calls.",
		"context":     map[string]any{"repo_name": repo},
	})
	out := client.Call(mcpserver.SearchToolName, map[string]any{
		"query":          "Keycloak token",
		"context_filter": map[string]any{"repo_name": repo},
	})
	if ids := harness.IDs(harness.Results(t, out)); !slices.Equal(ids, []any{seed["id"]}) {
		t.Errorf("search results = %v, want only papercut %v", ids, seed["id"])
	}

	// The log line is written when the response is, so it can trail the call
	// in kubectl logs by a moment.
	var log string
	deadline := time.Now().Add(logTimeout)
	for {
		log = serverLogs(t)
		if reportLine(logLines(log), sub) {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("no %q line for tools/call %s with subject %q in the server log within %s", "mcp request", mcpserver.ReportToolName, sub, logTimeout)
			break
		}
		time.Sleep(time.Second)
	}
	if !startupLine(logLines(log), "lenient") {
		t.Errorf("no %q line with token_profile %q in the server log", "bearer token authentication enabled", "lenient")
	}
	sig := tk.Access[strings.LastIndex(tk.Access, ".")+1:]
	if strings.Contains(log, tk.Access) || strings.Contains(log, sig) {
		t.Error("the server log holds the access token")
	}
}

// reportLine reports whether the log has the request log line of a
// papercuts_report call by subject sub.
func reportLine(lines []map[string]any, sub string) bool {
	for _, l := range lines {
		if l["msg"] == "mcp request" && l["method"] == "tools/call" &&
			l["tool"] == mcpserver.ReportToolName && l["subject"] == sub {
			return true
		}
	}
	return false
}

// startupLine reports whether the log has the server's startup line for
// bearer token authentication, naming token profile profile.
func startupLine(lines []map[string]any, profile string) bool {
	for _, l := range lines {
		if l["msg"] == "bearer token authentication enabled" && l["token_profile"] == profile {
			return true
		}
	}
	return false
}

// TestKindIDTokenRefused sends the ID token of a password grant as a bearer
// token. It is issued for the server's audience and signed by the issuer, so
// only the server's ID-token guard refuses it: 401 with
// error="invalid_token".
func TestKindIDTokenRefused(t *testing.T) {
	tk := passwordGrant(t)
	c := claims(t, tk.ID)
	if _, ok := c["at_hash"]; !ok || !hasAudience(c, audience) {
		t.Fatalf("the ID token does not carry at_hash with aud %q, so a refusal would not show the ID-token guard: %s", audience, describe(c))
	}
	status, challenge := post(t, tk.ID)
	checkInvalidToken(t, "the ID token", status, challenge)
}

// TestKindTamperedToken sends a Keycloak access token with one byte of its
// signature changed: 401 with error="invalid_token".
func TestKindTamperedToken(t *testing.T) {
	tk := passwordGrant(t)
	i := strings.LastIndex(tk.Access, ".")
	sig, err := base64.RawURLEncoding.DecodeString(tk.Access[i+1:])
	if err != nil || len(sig) == 0 {
		t.Fatalf("decode the access token's signature: %v", err)
	}
	sig[len(sig)/2] ^= 0x01
	tampered := tk.Access[:i+1] + base64.RawURLEncoding.EncodeToString(sig)

	// The untouched token is accepted, so the refusal is the signature's.
	if status, _ := post(t, tk.Access); status != http.StatusOK {
		t.Fatalf("POST /mcp with the untouched access token: status = %d, want 200", status)
	}
	status, challenge := post(t, tampered)
	checkInvalidToken(t, "the tampered access token", status, challenge)
}
