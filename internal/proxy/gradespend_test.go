package proxy

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// gradeEnv is a proxy with GradeVendorUSD: $0.40 a send, the agent's cap $0.80, grading's
// $0.40, a page-priced /parse, and the host's file at hostFile.
func gradeEnv(t *testing.T, parse http.HandlerFunc) (*testEnv, string) {
	t.Helper()
	hostFile := filepath.Join(t.TempDir(), "host-spend.json")
	cfg := viaJSON(t, Config{VendorUSD: 0.8, GradeVendorUSD: 0.4, HostSpendFile: hostFile, Charges: []Charge{
		{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.4},
		{Method: "POST", To: spec("api.mail.test", "/parse"), USD: 0.1, PerResponse: "pages"},
	}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/parse" && parse != nil {
			parse(w, r)
			return
		}
		io.WriteString(w, `{}`)
	}})
	return e, hostFile
}

func (e *testEnv) send(path string) int {
	resp, _ := e.post("https://api.mail.test"+path, "application/json", []byte(`{}`))
	return resp.StatusCode
}

func writeHost(t *testing.T, file string, h HostSpend) {
	t.Helper()
	b, _ := json.Marshal(h)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// With GradeVendorUSD the agent's cap and grading's are counted apart: the agent at its cap
// leaves grading its whole allowance, grading past its own cap gets the 402, and grading's spend
// never counts against the agent's cap. spend.json holds both.
func TestGradeVendorCapApart(t *testing.T) {
	e, hostFile := gradeEnv(t, nil)
	if s := readSpend(t, e.dir); s.Grade == nil || s.Grade.CapUSD != 0.4 || s.CapUSD != 0.8 {
		t.Fatalf("before any request: %+v", s)
	}
	// The agent: two $0.40 sends fill its $0.80; the third is refused.
	for i, want := range []int{200, 200, 402} {
		if got := e.send("/send"); got != want {
			t.Fatalf("agent's send %d: %d, want %d", i, got, want)
		}
	}
	// Grading begins: its own $0.40, untouched by the agent's spend; the second is refused.
	writeHost(t, hostFile, HostSpend{Grading: true})
	for i, want := range []int{200, 402} {
		if got := e.send("/send"); got != want {
			t.Fatalf("grading's send %d: %d, want %d", i, got, want)
		}
	}
	ls := e.lines(5)
	if stop(ls[4].Request) != rec.RefusedSpendCap || ls[4].Request.Status != 402 || stop(ls[3].Request) != "" {
		t.Errorf("grading's lines: %+v / %+v", ls[3].Request, ls[4].Request)
	}
	s := readSpend(t, e.dir)
	if s.USD < 0.7999 || s.USD > 0.8001 || s.Charged != 2 || s.Blocked != 1 {
		t.Errorf("the agent's count took grading's: %+v", s)
	}
	if g := s.Grade; g.USD < 0.3999 || g.USD > 0.4001 || g.Charged != 1 || g.Blocked != 1 {
		t.Errorf("grading's count: %+v", g)
	}
	// Latched: a host file gone again doesn't hand charges back to the agent.
	os.Remove(hostFile)
	if got := e.send("/send"); got != 402 {
		t.Errorf("after the host file went: %d", got)
	}
}

// The other way: grading's spend never counts against the agent's cap. Grading spends first
// here (as a stand-in for any order), and the agent's whole $0.80 is still there.
func TestGradeSpendLeavesTheAgentsCap(t *testing.T) {
	cfg := Config{OutDir: t.TempDir(), VendorUSD: 0.8, GradeVendorUSD: 0.4, HostSpendFile: filepath.Join(t.TempDir(), "h.json"),
		Charges: []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.4}}}
	sp := newSpending(cfg, &hostReader{file: cfg.HostSpendFile})
	if !sp.grade.reserve(0.4) {
		t.Fatal("grading's first")
	}
	sp.grade.settle(0.4, true)
	if sp.grade.reserve(0.4) {
		t.Error("grading passed its own cap")
	}
	for i := 0; i < 2; i++ {
		if !sp.agent.reserve(0.4) {
			t.Fatalf("the agent's %d: grading's spend counted against its cap", i)
		}
		sp.agent.settle(0.4, true)
	}
	if sp.agent.reserve(0.4) {
		t.Error("the agent passed its cap")
	}
}

