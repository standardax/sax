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
	// $2.50 with $1.00 caps: the third command finds $0.50 left, under its cap, and is refused rather than held
	// short (S3-SA3-1); every hold is exactly the cap its command runs with.
	h, _ := Reserve(ctx, Request{Path: path, Create: 2.5, ID: id()}, 0.01, 0)
	h.Settle(0, "")
	var mu sync.Mutex
	held, n := 0.0, 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h, err := Reserve(ctx, Request{Path: path, ID: id(), MaxUSD: 1}, 1, 0.25); err == nil {
				mu.Lock()
				held += h.USD
				n++
				if h.USD != 1 {
					t.Errorf("a command with a $1.00 cap held $%.2f", h.USD)
				}
				mu.Unlock()
			} else if c, ok := refusedCap(err); !ok || !c {
				t.Errorf("refused other than for the plan's money: %v", err)
			}
		}()
	}
	wg.Wait()
	if held > 2.5+1e-9 || n != 2 {
		t.Errorf("commands at once held $%.2f of a $2.50 plan (%d holds, want 2)", held, n)
	}
	p, err := read(path)
	if err != nil || p.Spent() > 2.5+1e-9 {
		t.Errorf("plan: %+v %v", p, err)
	}
}

// S3-SA3-1: two commands peek before either reserves. A runs under -max-usd 2; B, uncapped, peeked the
// whole $6.00. Once A holds $2.00, B's Reserve is refused (it would run with a $6.00 cap holding $4.00);
// peeking again gives it $4.00, and it holds exactly that.
func TestPlanHoldIsTheCap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "plan.json")
	h0, err := Reserve(ctx, Request{Path: path, Create: 6, ID: id()}, 0.01, 0)
	if err != nil {
		t.Fatal(err)
	}
	h0.Settle(0, "")
	a, b := Request{Path: path, ID: id(), MaxUSD: 2}, Request{Path: path, ID: id()}
	capA, _, _ := Peek(ctx, a)
	capB, _, _ := Peek(ctx, b)
	if capA != 2 || capB != 6 {
		t.Fatalf("peeked caps $%.2f, $%.2f", capA, capB)
	}
	hA, err := Reserve(ctx, a, capA, 1)
	if err != nil || hA.USD != capA {
		t.Fatalf("A: %+v %v", hA, err)
	}
	if hB, err := Reserve(ctx, b, capB, 1); err == nil {
		t.Fatalf("B runs with a $%.2f cap holding $%.2f", capB, hB.USD)
	} else if c, ok := refusedCap(err); !ok || !c || !strings.Contains(err.Error(), "$4.00") || !strings.Contains(err.Error(), "$6.00") {
		t.Fatalf("B: %v", err)
	}
	// The estimate is checked first: one over what's left says so.
	if _, err := Reserve(ctx, b, capB, 5); err == nil || !strings.Contains(err.Error(), "the estimate") {
		t.Fatalf("B's estimate over what's left: %v", err)
	}
	capB, _, _ = Peek(ctx, b)
	hB, err := Reserve(ctx, b, capB, 1)
	if err != nil || capB != 4 || hB.USD != 4 {
		t.Fatalf("B again: cap $%.2f %+v %v", capB, hB, err)
	}
	p, _ := read(path)
	if p.Spent() > 6+1e-9 {
		t.Errorf("held past the plan: %+v", p)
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
