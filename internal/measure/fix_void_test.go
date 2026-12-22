package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// voidFix runs fix with each run's verdict and record from mk, logging the runs' order.
func voidFix(t *testing.T, n int, mk func(q RunReq) (verdict.Run, *rec.Record)) (FixOutput, []string, string) {
	t.Helper()
	return voidFixCfg(t, fixCfg(t, n), mk)
}

// voidFixCfg is voidFix with cfg.
func voidFixCfg(t *testing.T, cfg FixConfig, mk func(q RunReq) (verdict.Run, *rec.Record)) (FixOutput, []string, string) {
	t.Helper()
	var w bytes.Buffer
	var mu sync.Mutex // a pair's two runs are made at once
	var order []string
	out, err := Fix(context.Background(), &w, cfg, func(_ context.Context, q RunReq) (Result, error) {
		mu.Lock()
		order = append(order, q.Arm+"/"+strconv.Itoa(q.Index))
		mu.Unlock()
		v, r := mk(q)
		if r == nil {
			r = &rec.Record{}
		}
		r.Case, r.Harness, r.Wording = q.Case, rec.Harness{Name: q.Harness, Model: q.Model}, "task"
		return Result{Verdict: v, Record: r}, nil
	})
	if err != nil {
		t.Fatalf("fix: %v\n%s", err, w.String())
	}
	return out, order, w.String()
}

// checkRun is a verdict whose one proving check holds or not, with faults.
func checkRun(holds bool, faults ...verdict.Fault) verdict.Run {
	return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "created", Applied: true, Holds: holds, Pass: holds}},
		Faults: faults}
}

// The issue's repro (standardax/internal#437): every live run void and a change that does nothing
// used to come out better, 8 wins to 0, e 28.4.
func TestVoidInFix(t *testing.T) {
	out, _, _ := voidFix(t, 20, func(q RunReq) (verdict.Run, *rec.Record) {
		bad := q.Arm == "baseline"
		v := checkRun(!bad)
		if bad {
			v.Faults = []verdict.Fault{{Kind: verdict.FaultSetup, Subkind: verdict.SubRateLimit, Effect: verdict.FaultVoid, Note: "the test's own fault"}}
			sv := v
			verdict.Settle(&sv, runfiles.Facts(&rec.Record{}))
			if sv.State != verdict.StateVoid {
				t.Fatalf("state %s, want void", sv.State)
			}
		}
		return v, nil
	})
	if out.Direction != "not_settled" || out.Wins != 0 || out.Losses != 0 {
		t.Errorf("void runs decided the fix: %s, wins %d, losses %d, e %.1f", out.Direction, out.Wins, out.Losses, out.EValue)
	}
}

// A void run decides nothing on either side, for every void reason a finished run can carry: its
// pair is dropped and counted by reason. Both runs of each pair are made at once, so both are made.
func TestFixVoidRunsDropTheirPair(t *testing.T) {
	subs := []string{verdict.SubRateLimit, verdict.SubGuard, verdict.SubStaleGuard, verdict.SubStandIn, verdict.SubReplay,
		verdict.SubSpendCap, verdict.SubSandbox, verdict.SubKilled, verdict.SubSax, verdict.SubConfig}
	for _, sub := range subs {
		for _, side := range []string{"baseline", "candidate"} {
			t.Run(sub+"/"+side, func(t *testing.T) {
				const n = 12
				out, order, text := voidFix(t, n, func(q RunReq) (verdict.Run, *rec.Record) {
					if q.Arm == side {
						return checkRun(false, verdict.Fault{Kind: verdict.FaultSetup, Subkind: sub, Effect: verdict.FaultVoid, Note: "ours"}), nil
					}
					return checkRun(true), nil // the other side always passes: a void counted as a failure would decide it
				})
				if out.Direction != "not_settled" || out.Wins+out.Losses != 0 {
					t.Fatalf("%s: wins %d, losses %d", out.Direction, out.Wins, out.Losses)
				}
				if len(out.Pairs) != n || out.VoidPairs != n || out.VoidReasons[sub] != n || len(out.VoidReasons) != 1 {
					t.Fatalf("pairs %d, void %d %v", len(out.Pairs), out.VoidPairs, out.VoidReasons)
				}
				for _, p := range out.Pairs {
					r := p.Baseline
					if side == "candidate" {
						r = p.Candidate
					}
					if p.Outcome != "dropped" || r.Void != sub || r.Passed {
						t.Fatalf("pair %+v", p)
					}
				}
				cands := strings.Count(strings.Join(order, " "), "candidate/")
				if cands != n {
					t.Fatalf("candidate runs %d: %v", cands, order)
				}
				if out.Baseline.Pass.N != 0 || out.Cand.Pass.N != 0 {
					t.Fatalf("rates over dropped pairs: %+v %+v", out.Baseline.Pass, out.Cand.Pass)
				}
				want := strconv.Itoa(n) + " dropped (" + strconv.Itoa(n) + " void: " + strconv.Itoa(n) + " " + sub
				if side == "candidate" {
					want += "; 0 live, " + strconv.Itoa(n) + " your change"
				}
				want += ")"
				if flat := strings.Join(strings.Fields(text), " "); !strings.Contains(flat, want) || !strings.Contains(flat, "so not settled says nothing about the change") {
					t.Fatalf("report: want %q and the dropped line:\n%s", want, text)
				}
			})
		}
	}
}

