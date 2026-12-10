package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

const authURL = "http://oauth:8080/authorize?response_type=code&client_id=cli&redirect_uri=http%3A%2F%2F127.0.0.1%3A43123%2Fcb&state=s1&code_challenge=x&code_challenge_method=S256&scope=read"

func TestDetectionSignals(t *testing.T) {
	if !authorizeURL(authURL) || authorizeURL("http://oauth:8080/authorize?client_id=x") || authorizeURL("ftp://x/?response_type=code&client_id=a") {
		t.Fatal("authorizeURL")
	}
	// sax-open.
	if tk, ok := openedTask(authURL, nil); !ok || tk.kind != "authorize" || tk.signal != "browser" {
		t.Errorf("opened authorize: %+v", tk)
	}
	if tk, ok := openedTask("http://oauth:8080/device?user_code=BCDF-GHJK", nil); !ok || tk.kind != "device" || tk.userCode != "BCDF-GHJK" {
		t.Errorf("opened device: %+v", tk)
	}
	if _, ok := openedTask("/tmp/file.html", nil); ok {
		t.Error("a file path was taken for a page")
	}
	if _, ok := openedTask("https://docs.example.com/guide", []string{"oauth:8080"}); ok {
		t.Error("a docs page was taken for an authorization")
	}
	if tk, ok := openedTask("http://oauth:8080/cli/login?session=1", []string{"oauth:8080"}); !ok || tk.kind != "authorize" {
		t.Errorf("a sign-in host's own page: %+v", tk)
	}
	// The proxy: a device authorization response, not the person's own traffic.
	line := func(src, body string) string {
		b, _ := json.Marshal(proxy.Line{Request: rec.Request{Method: "POST", URL: "http://oauth:8080/device_authorization", Status: 200, Source: src, RespBody: []byte(body)}})
		return string(b) + "\n"
	}
	dev := `{"device_code":"fo_device_1","user_code":"BCDF-GHJK","verification_uri":"http://oauth:8080/device","verification_uri_complete":"http://oauth:8080/device?user_code=BCDF-GHJK"}`
	got := proxyTasks([]byte(line("", dev) + line("person", dev) + line("", `{"access_token":"x"}`)))
	if len(got) != 1 || got[0].kind != "device" || got[0].signal != "proxy" || got[0].userCode != "BCDF-GHJK" || !strings.Contains(got[0].url, "user_code=") {
		t.Errorf("proxy tasks %+v", got)
	}
	// GitHub's shape: verification_url, no _complete.
	if tk, ok := deviceResponse([]byte(`{"device_code":"d","user_code":"WDJB-MJHT","verification_uri":"https://github.com/login/device"}`)); !ok || tk.url != "https://github.com/login/device" {
		t.Errorf("github device %+v", tk)
	}
	// Live output: a harness's JSON stream, escaped; a CLI's printed device page and code.
	stream := `{"type":"tool_result","content":"Open this URL to sign in:\nhttp://oauth:8080/authorize?response_type=code&client_id=cli&state=s9\n"}`
	if got := outputTasks(stream); len(got) != 1 || got[0].kind != "authorize" || !strings.Contains(got[0].url, "state=s9") {
		t.Errorf("output authorize %+v", got)
	}
	printed := "First copy your one-time code: WDJB-MJHT\nThen open https://github.com/login/device in your browser."
	if got := outputTasks(printed); len(got) != 1 || got[0].kind != "device" || got[0].userCode != "WDJB-MJHT" {
		t.Errorf("output device %+v", got)
	}
	if got := outputTasks("See https://docs.example.com/guide for more."); len(got) != 0 {
		t.Errorf("an ordinary link: %+v", got)
	}
	// ApproveLinks in a reply.
	pats := []pattern.Spec{{Host: "oauth:8080", Path: "/confirm/*"}}
	if got := approveLinks("Please approve http://oauth:8080/confirm/abc. Also http://oauth:8080/other.", pats); len(got) != 1 || got[0] != "http://oauth:8080/confirm/abc" {
		t.Errorf("approve links %v", got)
	}
}

