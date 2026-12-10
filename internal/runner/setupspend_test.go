package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// setupSpendSpec is gradeVendorSpec's case with one cap for the run ($0.50) and none for grading.
func setupSpendSpec(t *testing.T, srv *httptest.Server) Spec {
	spec := gradeVendorSpec(t, srv)
	spec.VendorUSD, spec.GradeVendorUSD = 0.5, 0
	return spec
}

// hostSends posts n sends through a Setup handle's client, returning the statuses.
func hostSends(t *testing.T, h SetupHandle, srv *httptest.Server, n int) []int {
	t.Helper()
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

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// What Reset spends through Setup.Client is the run's vendor spend: it comes off the cap the proxy
// enforces on the agent, and, with Cleanup's, it's in the record and the notes. Cleanup is
// counted, never refused, even once the agent has spent the cap.
func TestSetupAndCleanupSpend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	base := &spendInstance{}
	var cfg proxy.Config
	spec.Launcher = starting(func(l Launch) (Started, error) {
		json.Unmarshal(l.ProxyConfig, &cfg)
		// The agent spends what's left of the cap through the proxy.
		return Started{Session: spendSess{inst: base, turn: func(s *proxy.Spend) { s.USD, s.Charged, s.CapUSD = 0.1, 1, 0.1 }}, Instance: base}, nil
	})
	var setupCodes, cleanupCodes []int
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Reset:   func(h SetupHandle) error { setupCodes = hostSends(t, h, srv, 2); return nil },
		Cleanup: func(h SetupHandle, _ *rec.Record) error { cleanupCodes = hostSends(t, h, srv, 2); return nil },
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if got := codesString(setupCodes); got != "200 200" {
		t.Errorf("Reset's sends: %s", got)
	}
	if got := codesString(cleanupCodes); got != "200 200" {
		t.Errorf("Cleanup's sends (never refused): %s", got)
	}
	if !near(cfg.VendorUSD, 0.1) {
		t.Errorf("the proxy's cap %v, want 0.1 (0.5 less Reset's 0.4)", cfg.VendorUSD)
	}
	if !near(res.Record.VendorUSD, 0.1+0.4+0.4) {
		t.Errorf("the run's vendor spend %v, want 0.9 (the agent's 0.1, Reset's 0.4, Cleanup's 0.4)", res.Record.VendorUSD)
	}
	if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "setup and cleanup requests: $0.8000") {
		t.Errorf("no note of the setup and cleanup spend: %q", res.Verdict.Notes)
	}
}

// Reset past the run's cap gets the 402: it can't spend what the agent's run may.
func TestSetupSpendRefusedAtTheCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	base := &spendInstance{}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: spendSess{inst: base, turn: func(*proxy.Spend) {}}, Instance: base}, nil
	})
	var codes []int
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Reset: func(h SetupHandle) error { codes = hostSends(t, h, srv, 3); return nil }}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if got := codesString(codes); got != "200 200 402" {
		t.Errorf("Reset's sends: %s, want 200 200 402", got)
	}
}

// A Reset that fails after spending leaves its spend (and Cleanup's) in the result's record, so the
// cross-run budgets count it, though the run never started.
func TestFailedResetKeepsItsSpend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	spec.Launcher = starting(func(l Launch) (Started, error) { t.Fatal("started after a failed Reset"); return Started{}, nil })
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Reset:   func(h SetupHandle) error { hostSends(t, h, srv, 1); return errors.New("the sandbox account is full") },
		Cleanup: func(h SetupHandle, _ *rec.Record) error { hostSends(t, h, srv, 1); return nil },
	}
	res, err := Run(context.Background(), spec, hooks)
	if err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("err %v", err)
	}
	if res.Record == nil || !near(res.Record.VendorUSD, 0.4) || res.Record.Case != spec.CaseID {
		t.Fatalf("the failed run's record: %+v", res.Record)
	}
}

// Each setup or cleanup step a config runs is a line of steps.jsonl, redacted: a real value in a
// step's name or its templated URL is never written.
func TestStepLogRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	base := &spendInstance{}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: spendSess{inst: base, turn: func(*proxy.Spend) {}}, Instance: base}, nil
	})
	const real = "vk_test_0123456789abcdef" // gradeVendorSpec's key
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies,
		Reset: func(h SetupHandle) error {
			n, ok := h.(interface{ NoteStep(StepEntry) })
			if !ok {
				t.Fatal("the setup handle takes no step entries")
			}
			n.NoteStep(StepEntry{Phase: "setup", Name: "empty " + real, Method: "DELETE",
				URL: "https://api.vendor.example/v1/items?token=" + real, Status: 204, Attempt: 1, Millis: 12})
			return nil
		},
		Cleanup: func(h SetupHandle, _ *rec.Record) error {
			h.(interface{ NoteStep(StepEntry) }).NoteStep(StepEntry{Phase: "cleanup", Name: "archive", Method: "POST",
				URL: "https://api.vendor.example/v1/items/{{item}}/archive", Status: 200, Attempt: 2})
			return nil
		},
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(spec.RunDir, StepsFile)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), real) {
		t.Fatalf("steps.jsonl holds the real value:\n%s", b)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], `"phase":"cleanup"`) || !strings.Contains(lines[1], "{{item}}") {
		t.Errorf("steps.jsonl:\n%s", b)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	_ = res
}

func codesString(cs []int) string {
	var s []string
	for _, c := range cs {
		s = append(s, strconv.Itoa(c))
	}
	return strings.Join(s, " ")
}

