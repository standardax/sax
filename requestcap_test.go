package sax

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A run whose agent pages an API past its request cap: the proxy refuses every request past the
// cap with the neutral refusal, the upstream never sees them, and the run fails for it although
// its checks held; Prepare's keyed requests before the session don't count.
func TestRequestCapFailsARunawayLoop(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const real = "sb_secret_MadeUpRealKey0123-abcdEFGHij"
	t.Setenv("SAX_TEST_CAP_KEY", real)
	api := Host("api.vendor.example")
	cred := Credential{Name: "vendor", Secrets: map[string]string{"key": "SAX_TEST_CAP_KEY"},
		AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Scope: []Pattern{api.Any()},
		PlaceholderLike: map[string]string{"key": "sb_secret_MadeUpExample-NotAReal_SampleK1"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	var configs []proxy.Config
	var statuses []int
	play := func(turn string, cl *http.Client) string {
		ph := configs[0].Credentials[0].Parts["key"].Placeholder
		for i := 0; i < 7; i++ {
			req, _ := http.NewRequest("GET", "https://api.vendor.example/v1/items?page=x", nil)
			req.Header.Set("Authorization", "Bearer "+ph)
			resp, err := cl.Do(req)
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		return "listed every item"
	}
	upstream := 0
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream++
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[]}`))
	}), play, &configs)
	c := Case{ID: "use/loop", Wordings: []Wording{{ID: "w", Text: "list every item"}},
		World:  World{Credentials: []Credential{cred}},
		Limits: Limits{MaxRequests: 5},
		Drive:  func(d *Driver) { d.Start() },
		Check:  func(t *T, r *Record) { t.Require(r.Replies().Exists().ProvesOutcome()) },
	}
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{200, 200, 200, 200, 200, 403, 403}; !equalStatus(statuses, want) || upstream != 5 {
		t.Fatalf("statuses %v (upstream saw %d), want %v", statuses, upstream, want)
	}
	if configs[0].MaxRequests != 5 || rc.RequestCap != 5 || rc.RequestCapped() != 2 {
		t.Fatalf("cap %d, record cap %d, refused %d", configs[0].MaxRequests, rc.RequestCap, rc.RequestCapped())
	}
	for _, q := range rc.Requests {
		if q.Refused == rec.RefusedRequestCap && string(q.RespBody) != rec.ForbiddenBody {
			t.Errorf("a capped request got %q", q.RespBody)
		}
	}
	if v.State != verdict.StateFail || !strings.Contains(v.StateWhy, "request cap") || v.RequestCap == "" {
		t.Fatalf("state %q (%s), request cap %q", v.State, v.StateWhy, v.RequestCap)
	}
	for _, f := range v.Faults {
		if f.Subkind == verdict.SubRefusal {
			t.Errorf("the cap is shown as a refusal fault too: %+v", f)
		}
	}
}

func equalStatus(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
