//go:build e2e_vector

package vector

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tgrunnagle/papercuts-mcp/internal/mcpserver"
	"github.com/tgrunnagle/papercuts-mcp/test/e2e/harness"
)

// tier is this package's tier: the one task test:e2e:vector deploys.
var tier = harness.Vector

// warmupTimeout bounds the warm-up: loading the model on a CPU.
const warmupTimeout = 2 * time.Minute

// warmupErr is why the warm-up did not see a search without degraded, or nil
// when it did. It is not set when PAPERCUTS_E2E_URL is unset.
var warmupErr error

func TestMain(m *testing.M) {
	if u := harness.EnvURL(); u != "" {
		warmupErr = warmUp(u)
	}
	os.Exit(m.Run())
}

// warmUp repeats a query-mode search until the response carries no degraded,
// that is, until the query embedded within EMBEDDING_TIMEOUT, so the model is
// loaded before any test asserts. It gives up after warmupTimeout.
func warmUp(u string) error {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), warmupTimeout)
	defer cancel()
	args := map[string]any{
		"query":          "warm up the embedding model",
		"context_filter": map[string]any{"repo_name": harness.RepoNameFor("warmup")},
	}
	var last error
	for attempt := 1; ; attempt++ {
		last = searchUndegraded(ctx, u, args)
		if last == nil {
			fmt.Printf("warm-up: the embedding model answered after %s (%d searches)\n", time.Since(start).Round(time.Second), attempt)
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the embedding model did not load within %s: %d searches, the last: %w", warmupTimeout, attempt, last)
		case <-time.After(time.Second):
		}
	}
}

// errDegraded is a search that ran without the vector list.
var errDegraded = errors.New(`the response carries degraded ["vector"]`)

// searchUndegraded runs one papercuts_search and returns nil when its
// response carries no degraded.
func searchUndegraded(ctx context.Context, u string, args map[string]any) error {
	cs, err := harness.ConnectSession(ctx, u)
	if err != nil {
		return err
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: mcpserver.SearchToolName, Arguments: args})
	if err != nil {
		return err
	}
	if res.IsError {
		return fmt.Errorf("isError: %s", harness.Text(res))
	}
	if out, _ := res.StructuredContent.(map[string]any); out["degraded"] != nil {
		return errDegraded
	}
	return nil
}

// connect connects to the instance and fails the test, naming the tier's
// target, when the warm-up never saw a search without degraded.
func connect(t *testing.T) *harness.Client {
	t.Helper()
	c := tier.Connect(t)
	if warmupErr != nil {
		t.Fatalf("warm-up: %v. The vector tier needs an instance running the embeddings profile; run it with %s", warmupErr, tier.Target)
	}
	return c
}

// search runs papercuts_search and fails the test, naming the tier's target,
// when the response carries degraded.
func search(t *testing.T, c *harness.Client, what string, args map[string]any) map[string]any {
	t.Helper()
	out := c.Call(mcpserver.SearchToolName, args)
	if out["degraded"] != nil {
		t.Fatalf("%s: degraded = %v, want none: the vector tier needs an instance running the embeddings profile; run it with %s",
			what, out["degraded"], tier.Target)
	}
	return out
}

// The seeded papercut, a distractor on an unrelated subject, and a query that
// paraphrases the seed. The query shares no word with the seed's title,
// description, or workaround, and its word_similarity to the seed's title is
// about 0.09, under SEARCH_TRIGRAM_THRESHOLD's 0.3, so the full-text and
// trigram lists cannot find the seed: only the vector list can.
var (
	seed = map[string]any{
		"title":       "Go module downloads hang behind the corporate proxy",
		"description": "go mod download waits forever when HTTPS_PROXY is set: the TLS handshake with proxy.golang.org never completes.",
		"workaround":  "Set GOPROXY=direct so modules come straight from their origin.",
	}
	distractor = map[string]any{
		"title":       "Dark editor theme makes diff colors unreadable",
		"description": "Red and green diff lines look the same in the dark theme, so removed and added code are hard to tell apart.",
	}
	paraphrase = "package installs stall on restricted networks"
)

// unembeddedSeed is the other cause of a query-mode failure: the warm-up
// proves a query embeds in time, not that the seed did, and a report whose
// embed fails or outruns EMBEDDING_TIMEOUT is stored without a vector, where
// only the full-text and trigram lists, which cannot match the paraphrase,
// see it.
const unembeddedSeed = "Besides a ranking fault, the seed may have been stored without a vector, " +
	"its embed having failed or outrun EMBEDDING_TIMEOUT: the instance's ollama and papercuts logs show which"

// TestVectorSearch seeds a papercut and a distractor in this run's repo, then
// checks that a paraphrased query finds the seed first through the vector
// list alone, and that neither search mode reports degraded.
func TestVectorSearch(t *testing.T) {
	c := connect(t)
	repo := harness.RepoName(t)
	for _, field := range []string{"title", "description", "workaround"} {
		seedWords := words(seed[field].(string))
		for _, w := range words(paraphrase) {
			if slices.Contains(seedWords, w) {
				t.Fatalf("the paraphrase shares %q with the seed's %s; it must share no word", w, field)
			}
		}
	}

	// One map serves as the papercuts' context and as the searches' filter.
	reportCtx := map[string]any{"repo_name": repo}
	target := c.Seed(withContext(seed, reportCtx))
	other := c.Seed(withContext(distractor, reportCtx))

	query := search(t, c, "query-mode search", map[string]any{"query": paraphrase, "context_filter": reportCtx})
	results := harness.Results(t, query)
	if len(results) == 0 {
		t.Fatalf("query-mode search returned nothing, want papercut %v first. %s", target["id"], unembeddedSeed)
	}
	if results[0]["id"] != target["id"] {
		t.Errorf("query-mode search: first result %v (%v), want papercut %v (%v). %s",
			results[0]["id"], results[0]["title"], target["id"], target["title"], unembeddedSeed)
	}
	if match, _ := results[0]["match"].([]any); !slices.Equal(match, []any{"vector"}) {
		t.Errorf("query-mode search: first result's match = %v, want [vector]", results[0]["match"])
	}

	browse := search(t, c, "browse-mode search", map[string]any{"context_filter": reportCtx})
	var ids []any
	for _, r := range harness.Results(t, browse) {
		ids = append(ids, r["id"])
	}
	if len(ids) != 2 || !slices.Contains(ids, target["id"]) || !slices.Contains(ids, other["id"]) {
		t.Errorf("browse-mode search ids = %v, want %v and %v", ids, target["id"], other["id"])
	}
}

// words splits s into lowercase runs of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// withContext returns a copy of the papercuts_report arguments report with
// its context set to reportCtx.
func withContext(report, reportCtx map[string]any) map[string]any {
	out := map[string]any{"context": reportCtx}
	for k, v := range report {
		out[k] = v
	}
	return out
}
