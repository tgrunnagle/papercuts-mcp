package redact

import (
	"reflect"
	"strings"
	"testing"
)

const (
	auth = "[REDACTED:authorization]"
	sec  = "[REDACTED:secret]"
	pw   = "[REDACTED:password]"
)

type sample struct {
	in, want string
	mode     Mode
	kinds    []Kind
}

var gh = "ghp_" + strings.Repeat("A1b2", 9)

var assignmentSamples = []sample{
	ml("run AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG ok", "run AWS_SECRET_ACCESS_KEY="+sec+" ok", KindSecret),
	ml("then SECRET_KEY=abc123 make", "then SECRET_KEY="+sec+" make"),
	ml("PGPASSWORD=hunter2 psql -h db", "PGPASSWORD="+sec),
	sl("PGPASSWORD=hunter2 psql -h db", "PGPASSWORD="+sec+" psql -h db"),
	sl("with GPG_PASSPHRASE=s3cr3t set", "with GPG_PASSPHRASE="+sec+" set"),
	sl("with MYSQL_PWD=s3cr3t set", "with MYSQL_PWD="+sec+" set"),
	sl("with SMTP_PASS=s3cr3t set", "with SMTP_PASS="+sec+" set"),
	sl("GET /cb?access_token=abc.def&state=1 failed", "GET /cb?access_token="+sec+"&state=1 failed"),
	sl("GET /cb?access_token=abc#frag", "GET /cb?access_token="+sec+"#frag"),
	sl("GET /cb?x=1&access_token=abc next", "GET /cb?x=1&access_token="+sec+" next"),
	ml(`body {"password": "hunter2", "user": "bob"}`, `body {"password": "`+sec+`", "user": "bob"}`),
	ml("invalid token: signature mismatch", "invalid token: "+sec+" mismatch"),
	ml("CLIENT_SECRET : abc def", "CLIENT_SECRET : "+sec),
}

var quotedSamples = []sample{
	ml(`"password": "a;b,c&d e f"`, `"password": "`+sec+`"`),
	ml(`"password": "has \"quotes\" inside", "x": 1`, `"password": "`+sec+`", "x": 1`),
	ml(`log: {\"password\":\"hunter2\"} done`, `log: {\"password\":\"`+sec+`\"} done`),
	ml(`log: \"Authorization\":\"Bearer x\", next`, `log: \"Authorization\":\"`+auth+`\", next`, KindAuthorization),
	ml(`password="unterminated value`, `password="`+sec),
	ml(`{\"password\": \"C:\\\\\", \"note\": \"tail\"}`, `{\"password\": \"`+sec+`\", \"note\": \"tail\"}`),
}

var pythonRubySamples = []sample{
	ml(`{'password': 'a b'}`, `{'password': '`+sec+`'}`),
	ml(`{'Authorization': 'Bearer x'}`, `{'Authorization': '`+auth+`'}`),
	ml(`{"Authorization" => "Bearer x"}`, `{"Authorization" => "`+auth+`"}`),
	ml(`'password' => 'a b'`, `'password' => '`+sec+`'`),
	// A value closes only on the quote character that opened it.
	ml(`{'password': 'it"s a b', 'x': 1}`, `{'password': '`+sec+`', 'x': 1}`),
	ml(`{"password": "it's a b", "x": 1}`, `{"password": "`+sec+`", "x": 1}`),
}

var bracketSamples = []sample{
	ml(`{"Authorization":["Bearer x"]}`, `{"Authorization":`+auth+`}`),
	ml(`cfg "credentials": {"user": "a", "pass": "b"} end`, `cfg "credentials": `+sec+` end`),
	ml(`"credentials": {"note": "has } and ] inside", "k": [1]} end`, `"credentials": `+sec+` end`),
	ml(`"credentials": {"user": "a", "pass": "b"`+"\nmore text", `"credentials": `+sec),
	// In escaped JSON, a string inside the brackets closes at its own escape
	// level, so the value ends at its close bracket and the tail is kept.
	ml(`log: {\"credentials\": {\"user\": \"a\"}, \"n\": 1} tail`, `log: {\"credentials\": `+sec+`, \"n\": 1} tail`),
	ml(`req {\"Authorization\":[\"Bearer x\"], \"url\": \"https://h\"} done`,
		`req {\"Authorization\":`+auth+`, \"url\": \"https://h\"} done`),
	ml(`{\"credentials\": {\"note\": \"has } and \\\"q\\\" inside\"}} tail`, `{\"credentials\": `+sec+`} tail`),
	// An escaped string ending in a backslash (C:\\ escaped once is C:\\\\,
	// closed by \") still closes, so a later ] inside a string does not end
	// the value early.
	ml(`{\"credentials\": {\"home\": \"C:\\\\\", \"hint\": \"x]\", \"pass\": \"hunter2\"}}`, `{\"credentials\": `+sec+`}`),
}

