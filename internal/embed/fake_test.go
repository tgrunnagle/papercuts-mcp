package embed

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func TestNoopReturnsErrDisabled(t *testing.T) {
	cfg := defaultConfig(t, "http://example.invalid/v1")
	cfg.Enabled = false
	e := New(cfg)
	if _, ok := e.(noop); !ok {
		t.Fatalf("New with EMBEDDING_ENABLED=false returned %T, want noop", e)
	}
	if _, err := e.EmbedDocuments(ctx, []string{"x"}); !errors.Is(err, ErrDisabled) {
		t.Errorf("EmbedDocuments error = %v, want ErrDisabled", err)
	}
	if _, err := e.EmbedQuery(ctx, "x"); !errors.Is(err, ErrDisabled) {
		t.Errorf("EmbedQuery error = %v, want ErrDisabled", err)
	}
	if e.Model() != "" || e.Dimensions() != 768 {
		t.Errorf("Model() = %q, Dimensions() = %d; want \"\" and 768", e.Model(), e.Dimensions())
	}
	cfg.Enabled = true
	if _, ok := New(cfg).(*Client); !ok {
		t.Errorf("New with EMBEDDING_ENABLED=true did not return a *Client")
	}
}

// goldenPrefix is the start of Vector("docker hangs", 8), pinned so that a
// change to the derivation, which would make vectors differ across
// processes and versions, fails the test.
var goldenPrefix = []float32{0.34814325, 0.5296553}

func TestFakeDeterministic(t *testing.T) {
	f := NewFake("fake-model", 8)
	a1, err := f.EmbedQuery(ctx, "docker hangs")
	if err != nil {
		t.Fatal(err)
	}
	vs, err := f.EmbedDocuments(ctx, []string{"docker hangs", "go test is slow"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a1, vs[0]) {
		t.Errorf("the same text gave different vectors across calls")
	}
	if !reflect.DeepEqual(a1[:2], goldenPrefix) {
		t.Errorf("Vector(\"docker hangs\", 8) starts %v, want %v: vectors would differ across runs", a1[:2], goldenPrefix)
	}
	if reflect.DeepEqual(vs[0], vs[1]) {
		t.Errorf("different texts gave the same vector")
	}
	for _, dims := range []int{1, 7, 8, 9, 768, 2000} {
		v := NewFake("m", dims)
		got, err := v.EmbedQuery(ctx, "some text")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != dims {
			t.Errorf("dims %d: vector has %d components", dims, len(got))
		}
		var sum float64
		for _, x := range got {
			sum += float64(x) * float64(x)
		}
		if math.Abs(math.Sqrt(sum)-1) > 1e-5 {
			t.Errorf("dims %d: vector length %f, want 1", dims, math.Sqrt(sum))
		}
	}
	if f.Model() != "fake-model" || f.Dimensions() != 8 {
		t.Errorf("Model() = %q, Dimensions() = %d", f.Model(), f.Dimensions())
	}
}

func TestFakeFailureAndRecording(t *testing.T) {
	f := NewFake("m", 4)
	f.FailNext(2)
	if _, err := f.EmbedQuery(ctx, "a"); !errors.Is(err, ErrFake) {
		t.Errorf("call 1: error %v, want ErrFake", err)
	}
	if _, err := f.EmbedDocuments(ctx, []string{"b", "c"}); !errors.Is(err, ErrFake) {
		t.Errorf("call 2: error %v, want ErrFake", err)
	}
	if _, err := f.EmbedDocuments(ctx, []string{"d"}); err != nil {
		t.Errorf("call 3: error %v, want success", err)
	}
	f.Reject("bad")
	if _, err := f.EmbedDocuments(ctx, []string{"ok", "bad"}); !errors.Is(err, ErrFake) {
		t.Errorf("batch with a rejected text: error %v, want ErrFake", err)
	}
	if _, err := f.EmbedDocuments(ctx, []string{"ok"}); err != nil {
		t.Errorf("batch without the rejected text: error %v", err)
	}
	if want := []string{"a", "b", "c", "d", "ok", "bad", "ok"}; !reflect.DeepEqual(f.Texts(), want) {
		t.Errorf("Texts() = %v, want %v", f.Texts(), want)
	}
	if got := len(f.Calls()); got != 5 {
		t.Errorf("%d calls recorded, want 5", got)
	}
}

func TestFakeBlock(t *testing.T) {
	f := NewFake("m", 4)
	release := f.Block()
	done := make(chan error, 1)
	go func() { _, err := f.EmbedQuery(ctx, "x"); done <- err }()
	<-f.Entered()
	select {
	case err := <-done:
		t.Fatalf("blocked call returned %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Errorf("released call: %v", err)
	}

	release = f.Block()
	defer release()
	cctx, cancel := context.WithCancel(ctx)
	go func() { _, err := f.EmbedQuery(cctx, "y"); done <- err }()
	<-f.Entered()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled blocked call: %v, want context.Canceled", err)
	}
}
