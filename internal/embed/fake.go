package embed

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"sync"
)

// ErrFake is the error a Fake returns for a failed or rejected call.
var ErrFake = errors.New("fake embedder: call failed")

// Fake is a deterministic Embedder for tests (docs/design/mvp.md § 6.1). A
// text's vector is derived from a SHA-256 hash of the text alone, so it is
// the same across calls and processes, and has unit length. It lives in a
// non-test file so that other packages' tests can use it.
//
// Its controls let a test make it fail, reject chosen texts, or block, and
// it records every text it is given. It is safe for concurrent use.
type Fake struct {
	model string
	dims  int

	mu       sync.Mutex
	failNext int
	reject   map[string]bool
	gate     chan struct{} // non-nil while blocked; closed by the release
	calls    [][]string
	entered  chan struct{}
}

var _ Embedder = (*Fake)(nil)

// NewFake returns a working fake for model with dims dimensions.
func NewFake(model string, dims int) *Fake {
	return &Fake{model: model, dims: dims, reject: map[string]bool{}, entered: make(chan struct{}, 1024)}
}

// Model returns the model the fake was made with.
func (f *Fake) Model() string { return f.model }

// Dimensions returns the dimension the fake was made with.
func (f *Fake) Dimensions() int { return f.dims }

// FailNext makes the next n calls return ErrFake.
func (f *Fake) FailNext(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = n
}

// Reject makes every call that includes one of texts return ErrFake, as a
// provider rejects a batch with one input over its context window. Texts are
// matched as given to the fake, without any prefix.
func (f *Fake) Reject(texts ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range texts {
		f.reject[t] = true
	}
}

// RejectAll makes every call return ErrFake until Reset.
func (f *Fake) RejectAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reject = nil
}

// Reset clears FailNext, Reject, and RejectAll.
func (f *Fake) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext, f.reject = 0, map[string]bool{}
}

// Block makes every later call wait, after recording its texts and signaling
// Entered, until release is called or the call's context is done. release
// may be called more than once.
func (f *Fake) Block() (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			if f.gate == gate {
				f.gate = nil
			}
			f.mu.Unlock()
			close(gate)
		})
	}
}

// Entered receives once for every call, as it starts, after its texts are
// recorded.
func (f *Fake) Entered() <-chan struct{} { return f.entered }

// Calls returns the texts of every call so far, one slice per call.
func (f *Fake) Calls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = slices.Clone(c)
	}
	return out
}

// Texts returns every text passed to the fake, in call order.
func (f *Fake) Texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c...)
	}
	return out
}

// EmbedDocuments returns Vector of each text.
func (f *Fake) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return [][]float32{}, nil
	}
	if err := f.call(ctx, texts); err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = Vector(t, f.dims)
	}
	return out, nil
}

// EmbedQuery returns Vector of text.
func (f *Fake) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	if err := f.call(ctx, []string{text}); err != nil {
		return nil, err
	}
	return Vector(text, f.dims), nil
}

// call records texts, waits while blocked, and returns the configured
// failure, if any.
func (f *Fake) call(ctx context.Context, texts []string) error {
	f.mu.Lock()
	f.calls = append(f.calls, slices.Clone(texts))
	gate := f.gate
	f.mu.Unlock()
	select {
	case f.entered <- struct{}{}:
	default:
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext > 0 {
		f.failNext--
		return ErrFake
	}
	if f.reject == nil {
		return ErrFake
	}
	for _, t := range texts {
		if f.reject[t] {
			return ErrFake
		}
	}
	return nil
}

// Vector is the fake's vector for text: dims components drawn from SHA-256
// hashes of the text and a block counter, scaled to unit length.
func Vector(text string, dims int) []float32 {
	v := make([]float32, dims)
	var sum float64
	var block [sha256.Size]byte
	for i := range v {
		if i%(sha256.Size/4) == 0 {
			var ctr [8]byte
			binary.BigEndian.PutUint64(ctr[:], uint64(i/(sha256.Size/4)))
			block = sha256.Sum256(append(ctr[:], text...))
		}
		u := binary.BigEndian.Uint32(block[(i%(sha256.Size/4))*4:])
		x := float64(u)/math.MaxUint32*2 - 1
		v[i] = float32(x)
		sum += x * x
	}
	norm := math.Sqrt(sum)
	if norm == 0 {
		v[0], norm = 1, 1
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / norm)
	}
	return v
}