var authorizationSamples = []sample{
	ml(`headers: {"Authorization": "Bearer abc.def"}`, `headers: {"Authorization": "`+auth+`"}`),
	ml("sent Authorization: token abc123 twice\nnext line", "sent Authorization: "+auth+"\nnext line"),
	ml("Authorization: token abc123 more\nnext", "Authorization: "+auth+"\nnext"),
	ml("* Connected\n> Authorization: ApiKey abc\n> Accept: */*", "* Connected\n> Authorization: "+auth+"\n> Accept: */*"),
	sl("> Authorization: ApiKey abc", "> Authorization: "+auth),
	ml("the bot sent Authorization: Bot x and failed", "the bot sent Authorization: "+auth+" and failed"),
	ml("proxy Proxy-Authorization: Basic dXNlcjpwYXNz\nok", "proxy Proxy-Authorization: "+auth+"\nok"),
	ml("Authorization: Bearer x\r\nHost: h", "Authorization: "+auth+"\r\nHost: h"),
}

var lineStartSamples = []sample{
	ml("db:\n  password: correct horse battery\n  host: x", "db:\n  password: "+sec+"\n  host: x"),
	ml("DB_PASSWORD=correct horse battery staple\nPORT=5432", "DB_PASSWORD="+sec+"\nPORT=5432"),
	ml("export GITHUB_TOKEN=abc def\nls", "export GITHUB_TOKEN="+sec+"\nls"),
	ml("- api_token: a b c", "- api_token: "+sec),
	ml("config:\n  token: |\n    line one\n\n    line two\n  other: x", "config:\n  token: "+sec+"\n  other: x"),
	ml("token: >-\n  folded\n  text\nnext: 1", "token: "+sec+"\nnext: 1"),
	ml("token: |\nnext: 1", "token: "+sec+"\nnext: 1"),
}

var flagSamples = []sample{
	// A sensitive assignment inside a -u argument: rule 2 redacts it, and
	// rule 4 must not then split that placeholder at its colon.
	sl("curl -u password=x https://h", "curl -u password="+sec+" https://h", KindSecret),
	sl("curl --user=token:abc https://h", "curl --user=token:"+sec+" https://h", KindSecret),
	// A user part that rule 3 already redacted is one atomic unit: the
	// password after it is still replaced.
	sl("curl -u "+gh+":hunter2 https://h", "curl -u [REDACTED:github_token]:"+pw+" https://h", KindGitHubToken, KindPassword),
	sl("https://AKIAABCDEFGHIJKLMNOP:hunter2@s3.example.com/x", "https://[REDACTED:aws_access_key]:"+pw+"@s3.example.com/x", KindAWSAccessKey, KindPassword),
	// A quoted -u value runs to its closing quote, spaces included.
	sl(`curl -u "admin:hun ter2" https://h`, `curl -u "admin:`+pw+`" https://h`, KindPassword),
	sl(`curl --user='admin:a b c' https://h`, `curl --user='admin:`+pw+`' https://h`, KindPassword),
	sl("curl -u alice@example.com:hunter2 https://h", "curl -u alice@example.com:"+pw+" https://h", KindPassword),
	// A password with a sensitive assignment inside loses all of it, not
	// only the part rule 2 redacted.
	sl("curl -u admin:password=x https://h", "curl -u admin:"+pw+" https://h", KindPassword, KindSecret),
	sl("curl -u admin:hunter2,token=abc https://h", "curl -u admin:"+pw+" https://h", KindPassword, KindSecret),
	sl("curl -u admin:hunter2;password=abc https://h", "curl -u admin:"+pw+" https://h", KindPassword, KindSecret),
	ml("mysql --password hunter2 --verbose", "mysql --password "+sec+" --verbose", KindSecret),
	ml("--password hunter2 at line start", "--password "+sec+" at line start"),
	ml("mysql --password=hunter2 -v", "mysql --password="+sec+" -v"),
	ml("curl -u admin:hunter2 https://x", "curl -u admin:"+pw+" https://x", KindPassword),
	ml("curl --user admin:hunter2:more https://x", "curl --user admin:"+pw+" https://x"),
	ml("curl -u 'admin:hunter2' https://x", "curl -u 'admin:"+pw+"' https://x"),
	ml("dsn postgres://app:s3cr3t@db:5432/app ok", "dsn postgres://app:"+pw+"@db:5432/app ok"),
	sl("redis://:s3cr3t@cache:6379", "redis://:"+pw+"@cache:6379"),
	// An unencoded @ inside the password: it runs to the last @ before the
	// host, so no part of it is left.
	sl("postgres://admin:p@ssw0rd@db:5432/x", "postgres://admin:"+pw+"@db:5432/x"),
	sl("dsn postgres://admin:p@ss@w0rd@db/x and a@b", "dsn postgres://admin:"+pw+"@db/x and a@b"),
	// A password holding @ before ? or # goes whole.
	sl("postgres://admin:p@ss#w0rd@db/x", "postgres://admin:"+pw+"@db/x"),
	sl("postgres://admin:p@ss?w0rd@db/x", "postgres://admin:"+pw+"@db/x"),
	sl("https://u:a@b#c@host/x", "https://u:"+pw+"@host/x"),
	sl("https://u:p?ss#w@host/x", "https://u:"+pw+"@host/x"),
	// An @ in the query or fragment reads the same as one in the password,
	// so the host and query up to it go too: over-redacted, never leaked.
	sl("https://u:pw@host?q=me@example.com rest", "https://u:"+pw+"@example.com rest"),
	sl("https://u:pw@host#frag@x rest", "https://u:"+pw+"@x rest"),
	sl("https://u:pw@host:5432?sslmode=require&x=a@b", "https://u:"+pw+"@b"),
	sl("https://u:pw@host/p?q=me@example.com", "https://u:"+pw+"@host/p?q=me@example.com"),
}

