package spendplan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func id() Identity {
	return Identity{Config: "c1", Agents: []string{"claude-code=claude-sonnet-5-5", "codex=gpt-6.2-sol"}}
}

func refusedCap(err error) (cap, ok bool) {
	var r *Refused
	if errors.As(err, &r) {
		return r.Cap, true
	}
	return false, false
}

// A plan is created by the first command with -plan-usd, caps each command at what's left (or its
// own -max-usd, the lower), records what each spent, and refuses once it's spent.
func TestPlanLifecycle(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "plan.json")
	req := Request{Path: path, ID: id(), Summary: "run"}
	if _, _, err := Peek(ctx, req); err == nil || !strings.Contains(err.Error(), "-plan-usd") {
		t.Fatalf("no plan, no -plan-usd: %v", err)
	}
	req.Create = 6
	capUSD, line, err := Peek(ctx, req)
	if err != nil || capUSD != 6 || !strings.Contains(line, "$0.00 of $6.00 spent") {
		t.Fatalf("peek: $%v %q %v", capUSD, line, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("Peek wrote the plan")
	}
	h, err := Reserve(ctx, req, capUSD, 2)
	if err != nil || h.USD != 6 {
		t.Fatalf("reserve: %+v %v", h, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("plan file: %v %v", fi, err)
	}
	// While it holds the whole plan, another command can't start.
	req.Create = 0
	if _, _, err := Peek(ctx, req); err == nil {
		t.Fatal("a second command started while the first held everything")
	} else if c, ok := refusedCap(err); !ok || !c {
		t.Fatalf("held: %v", err)
	}
	if line, err := h.Settle(2.5, ""); err != nil || !strings.Contains(line, "$2.50 of $6.00 spent, $3.50 left") {
		t.Fatalf("settle: %q %v", line, err)
	}
	// -max-usd lowers a command's cap; -plan-usd again is refused.
	req.MaxUSD = 1
	if c, _, err := Peek(ctx, req); err != nil || c != 1 {
		t.Fatalf("-max-usd 1: $%v %v", c, err)
	}
	req.MaxUSD = 0
	if _, _, err := Peek(ctx, Request{Path: path, Create: 20, ID: id()}); err == nil || !strings.Contains(err.Error(), "already holds a plan") {
		t.Fatalf("-plan-usd on an existing plan: %v", err)
	}
	// An estimate over what's left is refused at Reserve.
	if _, err := Reserve(ctx, req, 3.5, 4); err == nil {
		t.Fatal("an estimate over what's left was held")
	}
	h, _ = Reserve(ctx, req, 3.5, 1)
	h.Settle(3.6, "") // a run's last turn passed the cap
	if _, _, err := Peek(ctx, req); err == nil || !strings.Contains(err.Error(), "spent or held") {
		t.Fatalf("spent plan: %v", err)
	}
}

// Hard stops: a changed config or price table, a harness or model the plan wasn't approved for,
// a judge or classifier chosen other than the plan's, and unknown spend.
func TestPlanHardStops(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "plan.json")
	h, err := Reserve(ctx, Request{Path: path, Create: 5, ID: id()}, 5, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.Settle(1, "")
	judge := "anthropic/claude-opus-5-5"
	for name, change := range map[string]func(*Identity){
		"config":     func(i *Identity) { i.Config = "c2" },
		"prices":     func(i *Identity) { i.Prices = "p" },
		"model":      func(i *Identity) { i.Agents = []string{"codex=gpt-6.1-terra"} },
		"harness":    func(i *Identity) { i.Agents = append(i.Agents, "agy=gemini-4-neon") },
		"judge":      func(i *Identity) { i.Judge = &judge },
		"classifier": func(i *Identity) { i.Classifier = &judge },
	} {
		i := id()
		change(&i)
		_, _, err := Peek(ctx, Request{Path: path, ID: i})
		if c, ok := refusedCap(err); !ok || c || !strings.Contains(err.Error(), "the person decides") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A subset of the plan's agents, and the default judge, run.
	def := ""
	i := id()
	i.Agents, i.Judge = i.Agents[:1], &def
	if _, _, err := Peek(ctx, Request{Path: path, ID: i}); err != nil {
		t.Errorf("a subset: %v", err)
	}
	h, _ = Reserve(ctx, Request{Path: path, ID: id()}, 4, 0.5)
	h.Settle(0.2, "a run's model had no price")
	if _, _, err := Peek(ctx, Request{Path: path, ID: id()}); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("unknown spend: %v", err)
	}
}

// Commands at once never hold more than the plan has: each Reserve re-reads it under its lock.
func TestPlanConcurrentReserve(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "plan.json")
	h, _ := Reserve(ctx, Request{Path: path, Create: 3, ID: id()}, 0.01, 0)
	h.Settle(0, "")
	var mu sync.Mutex
	held := 0.0
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h, err := Reserve(ctx, Request{Path: path, ID: id(), MaxUSD: 1}, 1, 0.5); err == nil {
				mu.Lock()
				held += h.USD
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if held > 3+1e-9 {
		t.Errorf("commands at once held $%.2f of a $3.00 plan", held)
	}
	p, err := read(path)
	if err != nil || p.Spent() > 3+1e-9 {
		t.Errorf("plan: %+v %v", p, err)
	}
}

// A file that isn't a plan, or a symlink, is refused, never overwritten.
func TestPlanFileRefused(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"version": 1, "usd": -5}`), 0o600)
	if _, _, err := Peek(context.Background(), Request{Path: bad, ID: id()}); err == nil {
		t.Error("a negative plan read")
	}
	link := filepath.Join(dir, "link.json")
	os.Symlink(bad, link)
	if _, _, err := Peek(context.Background(), Request{Path: link, ID: id()}); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("a symlink: %v", err)
	}
}
