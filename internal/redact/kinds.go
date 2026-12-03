package redact

import (
	"sort"
	"strings"
)

// Kind is the label inside a [REDACTED:<kind>] placeholder, also returned in a
// write response's redacted list. Kinds are written into the immutable record,
// so a kind is never renamed once shipped.
type Kind string

// The redaction kinds.
const (
	// KindAuthorization: the value of a name ending in "authorization" (rule 1).
	KindAuthorization Kind = "authorization"
	// KindSecret: the value assigned to any other sensitive name (rule 2), and
	// every value under a sensitive context key.
	KindSecret Kind = "secret"
	// KindGitHubToken: ghp_, gho_, ghs_, ghu_, ghr_, and github_pat_ tokens.
	KindGitHubToken Kind = "github_token"
	// KindAWSAccessKey: AWS access key IDs.
	KindAWSAccessKey Kind = "aws_access_key"
	// KindAPIKey: sk- keys (Anthropic, OpenAI).
	KindAPIKey Kind = "api_key"
	// KindSlackToken: Slack xox tokens.
	KindSlackToken Kind = "slack_token"
	// KindPrivateKey: PEM private-key blocks.
	KindPrivateKey Kind = "private_key"
	// KindPassword: the password in scheme://user:PASSWORD@host or in a -u or
	// --user argument (rule 4).
	KindPassword Kind = "password"
)

// Kinds lists every kind.
var Kinds = []Kind{
	KindAuthorization, KindSecret, KindGitHubToken, KindAWSAccessKey,
	KindAPIKey, KindSlackToken, KindPrivateKey, KindPassword,
}

const placeholderPrefix = "[REDACTED:"

func placeholder(k Kind) string { return placeholderPrefix + string(k) + "]" }

// placeholderLen returns the length of the placeholder s starts with, or 0.
func placeholderLen(s string) int {
	if !strings.HasPrefix(s, placeholderPrefix) {
		return 0
	}
	for _, k := range Kinds {
		if p := placeholder(k); strings.HasPrefix(s, p) {
			return len(p)
		}
	}
	return 0
}

func isPlaceholder(s string) bool { return s != "" && placeholderLen(s) == len(s) }

type kindSet map[Kind]struct{}

func (ks *kindSet) add(k Kind) {
	if *ks == nil {
		*ks = kindSet{}
	}
	(*ks)[k] = struct{}{}
}

// list returns the kinds sorted; it is never nil.
func (ks kindSet) list() []Kind {
	out := make([]Kind, 0, len(ks))
	for k := range ks {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
