package sax

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// Setup.Client and Grader.Client swap {{.part}} in headers (Basic auth decoded) for the real
// values on requests to its scope, on the host, but not in the query (data from the agent may
// carry a marker); elsewhere nothing is swapped; errors never carry a real value.
func TestHostClients(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_API_KEY", "sk_test_REAL_0123456789abcdef")
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Host+" "+r.Header.Get("Authorization")+" "+r.URL.RawQuery)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	_, port, _ := net.SplitHostPort(u.Host)
	inScope := "http://127.0.0.1:" + port
	outside := "http://localhost:" + port
	// A port nothing listens on, in the scope too.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := "http://" + ln.Addr().String()
	ln.Close()
	api := Credential{Name: "api", Secrets: map[string]string{"key": "SAX_TEST_API_KEY"}, AgentEnv: map[string]string{"key": "API_KEY"},
		Scope: []Pattern{Host("127.0.0.1:" + port).Any(), Host(strings.TrimPrefix(closed, "http://")).Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	var errText string
	get := func(c *http.Client, base, auth string) {
		req, _ := http.NewRequest("GET", base+"/v1/things?key={{.key}}", nil)
		req.Header.Set("Authorization", auth)
		resp, err := c.Do(req)
		if err != nil {
			errText += err.Error() + "\n"
			return
		}
		resp.Body.Close()
	}
	c := Case{ID: "client/host", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{Credentials: []Credential{api},
			Reset: func(s *Setup) error {
				cl := s.Client(api)
				get(cl, inScope, "Bearer {{.key}}")
				get(cl, outside, "Bearer {{.key}}")
				get(cl, closed, "Bearer {{.key}}")
				s.Issue(api, map[string]string{"key": "sk_test_ISSUED_0123456789ab"})
				get(cl, inScope, "Bearer {{.key}}")
				return nil
			}},
		Drive: func(d *Driver) { d.Start() },
		Grade: func(g *Grader) { get(g.Client(api), inScope, "Basic "+basic("u", "{{.key}}")) },
		Check: func(t *T, r *Record) {},
	}
	_, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"127.0.0.1:" + port + " Bearer sk_test_REAL_0123456789abcdef key={{.key}}",
		"localhost:" + port + " Bearer {{.key}} key={{.key}}",
		"127.0.0.1:" + port + " Bearer sk_test_ISSUED_0123456789ab key={{.key}}",
		"127.0.0.1:" + port + " Basic " + basic("u", "sk_test_ISSUED_0123456789ab") + " key={{.key}}",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the server saw\n%s\nwant\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
	if errText == "" || strings.Contains(errText, "REAL") || !strings.Contains(errText, "connect") {
		t.Fatalf("errors: %q", errText)
	}
	if len(rc.Requests) != 0 {
		t.Fatalf("host requests were recorded as the agent's: %+v", rc.Requests)
	}
}

func basic(user, pw string) string { return base64.StdEncoding.EncodeToString([]byte(user + ":" + pw)) }

// A Live credential (real money or real data) runs only with -allow-live, and the manifest says so.
func TestLiveCredentialsNeedLive(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_API_KEY", "sk_live_REAL_0123456789abcdef")
	c := supportedCase()
	c.ID, c.Wordings, c.Drive = "live/x", []Wording{{ID: "w", Text: "go"}}, func(d *Driver) { d.Start() }
	c.World.Credentials[0].Secrets = map[string]string{"key": "SAX_TEST_API_KEY"}
	c.World.Credentials[0].Live = true
	s := NewSuite(Product{Name: "P"}, Cases(c))
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart}); err == nil || !strings.Contains(err.Error(), "-allow-live") {
		t.Fatalf("a Live credential ran without -allow-live: %v", err)
	}
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart, Live: true}); err != nil {
		t.Fatalf("with -allow-live: %v", err)
	}
	if txt := credentialText(c.World.Credentials[0], true); !strings.Contains(txt, "LIVE") || !strings.Contains(txt, "run only with -allow-live") {
		t.Fatalf("the manifest: %s", txt)
	}
}

// run -allow-live reaches every run of a selection or of repeats: caseRuns passes the options on.
func TestLiveReachesRepeats(t *testing.T) {
	var got bool
	run := caseRuns(nil, runOptions{Live: true}, func(_ context.Context, _ *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		got = o.Live
		return verdict.Run{}, &rec.Record{}, nil
	})
	if _, err := run(context.Background(), measure.RunReq{Case: "x", RunDir: t.TempDir()}); err != nil || !got {
		t.Fatalf("live %v, %v", got, err)
	}
}