var keyFormatSamples = []sample{
	ml("token "+gh+" leaked", "token [REDACTED:github_token] leaked", KindGitHubToken),
	ml("gho_"+strings.Repeat("x", 36), "[REDACTED:github_token]"),
	ml("ghs_"+strings.Repeat("x", 36), "[REDACTED:github_token]"),
	ml("github_pat_11ABCDEFG0_"+strings.Repeat("z", 59), "[REDACTED:github_token]"),
	ml("key AKIAIOSFODNN7EXAMPLE used", "key [REDACTED:aws_access_key] used", KindAWSAccessKey),
	ml("ANTHROPIC sk-ant-api03-"+strings.Repeat("Ab", 20)+" set", "ANTHROPIC [REDACTED:api_key] set", KindAPIKey),
	ml("openai sk-proj-"+strings.Repeat("9x", 20), "openai [REDACTED:api_key]"),
	ml("slack xoxb-1234567890-abcdefghij ok", "slack [REDACTED:slack_token] ok", KindSlackToken),
	ml("key:\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----\nafter",
		"key:\n[REDACTED:private_key]\nafter", KindPrivateKey),
	ml("-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n(truncated", "[REDACTED:private_key]"),
	// A PEM block assigned to a sensitive name is replaced whole, before rule
	// 2 can cut it after the first line (line start) or word (mid-line).
	ml("SSH_PRIVATE_KEY=-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNz\nQUJD\n-----END OPENSSH PRIVATE KEY-----\nnext",
		"SSH_PRIVATE_KEY=[REDACTED:private_key]\nnext", KindPrivateKey),
	sl("env SSH_PRIVATE_KEY=-----BEGIN OPENSSH PRIVATE KEY----- b3BlbnNz QUJD -----END OPENSSH PRIVATE KEY----- PATH=/bin",
		"env SSH_PRIVATE_KEY=[REDACTED:private_key] PATH=/bin", KindPrivateKey),
	ml(`{"private_key": "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----", "k": 1}`,
		`{"private_key": "[REDACTED:private_key]", "k": 1}`, KindPrivateKey),
	ml("two "+gh+" and AKIAIOSFODNN7EXAMPLE", "two [REDACTED:github_token] and [REDACTED:aws_access_key]",
		KindAWSAccessKey, KindGitHubToken),
}

var keepFlagSamples = []sample{
	ml("if token == expected then", "if token == expected then"),
	sl("calls Secret::new twice", "calls Secret::new twice"),
	ml("mysql --no-password --verbose", "mysql --no-password --verbose"),
	ml("password: hunter2 # rotated monthly\nx: 1", "password: "+sec+" # rotated monthly\nx: 1"),
}

var quotedHeaderSamples = []sample{
	ml(`curl -H "Authorization: Bearer x" https://api.example.com/v1`, `curl -H "Authorization: `+auth+`" https://api.example.com/v1`),
	ml(`curl -H 'Authorization: Bearer x' https://api.example.com/v1`, `curl -H 'Authorization: `+auth+`' https://api.example.com/v1`),
	sl(`curl -H "Authorization: Bearer x" https://api.example.com/v1`, `curl -H "Authorization: `+auth+`" https://api.example.com/v1`),
}