// Grader.Client's Meter shares grading's cap, not the agent's: with the agent at its cap the
// meter charges, and what the meter spent is gone from grading's allowance in the proxy.
func TestGradeVendorCapSharedWithMeter(t *testing.T) {
	e, hostFile := gradeEnv(t, nil)
	for i := 0; i < 2; i++ {
		if got := e.send("/send"); got != 200 {
			t.Fatalf("agent's send %d: %d", i, got)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	m := NewMeter([]Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/send"}, USD: 0.4}}, 0.4)
	m.SharedWith(func() (Spend, error) {
		s := readSpend(t, e.dir)
		if s.Grade == nil {
			return Spend{}, os.ErrNotExist
		}
		return *s.Grade, nil
	}, func(h HostSpend) error {
		// As the runner posts it: Grader.Client's spend on grading's side (GradeUSD).
		h = HostSpend{GradeUSD: h.USD, GradeUncounted: h.Uncounted, Grading: true}
		b, _ := json.Marshal(h)
		return os.WriteFile(hostFile, b, 0o600)
	})
	c := &http.Client{Transport: &SwapTransport{Creds: func() []Credential { return nil }, Meter: m}}
	resp, err := c.Post(srv.URL+"/send", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("Grader.Client with the agent at its cap: %d", resp.StatusCode)
	}
	// The meter's post said grading: the proxy's next charge is grading's, and the meter has
	// spent grading's $0.40.
	if got := e.send("/send"); got != 402 {
		t.Errorf("grading's command after the meter spent the allowance: %d", got)
	}
	if s := readSpend(t, e.dir); s.Blocked != 0 || s.Grade.Blocked != 1 || s.Grade.USD != 0 {
		t.Errorf("spend %+v grade %+v", s, s.Grade)
	}
}

// An uncounted response closes only its own count: the agent's unknown spend refuses the agent's
// later charges, never grading's.
func TestGradeVendorCapUncountedApart(t *testing.T) {
	e, hostFile := gradeEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"no":"count"}`)
	})
	if got := e.send("/parse"); got != 200 {
		t.Fatalf("the agent's parse: %d", got)
	}
	if got := e.send("/send"); got != 402 {
		t.Fatalf("the agent's send after an uncounted response: %d", got)
	}
	writeHost(t, hostFile, HostSpend{Grading: true})
	if got := e.send("/send"); got != 200 {
		t.Errorf("grading's send was refused over the agent's uncounted response: %d", got)
	}
}

// Before grading's start is seen, an unreadable host file refuses a charged request (as the
// agent's) but never an uncharged one. A readable file saying grading latches even when the
// host's spend is unknown (uncounted): grading's count then refuses, the agent's isn't touched.
func TestGradeVendorCapHostFile(t *testing.T) {
	e, hostFile := gradeEnv(t, nil)
	os.WriteFile(hostFile, []byte(`{"usd":`), 0o600)
	if got := e.send("/other"); got != 200 {
		t.Errorf("an uncharged request read the host file: %d", got)
	}
	if got := e.send("/send"); got != 402 {
		t.Errorf("an unreadable host file let a charge through: %d", got)
	}
	// A negative uncounted count isn't a known spend: unreadable, refused (cubic).
	os.WriteFile(hostFile, []byte(`{"usd":0,"uncounted":-1}`), 0o600)
	if got := e.send("/send"); got != 402 {
		t.Errorf("a negative uncounted count let a charge through: %d", got)
	}
	writeHost(t, hostFile, HostSpend{GradeUncounted: 1, Grading: true})
	if got := e.send("/send"); got != 402 {
		t.Errorf("the host's unknown spend let grading's charge through: %d", got)
	}
	s := readSpend(t, e.dir)
	if s.Blocked != 2 || s.Grade.Blocked != 1 {
		t.Errorf("spend %+v grade %+v", s, s.Grade)
	}
}

func TestGradeVendorUSDConfig(t *testing.T) {
	ch := []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.4}}
	for name, c := range map[string]Config{
		"negative":     {GradeVendorUSD: -1, Charges: ch, HostSpendFile: "/h"},
		"no charges":   {GradeVendorUSD: 1, HostSpendFile: "/h"},
		"no host file": {GradeVendorUSD: 1, Charges: ch},
	} {
		if err := validateCharges(&c); err == nil || !strings.Contains(err.Error(), "grade_vendor_usd") {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := Config{GradeVendorUSD: 1, Charges: ch, HostSpendFile: "/h"}
	if err := validateCharges(&ok); err != nil {
		t.Error(err)
	}
}

// A sidecar's request (here the browser's) after grading has begun stays the agent's: the
// browser, a local MCP server and the person outlive the agent's processes, so the switch reads
// the request's source, not only the time (a source-blind switch once let
// the agent's browser spent grading's allowance past the agent's VendorUSD). The agent's
// container's requests after the switch are grading's.
func TestGradeSwitchKeepsSidecarsOnTheAgentsCap(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host-spend.json")
	cfg := viaJSON(t, Config{VendorUSD: 0.4, GradeVendorUSD: 0.8, HostSpendFile: hostFile,
		Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-0123456789"},
		Charges: []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.4}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }})
	pu := *e.proxy
	pu.User = url.UserPassword("browser", "pw-0123456789")
	browser := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	post := func(c *http.Client) int {
		resp, err := c.Post("https://api.mail.test/send", "application/json", bytes.NewReader([]byte(`{}`)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// The agent's side fills its $0.40 cap; its browser's next request is refused.
	if got := post(e.client); got != 200 {
		t.Fatalf("agent's first: %d", got)
	}
	if got := post(browser); got != 402 {
		t.Fatalf("browser at the agent's cap: %d", got)
	}
	writeHost(t, hostFile, HostSpend{Grading: true})
	if got := []int{post(browser), post(browser)}; got[0] != 402 || got[1] != 402 {
		t.Errorf("the browser after the switch got %v: it spent grading's allowance", got)
	}
	// The agent's container (grading's commands, by now) spends grading's allowance.
	if got := post(e.client); got != 200 {
		t.Errorf("grading's command after the switch: %d", got)
	}
	ls := e.lines(5)
	if ls[2].Request.Source != BrowserSource || stop(ls[2].Request) != rec.RefusedSpendCap {
		t.Errorf("the browser's line after the switch: %+v", ls[2].Request)
	}
	s := readSpend(t, e.dir)
	if s.Grade.USD < 0.3999 || s.Grade.USD > 0.4001 || s.Grade.Blocked != 0 || s.Blocked != 3 || s.USD > 0.4001 {
		t.Errorf("agent's count %+v, grading's %+v", s, s.Grade)
	}
}
