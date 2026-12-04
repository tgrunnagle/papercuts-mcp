package search

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

// testTrigramThreshold is the SEARCH_TRIGRAM_THRESHOLD default, which
// internal/config owns.
const testTrigramThreshold = 0.3

func TestNewTrigramThreshold(t *testing.T) {
	for _, v := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := New(nil, v); err == nil {
			t.Errorf("New(%v): want an error", v)
		}
	}
	for v, want := range map[float64]string{0: "0", testTrigramThreshold: "0.3", 1: "1"} {
		l, err := New(nil, v)
		if err != nil || l.trigramThreshold != want {
			t.Errorf("New(%v) = %+v, %v; want threshold %q", v, l, err, want)
		}
	}
}

func TestVectorQueryChecksInputs(t *testing.T) {
	f := Filter{State: StateAny}
	_, _, err := vectorQuery(make([]float32, 3), "m", 768, f)
	if err == nil || !strings.Contains(err.Error(), "3") || !strings.Contains(err.Error(), "768") {
		t.Errorf("dimension mismatch: err = %v, want one naming 3 and 768", err)
	}
	if _, _, err := vectorQuery(nil, "m", 0, f); err == nil {
		t.Error("zero dimension: want an error")
	}
	if _, _, err := vectorQuery(make([]float32, 2), "m", 2, f); err == nil || !strings.Contains(err.Error(), "zero norm") {
		t.Errorf("zero vector: err = %v, want a zero norm error", err)
	}
	if _, _, err := vectorQuery([]float32{0, 1}, "", 2, f); err == nil {
		t.Error("empty model: want an error")
	}
	if _, _, err := vectorQuery([]float32{0, 1}, "m", 2, Filter{}); err == nil {
		t.Error("invalid filter: want an error")
	}
	sql, a, err := vectorQuery([]float32{0.5, -1}, "m", 2, Filter{State: StateActive})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, args{"[0.5,-1]", "m"}) {
		t.Errorf("args = %#v", a)
	}
	for _, frag := range []string{"s.embedding IS NOT NULL", "s.embedding_model = $2", "m.active",
		"ORDER BY s.embedding <=> $1::text::vector LIMIT 50"} {
		if !strings.Contains(sql, frag) {
			t.Errorf("vector SQL lacks %q:\n%s", frag, sql)
		}
	}
}

func TestSortHits(t *testing.T) {
	hits := []VectorHit{{1, 0.5}, {2, 0.1}, {3, 0.5}, {4, 0.3}}
	sortHits(hits)
	want := []VectorHit{{2, 0.1}, {4, 0.3}, {3, 0.5}, {1, 0.5}}
	if !reflect.DeepEqual(hits, want) {
		t.Errorf("sortHits = %v, want %v", hits, want)
	}
}
