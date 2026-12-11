//go:build integration

package papercuts_test

import (
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// reportWith creates a papercut whose report has context c and returns its
// id.
func (e env) reportWith(t *testing.T, title string, c map[string]any) int64 {
	t.Helper()
	res, err := e.svc.Create(ctx, papercuts.Report{Title: title, Description: "description of " + title, Context: c}, nil)
	if err != nil {
		t.Fatalf("create %q: %v", title, err)
	}
	return res.Record.Papercut.ID
}

// occurrenceWith records an occurrence with context c and returns it.
func (e env) occurrenceWith(t *testing.T, id int64, c map[string]any) papercuts.Addendum {
	t.Helper()
	res, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Context: c})
	if err != nil {
		t.Fatalf("record occurrence on %d: %v", id, err)
	}
	return res.Occurrence
}

// addendumWith adds a note or workaround with context c.
func (e env) addendumWith(t *testing.T, id int64, kind papercuts.AddendumKind, c map[string]any) {
	t.Helper()
	if _, err := e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: kind, Body: string(kind) + " body", Context: c}); err != nil {
		t.Fatalf("add %s to %d: %v", kind, id, err)
	}
}

// versions returns a record's recorded versions as key to version.
func versions(r papercuts.Record) map[string]string {
	out := map[string]string{}
	for k, v := range r.RecordedVersions {
		out[k] = v.Version
	}
	return out
}

// commits returns a record's recorded commits as repo_name to commit.
func commits(r papercuts.Record) map[string]string {
	out := map[string]string{}
	for k, c := range r.RecordedCommits {
		out[k] = c.Commit
	}
	return out
}

func checkVersions(t *testing.T, r papercuts.Record, want map[string]string) {
	t.Helper()
	if got := versions(r); !maps.Equal(got, want) {
		t.Errorf("recorded versions = %v, want %v", got, want)
	}
}

func checkCommits(t *testing.T, r papercuts.Record, want map[string]string) {
	t.Helper()
	if got := commits(r); !maps.Equal(got, want) {
		t.Errorf("recorded commits = %v, want %v", got, want)
	}
}

// TestGetRecordedVersionLatestOccurrence covers #72 AC2.1: the latest
// occurrence wins over the report, and a later note is never read.
func TestGetRecordedVersionLatestOccurrence(t *testing.T) {
	e := newEnv(t)
	id := e.reportWith(t, "gh pr view fails on draft pull requests", map[string]any{"versions": map[string]any{"gh": "2.80.0"}})
	occ := e.occurrenceWith(t, id, map[string]any{"versions": map[string]any{"gh": "2.106.1"}})
	e.addendumWith(t, id, papercuts.AddendumNote, map[string]any{"versions": map[string]any{"gh": "9.9.9"}})

	r := e.get(t, id)
	got, ok := r.RecordedVersions["gh"]
	if !ok || len(r.RecordedVersions) != 1 || got.Version != "2.106.1" || !got.SeenAt.Equal(occ.CreatedAt) {
		t.Errorf("recorded versions = %+v, want only gh 2.106.1 seen at the occurrence's created_at %v", r.RecordedVersions, occ.CreatedAt)
	}
}

// TestGetRecordedVersionsPerKey covers #72 AC2.2: each versions key is
// tracked on its own, so a key missing from a later occurrence keeps the
// report's value and its created_at.
func TestGetRecordedVersionsPerKey(t *testing.T) {
	e := newEnv(t)
	id := e.reportWith(t, "go vet reports a false loopclosure warning", map[string]any{"versions": map[string]any{"gh": "1", "go": "1.25"}})
	e.occurrenceWith(t, id, map[string]any{"versions": map[string]any{"gh": "2"}})

	r := e.get(t, id)
	checkVersions(t, r, map[string]string{"gh": "2", "go": "1.25"})
	if !r.RecordedVersions["go"].SeenAt.Equal(r.Papercut.CreatedAt) {
		t.Errorf("go seen_at = %v, want the report's created_at %v", r.RecordedVersions["go"].SeenAt, r.Papercut.CreatedAt)
	}
}