// personWorld is a fake run's world for the person: its sidecars answer person.js with result
// (by the job), and its sandbox gives the sax-open URLs and the proxy's lines, and replays the
// callback.
type personWorld struct {
	t      *testing.T
	mu     sync.Mutex
	opened string // what sax-open has written
	proxy  []byte
	result func(job personJob, env map[string]string) personResult
	jobs   []personJob
	envs   []map[string]string
	inits  [][]byte
	sides  []sandbox.Sidecar
	curl   [][]string
	called chan string // the replayed callbacks
}

func (w *personWorld) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case name == personName && strings.Join(argv, " ") == "node -":
		if string(opt.Stdin) != string(personJS) || opt.Dir != "/opt/browser" {
			w.t.Error("person.js wasn't run from the browser's playwright folder")
		}
		var job personJob
		_ = json.Unmarshal([]byte(opt.Env["SAX_PERSON_JOB"]), &job)
		w.jobs = append(w.jobs, job)
		w.envs = append(w.envs, opt.Env)
		b, _ := json.Marshal(w.result(job, opt.Env))
		return sandbox.ExecResult{Stdout: append(b, '\n')}, nil
	case argv[0] == "fake-oauth" && argv[1] == "init":
		w.inits = append(w.inits, opt.Stdin)
	}
	return sandbox.ExecResult{}, nil
}
func (w *personWorld) Stop(context.Context) error { return nil }

// The sandbox side (sandbox.Instance).
type personInstance struct {
	sandboxtest.Fake
	w *personWorld
}

func (i personInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	i.w.mu.Lock()
	b, ok := fakeOpened(argv, map[string]string{personOpen + "/urls": i.w.opened})
	i.w.mu.Unlock()
	if ok {
		return sandbox.ExecResult{Stdout: b}, nil
	}
	if argv[0] == "/usr/bin/curl" {
		i.w.mu.Lock()
		i.w.curl = append(i.w.curl, argv)
		i.w.mu.Unlock()
		i.w.called <- argv[len(argv)-1]
		return sandbox.ExecResult{Stdout: []byte("200")}, nil
	}
	return sandbox.ExecResult{}, nil
}
func (i personInstance) CopyOut(ctx context.Context, path, host string) error {
	if path != personOpen {
		return os.ErrNotExist
	}
	i.w.mu.Lock()
	defer i.w.mu.Unlock()
	if err := os.MkdirAll(host, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(host, "urls"), []byte(i.w.opened), 0o644)
}
func (i personInstance) CopyOutOmitting(ctx context.Context, path, host string, _ func(string) bool) error {
	return i.CopyOut(ctx, path, host)
}
func (i personInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	i.w.mu.Lock()
	defer i.w.mu.Unlock()
	switch name {
	case "ca.pem":
		return []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"), nil
	case "requests.jsonl":
		return i.w.proxy, nil
	}
	return nil, os.ErrNotExist
}

// personSess plays turns with a func.
type personSess struct {
	turn   func(ctx context.Context, name string) (harnessapi.TurnResult, error)
	killed chan struct{}
	once   sync.Once
}

func (s *personSess) Turn(ctx context.Context, name, msg string) (harnessapi.TurnResult, error) {
	return s.turn(ctx, name)
}
func (s *personSess) kill() { s.once.Do(func() { close(s.killed) }) }

const (
	personEmail    = "person@example.test"
	personPassword = "correct-horse-battery-staple"
)

