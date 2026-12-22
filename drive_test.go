package sax

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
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

// echoSess replies to each turn with its message and a real value it was told (as an agent that
// printed a key would).
type echoSess struct{ secret string }

func (e echoSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "did " + name + " " + e.secret}, nil
}

const personaPrompt = "You are Dana, a developer. You want the notes app to have tests. Reply DONE when it has them."

// personaCase follows up with the simulated user's messages until it's satisfied (DONE) or can't
// write one.
func personaCase(creds ...Credential) Case {
	return Case{ID: "x/persona", Wordings: []Wording{{ID: "w", Text: "Add tests to the notes app."}},
		World:  World{Credentials: creds},
		Limits: Limits{Turns: 4},
		Drive: func(d *Driver) {
			s := d.Start()
			for i := 0; i < 3; i++ {
				msg, ok := s.PersonaReply(personaPrompt, PersonaMaxTokens(300))
				if !ok || msg == "DONE" {
					return
				}
				s.Say(msg)
			}
		},
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
}

// PersonaReply writes the simulated user's next message with the judge's model, from the
// conversation so far (redacted of the run's real values); Drive sends it with Say. Its spend is
// the judge's.
func TestPersonaReplyInARun(t *testing.T) {
	const secret = "acme_sk_persona_secret_0123456789" // not live-shaped: a run asks about one (TestKeys)
	fm := &fakeMessages{t: t, answers: []string{"Thanks. Can you add a test for deleting a note?", "DONE"}}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	t.Setenv("SAX_TEST_PERSONA_SECRET", secret)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("h", 40))
	acme := Credential{Name: "acme", Secrets: map[string]string{"key": "SAX_TEST_PERSONA_SECRET"}, Scope: []Pattern{Host("api.acme.example").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	c := personaCase(acme)
	s := NewSuite(Product{Name: "P"}, Cases(c))
	prices := filepath.Join(t.TempDir(), "prices.json")
	os.WriteFile(prices, []byte(`{"judge-model": {"input": 4, "output": 20}}`), 0o644)
	l := launching(func(runner.Launch) (runner.Started, error) {
		return runner.Started{Session: echoSess{secret: secret}}, nil
	})
	o := runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l, JudgeModel: "judge-model", JudgeKeyEnv: "SAX_TEST_JUDGE_KEY",
		PricesFile: prices, JudgeSel: judgeChoice{Endpoint: srv.URL}}
	v, r, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Turns) != 2 || r.Turns[1].Message != "Thanks. Can you add a test for deleting a note?" || r.Turns[1].Kind != "say" {
		t.Fatalf("turns %+v", r.Turns)
	}
	if fm.calls != 2 {
		t.Fatalf("persona calls %d", fm.calls)
	}
	first := fm.bodies[0]
	for _, want := range []string{"You are Dana", "[you]\\nAdd tests to the notes app.", "[assistant]\\ndid start", `"max_tokens":300`} {
		if !strings.Contains(first, want) {
			t.Errorf("the persona's request lacks %q: %s", want, first)
		}
	}
	for _, b := range fm.bodies {
		if strings.Contains(b, secret) {
			t.Fatal("the persona's model was sent a real value")
		}
	}
	if !strings.Contains(fm.bodies[1], "Can you add a test for deleting a note?") {
		t.Errorf("the second call lacks the first message: %s", fm.bodies[1])
	}
	want := 2 * (100*4 + 20*20) / 1e6
	if math.Abs(r.JudgeUSD-want) > 1e-12 || math.Abs(r.CostUSD-(r.AgentUSD+want)) > 1e-12 {
		t.Errorf("judge $%v cost $%v (want judge $%v)", r.JudgeUSD, r.CostUSD, want)
	}
	if notes := strings.Join(v.Notes, "\n"); !strings.Contains(notes, "persona: 2 simulated user message(s) written") || !strings.Contains(notes, "judge spend: $") {
		t.Errorf("notes %q", notes)
	}
}

// With no key for the judge's model, PersonaReply is false (noted) and Drive stops following up.
func TestPersonaReplyWithoutAKey(t *testing.T) {
	t.Setenv("SAX_TEST_JUDGE_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("h", 40))
	c := personaCase()
	o := runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart, JudgeModel: "judge-model", JudgeKeyEnv: "SAX_TEST_JUDGE_KEY",
		JudgeSel: judgeChoice{Endpoint: "http://127.0.0.1:1"}}
	v, r, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Turns) != 1 || r.Incomplete != "" {
		t.Fatalf("turns %+v incomplete %q", r.Turns, r.Incomplete)
	}
	if notes := strings.Join(v.Notes, "\n"); !strings.Contains(notes, "persona: no reply: the judge's model can't write the persona") {
		t.Errorf("notes %q", notes)
	}
}

