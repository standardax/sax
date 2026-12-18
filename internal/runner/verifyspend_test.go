package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// hostWrites is spendInstance recording each host file the run writes.
type hostWrites struct {
	spendInstance
	hmu    sync.Mutex
	writes []proxy.HostSpend
}

func (h *hostWrites) WriteHostSpend(_ context.Context, b []byte) error {
	var hs proxy.HostSpend
	if err := json.Unmarshal(b, &hs); err != nil {
		return err
	}
	h.hmu.Lock()
	defer h.hmu.Unlock()
	h.writes = append(h.writes, hs)
	return nil
}

func (h *hostWrites) last() proxy.HostSpend {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if len(h.writes) == 0 {
		return proxy.HostSpend{}
	}
	return h.writes[len(h.writes)-1]
}

// Both verify phases' spend reaches the proxy's host file, on the agent's side of the cap; with
// grading's own cap, Grader.Client's goes on grading's side (GradeUSD), apart from the verify
// reads', so neither cap counts the other's.
func TestVerifySpendPostedBothPhases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := gradeVendorSpec(t, srv) // $0.20 a send; the agent's cap $0.40, grading's $0.40
	inst := &hostWrites{}
	inst.spend.Grade = &proxy.Spend{CapUSD: 0.4} // the proxy's grading count, as spend.json has it
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: spendSess{inst: &inst.spendInstance, turn: func(*proxy.Spend) {}}, Instance: inst}, nil
	})
	var afterWrite proxy.HostSpend
	var phases []string
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Verify: func(h SetupHandle, phase string) error {
			phases = append(phases, phase)
			if got := codesString(hostSends(t, h, srv, 1)); got != "200" {
				t.Errorf("verify %s: %s", phase, got)
			}
			return nil
		},
		Grade: func(h GradeHandle) {
			afterWrite = inst.last()
			if got := codesString(clientSends(t, h, srv, 1)); got != "200" {
				t.Errorf("Grader.Client: %s", got)
			}
		}}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if strings.Join(phases, ",") != PhaseBefore+","+PhaseAfter {
		t.Fatalf("verify phases %q", phases)
	}
	if !near(afterWrite.USD, 0.4) || afterWrite.GradeUSD != 0 {
		t.Errorf("host file before Grade %+v, want usd 0.4 (both reads)", afterWrite)
	}
	if l := inst.last(); !near(l.USD, 0.4) || !near(l.GradeUSD, 0.2) || !l.Grading {
		t.Errorf("host file after Grader.Client %+v, want usd 0.4, grade_usd 0.2", l)
	}
}

// A verify read refused at the cross-run budget stops the run as Reset's refusal does, and the
// note says it was a verify read's, not Reset's.
func TestVerifyRefusalAtTheBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := gradeVendorSpec(t, srv)
	spec.VendorUSD, spec.GradeVendorUSD, spec.VendorLeftSet, spec.VendorLeft = 0, 0, true, 0.1
	m := proxy.NewMeter(spec.Charges, 0.1)
	resp, err := (&http.Client{Transport: &proxy.SwapTransport{Creds: func() []proxy.Credential { return nil }, Meter: m}}).
		Post(srv.URL+"/send", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("the verify read past the budget: %d", resp.StatusCode)
	}
	r := &run{spec: spec, rec: &rec.Record{}, noted: map[string]bool{}, verifyMeters: []*proxy.Meter{m}}
	r.foldHostSpend()
	notes := strings.Join(r.notes, "\n")
	if r.rec.Stopped != VendorBudgetStop || !strings.Contains(notes, "1 of the verify reads refused") || strings.Contains(notes, "Reset's refused") {
		t.Errorf("stopped %q, notes %q", r.rec.Stopped, notes)
	}
}