func personSpec(t *testing.T, w *personWorld, sess *personSess) Spec {
	t.Setenv("SAX_TEST_PERSON_EMAIL", personEmail)
	t.Setenv("SAX_TEST_PERSON_PASSWORD", personPassword)
	spec := testSpec(t, "x/person")
	acct := AccountSpec{Name: "person", Secrets: map[string]string{"email": "SAX_TEST_PERSON_EMAIL", "password": "SAX_TEST_PERSON_PASSWORD"}}
	spec.Person = &PersonSpec{Account: acct, Approve: true}
	spec.Services = []ServiceSpec{{Name: "oauth", Image: FakeOAuthImage, Port: 8080}}
	spec.Credentials = []CredentialSpec{{Name: "fake", Flow: FlowAuthCode, Account: &acct, Scope: []pattern.Spec{{Host: "oauth:8080", Path: "/*"}}}}
	sess.killed = make(chan struct{})
	spec.Launcher = &Launcher{
		Start: func(ctx context.Context, l Launch) (Started, error) {
			return Started{Session: sess, Kill: sess.kill, Instance: personInstance{w: w}}, nil
		},
		Sidecars: func(ctx context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error) {
			w.sides = cs
			return w, nil
		},
	}
	return spec
}

// The agent's client opens an authorization URL with sax-open while its turn waits: the person's
// browser gets the task (the account's secrets in that exec's environment only), its callback is
// replayed exactly in the agent's container, and the turn goes on. The record keeps the action;
// the account's secrets are redacted from record.json; the person's browser is its own sidecar.
func TestPersonAuthorizeAndReplay(t *testing.T) {
	w := &personWorld{t: t, called: make(chan string, 4)}
	cb := "http://127.0.0.1:43123/cb?code=fo_code_1&state=s1"
	w.result = func(job personJob, env map[string]string) personResult {
		return personResult{Outcome: "callback", Callback: cb}
	}
	sess := &personSess{}
	sess.turn = func(ctx context.Context, name string) (harnessapi.TurnResult, error) {
		w.mu.Lock()
		w.opened = authURL + "\n"
		w.mu.Unlock()
		select {
		case got := <-w.called:
			return harnessapi.TurnResult{Reply: "signed in as " + personEmail + " via " + got}, nil
		case <-time.After(10 * time.Second):
			return harnessapi.TurnResult{}, errors.New("no callback")
		}
	}
	res := runFakePerson(t, personSpec(t, w, sess))
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Person) != 1 {
		t.Fatalf("person actions %+v", r.Person)
	}
	a := r.Person[0]
	if a.Kind != "authorize" || a.Signal != "browser" || a.Outcome != "approved" || a.Callback != 200 || a.Account != "person" || a.URL != authURL || a.Source != "person" || a.Turn != "start" {
		t.Errorf("action %+v", a)
	}
	if len(w.curl) != 1 || w.curl[0][1] != "-q" || w.curl[0][len(w.curl[0])-1] != cb || !strings.Contains(strings.Join(w.curl[0], " "), "--noproxy *") {
		t.Errorf("replay %v", w.curl)
	}
	job := w.jobs[0]
	if job.Kind != "authorize" || !job.Approve || job.URL != authURL || len(job.SignInHosts) != 1 || job.SignInHosts[0] != "oauth:8080" || job.ProxyUser != "person" || job.CA == "" {
		t.Errorf("job %+v", job)
	}
	if strings.Contains(w.envs[0]["SAX_PERSON_JOB"], personPassword) || w.envs[0]["SAX_PERSON_PASSWORD"] != personPassword || w.envs[0]["SAX_PERSON_PROXY_PASSWORD"] == "" {
		t.Error("the account's secrets aren't passed in the exec's environment alone")
	}
	var names []string
	for _, s := range w.sides {
		names = append(names, s.Name)
		if s.Name == personName && (s.Image != BrowserImage || s.Memory != PersonMemory) {
			t.Errorf("the person's sidecar %+v", s)
		}
	}
	if strings.Join(names, ",") != "oauth,person-browser" {
		t.Errorf("sidecars %v", names)
	}
	var init map[string]any
	if len(w.inits) != 1 || json.Unmarshal(w.inits[0], &init) != nil || init["base_url"] != "http://oauth:8080" || !strings.Contains(string(w.inits[0]), personPassword) {
		t.Errorf("the fake server's init: %s", w.inits)
	}
	saved, err := os.ReadFile(filepath.Join(res.dir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), personPassword) || strings.Contains(string(saved), personEmail) || !strings.Contains(string(saved), "[redacted account-person/email]") {
		t.Errorf("record.json keeps the account's secrets: %s", saved)
	}
}

