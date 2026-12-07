package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// spendInstance is a sandbox whose proxy count of vendor spend the test sets: a grading command
// named grade-spends spends $0.25 through it.
type spendInstance struct {
	sandboxtest.Fake
	mu    sync.Mutex
	spend proxy.Spend
}

func (s *spendInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch argv[0] {
	case "/bin/mktemp":
		return sandbox.ExecResult{Stdout: []byte("/tmp/sax-checks-abcdefghijklmnop\n")}, nil
	case "grade-spends":
		sp := &s.spend
		if sp.Grade != nil { // grading's own count (Spec.GradeVendorUSD)
			sp = sp.Grade
		}
		sp.USD += 0.25
		sp.Charged++
	}
	return sandbox.ExecResult{}, nil
}

// ExecRoot runs nothing: the grading snapshot's root steps succeed.
func (s *spendInstance) ExecRoot(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}
func (s *spendInstance) CopyOut(ctx context.Context, path, host string) error { return fs.ErrNotExist }
func (s *spendInstance) CopyOutOmitting(ctx context.Context, path, host string, _ func(string) bool) error {
	return fs.ErrNotExist
}
func (s *spendInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name == proxy.SpendFile {
		return json.Marshal(s.spend)
	}
	return nil, fs.ErrNotExist
}

// spendSess plays turns, each spending what turn does through the instance's proxy.
type spendSess struct {
	inst *spendInstance
	turn func(*proxy.Spend)
}

func (s spendSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	s.inst.mu.Lock()
	s.turn(&s.inst.spend)
	s.inst.mu.Unlock()
	return harnessapi.TurnResult{Reply: "done"}, nil
}

