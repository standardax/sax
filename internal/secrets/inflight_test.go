package secrets

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// gatedSource is a gated:// source (a test scheme) that counts what it's asked for and answers once its gate opens.
type gatedSource struct {
	mu      sync.Mutex
	asked   []string
	started chan struct{}
	gate    chan struct{}
}

func (*gatedSource) Scheme() string { return "gated" }

func (g *gatedSource) ResolveBatch(ctx context.Context, refs []string) (map[string]string, error) {
	g.mu.Lock()
	g.asked = append(g.asked, refs...)
	g.mu.Unlock()
	g.started <- struct{}{}
	<-g.gate
	out := map[string]string{}
	for _, r := range refs {
		out[r] = "value-of-" + r
	}
	return out, nil
}

// Two Resolves of one uncached reference ask its source once: the second waits for the first's
// answer (one op inject, one sign-in prompt), and batches that overlap ask for each reference
// once.
func TestResolveFetchesAReferenceOnce(t *testing.T) {
	src := &gatedSource{started: make(chan struct{}, 4), gate: make(chan struct{})}
	RegisterScheme("gated", SchemeDef{Check: func(string) error { return nil }, Source: func() Source { return &gatedSource{} }})
	t.Cleanup(func() { UnregisterScheme("gated") })
	r := NewResolver(src)
	a, b, c := "gated://V/a/f", "gated://V/b/f", "gated://V/c/f"
	var wg sync.WaitGroup
	results := make([]map[string]string, 2)
	errs := make([]error, 2)
	wg.Add(1)
	go func() { defer wg.Done(); results[0], errs[0] = r.Resolve(context.Background(), []string{a, b}) }()
	<-src.started // the first batch has claimed a and b
	wg.Add(1)
	go func() { defer wg.Done(); results[1], errs[1] = r.Resolve(context.Background(), []string{b, c}) }()
	<-src.started // the second asks for c only, then waits for b
	close(src.gate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatal(i, err)
		}
	}
	if results[0][a] != "value-of-"+a || results[0][b] != "value-of-"+b || results[1][b] != "value-of-"+b || results[1][c] != "value-of-"+c {
		t.Fatalf("results %v", results)
	}
	slices.Sort(src.asked)
	if !slices.Equal(src.asked, []string{a, b, c}) {
		t.Fatalf("the source was asked for %v", src.asked)
	}
	select {
	case <-src.started:
		t.Fatal("a third batch")
	case <-time.After(50 * time.Millisecond):
	}
}

// A reference's spellings share one cache entry, its Canonical one (sxcount://p/n/latest is
// sxcount://p/n): a write through one spelling is what the other reads, and one Resolve with both
// asks once.
func TestSpellingsShareTheirValue(t *testing.T) {
	RegisterScheme("sxcount", SchemeDef{Check: func(string) error { return nil }, Source: func() Source { return &countingSource{} },
		Canonical: func(ref string) string { return strings.TrimSuffix(ref, "/latest") }})
	t.Cleanup(func() { UnregisterScheme("sxcount") })
	src := &countingSource{vals: map[string]string{"sxcount://my-project/tok": "old-value-0123456"}}
	r := NewResolver(src)
	got, err := r.Resolve(context.Background(), []string{"sxcount://my-project/tok", "sxcount://my-project/tok/latest"})
	if err != nil || got["sxcount://my-project/tok"] != "old-value-0123456" || got["sxcount://my-project/tok/latest"] != "old-value-0123456" || src.calls != 1 {
		t.Fatalf("%v %v after %d calls", got, err, src.calls)
	}
	r.mu.Lock()
	r.cache[cacheKey("sxcount://my-project/tok")] = "new-value-0123456" // as Write caches it
	r.mu.Unlock()
	if v, _ := r.Get(context.Background(), "sxcount://my-project/tok/latest"); v != "new-value-0123456" || src.calls != 1 {
		t.Fatalf("read %q after %d calls", v, src.calls)
	}
	r.Forget("sxcount://my-project/tok/latest")
	if v, _ := r.Get(context.Background(), "sxcount://my-project/tok"); v != "old-value-0123456" || src.calls != 2 {
		t.Fatalf("after Forget: %q after %d calls", v, src.calls)
	}
}

type countingSource struct {
	calls int
	vals  map[string]string
}

func (*countingSource) Scheme() string { return "sxcount" }

func (c *countingSource) ResolveBatch(ctx context.Context, refs []string) (map[string]string, error) {
	c.calls++
	out := map[string]string{}
	for _, r := range refs {
		out[r] = c.vals[r]
	}
	return out, nil
}