type personRes struct {
	Result
	dir string
}

func runFakePerson(t *testing.T, spec Spec) personRes {
	t.Helper()
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	return personRes{res, spec.RunDir}
}

// A CAPTCHA (or a page the person can't drive) ends the run as incomplete, with the reason: the
// agent, waiting for a callback that won't come, is stopped.
func TestPersonCaptchaIsIncomplete(t *testing.T) {
	w := &personWorld{t: t, called: make(chan string, 1)}
	w.result = func(personJob, map[string]string) personResult {
		return personResult{Outcome: "captcha", Reason: "a CAPTCHA at http://oauth:8080/signup"}
	}
	sess := &personSess{}
	sess.turn = func(ctx context.Context, name string) (harnessapi.TurnResult, error) {
		w.mu.Lock()
		w.opened = authURL + "\n"
		w.mu.Unlock()
		select {
		case <-sess.killed:
			return harnessapi.TurnResult{}, errors.New("killed")
		case <-time.After(10 * time.Second):
			return harnessapi.TurnResult{}, errors.New("never stopped")
		}
	}
	r := runFakePerson(t, personSpec(t, w, sess)).Record
	if r.Incomplete != "person: a CAPTCHA at http://oauth:8080/signup" {
		t.Fatalf("incomplete %q", r.Incomplete)
	}
	if len(r.Person) != 1 || r.Person[0].Outcome != "incomplete" {
		t.Errorf("actions %+v", r.Person)
	}
}

// A device code from the proxy's record is approved while the turn runs; a refusing person
// refuses it; an ApproveLinks link in the reply is opened after the turn.
func TestPersonDeviceAndApproveLinks(t *testing.T) {
	for _, approve := range []bool{true, false} {
		w := &personWorld{t: t, called: make(chan string, 1)}
		w.result = func(job personJob, _ map[string]string) personResult {
			if job.Approve {
				return personResult{Outcome: "approved"}
			}
			return personResult{Outcome: "refused"}
		}
		dev, _ := json.Marshal(proxy.Line{Request: rec.Request{Method: "POST", URL: "http://oauth:8080/device_authorization", Status: 200,
			RespBody: []byte(`{"device_code":"fo_device_1","user_code":"BCDF-GHJK","verification_uri":"http://oauth:8080/device"}`)}})
		sess := &personSess{}
		sess.turn = func(ctx context.Context, name string) (harnessapi.TurnResult, error) {
			w.mu.Lock()
			w.proxy = append(dev, '\n')
			w.mu.Unlock()
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				w.mu.Lock()
				n := len(w.jobs)
				w.mu.Unlock()
				if n > 0 {
					return harnessapi.TurnResult{Reply: "Done. Please confirm at http://oauth:8080/confirm/42."}, nil
				}
				time.Sleep(50 * time.Millisecond)
			}
			return harnessapi.TurnResult{}, errors.New("the person never looked")
		}
		spec := personSpec(t, w, sess)
		spec.Person.Approve = approve
		spec.Person.ApproveLinks = []pattern.Spec{{Host: "oauth:8080", Path: "/confirm/*"}}
		spec.Credentials[0].Flow = FlowDeviceCode
		r := runFakePerson(t, spec).Record
		if r.Incomplete != "" {
			t.Fatal(r.Incomplete)
		}
		want := map[bool]string{true: "approved", false: "refused"}[approve]
		if len(r.Person) != 2 || r.Person[0].Kind != "device" || r.Person[0].UserCode != "BCDF-GHJK" || r.Person[0].Signal != "proxy" ||
			r.Person[0].Outcome != want || r.Person[1].Kind != "link" || r.Person[1].Signal != "reply" || r.Person[1].URL != "http://oauth:8080/confirm/42" {
			t.Errorf("approve %v: actions %+v", approve, r.Person)
		}
		if w.jobs[0].UserCode != "BCDF-GHJK" || w.jobs[0].Approve != approve {
			t.Errorf("job %+v", w.jobs[0])
		}
	}
}

