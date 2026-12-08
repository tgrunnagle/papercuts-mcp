//go:build e2e_kind

package kind

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// tier is this package's tier: the kind cluster task test:e2e:kind deploys.
var tier = harness.Kind

// The realm test/e2e/kind/manifests/keycloak.yaml imports: the client the
// tests get tokens with, its secret, the static user, and the client whose ID
// the server takes as its audience.
const (
	testClientID     = "papercuts-e2e"
	testClientSecret = "papercuts-e2e-client-only"
	testUser         = "e2e"
	testPassword     = "papercuts-e2e-only"
	audience         = "papercuts"
)

// namespace and deployment locate the server in the cluster.
const (
	namespace  = "papercuts"
	deployment = "deploy/papercuts"
)

// env returns the variable scripts/e2e-kind.sh sets, failing the test,
// naming the tier's target, when it is unset.
func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set: the kind tier drives a kind cluster; run it with %s", name, tier.Target)
	}
	return v
}

// tokens is the response of one password grant.
type tokens struct {
	Access string `json:"access_token"`
	ID     string `json:"id_token"`
}

// passwordGrant gets tokens from Keycloak with the password grant, as the
// realm's static user, through Keycloak's port forward. The connection
// trusts only the run's test CA.
func passwordGrant(t *testing.T) tokens {
	t.Helper()
	realm := env(t, "PAPERCUTS_E2E_ISSUER_URL")
	pem, err := os.ReadFile(env(t, "PAPERCUTS_E2E_CA"))
	if err != nil {
		t.Fatalf("read the test CA: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("the test CA file holds no PEM certificate")
	}
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
	form := url.Values{
		"grant_type": {"password"},
		"username":   {testUser},
		"password":   {testPassword},
		"scope":      {"openid"},
	}
	req, err := http.NewRequest(http.MethodPost, realm+"/protocol/openid-connect/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(testClientID, testClientSecret)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("password grant: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("password grant: read the response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("password grant: %s: %s", resp.Status, body)
	}
	var tk tokens
	if err := json.Unmarshal(body, &tk); err != nil {
		t.Fatalf("password grant: decode the response: %v", err)
	}
	if tk.Access == "" || tk.ID == "" {
		t.Fatal("password grant: the response lacks an access token or an ID token")
	}
	return tk
}

// claims decodes a JWT's payload without checking its signature: the tests
// read what the issuer put in the token, and the server does the checking.
func claims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want a compact JWS", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the token payload: %v", err)
	}
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("decode the token claims: %v", err)
	}
	return c
}

// header decodes a JWT's protected header without checking its signature,
// as claims decodes its payload.
func header(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want a compact JWS", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode the token header: %v", err)
	}
	var h map[string]any
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatalf("decode the token header: %v", err)
	}
	return h
}

// describeHeader names a token's header fields for a failure message: its
// typ, alg, and the names of the rest.
func describeHeader(h map[string]any) string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return fmt.Sprintf("header fields %v, typ %v, alg %v", keys, h["typ"], h["alg"])
}

// hasAudience reports whether a token's aud claim, a string or a list,
// contains aud.
func hasAudience(c map[string]any, aud string) bool {
	switch v := c["aud"].(type) {
	case string:
		return v == aud
	case []any:
		for _, a := range v {
			if a == aud {
				return true
			}
		}
	}
	return false
}

// serverLogs returns the server pod's log, read with kubectl through the
// cluster's KUBECONFIG.
func serverLogs(t *testing.T) string {
	t.Helper()
	env(t, "KUBECONFIG")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "kubectl", "-n", namespace, "logs", deployment, "--tail=-1").CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl logs %s: %v: %s", deployment, err, out)
	}
	return string(out)
}

// logLines decodes the JSON lines of a log, skipping any that are not JSON.
func logLines(log string) []map[string]any {
	var lines []map[string]any
	for _, l := range strings.Split(log, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(l)), &m) == nil {
			lines = append(lines, m)
		}
	}
	return lines
}

// post sends a JSON-RPC initialize request to the server's /mcp, with the
// bearer token when it is not empty, and returns the response's status and
// WWW-Authenticate header.
func post(t *testing.T, bearer string) (status int, challenge string) {
	t.Helper()
	u := tier.URL(t)
	ctx, cancel := harness.Context()
	defer cancel()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"papercuts-e2e","version":"1"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("WWW-Authenticate")
}

// challengeParam returns the value of the auth-param name in a Bearer
// WWW-Authenticate challenge, or "" when it has none. The server quotes every
// value.
func challengeParam(challenge, name string) string {
	scheme, params, ok := strings.Cut(challenge, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	for _, p := range strings.Split(params, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && k == name {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// checkInvalidToken fails the test unless a refusal is a 401 whose challenge
// carries error="invalid_token".
func checkInvalidToken(t *testing.T, what string, status int, challenge string) {
	t.Helper()
	if status != http.StatusUnauthorized {
		t.Errorf("POST /mcp with %s: status = %d, want 401", what, status)
	}
	if got := challengeParam(challenge, "error"); got != "invalid_token" {
		t.Errorf("POST /mcp with %s: WWW-Authenticate = %q, want error=%q", what, challenge, "invalid_token")
	}
}

// describe names a token's claims for a failure message, without the token.
func describe(c map[string]any) string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return fmt.Sprintf("claims %v, aud %v", keys, c["aud"])
}
