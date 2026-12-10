package measure

import (
	"bytes"
	"context"
	"errors"
	"math"
	"testing"
)

// A direct Go caller's negative, NaN or infinite Budget or VendorBudget is refused before
// anything runs, as the command line's are, by every entry point that runs cases or picks.
func TestBadBudgetsRefused(t *testing.T) {
	ran := 0
	run := func(context.Context, RunReq) (Result, error) { ran++; return Result{}, nil }
	for _, v := range []float64{-1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, vendor := range []bool{false, true} {
			s := suiteOf(0, "a")
			if vendor {
				s.VendorBudget = v
			} else {
				s.Budget = v
			}
			var b bytes.Buffer
			var r *Refused
			if err := RunChosen(context.Background(), &b, s, Chosen{Run: all(s)}, t.TempDir(), "claude-code", "", run); !errors.As(err, &r) {
				t.Errorf("RunChosen, budget %v (vendor %v): %v", v, vendor, err)
			}
			if err := RunRepeatsChosen(context.Background(), &b, s, Chosen{Run: all(s)}, t.TempDir(), Plan{N: 1}, "", run); !errors.As(err, &r) {
				t.Errorf("RunRepeatsChosen, budget %v (vendor %v): %v", v, vendor, err)
			}
			if _, err := Fix(context.Background(), &b, FixConfig{N: 1, Case: s.Cases[0], Budget: s.Budget, VendorBudget: s.VendorBudget,
				Files: []FixFile{{}}, Dir: t.TempDir()}, run); !errors.As(err, &r) {
				t.Errorf("Fix, budget %v (vendor %v): %v", v, vendor, err)
			}
			if !vendor {
				if _, err := RunPicks(context.Background(), &b, PickConfig{Budget: v, RunDir: t.TempDir()}); !errors.As(err, &r) {
					t.Errorf("RunPicks, budget %v: %v", v, err)
				}
			}
		}
	}
	for _, cs := range []CaseMeta{{ID: "a", VendorUSD: -1}, {ID: "a", VendorUSD: math.NaN()}, {ID: "a", LimitUSD: math.Inf(1)}} {
		s := Suite{Cases: []CaseMeta{cs}}
		var r *Refused
		if err := RunChosen(context.Background(), &bytes.Buffer{}, s, Chosen{Run: all(s)}, "", "claude-code", "", run); !errors.As(err, &r) {
			t.Errorf("RunChosen, case %+v: %v", cs, err)
		}
	}
	if ran > 0 {
		t.Errorf("%d runs made with a bad budget", ran)
	}
}
