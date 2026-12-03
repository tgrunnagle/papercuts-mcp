package redact

import (
	"regexp"
	"sort"
	"strings"
)

// Mode says which value-end forms apply to a free-text field.
type Mode int

const (
	// SingleLine is for a title or a search query. It never uses the
	// line-start form, even at the start of the text.
	SingleLine Mode = iota
	// MultiLine is for a description, workaround, addendum body,
	// resolution_note, and every string context value.
	MultiLine
)

// Text redacts likely secrets in s, applying the four value patterns of
// docs/design/mvp.md § 4.4 in order: authorization values, assignments to a
// sensitive name, well-known key formats, then passwords in connection
// strings and user arguments. PEM private-key blocks are the one exception:
// they are replaced first, whole, so a block assigned to a sensitive name is
// not cut after its first line. It returns the redacted text and the kinds
// replaced, deduplicated and sorted.
//
// A [REDACTED:<kind>] placeholder is a complete value that no rule extends
// past, so redacting the output again changes nothing.
func Text(s string, mode Mode) (string, []Kind) {
	var ks kindSet
	s = redactFormats(s, pemFormats, &ks)
	s = redactNames(s, mode, true, &ks)
	s = redactNames(s, mode, false, &ks)
	s = redactFormats(s, keyFormats, &ks)
	s = redactUserPasswords(s, &ks)
	return s, ks.list()
}

// --- Rules 1 and 2: names and their values ---------------------------------

