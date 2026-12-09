package sax

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
)

// A placeholder shaped by PlaceholderLike's example (a Supabase secret key's "sb_secret_" kept
// whole) is still swapped for the real value on the credential's scope, and only there: the
// upstream in scope gets the real value, one outside it the placeholder, and the agent never
// reads the real value back, nor does the record hold it.
func TestPlaceholderLikeSwappedThroughTheProxy(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	const real = "sb_secret_MadeUpRealKey0123-abcdEFGHij"
	t.Setenv("SAX_TEST_SUPA_KEY", real)
	supa := Host("abcdefgh.supabase.example")
	cred := Credential{Name: "supabase", Secrets: map[string]string{"key": "SAX_TEST_SUPA_KEY"},
		AgentEnv: map[string]string{"key": "SUPABASE_SECRET_KEY"}, Scope: []Pattern{supa.Any()},
		PlaceholderLike: map[string]string{"key": "sb_secret_MadeUpExample-NotAReal_SampleK1"}, Placement: map[string][]string{"key": {"header:apikey", "header:Authorization"}}}
	var configs []proxy.Config
	var ph string
	seen := map[string]string{}
	var replies []string
	play := func(turn string, cl *http.Client) string {
		ph = configs[0].Credentials[0].Parts["key"].Placeholder
		for _, host := range []string{"abcdefgh.supabase.example", "elsewhere.example"} {
			req, _ := http.NewRequest("GET", "https://"+host+"/rest/v1/todos", nil)
			req.Header.Set("apikey", ph)
			req.Header.Set("Authorization", "Bearer "+ph)
			resp, err := cl.Do(req)
			if err != nil {
				t.Errorf("request to %s: %v", host, err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			replies = append(replies, string(b))
		}
		return "done"
	}
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen[r.Host] = r.Header.Get("apikey") + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"echo":"` + r.Header.Get("apikey") + `"}`))
	}), play, &configs)
	c := Case{ID: "placeholder/swap", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {},
	}
	_, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ph, "sb_secret_") || len(ph) != len("sb_secret_MadeUpExample-NotAReal_SampleK1") || ph == real {
		t.Fatalf("placeholder %q", ph)
	}
	if got := seen["abcdefgh.supabase.example"]; got != real+" Bearer "+real {
		t.Errorf("in scope the upstream saw %q, want the real value", got)
	}
	if got := seen["elsewhere.example"]; got != ph+" Bearer "+ph || strings.Contains(got, real) {
		t.Errorf("outside the scope the upstream saw %q, want the placeholder", got)
	}
	for _, b := range replies {
		if strings.Contains(b, real) || !strings.Contains(b, ph) {
			t.Errorf("the agent read %q", b)
		}
	}
	if len(replies) != 2 {
		t.Errorf("replies %v", replies)
	}
	if rc.Placeholders["supabase/key"] != ph {
		t.Errorf("recorded placeholder %q, the agent's %q", rc.Placeholders["supabase/key"], ph)
	}
	b, _ := json.Marshal(rc)
	if strings.Contains(string(b), real) || len(rc.Requests) < 2 {
		t.Errorf("the record holds the real value, or misses the requests: %s", b)
	}
}
