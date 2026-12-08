package config

import (
	"reflect"
	"strings"
	"testing"
)

// authEnv is a valid serve environment with auth enabled, plus extra; an
// extra value of "\x00unset" removes the variable.
func authEnv(extra map[string]string) func(string) (string, bool) {
	kv := map[string]string{
		EnvDatabaseURL:  testDBURL,
		EnvAuthEnabled:  "true",
		EnvAuthIssuer:   "https://idp.example/realms/x",
		EnvAuthResource: "https://papercuts.example/mcp",
	}
	for k, v := range extra {
		if v == "\x00unset" {
			delete(kv, k)
			continue
		}
		kv[k] = v
	}
	return envOf(kv)
}

func TestLoadAuthDefaults(t *testing.T) {
	c, err := Load(envOf(map[string]string{EnvDatabaseURL: testDBURL}), ScopeServe)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(c.Auth, Auth{}) {
		t.Errorf("auth with no variables set = %+v, want disabled and empty", c.Auth)
	}
}

func TestLoadAuthValid(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]string
		want  Auth
	}{
		{"audience defaults to the resource", nil, Auth{
			Enabled: true, Issuer: "https://idp.example/realms/x", Resource: "https://papercuts.example/mcp",
			Audience: "https://papercuts.example/mcp", TokenProfile: TokenProfileLenient,
		}},
		{"audience override and scopes", map[string]string{
			EnvAuthAudience: "api://papercuts",
			EnvAuthScopes:   " papercuts,read  write,papercuts ",
		}, Auth{
			Enabled: true, Issuer: "https://idp.example/realms/x", Resource: "https://papercuts.example/mcp",
			Audience: "api://papercuts", Scopes: []string{"papercuts", "read", "write"},
			TokenProfile: TokenProfileLenient,
		}},
		{"loopback http", map[string]string{
			EnvAuthIssuer:   "http://127.0.0.1:5556/dex",
			EnvAuthResource: "http://localhost:8080/mcp",
		}, Auth{
			Enabled: true, Issuer: "http://127.0.0.1:5556/dex", Resource: "http://localhost:8080/mcp",
			Audience: "http://localhost:8080/mcp", TokenProfile: TokenProfileLenient,
		}},
		{"ipv6 loopback and an issuer without a path", map[string]string{
			EnvAuthIssuer:   "http://[::1]:5556",
			EnvAuthResource: "https://h.example/papercuts/mcp",
		}, Auth{
			Enabled: true, Issuer: "http://[::1]:5556", Resource: "https://h.example/papercuts/mcp",
			Audience: "https://h.example/papercuts/mcp", TokenProfile: TokenProfileLenient,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load(authEnv(tc.extra), ScopeServe)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !reflect.DeepEqual(c.Auth, tc.want) {
				t.Errorf("auth = %+v, want %+v", c.Auth, tc.want)
			}
		})
	}
}

// TestLoadAuthTokenProfile covers #64 AC1.1 and AC1.2: unset is lenient, the
// two profile names are taken as given, and any other value, the empty string
// included, fails with one error for the variable naming both profiles.
func TestLoadAuthTokenProfile(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"\x00unset", TokenProfileLenient},
		{"lenient", TokenProfileLenient},
		{"rfc9068", TokenProfileRFC9068},
	} {
		c, err := Load(authEnv(map[string]string{EnvAuthTokenProfile: tc.value}), ScopeServe)
		if err != nil {
			t.Errorf("%s=%q: Load: %v", EnvAuthTokenProfile, tc.value, err)
			continue
		}
		if c.Auth.TokenProfile != tc.want {
			t.Errorf("%s=%q: token profile %q, want %q", EnvAuthTokenProfile, tc.value, c.Auth.TokenProfile, tc.want)
		}
	}
	for _, v := range []string{"strict", "RFC9068", ""} {
		_, err := Load(authEnv(map[string]string{EnvAuthTokenProfile: v}), ScopeServe)
		fes := fieldErrors(t, err)
		if len(fes) != 1 || fes[0].Var != EnvAuthTokenProfile {
			t.Errorf("%s=%q: %v; want one error for %s", EnvAuthTokenProfile, v, err, EnvAuthTokenProfile)
			continue
		}
		if !strings.Contains(fes[0].Reason, TokenProfileLenient) || !strings.Contains(fes[0].Reason, TokenProfileRFC9068) {
			t.Errorf("%s=%q: reason %q, want it to name %s and %s", EnvAuthTokenProfile, v, fes[0].Reason, TokenProfileLenient, TokenProfileRFC9068)
		}
	}
}