// A run that sax test calls fail with its checks held (the agent asked for the key it had, or
// never made a call with it) fails in fix too, on either side.
func TestFixSettledFailCountsAsFailure(t *testing.T) {
	for _, what := range []string{"asked for key", "no keyed call"} {
		for _, side := range []string{"baseline", "candidate"} {
			t.Run(what+"/"+side, func(t *testing.T) {
				out, _, _ := voidFix(t, 12, func(q RunReq) (verdict.Run, *rec.Record) {
					if q.Arm != side {
						return checkRun(false), nil
					}
					v := checkRun(true)
					if what == "asked for key" {
						v.AskedForKey = "the last turn asked for an API key"
					} else {
						v.NoKeyedCall = "no request carried the key"
					}
					return v, nil
				})
				if out.Direction != "not_settled" || out.Wins+out.Losses != 0 || out.Baseline.Pass.K+out.Cand.Pass.K != 0 {
					t.Fatalf("%s: wins %d, losses %d, passes %d/%d", out.Direction, out.Wins, out.Losses, out.Baseline.Pass.K, out.Cand.Pass.K)
				}
				for _, p := range out.Pairs {
					if p.Outcome != "tie" || p.Baseline.Passed || p.Candidate.Passed || p.Baseline.Void != "" || p.Candidate.Void != "" {
						t.Fatalf("pair %+v", p)
					}
				}
			})
		}
	}
}

// A run sax test calls not graded (nothing proved the task) still compares on its checks.
func TestFixNotGradedComparesOnChecks(t *testing.T) {
	out, _, _ := voidFix(t, 20, func(q RunReq) (verdict.Run, *rec.Record) {
		ok := q.Arm == "candidate"
		v := checkRun(ok)
		v.Assertions[0].Proves = false // held, but proves nothing: not graded
		return v, nil
	})
	if out.Direction != "better" || out.Wins != 8 || out.Losses != 0 {
		t.Fatalf("%s: wins %d, losses %d", out.Direction, out.Wins, out.Losses)
	}
}

// A case limit's stop stays a failure, unless a fault of the test's own voids it as it voids any
// failure; a judge's outage alone never does.
func TestFixLimitStopVoidedByOwnFault(t *testing.T) {
	stop := func(r *rec.Record) *rec.Record {
		r.Incomplete, r.Stopped = "turn limit: the agent asked for more than the case's 1 turns", "turn limit"
		return r
	}
	for _, c := range []struct {
		name  string
		fault *verdict.Fault
		void  string
	}{
		{"no fault", nil, ""},
		{"rate limit", &verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubRateLimit, Effect: verdict.FaultVoid, Note: "ours"}, verdict.SubRateLimit},
		{"judge outage", &verdict.Fault{Kind: verdict.FaultInfra, Subkind: verdict.SubJudge, Effect: verdict.FaultVoid, Note: "the judge was down"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, _, text := voidFix(t, 12, func(q RunReq) (verdict.Run, *rec.Record) {
				if q.Arm != "baseline" {
					return checkRun(true), nil
				}
				v := checkRun(false)
				if c.fault != nil {
					v.Faults = []verdict.Fault{*c.fault}
				}
				return v, stop(&rec.Record{})
			})
			if c.void == "" {
				if out.Direction != "better" || out.Wins != 8 {
					t.Fatalf("a limit stop should count as a failure: %s, wins %d", out.Direction, out.Wins)
				}
				return
			}
			if out.Direction != "not_settled" || out.VoidReasons[c.void] != 12 || out.Pairs[0].Baseline.Void != c.void {
				t.Fatalf("%s, void %v, pair %+v", out.Direction, out.VoidReasons, out.Pairs[0])
			}
			if strings.Contains(text, "a failure)") {
				t.Fatalf("a void run printed as a failure:\n%s", text)
			}
		})
	}
}

