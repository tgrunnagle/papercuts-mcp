package papercuts

import (
	"reflect"
	"testing"
	"time"
)

func TestRecordSummary(t *testing.T) {
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	seen := created.Add(time.Hour)
	fixed := ResolutionFixed
	w := "restart it"
	r := Record{
		Papercut: Papercut{ID: 7, Title: "t", Description: "d", CreatedAt: created,
			Context: map[string]any{"repo_name": "org/repo", "tool": "x"}},
		Metadata: Metadata{PapercutID: 7, Severity: SeverityHigh, Active: false, Resolution: &fixed,
			ResolvedAt: &seen},
		Projection: Projection{CurrentWorkaround: &w, OccurrenceCount: 2, LastSeenAt: seen},
	}
	want := Summary{
		ID: 7, Title: "t", Severity: SeverityHigh, Active: false, Resolution: &fixed, ResolvedAt: &seen,
		CurrentWorkaround: &w, OccurrenceCount: 2, LastSeenAt: seen, CreatedAt: created, RepoName: new("org/repo"),
	}
	if got := RecordSummary(r); !reflect.DeepEqual(got, want) {
		t.Errorf("RecordSummary = %+v, want %+v", got, want)
	}

	// repo_name is taken only when it is a string.
	r.Papercut.Context = map[string]any{"repo_name": 42}
	if got := RecordSummary(r).RepoName; got != nil {
		t.Errorf("RepoName = %q for a non-string repo_name, want nil", *got)
	}
	r.Papercut.Context = nil
	if got := RecordSummary(r).RepoName; got != nil {
		t.Errorf("RepoName = %q for no context, want nil", *got)
	}
}