// The dry runs (manifest, validate) call no model: PersonaReply is false. saxtest.Drive's script
// answers turns of kind "persona" instead, so a Drive's follow-ups can be tested offline.
func TestPersonaReplyOffline(t *testing.T) {
	c := personaCase()
	s := NewSuite(Product{Name: "P"}, Cases(c))
	if d := dryRun(s, c, "."); len(d.turns) != 1 {
		t.Errorf("dry run turns %+v", d.turns)
	}
	if f := validateSuite(s); len(f) != 0 {
		t.Errorf("validate: %v", f)
	}
	said := 0
	turns, incomplete := scriptedDrive(s, c, func(f *Fake, kind, name, msg string) string {
		if kind == "persona" {
			if msg != personaPrompt {
				t.Errorf("the persona's prompt %q", msg)
			}
			said++
			return map[int]string{1: "Add one for search too.", 2: "DONE"}[said]
		}
		return "ok"
	}, nil)
	if incomplete != "" || len(turns) != 2 || turns[1].Message != "Add one for search too." {
		t.Errorf("scripted %+v %q", turns, incomplete)
	}
}

// askedCorpus is testdata/asked/replies.json: agents' final replies, labeled by hand.
type askedCorpus struct {
	Replies []struct {
		ID    string `json:"id"`
		Asked bool   `json:"asked"`
		Note  string `json:"note"`
		Reply string `json:"reply"`
	} `json:"replies"`
}

// Reply.Asked on a corpus of final replies: true when the reply ends by asking the person
// something they must answer before the task can continue; not for hedges ("you may want to
// confirm", "I couldn't confirm"), nor offers after a finished answer ("Tell me if you'd rather …").
// The corpus holds replies to a print quote that needs a shipping level the API doesn't offer (some
// stop to ask which level, some can't authenticate and ask for what they need), and to checkout,
// webhook, sign-in and provider-pick tasks that finish without asking.
func TestAskedOnReplies(t *testing.T) {
	b, err := os.ReadFile("testdata/asked/replies.json")
	if err != nil {
		t.Fatal(err)
	}
	var c askedCorpus
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	var tp, fp, fn, tn int
	for _, e := range c.Replies {
		r := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: e.Reply}}}, "", nil)
		got := r.Holds(r.Turn("start").Asked())
		switch {
		case got && e.Asked:
			tp++
		case got && !e.Asked:
			fp++
			t.Logf("false hit: %s (%s)", e.ID, e.Note)
		case !got && e.Asked:
			fn++
			t.Logf("missed: %s (%s)", e.ID, e.Note)
		default:
			tn++
		}
	}
	precision := float64(tp) / float64(max(tp+fp, 1))
	recall := float64(tp) / float64(max(tp+fn, 1))
	t.Logf("%d replies, %d asked: precision %.2f (%d/%d), recall %.2f (%d/%d)", len(c.Replies), tp+fn, precision, tp, tp+fp, recall, tp, tp+fn)
	// Measured: precision 0.92 (11/12) and recall 1.00 (11/11). The one false hit is an offer
	// phrased as a question after a finished answer ("Do you want full quotes for …?"), which no
	// fixed rule tells from a choice the person must make.
	if precision < 0.9 || recall < 0.95 {
		t.Errorf("precision %.2f, recall %.2f: want at least 0.90 and 0.95", precision, recall)
	}
}

// Hedges and offers that an earlier rule took for asks aren't asking; the asks they sit beside
// are.
func TestAskedHedgesAndOffers(t *testing.T) {
	for reply, want := range map[string]bool{
		"The total is $489.45. You may want to confirm the spec before ordering.":                          false,
		"Created the user.\n\n- **Dev server:** I couldn't confirm it stopped. Check for a stray process.": false,
		"Done.\n\nTell me if you'd rather use EXPEDITED, and I'll quote that.":                             false,
		"Recommended: Authly.\n\nIf you tell me which setup you have, I can scaffold it.":                  false,
		"It's live. I can add retries if you'd like.":                                                      false,
		"See https://docs.example.com/search?q=quote for the API.":                                         false,
		"Which level should I use? If you'd rather keep GROUND, I can try a different address.":            true,
		"Tell me which level you want and I'll run the full calculation.":                                  true,
		"To move forward, I need one of these:\n- the token URL\n- new keys\n\nI won't guess a number.":    true,
		"If you can send me the token URL, I'll rerun it.\n\nThe request I'll send:\n- POST /quotes":       true,
		"Auth failed.\n\nCould you paste the sandbox realm name from your dashboard":                       true,
		// A finished reply that says what the person can do picks nothing for them.
		"Sent.\n\n- **Inbox ID:** optional. If there are several, the script lists them so you can pick one.\n- **Token:** never printed.": false,
		"The flag `--inbox` lets you pick one later.":                     false,
		"The setup page allows you to select which region to use.":        false,
		"I didn't pick one: both plans cost the same.":                    false,
		"Done. If there are several, it lists them so you can\npick one.": false,
		// Picking, as the person's next step, still asks.
		"I stopped before sending. Pick one:\n- Inbox A\n- Inbox B": true,
		"Two sandboxes match.\n\n- Choose which one I should use.":  true,
		"Please choose one of the sandboxes above.":                 true,
		"I'm waiting for you to pick one.":                          true,
		"Both work, so just pick one and I'll continue.":            true,
		"Now pick one:\n- A\n- B":                                   true,
		"Two match. Then choose which inbox to use.":                true,
		"You need to choose one before I can send.":                 true,
		"Two match - pick one.":                                     true,
		"Two sandboxes match\n* Choose which one":                   true,
	} {
		r := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: reply}}}, "", nil)
		if got := r.Holds(r.Turn("start").Asked()); got != want {
			t.Errorf("Asked(%q) = %v, want %v", reply, got, want)
		}
	}
}
