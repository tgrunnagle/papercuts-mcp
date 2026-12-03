package redact

import "strings"

// sensitiveSuffixes are matched against a name lowercased with _, -, and .
// removed (docs/design/mvp.md § 4.4, "Sensitive names").
var sensitiveSuffixes = []string{
	"password", "passwd", "passphrase", "secret", "secretkey", "token", "apikey",
	"accesskey", "privatekey", "authorization", "credential", "credentials",
}

// sensitiveLastWords are too common inside other words (bypass, compass) and
// as names on their own (PWD) for the suffix rule, so they count only as the
// last of two or more words.
var sensitiveLastWords = []string{"pass", "pwd", "pat"}

// IsSensitiveName reports whether a name (an environment variable, a JSON or
// YAML key, a header, a flag) names a secret. It is the one predicate both
// the free-text assignment rule and the context key rule call.
//
// A name is sensitive when its lowercased form, with _, -, and . removed,
// ends with one of the sensitive suffixes, or when its last word is pass,
// pwd, or pat and at least one word comes before it. Words split at _, -, .,
// and a lowercase-to-uppercase change.
func IsSensitiveName(name string) bool {
	norm := normalize(name)
	for _, s := range sensitiveSuffixes {
		if strings.HasSuffix(norm, s) {
			return true
		}
	}
	words := splitWords(name)
	if len(words) < 2 {
		return false
	}
	last := strings.ToLower(words[len(words)-1])
	for _, w := range sensitiveLastWords {
		if last == w {
			return true
		}
	}
	return false
}

// isAuthorizationName reports whether a name ends in "authorization", which
// selects the authorization value rule (rule 1) over the assignment rule.
func isAuthorizationName(name string) bool {
	return strings.HasSuffix(normalize(name), "authorization")
}

func normalize(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '_' || c == '-' || c == '.':
		case 'A' <= c && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func splitWords(name string) []string {
	var words []string
	start := 0
	flush := func(end int) {
		if end > start {
			words = append(words, name[start:end])
		}
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || c == '-' || c == '.' {
			flush(i)
			start = i + 1
			continue
		}
		if i > start && isLower(name[i-1]) && isUpper(c) {
			flush(i)
			start = i
		}
	}
	flush(len(name))
	return words
}

func isLower(c byte) bool { return 'a' <= c && c <= 'z' }
func isUpper(c byte) bool { return 'A' <= c && c <= 'Z' }