// A credential's RequirePrefix is checked on its real value as the run reads it, from any source (a
// variable, a file:// reference): a value without the prefix refuses the run before anything
// starts, and the refusal names the credential and part, never the value or the prefix.
func TestRequirePrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("vk_test_0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"SAX_TEST_VENDOR_KEY", "file://" + keyFile} {
		for _, prefix := range []string{"vk_test_", "vk_live_"} {
			spec := setupSpendSpec(t, srv)
			spec.Credentials[0].Secrets["key"] = ref
			spec.Credentials[0].RequirePrefix = map[string]string{"key": prefix}
			started := false
			spec.Launcher = starting(func(l Launch) (Started, error) {
				started = true
				base := &spendInstance{}
				return Started{Session: spendSess{inst: base, turn: func(*proxy.Spend) {}}, Instance: base}, nil
			})
			_, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
			if prefix == "vk_test_" {
				if err != nil || !started {
					t.Errorf("%s with its prefix: started %v, err %v", ref, started, err)
				}
				continue
			}
			var refused *Refusal
			if err == nil || started || !errors.As(err, &refused) {
				t.Fatalf("%s without its prefix: started %v, err %v", ref, started, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "credential v") || !strings.Contains(msg, "key") ||
				strings.Contains(msg, "vk_test_0123456789abcdef") || strings.Contains(msg, "vk_live_") {
				t.Errorf("the refusal: %s", msg)
			}
		}
	}
}

// Under the budgets across runs, what Reset spent comes off what's left of them before the agent's
// cap and grading's own allowance are set: here Reset's $0.40 of the $0.60 left leaves grading its
// $0.20 and the agent nothing.
func TestSetupSpendUnderTheBudgets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	spec.VendorUSD, spec.GradeVendorUSD = 0, 0.2
	spec.VendorLeft, spec.VendorLeftSet = 0.6, true
	base := &spendInstance{}
	var cfg proxy.Config
	spec.Launcher = starting(func(l Launch) (Started, error) {
		json.Unmarshal(l.ProxyConfig, &cfg)
		return Started{Session: spendSess{inst: base, turn: func(s *proxy.Spend) { s.Grade = &proxy.Spend{} }}, Instance: &sharingInstance{spendInstance: base}}, nil
	})
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(GradeHandle) {},
		Reset: func(h SetupHandle) error { hostSends(t, h, srv, 2); return nil }}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if cfg.VendorUSD > 1e-9 || !near(cfg.GradeVendorUSD, 0.2) {
		t.Errorf("the proxy's caps: agent %v (want closed), grading %v (want 0.2)", cfg.VendorUSD, cfg.GradeVendorUSD)
	}
}

// A request Reset's client sends after Cleanup (a hook left it running) is still in the saved
// record's spend: the host's count is folded in again before the record is saved.
func TestLateSetupSpendFolded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	spec.VendorUSD = 0
	base := &spendInstance{}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: spendSess{inst: base, turn: func(*proxy.Spend) {}}, Instance: base}, nil
	})
	var kept SetupHandle
	hooks := Hooks{Drive: startOnly,
		Reset: func(h SetupHandle) error { kept = h; return nil },
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
			hostSends(t, kept, srv, 1) // after Cleanup and the first fold
			return passIfReplies(ctx, r, j)
		}}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if !near(res.Record.VendorUSD, 0.2) {
		t.Errorf("the saved spend %v, want 0.2", res.Record.VendorUSD)
	}
}

// A client kept past Reset, under a cap, is refused: the proxy's cap holds what's left of it, so
// it can't be spent twice.
func TestKeptSetupClientClosedUnderACap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	base := &spendInstance{}
	spec.Launcher = starting(func(l Launch) (Started, error) {
		return Started{Session: spendSess{inst: base, turn: func(*proxy.Spend) {}}, Instance: base}, nil
	})
	var kept SetupHandle
	var codes []int
	hooks := Hooks{Drive: startOnly,
		Reset: func(h SetupHandle) error { kept = h; return nil },
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run {
			codes = hostSends(t, kept, srv, 1)
			return passIfReplies(ctx, r, j)
		}}
	if _, err := Run(context.Background(), spec, hooks); err != nil {
		t.Fatal(err)
	}
	if got := codesString(codes); got != "402" {
		t.Errorf("a kept Reset client after Reset: %s, want 402", got)
	}
}

// Reset can't issue a value without its part's RequirePrefix, and a failed Reset's error is
// redacted.
func TestIssueKeepsRequirePrefixAndResetErrorRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	spec := setupSpendSpec(t, srv)
	spec.Credentials[0].RequirePrefix = map[string]string{"key": "vk_test_"}
	spec.Launcher = starting(func(l Launch) (Started, error) { t.Fatal("started"); return Started{}, nil })
	var issueErr error
	hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Reset: func(h SetupHandle) error {
		issueErr = h.Issue("v", map[string]string{"key": "vk_live_0123456789abcdef"})
		return errors.New("the vendor echoed vk_test_0123456789abcdef")
	}}
	_, err := Run(context.Background(), spec, hooks)
	if issueErr == nil || strings.Contains(issueErr.Error(), "vk_live_") {
		t.Errorf("Issue: %v", issueErr)
	}
	if err == nil || strings.Contains(err.Error(), "vk_test_0123456789abcdef") {
		t.Errorf("the error: %v", err)
	}
}
