package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// gradeVendorSpec is a case charging $0.20 a send to srv, the agent's cap $0.40 and grading's own
// $0.40 (Spec.GradeVendorUSD).
func gradeVendorSpec(t *testing.T, srv *httptest.Server) Spec {
	u, _ := url.Parse(srv.URL)
	spec := testSpec(t, "x/vendor")
	t.Setenv("SAX_TEST_VENDOR_KEY", "vk_test_0123456789abcdef")
	spec.Credentials = []CredentialSpec{{Name: "v", Scope: []pattern.Spec{{Host: u.Host, Path: "/*"}},
		Secrets: map[string]string{"key": "SAX_TEST_VENDOR_KEY"}, AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.Charges = []proxy.Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/send"}, USD: 0.2}}
	spec.VendorUSD, spec.GradeVendorUSD = 0.4, 0.4
	return spec
}

// clientSends posts n sends through Grader.Client, returning the statuses.
func clientSends(t *testing.T, h GradeHandle, srv *httptest.Server, n int) []int {
	rt, err := h.Client("v")
	if err != nil {
		t.Fatal(err)
	}
	var codes []int
	for i := 0; i < n; i++ {
		resp, err := (&http.Client{Transport: rt}).Post(srv.URL+"/send", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	return codes
}

// With Limits.GradeVendorUSD the agent's cap and grading's are counted apart: an agent at its cap
// (the proxy refused it) leaves Grader.Client grading's whole allowance, Grader.Client past that
// allowance gets the 402, and Grade's commands share grading's allowance, not the agent's. The
// proxy is told grading has begun before Grade runs; the record and the notes give grading's part.
func TestGradeVendorUSDOwnAllowance(t *testing.T) {
	for _, tc := range []struct {
		name      string
		command   bool // a grading command spends $0.25 through the proxy first
		wantCodes string
		wantGrade float64
	}{
		{"Grader.Client alone", false, "[200 200 402]", 0.4},
		{"a command first", true, "[402]", 0.25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
			defer srv.Close()
			spec := gradeVendorSpec(t, srv)
			base := &spendInstance{}
			sh := &sharingInstance{spendInstance: base}
			var cfg proxy.Config
			spec.Launcher = starting(func(l Launch) (Started, error) {
				json.Unmarshal(l.ProxyConfig, &cfg)
				// The agent spent its $0.40 and was refused once; the proxy's grading count is empty.
				return Started{Session: spendSess{inst: base, turn: func(s *proxy.Spend) {
					s.USD, s.Charged, s.Blocked, s.CapUSD = 0.4, 2, 1, 0.4
					s.Grade = &proxy.Spend{CapUSD: 0.4}
				}}, Instance: sh}, nil
			})
			var codes []int
			var postedBefore []string
			hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(h GradeHandle) {
				postedBefore = append([]string(nil), sh.posted...)
				n := 3
				if tc.command {
					h.Run("in the container", ExecSpec{Argv: []string{"grade-spends"}})
					n = 1
				}
				codes = clientSends(t, h, srv, n)
			}}
			res, err := Run(context.Background(), spec, hooks)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.VendorUSD != 0.4 || cfg.GradeVendorUSD != 0.4 {
				t.Errorf("the proxy's caps: agent %v, grading %v", cfg.VendorUSD, cfg.GradeVendorUSD)
			}
			// The harness's key on for the session and off after it, then grading's start.
			if fmt.Sprint(postedBefore) != `[{"usd":0,"harness_key":"on"} {"usd":0,"harness_key":"off"} {"usd":0,"grading":true,"harness_key":"off"}]` {
				t.Errorf("before Grade the host posted %v", postedBefore)
			}
			for _, p := range sh.posted[min(2, len(sh.posted)):] {
				if !strings.Contains(p, `"grading":true`) {
					t.Errorf("a post without grading: %s", p)
				}
			}
			if got := fmt.Sprint(codes); got != tc.wantCodes {
				t.Errorf("Grader.Client got %s, want %s", got, tc.wantCodes)
			}
			r := res.Record
			if r.Stopped != "" || r.Incomplete != "" {
				t.Errorf("stopped %q, incomplete %q", r.Stopped, r.Incomplete)
			}
			if d := r.GradeVendorUSD - tc.wantGrade; d > 1e-9 || d < -1e-9 {
				t.Errorf("grading's spend %v, want %v", r.GradeVendorUSD, tc.wantGrade)
			}
			if d := r.VendorUSD - (0.4 + tc.wantGrade); d > 1e-9 || d < -1e-9 {
				t.Errorf("the run's spend %v", r.VendorUSD)
			}
			want := fmt.Sprintf("the agent's $0.4000 (cap $0.40), grading's $%.4f (its own cap $0.40)", tc.wantGrade)
			if notes := strings.Join(res.Verdict.Notes, "\n"); !strings.Contains(notes, want) || !strings.Contains(notes, "refused at the cap: 1 of the agent's, 1 of grading's") {
				t.Errorf("notes:\n%s", notes)
			}
		})
	}
}

// What's left of the cross-run vendor budgets is split: grading's cap first (up to its
// allowance), the agent's the rest, so together they never pass it. Without Grade nothing is held
// for grading, and one cap counts everything as before.
func TestGradeVendorUSDBudgetSplit(t *testing.T) {
	for _, tc := range []struct {
		name               string
		left               float64
		grade              bool
		wantAgent, wantGrd float64
	}{
		{"room for both", 0.5, true, 0.2, 0.3},
		{"less than grading's", 0.2, true, 1e-12, 0.2},
		{"no Grade", 0.5, false, 0.5, 0},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
		spec := gradeVendorSpec(t, srv)
		spec.VendorUSD, spec.GradeVendorUSD, spec.VendorLeft, spec.VendorLeftSet = 1, 0.3, tc.left, true
		inst := &spendInstance{}
		var cfg proxy.Config
		spec.Launcher = starting(func(l Launch) (Started, error) {
			json.Unmarshal(l.ProxyConfig, &cfg)
			return Started{Session: spendSess{inst: inst, turn: func(*proxy.Spend) {}}, Instance: inst}, nil
		})
		hooks := Hooks{Drive: startOnly, Judge: passIfReplies}
		if tc.grade {
			hooks.Grade = func(GradeHandle) {}
		}
		_, err := Run(context.Background(), spec, hooks)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if d := cfg.VendorUSD - tc.wantAgent; d > 1e-9 || d < -1e-9 || cfg.GradeVendorUSD != tc.wantGrd {
			t.Errorf("%s: agent's cap %v, grading's %v; want %v, %v", tc.name, cfg.VendorUSD, cfg.GradeVendorUSD, tc.wantAgent, tc.wantGrd)
		}
	}
}

// failingHostSpend's proxy can't be told grading has begun.
type failingHostSpend struct{ *spendInstance }

func (f failingHostSpend) WriteHostSpend(ctx context.Context, b []byte) error {
	if !strings.Contains(string(b), `"grading":true`) {
		return f.spendInstance.WriteHostSpend(ctx, b) // the session's start and end get through
	}
	return errors.New("docker went away")
}

// A proxy that can't be told grading has begun would count grading's charges against the agent's
// cap: the run is incomplete and Grade doesn't run.
func TestGradeVendorUSDUnannounced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := gradeVendorSpec(t, srv)
	base := &spendInstance{}
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: spendSess{inst: base, turn: func(*proxy.Spend) {}}, Instance: failingHostSpend{base}}, nil
	})
	graded := false
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(GradeHandle) { graded = true }})
	if err != nil {
		t.Fatal(err)
	}
	if graded || !strings.Contains(res.Record.Incomplete, "grading's own vendor allowance couldn't be set up") {
		t.Errorf("graded %v, incomplete %q", graded, res.Record.Incomplete)
	}
}

