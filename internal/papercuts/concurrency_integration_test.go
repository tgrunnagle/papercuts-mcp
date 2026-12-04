//go:build integration

package papercuts_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

const races = 50

// race runs a and b at once and returns their errors.
func race(a, b func() error) (errA, errB error) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(2)
	go func() { defer wg.Done(); <-start; errA = a() }()
	go func() { defer wg.Done(); <-start; errB = b() }()
	close(start)
	wg.Wait()
	return errA, errB
}

// noConstraintError fails the test on a database error, such as a CHECK
// violation: every rule must be caught before the write.
func noConstraintError(t *testing.T, err error) {
	t.Helper()
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		t.Fatalf("database error %s: %v", pe.Code, err)
	}
}

func TestConcurrentCloseReopenHistoryChains(t *testing.T) {
	e := newEnv(t)
	id := e.report(t, "flapping")
	for i := 0; i < races; i++ {
		errClose, errReopen := race(
			func() error {
				_, err := e.svc.Update(ctx, resolveReq(id, papercuts.ResolutionFixed, "fixed again"))
				return err
			},
			func() error {
				_, err := e.svc.RecordOccurrence(ctx, papercuts.OccurrenceInput{ID: id, Reopen: true})
				return err
			},
		)
		for _, err := range []error{errClose, errReopen} {
			noConstraintError(t, err)
			if err != nil {
				t.Fatalf("race %d: %v", i, err)
			}
		}
	}

	scs := e.addendums(t, id, papercuts.AddendumStateChange)
	if len(scs) < races {
		t.Fatalf("%d state changes after %d races, want at least %d (every race closes or reopens)", len(scs), races, races)
	}
	if from, _ := scs[0].Context["from"].(map[string]any); from["active"] != true {
		t.Errorf("first state change starts from %v, want the active papercut", from)
	}
	for i := 1; i < len(scs); i++ {
		prevTo := scs[i-1].Context["to"]
		from, _ := scs[i].Context["from"].(map[string]any)
		cur := map[string]any{}
		for k, v := range from {
			if k != "resolution_note" {
				cur[k] = v
			}
		}
		if !reflect.DeepEqual(cur, prevTo) {
			t.Fatalf("state change %d (id %d) starts from %v, but the previous one ended at %v", i, scs[i].ID, cur, prevTo)
		}
	}
	final := e.get(t, id).Metadata
	if last := scs[len(scs)-1].Context["to"]; !reflect.DeepEqual(last, toView(final)) {
		t.Errorf("last state change ends at %v, metadata is %v", last, toView(final))
	}
}

func TestConcurrentCloseWorkaround(t *testing.T) {
	e := newEnv(t)
	rejected := 0
	for i := 0; i < races; i++ {
		id := e.report(t, "race")
		var wa papercuts.AddendumResult
		errClose, errWA := race(
			func() error {
				_, err := e.svc.Update(ctx, resolveReq(id, papercuts.ResolutionWontFix, "accepted"))
				return err
			},
			func() error {
				var err error
				wa, err = e.svc.AddAddendum(ctx, papercuts.AddendumInput{ID: id, Kind: papercuts.AddendumWorkaround, Body: "retry"})
				return err
			},
		)
		noConstraintError(t, errClose)
		noConstraintError(t, errWA)
		if errClose != nil {
			t.Fatalf("race %d: close: %v", i, errClose)
		}
		scs := e.addendums(t, id, papercuts.AddendumStateChange)
		if len(scs) != 1 {
			t.Fatalf("race %d: %d state changes", i, len(scs))
		}
		if errWA != nil {
			var se *papercuts.StateError
			if !errors.As(errWA, &se) || !strings.Contains(errWA.Error(), "reactivate it") {
				t.Fatalf("race %d: workaround error %v, want the inactive error", i, errWA)
			}
			rejected++
			continue
		}
		if wa.Addendum.ID >= scs[0].ID {
			t.Fatalf("race %d: workaround %d committed after the close's state_change %d", i, wa.Addendum.ID, scs[0].ID)
		}
	}
	t.Logf("%d of %d workarounds were rejected as inactive", rejected, races)
}

func TestConcurrentMutualDuplicates(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < races; i++ {
		a, b := e.report(t, "A"), e.report(t, "B")
		// Each race gets its own deadline, so a timeout means this race hung.
		tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		errAB, errBA := race(
			func() error { _, err := e.svc.Update(tctx, duplicateReq(a, b)); return err },
			func() error { _, err := e.svc.Update(tctx, duplicateReq(b, a)); return err },
		)
		timedOut := tctx.Err() != nil
		cancel()
		if timedOut {
			t.Fatalf("race %d: deadline exceeded (deadlock?): %v %v", i, errAB, errBA)
		}
		noConstraintError(t, errAB)
		noConstraintError(t, errBA)
		if (errAB == nil) == (errBA == nil) {
			t.Fatalf("race %d: errors %v and %v, want exactly one success", i, errAB, errBA)
		}
		loser := errAB
		if loser == nil {
			loser = errBA
		}
		var se *papercuts.StateError
		if !errors.As(loser, &se) || !strings.Contains(loser.Error(), "(this papercut)") {
			t.Fatalf("race %d: loser error %v, want the duplicate-target error", i, loser)
		}
	}
}
