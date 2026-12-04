//go:build integration

package search

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
	"github.com/tgrunnagle/papercuts-mcp/internal/store"
)

// dockerTitle is the calibration title of docs/design/mvp.md § 12 item 3.1.
const dockerTitle = "`go test ./...` hangs when Docker is not running"

// seedDocker stores the calibration papercut and an unrelated one, and
// returns the calibration papercut's id.
func (e env) seedDocker(t *testing.T) int64 {
	t.Helper()
	return e.seed(t, []store.NewPapercut{report(dockerTitle), report("flaky widget in the settings page")})[0]
}

// AC3.1: a one-word query matches a long title.
func TestTrigramShortQuery(t *testing.T) {
	e := newEnv(t)
	id := e.seedDocker(t)
	assertOrder(t, "docker", e.trigram(t, "docker", anyState), id)
}

// AC3.2: a substitution typo matches at the default threshold.
func TestTrigramSubstitutionTypo(t *testing.T) {
	e := newEnv(t)
	id := e.seedDocker(t)
	assertOrder(t, "dicker", e.trigram(t, "dicker", anyState), id)
}

// AC3.3: the configured threshold reaches Postgres.
func TestTrigramThresholdApplied(t *testing.T) {
	e := newEnv(t)
	id := e.seedDocker(t)
	strict := mustLists(t, e.pool, 0.9)

	got, err := strict.Trigram(ctx, "dicker", anyState)
	if err != nil {
		t.Fatal(err)
	}
	assertSet(t, "dicker at 0.9", got)
	got, err = strict.Trigram(ctx, "docker", anyState)
	if err != nil {
		t.Fatal(err)
	}
	assertSet(t, "docker at 0.9", got, id)
	assertSet(t, "dicker at 0.3", e.trigram(t, "dicker", anyState), id)
}

// AC3.4: the threshold does not stay on the pooled connection.
func TestTrigramThresholdDoesNotLeak(t *testing.T) {
	e := newEnv(t)
	e.seedDocker(t)
	pool := e.singleConnPool(t)
	l := mustLists(t, pool, 0.9)

	if _, err := l.Trigram(ctx, "docker", anyState); err != nil {
		t.Fatal(err)
	}
	var got, reset string
	if err := pool.QueryRow(ctx, `SELECT current_setting('pg_trgm.word_similarity_threshold'), reset_val
		FROM pg_settings WHERE name = 'pg_trgm.word_similarity_threshold'`).Scan(&got, &reset); err != nil {
		t.Fatal(err)
	}
	if got != "0.6" || got != reset {
		t.Errorf("pg_trgm.word_similarity_threshold after the call = %q (reset value %q), want the server default 0.6", got, reset)
	}
}

// AC3.5: the trigram list applies the shared filter.
func TestTrigramAppliesFilter(t *testing.T) {
	e := newEnv(t)
	ids := e.seed(t, []store.NewPapercut{report("docker hangs on start"), report("docker crashes on stop")})
	active, inactive := ids[0], ids[1]
	e.close(t, inactive, papercuts.ResolutionFixed, nil)

	assertSet(t, "active", e.trigram(t, "docker", Filter{State: StateActive}), active)
	assertSet(t, "any", e.trigram(t, "docker", anyState), active, inactive)
}
