package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// hostFileInstance is a spendInstance that keeps what the run writes to the proxy's host file.
type hostFileInstance struct {
	spendInstance
	hmu    sync.Mutex
	writes []proxy.HostSpend
}

func (s *hostFileInstance) WriteHostSpend(_ context.Context, b []byte) error {
	var h proxy.HostSpend
	if err := json.Unmarshal(b, &h); err != nil {
		return err
	}
	s.hmu.Lock()
	s.writes = append(s.writes, h)
	s.hmu.Unlock()
	return nil
}

// Without an exercise, the verify read before runs just before the first turn: once the session
// started (so its time is the run's, not the record's start saturated) and after Prepare, never
// before; it runs once. Its reads go on a meter of their own under what's left of the run's cap:
// one past it is unavailable (sax's cap, not the vendor's 402); what it spent is posted to the
// proxy's host file and is in the record; its log lines say "verify before".
func TestVerifyBeforeAtTheFirstTurn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	base := &hostFileInstance{}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: spendSess{inst: &base.spendInstance, turn: func(*proxy.Spend) {}}, Instance: base}, nil
	})
	var phases []string
	var turnsAtBefore = -1
	var codes []int
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Verify: func(h SetupHandle, phase string) error {
			phases = append(phases, phase)
			sh := h.(setupHandle)
			if phase == PhaseBefore {
				turnsAtBefore = len(sh.r.rec.Turns)
				for range 3 { // each read observed as it's answered, as the verify steps do
					c := hostSends(t, h, srv, 1)[0]
					codes = append(codes, c)
					sh.Observe("sub", rec.Request{Event: rec.Event{Phase: phase}, Method: "POST", URL: srv.URL + "/send", Status: c})
				}
			}
			return nil
		}}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if strings.Join(phases, ",") != "before,after" || turnsAtBefore != 0 {
		t.Fatalf("verify phases %q, turns at the read before %d", phases, turnsAtBefore)
	}
	reads := r.Verify["sub"]
	if codesString(codes) != "200 200 402" || len(reads) != 3 || reads[0].At <= 0 || reads[2].Status != 0 || reads[2].Refused != rec.RefusedSpendCap {
		t.Errorf("codes %v, reads %+v", codes, reads)
	}
	if !near(r.VendorUSD, 0.4) {
		t.Errorf("the run's vendor spend %v, want the verify reads' 0.4", r.VendorUSD)
	}
	posted := false
	for _, h := range base.writes {
		posted = posted || near(h.USD, 0.4)
	}
	if !posted {
		t.Errorf("the verify reads' spend wasn't posted to the proxy: %+v", base.writes)
	}
}

// A verify hook that panics makes the run incomplete: it never unwinds the runner.
func TestVerifyPanicIsIncomplete(t *testing.T) {
	spec := testSpec(t, "x/verify-panic")
	res := runFake(t, spec, Hooks{Drive: startOnly, Judge: passIfReplies,
		Verify: func(h SetupHandle, phase string) error { panic("boom") }}, &fakeSess{})
	if !strings.Contains(res.Record.Incomplete, "verify before: boom") {
		t.Errorf("incomplete %q", res.Record.Incomplete)
	}
}

// A verify read's log lines name its phase.
func TestVerifyStepPhase(t *testing.T) {
	r := &run{rec: &rec.Record{}, runDir: t.TempDir()}
	setupHandle{r: r, verify: PhaseAfter}.NoteStep(StepEntry{Name: "sub"})
	b, err := os.ReadFile(filepath.Join(r.runDir, StepsFile))
	if err != nil || !strings.Contains(string(b), `"verify after"`) {
		t.Errorf("steps %s (%v)", b, err)
	}
}

// What the verify reads spent is off grading's share of the run's cap too: the run's spend never
// passes the cap however its host-side clients split it.
func TestVerifySpendLeavesLessForGrading(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv) // one cap of $0.50, $0.20 a send
	base := &hostFileInstance{}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: spendSess{inst: &base.spendInstance, turn: func(*proxy.Spend) {}}, Instance: base}, nil
	})
	var graded []int
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Verify: func(h SetupHandle, phase string) error {
			if phase == PhaseAfter {
				hostSends(t, h, srv, 2) // $0.40
			}
			return nil
		},
		Grade: func(h GradeHandle) { graded = clientSends(t, h, srv, 1) }}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if codesString(graded) != "402" {
		t.Errorf("grading's send past what the verify reads left: %v", graded)
	}
}