// TestGetRecordedVersionsIgnoredShapes covers #72 AC2.3: non-string
// versions values and a versions that is not an object are ignored, and
// note, workaround, state_change, and metadata contexts are never read.
func TestGetRecordedVersionsIgnoredShapes(t *testing.T) {
	e := newEnv(t)
	id := e.reportWith(t, "task lint reports unformatted files on Windows", map[string]any{"versions": map[string]any{
		"gh": "2.80.0", "num": 3, "arr": []any{"1", "2"}, "obj": map[string]any{"v": "1"}, "flag": true,
	}})
	// Each later occurrence holds a shape that must be ignored, so gh keeps
	// the report's value.
	for _, v := range []any{"2.0", 2, []any{"2.0"}, true} {
		e.occurrenceWith(t, id, map[string]any{"versions": v})
	}
	e.occurrenceWith(t, id, map[string]any{"versions": map[string]any{"gh": 9, "go": []any{"1.26"}}})

	// Contexts of kinds that never count.
	other := map[string]any{"versions": map[string]any{"gh": "9.9.9", "node": "22"}, "repo_name": "org/repo", "commit": "abcdef1"}
	e.addendumWith(t, id, papercuts.AddendumNote, other)
	e.addendumWith(t, id, papercuts.AddendumWorkaround, other)
	e.update(t, papercuts.UpdateRequest{ID: id, ContextPatch: papercuts.Some[any](other)})
	if err := e.st.WriteTx(ctx, func(tx pgx.Tx) error {
		_, err := e.st.AppendAddendum(ctx, tx, papercuts.NewAddendum{PapercutID: id, Kind: papercuts.AddendumStateChange, Context: other})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	r := e.get(t, id)
	checkVersions(t, r, map[string]string{"gh": "2.80.0"})
	checkCommits(t, r, map[string]string{})
}

// TestGetRecordedCommitRejectedShapes covers #72 AC2.4: a commit that does
// not match papercuts.CommitPattern is never returned; the latest matching
// one is, or none.
func TestGetRecordedCommitRejectedShapes(t *testing.T) {
	e := newEnv(t)
	const repo = "tgrunnagle/papercuts-mcp"
	good := "0123456789abcdef0123456789abcdef01234567"
	id := e.reportWith(t, "make e2e leaves containers behind", map[string]any{"repo_name": repo, "commit": good})
	bad := []any{"--output=/tmp/x", "HEAD", "$(id)", "abc123", "0123456789ABCDEF", good + "0", "abcdef1 ", 1234567}
	for _, c := range bad {
		e.occurrenceWith(t, id, map[string]any{"repo_name": repo, "commit": c})
	}
	checkCommits(t, e.get(t, id), map[string]string{repo: good})

	short := "abcdef1"
	e.occurrenceWith(t, id, map[string]any{"repo_name": repo, "commit": short})
	checkCommits(t, e.get(t, id), map[string]string{repo: short})

	// Only rejected shapes, or a commit without a string repo_name: no entry.
	none := e.reportWith(t, "go generate rewrites unrelated files", map[string]any{"repo_name": repo, "commit": "HEAD"})
	e.occurrenceWith(t, none, map[string]any{"repo_name": repo, "commit": "$(id)"})
	e.occurrenceWith(t, none, map[string]any{"commit": good})
	e.occurrenceWith(t, none, map[string]any{"repo_name": []any{repo}, "commit": good})
	checkCommits(t, e.get(t, none), map[string]string{})
}

// TestGetRecordedCommitsTwoRepos covers #72 AC2.5: one entry per repo_name,
// each the latest for that repo.
func TestGetRecordedCommitsTwoRepos(t *testing.T) {
	e := newEnv(t)
	id := e.reportWith(t, "docker compose up fails on a stale network", map[string]any{"repo_name": "org/a", "commit": "aaaaaaa"})
	e.occurrenceWith(t, id, map[string]any{"repo_name": "org/b", "commit": "bbbbbbb"})
	occA := e.occurrenceWith(t, id, map[string]any{"repo_name": "org/a", "commit": "aaaaaa2"})
	occB := e.occurrenceWith(t, id, map[string]any{"repo_name": "org/b", "commit": "bbbbbb2"})

	r := e.get(t, id)
	checkCommits(t, r, map[string]string{"org/a": "aaaaaa2", "org/b": "bbbbbb2"})
	if !r.RecordedCommits["org/a"].SeenAt.Equal(occA.CreatedAt) || !r.RecordedCommits["org/b"].SeenAt.Equal(occB.CreatedAt) {
		t.Errorf("recorded commits = %+v, want seen_at %v and %v", r.RecordedCommits, occA.CreatedAt, occB.CreatedAt)
	}
}

// TestGetRecordedEmpty checks that a papercut with neither key gets empty,
// non-nil maps, and that a multi-id get keeps each papercut's values apart.
func TestGetRecordedEmpty(t *testing.T) {
	e := newEnv(t)
	plain := e.report(t, "go test caches a stale result")
	with := e.reportWith(t, "gh auth status hangs", map[string]any{"versions": map[string]any{"gh": "2.80.0"}, "repo_name": "org/a", "commit": "abcdef1"})
	res, err := e.svc.Get(ctx, papercuts.GetInput{IDs: []int64{plain, with}})
	if err != nil || len(res.Records) != 2 {
		t.Fatalf("get: %v (found %d)", err, len(res.Records))
	}
	if r := res.Records[0]; r.RecordedVersions == nil || r.RecordedCommits == nil || len(r.RecordedVersions) != 0 || len(r.RecordedCommits) != 0 {
		t.Errorf("papercut without versions: recorded versions %v, commits %v; want empty, non-nil", r.RecordedVersions, r.RecordedCommits)
	}
	checkVersions(t, res.Records[1], map[string]string{"gh": "2.80.0"})
	checkCommits(t, res.Records[1], map[string]string{"org/a": "abcdef1"})
}

// TestGetRecordedVersionEmptyString checks that an empty string is a string:
// it is recorded like any other version, and a later empty value replaces an
// earlier one (docs/design/mvp.md § 4.3 counts every string value).
func TestGetRecordedVersionEmptyString(t *testing.T) {
	e := newEnv(t)
	id := e.reportWith(t, "kubectl port-forward drops after idle", map[string]any{"versions": map[string]any{"kubectl": "1.31.0", "kind": ""}})
	checkVersions(t, e.get(t, id), map[string]string{"kubectl": "1.31.0", "kind": ""})
	e.occurrenceWith(t, id, map[string]any{"versions": map[string]any{"kubectl": ""}})
	checkVersions(t, e.get(t, id), map[string]string{"kubectl": "", "kind": ""})
}

// TestGetRecordedLatestByID checks that two occurrences sharing one
// created_at, written in one transaction, are ordered by id: the higher id
// wins (docs/design/mvp.md § 4.2).
func TestGetRecordedLatestByID(t *testing.T) {
	e := newEnv(t)
	id := e.reportWith(t, "go mod tidy drops a needed replace", map[string]any{"versions": map[string]any{"go": "1.25.0"}})
	var occ []papercuts.Addendum
	if err := e.st.WriteTx(ctx, func(tx pgx.Tx) error {
		for _, c := range []map[string]any{
			{"versions": map[string]any{"go": "1.26.0"}, "repo_name": "org/a", "commit": "aaaaaaa"},
			{"versions": map[string]any{"go": "1.27.0"}, "repo_name": "org/a", "commit": "bbbbbbb"},
		} {
			a, err := e.st.AppendAddendum(ctx, tx, papercuts.NewAddendum{PapercutID: id, Kind: papercuts.AddendumOccurrence, Context: c})
			if err != nil {
				return err
			}
			occ = append(occ, a)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	first, second := occ[0], occ[1]
	if !first.CreatedAt.Equal(second.CreatedAt) || second.ID <= first.ID {
		t.Fatalf("occurrences %d at %v and %d at %v, want one created_at and ascending ids", first.ID, first.CreatedAt, second.ID, second.CreatedAt)
	}
	r := e.get(t, id)
	checkVersions(t, r, map[string]string{"go": "1.27.0"})
	checkCommits(t, r, map[string]string{"org/a": "bbbbbbb"})
}