// TestLoadAuth covers AC1.2: with auth enabled, a bad issuer or resource
// fails loading with one line per invalid variable.
func TestLoadAuth(t *testing.T) {
	bad := []struct {
		name, value, reason string
	}{
		{"unset", "\x00unset", "is required"},
		{"empty", "", "is required"},
		{"ftp", "ftp://idp.example/x", "must be an https:// URL"},
		{"non-loopback http", "http://idp.example", "must be an https:// URL"},
		{"query", "https://idp.example/x?tenant=1", "must not have a query"},
		{"empty query", "https://idp.example/x?", "must not have a query"},
		{"fragment", "https://idp.example/x#f", "must not have a fragment"},
		{"userinfo", "https://user:pw@idp.example/x", "must not contain userinfo"},
		{"no host", "https:///x", "with a host"},
		{"relative", "idp.example/x", "must be an https:// URL"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(authEnv(map[string]string{EnvAuthIssuer: tc.value, EnvAuthResource: tc.value}), ScopeServe)
			fes := fieldErrors(t, err)
			if len(fes) != 2 || fes[0].Var != EnvAuthIssuer || fes[1].Var != EnvAuthResource {
				t.Fatalf("errors = %v; want one line each for %s and %s", err, EnvAuthIssuer, EnvAuthResource)
			}
			for _, fe := range fes {
				if !strings.Contains(fe.Reason, tc.reason) {
					t.Errorf("%s: reason %q, want it to contain %q", fe.Var, fe.Reason, tc.reason)
				}
			}
			if lines := strings.Split(err.Error(), "\n"); len(lines) != 2 {
				t.Errorf("error has %d lines, want 2: %q", len(lines), err.Error())
			}
			if strings.Contains(err.Error(), "pw@") {
				t.Errorf("error quotes the userinfo: %q", err.Error())
			}
		})
	}

	// The resource also needs a path.
	for _, r := range []string{"https://papercuts.example", "https://papercuts.example/"} {
		_, err := Load(authEnv(map[string]string{EnvAuthResource: r}), ScopeServe)
		if fes := fieldErrors(t, err); len(fes) != 1 || fes[0].Var != EnvAuthResource || !strings.Contains(fes[0].Reason, "must have a path") {
			t.Errorf("resource %q: %v; want one error for %s naming the path", r, err, EnvAuthResource)
		}
	}

	// The other auth variables.
	others := []struct {
		env  map[string]string
		name string
	}{
		{map[string]string{EnvAuthEnabled: "yes"}, EnvAuthEnabled},
		{map[string]string{EnvAuthAudience: ""}, EnvAuthAudience},
		{map[string]string{EnvAuthScopes: `papercuts bad"scope`}, EnvAuthScopes},
		{map[string]string{EnvAuthScopes: "papercuts,café"}, EnvAuthScopes},
	}
	for _, tc := range others {
		_, err := Load(authEnv(tc.env), ScopeServe)
		if fes := fieldErrors(t, err); len(fes) != 1 || fes[0].Var != tc.name {
			t.Errorf("%v: %v; want one error for %s", tc.env, err, tc.name)
		}
	}
}

// TestLoadAuthScope covers AC1.3: the auth variables other than
// PAPERCUTS_AUTH_ENABLED are not validated with auth disabled, and none is
// validated outside a scope with Auth.
func TestLoadAuthScope(t *testing.T) {
	malformed := map[string]string{
		EnvAuthIssuer:   "ftp://not a url?",
		EnvAuthResource: "http://idp.example",
		EnvAuthAudience: "",
		EnvAuthScopes:   `"`,
		// #64 AC1.3.
		EnvAuthTokenProfile: "bogus",
	}

	disabled := map[string]string{EnvAuthEnabled: "false"}
	for k, v := range malformed {
		disabled[k] = v
	}
	for _, kv := range []map[string]string{disabled, func() map[string]string {
		m := map[string]string{}
		for k, v := range malformed {
			m[k] = v
		}
		m[EnvAuthEnabled] = "\x00unset"
		return m
	}()} {
		c, err := Load(authEnv(kv), ScopeServe)
		if err != nil {
			t.Errorf("auth disabled (%s=%q) with malformed auth variables: %v", EnvAuthEnabled, kv[EnvAuthEnabled], err)
			continue
		}
		if !reflect.DeepEqual(c.Auth, Auth{}) {
			t.Errorf("disabled auth = %+v, want zero", c.Auth)
		}
	}

	enabled := map[string]string{EnvAuthEnabled: "not-a-bool"}
	for k, v := range malformed {
		enabled[k] = v
	}
	// healthcheck and version (ScopeBase), migrate down/status and reindex
	// (ScopeDatabase), migrate up and reembed (ScopeFull).
	for name, scope := range map[string]Scope{"ScopeBase": ScopeBase, "ScopeDatabase": ScopeDatabase, "ScopeFull": ScopeFull} {
		c, err := Load(authEnv(enabled), scope)
		if err != nil {
			t.Errorf("Load(%s) with malformed auth variables: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(c.Auth, Auth{}) {
			t.Errorf("Load(%s) filled Auth: %+v", name, c.Auth)
		}
	}
	if _, err := Load(authEnv(enabled), ScopeServe); err == nil {
		t.Error("Load(ScopeServe) with malformed auth variables succeeded")
	}
}

func TestAuthFormatting(t *testing.T) {
	c, err := Load(authEnv(map[string]string{EnvAuthScopes: "a b"}), ScopeServe)
	if err != nil {
		t.Fatal(err)
	}
	want := "auth=[enabled=true issuer=https://idp.example/realms/x resource=https://papercuts.example/mcp audience=https://papercuts.example/mcp scopes=a b token_profile=lenient]"
	if s := c.String(); !strings.Contains(s, want) {
		t.Errorf("String() = %q; want it to contain %q", s, want)
	}
}