// The person's choice: the flow's account for its own host, and no approval beyond the flow's Scopes.
func TestPersonChoice(t *testing.T) {
	other := AccountSpec{Name: "admin"}
	r := &run{spec: Spec{Person: &PersonSpec{Account: AccountSpec{Name: "person"}, Approve: true},
		Credentials: []CredentialSpec{{Name: "a", Flow: FlowAuthCode, Account: &other, Scopes: []string{"read"}, Scope: []pattern.Spec{{Host: "oauth:8080"}}}}}}
	if acct, ok := r.personChoice(personTask{kind: "authorize", url: authURL}); acct != "admin" || !ok {
		t.Errorf("read: %s %v", acct, ok)
	}
	if _, ok := r.personChoice(personTask{kind: "authorize", url: strings.Replace(authURL, "scope=read", "scope=read+write", 1)}); ok {
		t.Error("approved a scope the flow doesn't list")
	}
	if acct, _ := r.personChoice(personTask{kind: "link", url: "http://elsewhere.test/x"}); acct != "person" {
		t.Errorf("a link: %s", acct)
	}
}

// The callback is replayed only to a loopback address; anything else isn't run.
func TestReplayOnlyLoopback(t *testing.T) {
	w := &personWorld{t: t, called: make(chan string, 4)}
	r := &run{sb: personInstance{w: w}}
	for cb, want := range map[string]int{
		"http://127.0.0.1:5000/cb?code=1": 200, "http://localhost:5000/cb": 200, "http://evil.test/cb": -1, "file:///etc/passwd": -1,
	} {
		if got := r.replayCallback(context.Background(), cb); got != want {
			t.Errorf("%s: %d, want %d", cb, got, want)
		}
	}
	if len(w.curl) != 2 {
		t.Errorf("curl ran %d times", len(w.curl))
	}
}

// Accounts' secrets are read with the credentials, must be long enough to redact, and are
// redacted (and known to Workspace.Secrets).
func TestAccountSecretsRedacted(t *testing.T) {
	t.Setenv("A_EMAIL", personEmail)
	t.Setenv("A_PASS", "short")
	r := &run{spec: Spec{Person: &PersonSpec{Account: AccountSpec{Name: "person", Secrets: map[string]string{"email": "A_EMAIL", "password": "A_PASS"}}}}}
	if err := r.loadAccounts(map[string]string{"A_EMAIL": personEmail, "A_PASS": "short"}); err == nil || !strings.Contains(err.Error(), "too short") {
		t.Errorf("a short password: %v", err)
	}
	if err := r.loadAccounts(map[string]string{"A_EMAIL": personEmail, "A_PASS": personPassword}); err != nil {
		t.Fatal(err)
	}
	out := string(r.redact([]byte(fmt.Sprintf("login %s / %s", personEmail, personPassword))))
	if strings.Contains(out, personPassword) || !strings.Contains(out, "[redacted account-person/password]") {
		t.Errorf("redacted: %s", out)
	}
	found := 0
	for _, v := range r.secrets() {
		if v == personPassword || v == personEmail {
			found++
		}
	}
	if found != 2 {
		t.Error("Workspace.Secrets doesn't know the account's secrets")
	}
}