// redactNames runs rule 1 (auth: names ending in "authorization") or rule 2
// (every other sensitive name) over s.
func redactNames(s string, mode Mode, auth bool, ks *kindSet) string {
	kind := KindSecret
	if auth {
		kind = KindAuthorization
	}
	var b strings.Builder
	var quotes quoteIndex
	last := 0
	for i := 0; i < len(s); {
		if n := placeholderLen(s[i:]); n > 0 {
			i += n
			continue
		}
		if !isIdent(s[i]) || (i > 0 && isIdent(s[i-1])) {
			i++
			continue
		}
		e := i
		for e < len(s) && isIdent(s[e]) {
			e++
		}
		name := s[i:e]
		match := isAuthorizationName(name)
		if !auth {
			match = !match && IsSensitiveName(name)
		}
		if !match {
			i = e
			continue
		}
		vs, ve, ok := findValue(s, i, e, mode, auth, &quotes)
		if !ok {
			i = e
			continue
		}
		b.WriteString(s[last:vs])
		b.WriteString(placeholder(kind))
		ks.add(kind)
		last, i = ve, ve
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// findValue locates the value assigned to the name s[ns:ne], following the
// name, separator, and value-end rules of § 4.4. It returns the span to
// replace, or ok=false when there is no value or the value is already a
// placeholder.
func findValue(s string, ns, ne int, mode Mode, auth bool, quotes *quoteIndex) (vs, ve int, ok bool) {
	// A quoted name: a quote (with any backslashes before it) right before
	// the name, and the same quote at the same escape level right after it.
	nameStart, after := ns, ne
	quotedName := false
	if ns > 0 && isQuote(s[ns-1]) {
		q := s[ns-1]
		nb := backslashesBefore(s, ns-1, 0)
		if escapedQuoteAt(s, ne, nb, q) {
			quotedName = true
			nameStart = ns - 1 - nb
			after = ne + nb + 1
		}
	}
	flag := !quotedName && s[ns] == '-'

	// The separator: =, :, or =>, with optional spaces on both sides (== and
	// :: are comparisons and scope operators, not separators). A CLI
	// flag may be separated by whitespace alone, but then a value that starts
	// with - is not taken (--no-password --verbose keeps --verbose).
	p := skipSpace(s, after)
	switch {
	case strings.HasPrefix(s[p:], "=>"):
		p = skipSpace(s, p+2)
	case p < len(s) && s[p] == '=' && !strings.HasPrefix(s[p:], "=="):
		p = skipSpace(s, p+1)
	case p < len(s) && s[p] == ':' && !strings.HasPrefix(s[p:], "::"):
		p = skipSpace(s, p+1)
	case flag && p > after && p < len(s) && s[p] != '-':
	default:
		return 0, 0, false
	}
	vs = p
	if vs >= len(s) || isSpaceOrEOL(s[vs]) || placeholderLen(s[vs:]) > 0 {
		return 0, 0, false
	}

	// Quoted: the value runs to the matching closing quote at the same
	// escape level, or to the end of the field when there is none.
	if nb, q, isQ := quoteAt(s, vs); isQ {
		cs := vs + nb + 1
		ce := closingQuote(s, cs, q, nb)
		if ce < 0 {
			ce = len(s)
		}
		if ce == cs || isPlaceholder(s[cs:ce]) {
			return 0, 0, false
		}
		return cs, ce, true
	}

	// Bracketed: to the matching close bracket, or the end of the field.
	if s[vs] == '[' || s[vs] == '{' {
		end := matchBracket(s, vs)
		if end < 0 {
			return vs, len(s), true
		}
		return vs, end + 1, true
	}

	// URL query: the name follows ? or &.
	if !quotedName && ns > 0 && (s[ns-1] == '?' || s[ns-1] == '&') {
		end := vs
		for end < len(s) && s[end] != '&' && s[end] != '#' && !isSpaceOrEOL(s[end]) {
			end++
		}
		return vs, end, true
	}

	// Line start (multi-line fields only): the rest of the line, keeping a
	// " #" comment, plus a YAML block scalar's deeper-indented lines.
	if mode == MultiLine && !flag && atLineStart(s, nameStart) {
		le := lineEnd(s, vs)
		end := le
		for j := vs + 1; j < le; j++ {
			if s[j] == '#' && (s[j-1] == ' ' || s[j-1] == '\t') {
				end = j
				break
			}
		}
		end = trimSpaceRight(s, vs, end)
		if isBlockIndicator(s[vs:end]) {
			if blockEnd := blockScalarEnd(s, lineStart(s, nameStart), le); blockEnd > le {
				return vs, blockEnd, true
			}
		}
		return vs, end, true
	}

	// Inside a quoted string: the name follows an opening quote, so the value
	// runs to that string's closing quote and what follows it is kept.
	if !quotedName && ns > 0 && isQuote(s[ns-1]) {
		nb := backslashesBefore(s, ns-1, 0)
		if ce := quotes.closingQuote(s, vs, s[ns-1], nb); ce > vs {
			return vs, ce, true
		}
	}

	// Otherwise (mid-line): one word. An authorization value covers the
	// scheme and the credential after it; a known scheme in a multi-line
	// field runs to the end of the line.
	w1 := wordEnd(s, vs)
	if !auth {
		return vs, w1, true
	}
	if mode == MultiLine && isKnownScheme(s[vs:w1]) {
		return vs, trimSpaceRight(s, vs, lineEnd(s, vs)), true
	}
	p = skipSpace(s, w1)
	if p == w1 || p >= len(s) || isSpaceOrEOL(s[p]) || placeholderLen(s[p:]) > 0 {
		return vs, w1, true
	}
	return vs, wordEnd(s, p), true
}

var knownSchemes = []string{"bearer", "basic", "digest", "token", "negotiate", "aws4-hmac-sha256"}

func isKnownScheme(w string) bool {
	w = strings.ToLower(w)
	for _, s := range knownSchemes {
		if w == s {
			return true
		}
	}
	return false
}

// isIdent reports whether c can be part of a name ([\w.-]).
func isIdent(c byte) bool {
	return c == '_' || c == '.' || c == '-' ||
		('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}

func isQuote(c byte) bool { return c == '"' || c == '\'' }

func isSpace(c byte) bool { return c == ' ' || c == '\t' }

func isSpaceOrEOL(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func skipSpace(s string, i int) int {
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	return i
}

func wordEnd(s string, i int) int {
	for i < len(s) && !isSpaceOrEOL(s[i]) {
		i++
	}
	return i
}

func trimSpaceRight(s string, lo, hi int) int {
	for hi > lo && isSpace(s[hi-1]) {
		hi--
	}
	return hi
}

// backslashesBefore counts the backslashes immediately before s[i], not
// looking before index lo.
func backslashesBefore(s string, i, lo int) int {
	n := 0
	for i-1-n >= lo && s[i-1-n] == '\\' {
		n++
	}
	return n
}

// escapedQuoteAt reports whether s[i:] starts with exactly nb backslashes
// followed by q.
func escapedQuoteAt(s string, i, nb int, q byte) bool {
	if i+nb >= len(s) {
		return false
	}
	for k := 0; k < nb; k++ {
		if s[i+k] != '\\' {
			return false
		}
	}
	return s[i+nb] == q
}

// quoteAt reports whether s[i:] is an opening quote, with any backslashes
// before it, returning the backslash count and the quote character.
func quoteAt(s string, i int) (nb int, q byte, ok bool) {
	for i+nb < len(s) && s[i+nb] == '\\' {
		nb++
	}
	if i+nb < len(s) && isQuote(s[i+nb]) {
		return nb, s[i+nb], true
	}
	return 0, 0, false
}

// closingQuote finds where a string opened by q with nb backslashes closes,
// scanning from i, by the rule in closes. It returns the index where the
// closing sequence (nb backslashes and q) begins, or -1.
func closingQuote(s string, i int, q byte, nb int) int {
	for j := i; j < len(s); j++ {
		if s[j] == q && closes(backslashesBefore(s, j, i), nb) {
			return j - nb
		}
	}
	return -1
}

// closes reports whether a quote preceded by c backslashes closes a string
// opened at escape level nb (nb backslashes before its opening quote). Each
// escaping doubles a backslash and adds one before a quote, so inside a
// string at level nb a literal backslash is 2(nb+1) backslashes and the
// closing quote is nb more: an escaped string ending in a backslash
// (\"C:\\\\\", c = 5 at nb 1) still closes. For nb 0 this is an even count.
func closes(c, nb int) bool {
	return c >= nb && (c-nb)%(2*(nb+1)) == 0
}

// quoteIndex answers closingQuote for the inside-a-quoted-string form without
// scanning. That form's search fails when no string closes, and failed
// searches at many escape levels would each scan to the end of the field,
// making the scan super-linear.
//
// One quoteIndex serves one field, built on first use. For each quote
// character and escape level it lists the positions of the quotes that close
// a string at that level. A quote after c backslashes closes at most c+1
// levels, so the index is linear in the field.
type quoteIndex struct {
	built bool
	at    map[quoteLevel][]int
}

type quoteLevel struct {
	q  byte
	nb int
}

func (x *quoteIndex) build(s string) {
	x.built = true
	x.at = map[quoteLevel][]int{}
	for j := 0; j < len(s); j++ {
		if !isQuote(s[j]) {
			continue
		}
		c := backslashesBefore(s, j, 0)
		for nb := 0; nb <= c; nb++ {
			if closes(c, nb) {
				k := quoteLevel{s[j], nb}
				x.at[k] = append(x.at[k], j)
			}
		}
	}
}

// closingQuote returns what closingQuote(s, i, q, nb) would. The callers
// start i right after a quote or a separator, never inside a run of
// backslashes, so counting each run in full gives the same answer.
func (x *quoteIndex) closingQuote(s string, i int, q byte, nb int) int {
	if !x.built {
		x.build(s)
	}
	pos := x.at[quoteLevel{q, nb}]
	k := sort.SearchInts(pos, i+nb)
	if k == len(pos) {
		return -1
	}
	return pos[k] - nb
}

// matchBracket returns the index of the bracket that closes the one at s[i],
// counting nesting and skipping brackets inside quoted strings, or -1. A
// string inside closes at its own escape level, so a bracketed value in
// escaped JSON ({\"user\": \"a\"}) ends at its close bracket.
func matchBracket(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch c := s[j]; c {
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth == 0 {
				return j
			}
		case '"', '\'':
			nb := backslashesBefore(s, j, i)
			k := closingQuote(s, j+1, c, nb)
			if k < 0 {
				return -1
			}
			j = k + nb
		}
	}
	return -1
}

func lineStart(s string, i int) int {
	return strings.LastIndexByte(s[:i], '\n') + 1
}

// lineEnd returns the end of the line holding s[i], before any \r\n or \n.
func lineEnd(s string, i int) int {
	e := len(s)
	if k := strings.IndexByte(s[i:], '\n'); k >= 0 {
		e = i + k
	}
	if e > i && s[e-1] == '\r' {
		e--
	}
	return e
}

// linePrefixes may come between a line's indentation and a line-start name:
// a YAML list item, a shell export, and curl -v's request and response
// header markers.
var linePrefixes = []string{"- ", "export ", "> ", "< "}

// atLineStart reports whether s[i] begins a line, after optional indentation
// and one of linePrefixes. It looks back only as far as that prefix and the
// indentation, so a long line with many names stays linear.
func atLineStart(s string, i int) bool {
	for _, p := range linePrefixes {
		if strings.HasSuffix(s[:i], p) {
			return onlyIndentBefore(s, i-len(p))
		}
	}
	return onlyIndentBefore(s, i)
}

func onlyIndentBefore(s string, i int) bool {
	for i > 0 && isSpace(s[i-1]) {
		i--
	}
	return i == 0 || s[i-1] == '\n'
}

// blockIndicatorRE matches a YAML block scalar header: | or >, with an
// optional chomping indicator (- or +) and indentation digit in either order.
var blockIndicatorRE = regexp.MustCompile(`^[|>](?:[-+]?[1-9]?|[1-9][-+])$`)

func isBlockIndicator(v string) bool { return blockIndicatorRE.MatchString(v) }

func indentOf(line string) int {
	n := 0
	for n < len(line) && isSpace(line[n]) {
		n++
	}
	return n
}

// blockScalarEnd returns the end of the block scalar whose header line starts
// at ls and ends at le: the following lines indented deeper than the header
// line, with blank lines inside the block kept and trailing ones excluded.
// It returns le when no line follows.
func blockScalarEnd(s string, ls, le int) int {
	indent := indentOf(s[ls:le])
	end := le
	j := le
	for j < len(s) {
		nl := strings.IndexByte(s[j:], '\n')
		if nl < 0 {
			break
		}
		start := j + nl + 1
		e := lineEnd(s, start)
		line := s[start:e]
		if strings.TrimSpace(line) == "" {
			j = e
			continue
		}
		if indentOf(line) <= indent {
			break
		}
		end, j = e, e
	}
	return end
}

// --- Rule 3: well-known key formats ----------------------------------------

type keyFormat struct {
	kind Kind
	re   *regexp.Regexp
}

// pemFormats run before every other rule (§ 4.4's one exception to the rule
// order). Rules 1 and 2 would otherwise replace only the first line or word
// of a PEM block assigned to a sensitive name (SSH_PRIVATE_KEY=-----BEGIN
// ...), removing the BEGIN marker these patterns need and leaving the key
// body in the clear. An unterminated block runs to the end of the field.
var pemFormats = []keyFormat{
	{KindPrivateKey, regexp.MustCompile(`-----BEGIN[A-Z0-9 ]* PRIVATE KEY-----(?s:.*?)-----END[A-Z0-9 ]* PRIVATE KEY-----`)},
	{KindPrivateKey, regexp.MustCompile(`-----BEGIN[A-Z0-9 ]* PRIVATE KEY-----(?s:.*)`)},
}

// keyFormats are the rest of rule 3, run in its place in the order.
var keyFormats = []keyFormat{
	{KindGitHubToken, regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`)},
	{KindAWSAccessKey, regexp.MustCompile(`\b(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}\b`)},
	{KindAPIKey, regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{KindSlackToken, regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
}

func redactFormats(s string, formats []keyFormat, ks *kindSet) string {
	for _, f := range formats {
		s = f.re.ReplaceAllStringFunc(s, func(string) string {
			ks.add(f.kind)
			return placeholder(f.kind)
		})
	}
	return s
}

// --- Rule 4: passwords in connection strings and user arguments ------------

// userPart matches the user in user:PASSWORD, given the characters a user may
// not contain. A placeholder there (rule 3 may already have replaced a token
// used as the user) is one atomic unit, so its own colon is never taken for
// the separator.
func userPart(excluded string) string {
	return `(?:\[REDACTED:[a-z_]+\]|[^\s:'"\[` + excluded + `])*`
}

var (
	// scheme://user:PASSWORD@host; the password is group 1 or 2. The user
	// stops at / and @, which end URL userinfo. The password runs to the last
	// @ before the next /, ?, #, whitespace, or quote, so an unencoded @
	// inside it (postgres://admin:p@ssw0rd@db) leaves nothing in the clear,
	// and an @ in the query (host?q=me@example.com) keeps the host. Only a
	// password holding ? or # itself falls back to the last @ before /,
	// whitespace, or a quote, which may take the host too but never leaks.
	urlPasswordRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://` + userPart(`/@`) +
		`:(?:([^\s/?#'"]+)@|([^\s/'"]+)@)`)
	// -u user:PASSWORD or --user user:PASSWORD; the password is the part
	// after the first colon. A quoted argument's password runs to its
	// closing quote, spaces included; an unquoted one stops at whitespace.
	// Each alternative captures the password in its own group.
	userArgRE = regexp.MustCompile(`(?:^|[\s"'])(?:-u|--user)(?:[ \t]+|=)(?:` +
		`"` + userPart(``) + `:([^"]*)"` +
		`|'` + userPart(``) + `:([^']*)'` +
		`|['"]?` + userPart(``) + `:([^\s'"]+))`)
)

func redactUserPasswords(s string, ks *kindSet) string {
	for _, re := range []*regexp.Regexp{urlPasswordRE, userArgRE} {
		s = replaceGroup(s, re, KindPassword, ks)
	}
	return s
}

// replaceGroup replaces the password, the first submatch that took part in
// each match of re, with a placeholder, leaving a password that already is
// one.
func replaceGroup(s string, re *regexp.Regexp, kind Kind, ks *kindSet) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		gs, ge := -1, -1
		for g := 2; g+1 < len(m); g += 2 {
			if m[g] >= 0 {
				gs, ge = m[g], m[g+1]
				break
			}
		}
		// userPart keeps a placeholder whole, so the password never starts or
		// ends inside one. A password that is exactly a placeholder is done;
		// any other, even one holding a rule 2 placeholder, is replaced whole.
		if gs < 0 || gs == ge || isPlaceholder(s[gs:ge]) {
			continue
		}
		b.WriteString(s[last:gs])
		b.WriteString(placeholder(kind))
		ks.add(kind)
		last = ge
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}