// A run's vendor spend is the proxy's count once Grade is done (its commands' requests included)
// plus Grader.Client's, priced on the host as the proxy prices them (here by a page count in the
// response); it's in the record and the notes.
func TestVendorSpendCountsGrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"pages":3}}`)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	spec := testSpec(t, "x/vendor")
	t.Setenv("SAX_TEST_VENDOR_KEY", "vk_test_0123456789abcdef")
	spec.Credentials = []CredentialSpec{{Name: "v", Scope: []pattern.Spec{{Host: u.Host, Path: "/*"}},
		Secrets: map[string]string{"key": "SAX_TEST_VENDOR_KEY"}, AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.Charges = []proxy.Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/parse"}, USD: 0.1, PerResponse: "usage.pages", Unit: "pages"}}
	inst := &spendInstance{}
	spec.Launcher = starting(func(Launch) (Started, error) {
		return Started{Session: spendSess{inst: inst, turn: func(s *proxy.Spend) { s.USD, s.Charged, s.Uncounted = 0.5, 1, 2 }}, Instance: inst}, nil
	})
	var status int
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(h GradeHandle) {
		h.Run("in the container", ExecSpec{Argv: []string{"grade-spends"}})
		rt, err := h.Client("v")
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: rt}).Post(srv.URL+"/parse", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		status = resp.StatusCode
	}}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if status != 200 || r.VendorUSD < 1.0499 || r.VendorUSD > 1.0501 || r.Stopped != "" || r.VendorUncounted != 2 {
		t.Fatalf("status %d, vendor spend %v (%d uncounted), stopped %q", status, r.VendorUSD, r.VendorUncounted, r.Stopped)
	}
	if notes := strings.Join(res.Verdict.Notes, "\n"); !strings.Contains(notes, "vendor spend: $1.0500 counted from the declared charges over 3 requests (1 of them Grader.Client's)") {
		t.Errorf("notes:\n%s", notes)
	}
}

// What's left of the vendor budgets across runs caps the proxy (when it's less than the case's
// own VendorUSD), Grader.Client's meter holds what the proxy left, and a refusal at it stops the
// run as "vendor budget": incomplete, not failed. A refusal at the case's own cap doesn't stop it.
func TestVendorBudgetStopsTheRun(t *testing.T) {
	for _, tc := range []struct {
		name          string
		caseCap, left float64
		wantCap       float64
		wantStop      bool
	}{
		{"the budget binds", 1, 0.4, 0.4, true},
		{"the case's cap binds", 0.3, 0.4, 0.3, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
		u, _ := url.Parse(srv.URL)
		spec := testSpec(t, "x/vendor")
		t.Setenv("SAX_TEST_VENDOR_KEY", "vk_test_0123456789abcdef")
		spec.Credentials = []CredentialSpec{{Name: "v", Scope: []pattern.Spec{{Host: u.Host, Path: "/*"}},
			Secrets: map[string]string{"key": "SAX_TEST_VENDOR_KEY"}, AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
		spec.Charges = []proxy.Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/send"}, USD: 0.2}}
		spec.VendorUSD, spec.VendorLeft, spec.VendorLeftSet = tc.caseCap, tc.left, true
		inst := &spendInstance{}
		var cfg proxy.Config
		spec.Launcher = starting(func(l Launch) (Started, error) {
			json.Unmarshal(l.ProxyConfig, &cfg)
			return Started{Session: spendSess{inst: inst, turn: func(s *proxy.Spend) { s.USD, s.Charged, s.Blocked = 0.2, 1, 1 }}, Instance: inst}, nil
		})
		var status int
		hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(h GradeHandle) {
			rt, _ := h.Client("v")
			resp, err := (&http.Client{Transport: rt}).Post(srv.URL+"/send", "application/json", strings.NewReader(`{}`))
			if err == nil {
				resp.Body.Close()
				status = resp.StatusCode
			}
		}}
		res, err := Run(context.Background(), spec, hooks)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		r := res.Record
		if cfg.VendorUSD != tc.wantCap {
			t.Errorf("%s: the proxy's cap %v, want %v", tc.name, cfg.VendorUSD, tc.wantCap)
		}
		if got := r.Stopped == VendorBudgetStop && r.Incomplete != ""; got != tc.wantStop {
			t.Errorf("%s: stopped %q (%q)", tc.name, r.Stopped, r.Incomplete)
		}
		// The budget's stop comes after the turn, so Grade doesn't run; otherwise the meter holds
		// what the proxy left ($0.10 under $0.30 for a $0.20 charge): refused.
		if tc.wantStop && status != 0 || !tc.wantStop && status != http.StatusPaymentRequired {
			t.Errorf("%s: Grader.Client got %d", tc.name, status)
		}
	}
}

// sharingInstance is a spendInstance whose proxy reads the host's spend (Instance.WriteHostSpend).
type sharingInstance struct {
	*spendInstance
	posted []string
}

func (s *sharingInstance) WriteHostSpend(_ context.Context, b []byte) error {
	s.posted = append(s.posted, string(b))
	return nil
}

// Under a cap, Grader.Client shares it with the proxy: it tells the proxy what it holds and
// charges only what the proxy (its spend and its requests in flight) left.
func TestGraderClientSharesTheCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	u, _ := url.Parse(srv.URL)
	spec := testSpec(t, "x/vendor")
	t.Setenv("SAX_TEST_VENDOR_KEY", "vk_test_0123456789abcdef")
	spec.Credentials = []CredentialSpec{{Name: "v", Scope: []pattern.Spec{{Host: u.Host, Path: "/*"}},
		Secrets: map[string]string{"key": "SAX_TEST_VENDOR_KEY"}, AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.Charges = []proxy.Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/send"}, USD: 0.2}}
	spec.VendorUSD = 1
	base := &spendInstance{}
	sh := &sharingInstance{spendInstance: base}
	var cfg proxy.Config
	spec.Launcher = starting(func(l Launch) (Started, error) {
		json.Unmarshal(l.ProxyConfig, &cfg)
		return Started{Session: spendSess{inst: base, turn: func(s *proxy.Spend) { s.USD, s.Charged, s.ReservedUSD = 0.4, 2, 0.3 }}, Instance: sh}, nil
	})
	var codes []int
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(h GradeHandle) {
		rt, _ := h.Client("v")
		for i := 0; i < 3; i++ {
			resp, err := (&http.Client{Transport: rt}).Post(srv.URL+"/send", "application/json", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			codes = append(codes, resp.StatusCode)
		}
	}}
	_, err := Run(context.Background(), spec, hooks)
	srv.Close()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HostSpendFile != sandbox.HostSpendFile {
		t.Errorf("the proxy's host spend file %q", cfg.HostSpendFile)
	}
	// $0.70 the proxy's: one $0.20 charge fits, a second would pass $1.
	if got := fmt.Sprint(codes); got != "[200 402 402]" {
		t.Errorf("Grader.Client got %s", got)
	}
	if len(sh.posted) == 0 || !strings.Contains(strings.Join(sh.posted, " "), `{"usd":0.2}`) {
		t.Errorf("posted %v", sh.posted)
	}
}

// lateSpendInstance's proxy charges $0.30 more as it stops, or can't be read at all.
type lateSpendInstance struct {
	*spendInstance
	unreadable bool
}

func (l *lateSpendInstance) Stop(ctx context.Context) error {
	l.mu.Lock()
	l.spend.USD += 0.3
	l.spend.Charged++
	l.mu.Unlock()
	return nil
}

func (l *lateSpendInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	if l.unreadable && name == proxy.SpendFile {
		return nil, errors.New("docker went away")
	}
	return l.spendInstance.ReadProxyFile(ctx, name)
}

// The vendor spend is read again once the proxy has stopped, so a charge that settled late
// counts; a count that can't be read is unknown (uncounted, the run incomplete), never $0.
func TestVendorSpendAfterTeardown(t *testing.T) {
	for _, unreadable := range []bool{false, true} {
		spec := testSpec(t, "x/vendor")
		spec.Charges = []proxy.Charge{{Method: "POST", To: pattern.Spec{Host: "api.vendor.test", Path: "/send"}, USD: 0.3}}
		inst := &lateSpendInstance{spendInstance: &spendInstance{}, unreadable: unreadable}
		spec.Launcher = starting(func(Launch) (Started, error) {
			return Started{Session: spendSess{inst: inst.spendInstance, turn: func(s *proxy.Spend) { s.USD, s.Charged = 0.3, 1 }}, Instance: inst}, nil
		})
		res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
		if err != nil {
			t.Fatal(err)
		}
		r := res.Record
		if unreadable {
			if r.VendorUncounted < 1 || !strings.Contains(r.Incomplete, "vendor spend couldn't be read") {
				t.Errorf("unreadable: $%v, %d uncounted, incomplete %q", r.VendorUSD, r.VendorUncounted, r.Incomplete)
			}
			continue
		}
		if r.VendorUSD < 0.5999 || r.VendorUSD > 0.6001 || r.Incomplete != "" {
			t.Errorf("late charge: $%v, incomplete %q", r.VendorUSD, r.Incomplete)
		}
		if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "$0.3000 more (0 uncounted) settled after Grade") {
			t.Errorf("notes %q", res.Verdict.Notes)
		}
	}
}