var proseSamples = []sample{
	sl("GITHUB_TOKEN: not forwarded into devcontainer", "GITHUB_TOKEN: "+sec+" forwarded into devcontainer"),
	sl("the secret: rotate it weekly", "the secret: "+sec+" it weekly"),
}

// singleLineAuthSamples hold the § 4.4 title examples; a search query uses
// the same SingleLine mode.
var singleLineAuthSamples = []sample{
	sl("OAuth authorization: callback port 8080 already in use", "OAuth authorization: "+auth+" 8080 already in use"),
	sl("authorization: token refresh fails after laptop sleep", "authorization: "+auth+" fails after laptop sleep"),
	sl("Proxy strips Authorization: Bearer header on redirect", "Proxy strips Authorization: "+auth+" on redirect"),
}

func allSamples() [][]sample {
	return [][]sample{
		assignmentSamples, quotedSamples, pythonRubySamples, bracketSamples, authorizationSamples,
		lineStartSamples, flagSamples, keyFormatSamples, keepFlagSamples, quotedHeaderSamples,
		singleLineAuthSamples, proseSamples,
	}
}

func check(t *testing.T, cases []sample) {
	t.Helper()
	for _, c := range cases {
		got, kinds := Text(c.in, c.mode)
		if got != c.want {
			t.Errorf("Text(%q, %v)\n got: %q\nwant: %q", c.in, c.mode, got, c.want)
		}
		if c.kinds != nil && !reflect.DeepEqual(kinds, c.kinds) {
			t.Errorf("Text(%q) kinds = %v, want %v", c.in, kinds, c.kinds)
		}
	}
}

func ml(in, want string, kinds ...Kind) sample {
	return sample{in: in, want: want, mode: MultiLine, kinds: kinds}
}

func sl(in, want string, kinds ...Kind) sample {
	return sample{in: in, want: want, mode: SingleLine, kinds: kinds}
}

func TestRedactAssignments(t *testing.T) { check(t, assignmentSamples) }

func TestRedactQuotedValues(t *testing.T) { check(t, quotedSamples) }

func TestRedactPythonAndRubyForms(t *testing.T) { check(t, pythonRubySamples) }

func TestRedactBracketedValues(t *testing.T) { check(t, bracketSamples) }

func TestRedactAuthorization(t *testing.T) { check(t, authorizationSamples) }

func TestRedactLineStartForms(t *testing.T) { check(t, lineStartSamples) }

func TestRedactFlagsAndUserArguments(t *testing.T) { check(t, flagSamples) }

func TestRedactKnownKeyFormats(t *testing.T) { check(t, keyFormatSamples) }

func TestRedactLeavesNonSensitiveNames(t *testing.T) {
	for _, s := range []string{
		"max_tokens=4096", "token_count: 12", "tokenizer: bpe",
		"credential_helper=osxkeychain", "PWD=/home/x", "cache_bypass=true",
	} {
		for _, mode := range []Mode{SingleLine, MultiLine} {
			if got, kinds := Text(s, mode); got != s || len(kinds) != 0 {
				t.Errorf("Text(%q, %v) = %q, %v", s, mode, got, kinds)
			}
		}
	}
}

func TestRedactKeepsFlagsAndComments(t *testing.T) { check(t, keepFlagSamples) }

func TestRedactKeepsUrlAfterQuotedHeader(t *testing.T) { check(t, quotedHeaderSamples) }

func TestRedactSingleLineAuthorization(t *testing.T) { check(t, singleLineAuthSamples) }

func TestRedactProseLosesOneWord(t *testing.T) { check(t, proseSamples) }

func TestRedactIsIdempotent(t *testing.T) {
	for _, table := range allSamples() {
		for _, c := range table {
			if c.in == c.want {
				continue
			}
			once, _ := Text(c.in, c.mode)
			twice, kinds := Text(once, c.mode)
			if twice != once || len(kinds) != 0 {
				t.Errorf("second pass over %q\n got: %q %v\nwant: %q []", c.in, twice, kinds, once)
			}
		}
	}
}

func TestRedactNoMatchReturnsInput(t *testing.T) {
	s := "go test ./... hangs when Docker is not running: exit 1"
	got, kinds := Text(s, MultiLine)
	if got != s || kinds == nil || len(kinds) != 0 {
		t.Errorf("Text(%q) = %q, %#v", s, got, kinds)
	}
}