// failingSidecars can't run anything in a sidecar.
type failingSidecars struct{}

func (failingSidecars) Exec(context.Context, string, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, errors.New("docker went away")
}
func (failingSidecars) Stop(context.Context) error { return nil }

// A browser whose pages couldn't be closed makes a run with Grade incomplete, so Grade doesn't run
// beside a sidecar of the agent's still acting (whose requests could be filed as a command's), with
// grading's own allowance or not. A local MCP server whose sessions couldn't be ended makes it incomplete either way (a
// host fault: a call may land after the record is read).
func TestGradeVendorUSDSidecarLeftRunning(t *testing.T) {
	for _, own := range []bool{true, false} {
		for name, stop := range map[string]func(*run){
			"browser": func(r *run) { r.closeBrowserPages(context.Background()) },
			"mcp":     func(r *run) { r.stopMCP(context.Background()) },
		} {
			spec := Spec{Browser: true, MCP: []MCPServerSpec{{Name: "files"}},
				Charges: []proxy.Charge{{Method: "POST", To: pattern.Spec{Host: "api.vendor.test", Path: "/send"}, USD: 0.2}}}
			if own {
				spec.GradeVendorUSD = 0.4
			}
			r := &run{spec: spec, hooks: Hooks{Grade: func(GradeHandle) {}}, rec: &rec.Record{}, sidecars: failingSidecars{}, sb: sandboxtest.Fake{}}
			stop(r)
			want := own
			if name == "mcp" || name == "browser" {
				// A browser page left open during Grade could be filed as a grading command's (the
				// proxy stamps the browser's requests with the stage they arrive in): with Grade,
				// the run is incomplete whatever the allowance.
				want = true
			}
			if got := r.rec.Incomplete != ""; got != want || len(r.notes) == 0 {
				t.Errorf("%s, own allowance %v: incomplete %q, notes %v", name, own, r.rec.Incomplete, r.notes)
			}
		}
	}
}