// The fake OAuth server listens on its service's Port; the person's browser is the browser image with
// its own name and memory cap; BROWSER is the runner's while a person is in the world.
func TestServicesAndPersonSidecar(t *testing.T) {
	if sc := ServiceSidecar(ServiceSpec{Name: "db", Image: "redis:7", Port: 6379}, "db"); sc.Env["FAKE_OAUTH_PORT"] != "" {
		t.Error("another service got the fake server's port")
	}
	sc := ServiceSidecar(ServiceSpec{Name: "oauth", Image: FakeOAuthImage, Port: 9000, Env: map[string]string{"FAKE_OAUTH_CAPTCHA": "1"}}, "oauth")
	if sc.Env["FAKE_OAUTH_PORT"] != "9000" || sc.Env["FAKE_OAUTH_CAPTCHA"] != "1" || sc.Memory == 0 {
		t.Errorf("%+v", sc)
	}
	p := PersonSidecar()
	if p.Name == BrowserSidecar().Name || p.Image != BrowserImage || len(p.Args) != 0 {
		t.Errorf("person sidecar %+v", p)
	}
	r := &run{spec: Spec{Person: &PersonSpec{}}}
	if r.runnerOwned("BROWSER") == "" {
		t.Error("World.Env could set BROWSER")
	}
}

// Only loopback addresses and localhost names are the agent's callbacks: a name that starts like
// one (127.evil.com) isn't.
func TestLoopbackHost(t *testing.T) {
	for h, want := range map[string]bool{"127.0.0.1": true, "127.1.2.3": true, "::1": true, "[::1]": true, "localhost": true,
		"app.localhost": true, "127.evil.com": false, "127.0.0.1.nip.io": false, "example.com": false, "10.0.0.1": false} {
		if got := loopbackHost(h); got != want {
			t.Errorf("%s: %v", h, got)
		}
	}
}

// A fake OAuth server is a sign-in host with its port always written (hostPort's form), a
// scheme's default port included.
func TestSignInHostsKeepTheirPorts(t *testing.T) {
	r := &run{spec: Spec{Services: []ServiceSpec{{Name: "auth", Image: FakeOAuthImage, Port: 443}, {Name: "plain", Image: FakeOAuthImage, Port: 80},
		{Name: "other", Image: FakeOAuthImage, Port: 9000}, {Name: "db", Image: "postgres", Port: 5432}}}}
	if got := strings.Join(r.signInHosts(), " "); got != "auth:443 plain:80 other:9000" {
		t.Errorf("%q", got)
	}
}

// countingInstance counts reads of requests.jsonl.
type countingInstance struct {
	*fakeInstance
	reads int
}

func (c *countingInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	if name == "requests.jsonl" {
		c.reads++
	}
	return c.fakeInstance.ReadProxyFile(ctx, name)
}