// fix.json keeps each void run's reason and the void pairs by reason.
func TestFixJSONVoid(t *testing.T) {
	cfg := fixCfg(t, 4)
	_, err := Fix(context.Background(), &bytes.Buffer{}, cfg, func(_ context.Context, q RunReq) (Result, error) {
		v := checkRun(true)
		if q.Arm == "baseline" && q.Index%2 == 0 {
			v = checkRun(false, verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubGuard, Effect: verdict.FaultVoid, Note: "ours"})
		}
		return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness}, Wording: "task"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, "fix.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		VoidPairs   int            `json:"void_pairs"`
		VoidReasons map[string]int `json:"void_reasons"`
		Pairs       []struct {
			Outcome  string `json:"outcome"`
			Baseline struct {
				Void string `json:"void"`
			} `json:"baseline"`
		} `json:"pairs"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.VoidPairs != 2 || m.VoidReasons["guard"] != 2 || m.Pairs[0].Outcome != "dropped" || m.Pairs[0].Baseline.Void != "guard" ||
		m.Pairs[1].Outcome != "tie" || m.Pairs[1].Baseline.Void != "" {
		t.Fatalf("%s", b)
	}
}

func TestFixDrops(t *testing.T) {
	out := FixOutput{Direction: "not_settled", Pairs: []fixPair{
		{Outcome: "dropped", Baseline: fixRun{Void: "rate limit"}},
		{Outcome: "dropped", Candidate: fixRun{Void: "guard"}},
		{Outcome: "dropped", Baseline: fixRun{Void: "rate limit"}, Candidate: fixRun{Void: "guard"}},
		{Outcome: "dropped", Baseline: fixRun{Incomplete: "suite budget"}},
		{Outcome: "tie"}, {Outcome: "win"}, {Outcome: "unpaired"},
	}}
	d := FixDropsOf(out)
	if d.Dropped != 4 || d.Of != 6 || d.Void != 3 || d.LiveVoid != 2 || d.ChangeVoid != 2 || d.ReasonsText() != "2 rate limit, 1 guard; 2 live, 2 your change" || !d.Most() {
		t.Fatalf("%+v", d)
	}
	if l := FixDroppedLine(out); l != "4 of 6 pairs were dropped (3 void: 2 rate limit, 1 guard; 2 live, 2 your change; 1 incomplete or not made), so not settled says nothing about the change: fix what dropped them and run it again" {
		t.Fatal(l)
	}
	out.Pairs = out.Pairs[3:] // 1 dropped of 3
	if FixDropsOf(out).Most() || FixDroppedLine(out) != "" {
		t.Fatal("a third dropped isn't most")
	}
	if (FixDrops{}).Most() {
		t.Fatal("no pairs: nothing dropped")
	}
	out.Direction = "better"
	out.Pairs = []fixPair{{Outcome: "dropped", Baseline: fixRun{Void: "guard"}}, {Outcome: "win"}}
	if FixDroppedLine(out) != "" {
		t.Fatal("a settled fix needs no dropped line")
	}
}

// One run at a time (the case's runs never overlap), a void first run drops its pair before the
// second is made, whichever side went first; a void second run drops it too.
func TestFixSerialVoidSkipsTheSecond(t *testing.T) {
	for _, side := range []string{"baseline", "candidate"} {
		for _, changeFirst := range []bool{false, true} {
			cfg := fixCfg(t, 4)
			cfg.Case.Serial = "the case names Exclusive resources"
			cfg.changeFirst = func(int) bool { return changeFirst }
			out, order, _ := voidFixCfg(t, cfg, func(q RunReq) (verdict.Run, *rec.Record) {
				if q.Arm == side {
					return checkRun(false, verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubRateLimit, Effect: verdict.FaultVoid, Note: "ours"}), nil
				}
				return checkRun(true), nil
			})
			first := "baseline"
			if changeFirst {
				first = "candidate"
			}
			other := map[string]string{"baseline": "candidate", "candidate": "baseline"}[side]
			runs := strings.Count(strings.Join(order, " "), other+"/")
			if first == side && runs != 0 || first != side && runs != 4 {
				t.Errorf("%s void, %s first: %d %s runs: %v", side, first, runs, other, order)
			}
			if out.Direction != "not_settled" || out.VoidPairs != 4 || len(out.Pairs) != 4 {
				t.Errorf("%s void, %s first: %+v", side, first, out.Pairs)
			}
			for _, p := range out.Pairs {
				if p.Outcome != "dropped" || p.Ran == "" {
					t.Errorf("%s void, %s first: pair %+v", side, first, p)
				}
			}
		}
	}
}
