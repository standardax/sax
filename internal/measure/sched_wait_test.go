package measure

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

var (
	_ waitingSource = (*repeatSource)(nil)
	_ waitingSource = (*pickSource)(nil)
)

// listSource offers its jobs in order; a job set aside is offered again once a run ends.
type listSource struct {
	jobs    []*job
	names   map[*job]string
	aside   map[*job]bool
	started []string
	stopped []string // the scopes stop named
}

func (s *listSource) next() *job {
	for _, j := range s.jobs {
		if !s.aside[j] {
			return j
		}
	}
	return nil
}
func (s *listSource) start(j *job) {
	s.started = append(s.started, s.names[j])
	for i, x := range s.jobs {
		if x == j {
			s.jobs = append(s.jobs[:i], s.jobs[i+1:]...)
			break
		}
	}
}
func (s *listSource) stop(scope, reason string) { s.jobs, s.stopped = nil, append(s.stopped, scope) }
func (s *listSource) finished(j *job)           { clear(s.aside) }
func (s *listSource) wait(j *job)               { s.aside[j] = true }

// A job waiting on one cap doesn't hold up a job that doesn't count toward it: with study a's
// cap held by a run in flight, b's run starts in the free slot at once.
func TestWaitOnOneCapLetsOthersRun(t *testing.T) {
	gate := newSpendGate()
	gate.caps["study:a"], gate.caps["study:b"] = 1, 1
	release := make(chan struct{})
	var mu sync.Mutex
	var order []string
	mk := func(name, scope string, cost float64, block bool) *job {
		return &job{scopes: []string{scope}, run: func(capUSD float64, capSet bool) (float64, string) {
			if block {
				<-release
			}
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return cost, ""
		}}
	}
	a1 := mk("a1", "study:a", 0.5, false) // spends all it held
	a2 := mk("a2", "study:a", 0, true)    // holds the rest until released
	a3 := mk("a3", "study:a", 0, false)
	b1 := mk("b1", "study:b", 0, false)
	src := &listSource{jobs: []*job{a1, a2, a3, b1}, names: map[*job]string{a1: "a1", a2: "a2", a3: "a3", b1: "b1"}, aside: map[*job]bool{}}
	done := make(chan struct{})
	go func() { schedule(context.Background(), src, gate, 2); close(done) }()
	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		sawB := false
		for _, n := range order {
			sawB = sawB || n == "b1"
		}
		mu.Unlock()
		if sawB {
			break
		}
		select {
		case <-deadline:
			close(release)
			<-done
			t.Fatalf("b1 waited for a's cap: %v", order)
		case <-time.After(5 * time.Millisecond):
		}
	}
	close(release)
	<-done
}

// The same through run's own source: with case a's cap held by its run in flight, a's next run is
// set aside (waiting) and case b's starts in the free slot; a's resumes once a run ends.
func TestRepeatSourceWaitsOnOneCap(t *testing.T) {
	gate := newSpendGate()
	gate.caps["study:a"], gate.caps["study:b"] = 1, 1
	release := make(chan struct{})
	var mu sync.Mutex
	var order []string
	src := &repeatSource{plan: Plan{N: 3, Parallel: 2}}
	a := &repeatCell{c: CaseMeta{ID: "a"}}
	b := &repeatCell{c: CaseMeta{ID: "b"}}
	src.cells = []*repeatCell{a, b}
	src.mk = func(c *repeatCell, i int) *job {
		name := c.c.ID + string(rune('1'+i))
		return &job{scopes: []string{"study:" + c.c.ID}, run: func(float64, bool) (float64, string) {
			if name == "a2" {
				<-release // holds the rest of a's cap
			}
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			if name == "a1" {
				return 0.5, "" // spends all it held
			}
			return 0, ""
		}}
	}
	done := make(chan struct{})
	go func() { schedule(context.Background(), src, gate, 2); close(done) }()
	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		got := slices.Contains(order, "b1")
		mu.Unlock()
		if got {
			break
		}
		select {
		case <-deadline:
			close(release)
			<-done
			t.Fatalf("b's run waited for a's cap: %v", order)
		case <-time.After(5 * time.Millisecond):
		}
	}
	close(release)
	<-done
	if a.started != 3 || b.started != 3 || a.waiting || b.waiting {
		t.Errorf("a started %d (waiting %v), b started %d (waiting %v); order %v", a.started, a.waiting, b.started, b.waiting, order)
	}
}

// Once the invocation's context ends, no job starts: the source hears one stop for the
// interruption, and the run in flight ends.
func TestScheduleStopsOnInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &listSource{names: map[*job]string{}, aside: map[*job]bool{}}
	for _, name := range []string{"a", "b", "c"} {
		j := &job{scopes: []string{"budget"}, run: func(float64, bool) (float64, string) {
			cancel() // Ctrl-C while the first run is in flight
			return 0, ""
		}}
		src.jobs = append(src.jobs, j)
		src.names[j] = name
	}
	schedule(ctx, src, newSpendGate(), 1)
	if !slices.Equal(src.started, []string{"a"}) {
		t.Errorf("started %v, want only a", src.started)
	}
	if !slices.Equal(src.stopped, []string{scopeInterrupt}) {
		t.Errorf("stops %v", src.stopped)
	}
}