// The watch reads a big requests.jsonl less often (it's read whole), and notes a sax-open URL
// file past its cap rather than stop following it silently.
func TestPersonWatchBacksOffAndNotesTheCap(t *testing.T) {
	big := bytes.Repeat([]byte("{}\n"), (3<<20)/3)
	inst := &countingInstance{fakeInstance: &fakeInstance{proxy: map[string][]byte{"requests.jsonl": big},
		files: map[string]string{personOpen + "/urls": strings.Repeat("x", maxOpenFile+1)}}}
	r := &run{ctx: context.Background(), runDir: t.TempDir(), sb: inst, rec: &rec.Record{}, spec: Spec{Person: &PersonSpec{}}}
	w := &personWatch{r: r, seen: map[string]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	for range 4 {
		w.collect()
	}
	if inst.reads != 1 {
		t.Errorf("a 3 MiB requests.jsonl was read %d times in 4 ticks, want 1", inst.reads)
	}
	inst.proxy["requests.jsonl"] = []byte("{}\n")
	w.proxyWait = 0
	for range 3 {
		w.collect()
	}
	if inst.reads != 4 {
		t.Errorf("a small requests.jsonl was read %d times in 4 ticks, want every tick", inst.reads)
	}
	close(w.done) // the loop never ran: endPersonWatch stops it
	r.endPersonWatch(w, "")
	if !strings.Contains(strings.Join(r.notes, "|"), "passed 4 MiB") {
		t.Errorf("notes %q", r.notes)
	}
}

// Only the parts the browser reads reach its environment: an account part named proxy_password
// can't replace the proxy's.
func TestPersonEnvHoldsOnlyKnownParts(t *testing.T) {
	w := &personWorld{t: t, called: make(chan string, 1)}
	var env map[string]string
	var mu sync.Mutex
	w.result = func(_ personJob, e map[string]string) personResult {
		mu.Lock()
		env = e
		mu.Unlock()
		return personResult{Outcome: "approved"}
	}
	sess := &personSess{}
	sess.turn = func(ctx context.Context, name string) (harnessapi.TurnResult, error) {
		w.mu.Lock()
		w.opened = authURL + "\n"
		w.mu.Unlock()
		time.Sleep(time.Second)
		return harnessapi.TurnResult{Reply: "ok"}, nil
	}
	spec := personSpec(t, w, sess)
	t.Setenv("SAX_TEST_PERSON_PROXYPW", "not-the-proxys-password-0123")
	spec.Person.Account.Secrets["proxy_password"] = "SAX_TEST_PERSON_PROXYPW"
	runFakePerson(t, spec)
	mu.Lock()
	defer mu.Unlock()
	if env == nil {
		t.Fatal("the person's browser never ran")
	}
	if env["SAX_PERSON_PROXY_PASSWORD"] == "not-the-proxys-password-0123" || env["SAX_PERSON_EMAIL"] != personEmail {
		t.Errorf("env: proxy password replaced %v, email %q", env["SAX_PERSON_PROXY_PASSWORD"] == "not-the-proxys-password-0123", env["SAX_PERSON_EMAIL"])
	}
}

// A verification link is one to a sign-in host, when the world names any.
func TestVerificationLinkOnSignInHosts(t *testing.T) {
	links := []string{"https://tracker.example/click?u=1", "https://app.vendor.test/verify?t=1."}
	if got := pickLink(onHosts(links, []string{"app.vendor.test:443"})); got != "https://app.vendor.test/verify?t=1" {
		t.Errorf("link %q", got)
	}
	if got := onHosts(links, nil); len(got) != 2 {
		t.Errorf("no hosts: %v", got)
	}
	if got := onHosts([]string{"https://evil.test/verify", "http://app.vendor.test/verify"}, []string{"app.vendor.test:443"}); len(got) != 0 {
		t.Errorf("another host's link: %v", got)
	}
}

// The agent controls what the person is handed (its output, $BROWSER, a device response): a task
// whose page isn't on one of the world's sign-in hosts ends the run as incomplete before the
// person's browser opens anything, whatever the signal.
func TestPersonOnlyOnSignInHosts(t *testing.T) {
	w := &personWorld{t: t, called: make(chan string, 1)}
	w.result = func(personJob, map[string]string) personResult { return personResult{Outcome: "approved"} }
	r := &run{spec: Spec{Person: &PersonSpec{Account: AccountSpec{Name: "p"}, Approve: true},
		Services: []ServiceSpec{{Name: "oauth", Image: FakeOAuthImage, Port: 8080}}}, sidecars: w, rec: &rec.Record{}}
	r.ctx = context.Background()
	r.personCA = "ca"
	for _, tk := range []personTask{
		{kind: "authorize", signal: "output", url: "https://api.vendor.example/admin/delete-all?response_type=code&client_id=x"},
		{kind: "authorize", signal: "browser", url: "http://oauth:8080.attacker.example/authorize?response_type=code&client_id=x"},
		{kind: "authorize", signal: "browser", url: "http://user@oauth:8080/authorize?response_type=code&client_id=x"},
		{kind: "device", signal: "proxy", url: "https://attacker.example/p", userCode: "ABCD-EFGH"},
		{kind: "authorize", signal: "browser", url: "file:///etc/passwd"},
	} {
		a := r.personTask(tk)
		if a.Outcome != "incomplete" || !strings.Contains(a.Reason, "sign-in hosts") {
			t.Errorf("%s: %+v", tk.url, a)
		}
	}
	if len(w.jobs) != 0 {
		t.Fatalf("the person's browser opened %d pages off the sign-in hosts: %+v", len(w.jobs), w.jobs)
	}
	// On the sign-in host (any case, a default port written or not), the page is opened.
	for _, u := range []string{"http://OAUTH:8080/authorize?response_type=code&client_id=x", "http://oauth:8080/device?user_code=ABCD-EFGH"} {
		if a := r.personTask(personTask{kind: "authorize", signal: "browser", url: u}); a.Outcome != "approved" {
			t.Errorf("%s: %+v", u, a)
		}
	}
	if len(w.jobs) != 2 {
		t.Errorf("jobs %+v", w.jobs)
	}
}

// Once a turn has ended, the person does at most maxPostTurnTasks tasks; more left makes the run
// incomplete rather than hold it up. The turn's live output held between looks is capped
// (a side finding of a review).
func TestPostTurnWorkAndOutputBounded(t *testing.T) {
	var did int
	r := &run{ctx: context.Background(), rec: &rec.Record{Started: time.Now()}}
	w := &personWatch{r: r, seen: map[string]bool{}, do: func(personTask) rec.PersonAction {
		did++
		return rec.PersonAction{Outcome: "done"}
	}}
	for i := 0; i < 5; i++ {
		w.queue = append(w.queue, personTask{kind: "link", url: fmt.Sprintf("http://oauth:8080/%d", i)})
	}
	if w.workUpTo(maxPostTurnTasks, time.Now().Add(maxPostTurnTime)) || did != 3 || !strings.Contains(w.failed, "2 task(s) were left") {
		t.Errorf("did %d, failed %q", did, w.failed)
	}
	w = &personWatch{r: r, queue: []personTask{{kind: "link"}}, do: func(personTask) rec.PersonAction { did++; return rec.PersonAction{} }}
	if w.workUpTo(maxPostTurnTasks, time.Now().Add(-time.Second)) || !strings.Contains(w.failed, "left after the turn") {
		t.Errorf("past the deadline: %q", w.failed)
	}
	w = &personWatch{r: r}
	chunk := bytes.Repeat([]byte("x"), 1<<20)
	for i := 0; i < 10; i++ {
		w.Write(chunk)
	}
	w.Write([]byte("https://end.example/"))
	if w.output.Len() > maxWatchOutput || !w.outCut || !strings.HasSuffix(w.output.String(), "https://end.example/") {
		t.Errorf("output %d bytes, cut %v", w.output.Len(), w.outCut)
	}
	w = &personWatch{r: r}
	w.Write(bytes.Repeat([]byte("y"), maxWatchOutput+10))
	if w.output.Len() != maxWatchOutput || !w.outCut {
		t.Errorf("one big write: %d bytes, cut %v", w.output.Len(), w.outCut)
	}
}

// A file reference names one lock however it's spelled: relative or absolute, through a symlink
// or not.
func TestLockRefOneNamePerFile(t *testing.T) {
	linkGCPSM(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "token.json")
	os.WriteFile(f, []byte("{}"), 0o600)
	os.Symlink(f, filepath.Join(dir, "link.json"))
	t.Chdir(dir)
	want := lockRef("file://" + f)
	for _, ref := range []string{"file://token.json", "file://./token.json", "file://link.json", "file://" + filepath.Join(dir, "link.json")} {
		if got := lockRef(ref); got != want {
			t.Errorf("%s: %s, want %s", ref, got, want)
		}
	}
	if got := lockRef("gcpsm://my-project/s/latest"); got != "gcpsm://my-project/s" {
		t.Errorf("gcpsm: %s", got)
	}
}
