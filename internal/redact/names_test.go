package redact

import "testing"

var sensitiveNames = []string{
	"DB_PASSWORD", "PGPASSWORD", "GITHUB_TOKEN", "clientSecret", "SECRET_KEY",
	"AWS_SECRET_KEY", "aws_secret_access_key", "AWS_SECRET_ACCESS_KEY",
	"Proxy-Authorization", "GPG_PASSPHRASE", "MYSQL_PWD", "SMTP_PASS", "dbPass",
	"GITLAB_PAT", "access_token", "has_api_key",
}

var nonSensitiveNames = []string{
	"max_tokens", "token_count", "tokenizer", "credential_helper", "secret_scanning",
	"PWD", "OLDPWD", "cache_bypass",
}

func TestSensitiveNamePositive(t *testing.T) {
	for _, n := range sensitiveNames {
		if !IsSensitiveName(n) {
			t.Errorf("IsSensitiveName(%q) = false", n)
		}
	}
}

func TestSensitiveNameNegative(t *testing.T) {
	for _, n := range nonSensitiveNames {
		if IsSensitiveName(n) {
			t.Errorf("IsSensitiveName(%q) = true", n)
		}
	}
}

func TestOnePredicateServesBothRules(t *testing.T) {
	names := append(append([]string{}, sensitiveNames...), nonSensitiveNames...)
	for _, n := range names {
		want := IsSensitiveName(n)
		text, _ := Text(n+"=value1", SingleLine)
		byText := text != n+"=value1"
		ctx, _ := Context(map[string]any{n: "value1"})
		byKey := ctx[n] != "value1"
		if byText != want || byKey != want {
			t.Errorf("%q: predicate %v, assignment rule %v, context key rule %v", n, want, byText, byKey)
		}
	}
}
