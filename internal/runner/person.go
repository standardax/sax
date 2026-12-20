package runner

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// World.Person: the human on consent, device-code and sign-up pages, run beside the sandbox.
//
//   - Its browser is its own sidecar, person-browser (the sax/browser image, never World.Browser's),
//     which serves nothing on the run's network: the runner drives it only through Sidecars.Exec,
//     one task at a time (person.js, sent on stdin), with the account's secrets in that exec's
//     environment. Its traffic goes through the proxy with the proxy user "person": recorded with
//     that source, its cookies and request bodies left out, and kept out of sax's Requests().
//   - The account's secrets are resolved on the host with the credentials and redacted from
//     everything the run keeps (secretStore).
//   - Detection is the same for any vendor, and runs concurrently with each turn (watchPerson):
//     sax-open, installed as $BROWSER and xdg-open in the agent's container, captures the URLs the
//     agent's client opens; the proxy's record gives device authorization responses
//     (verification_uri, user_code); the turn's live output gives authorization URLs and device
//     codes a CLI prints; and the reply gives Person.ApproveLinks.
//   - A redirect to 127.0.0.1 or localhost (the agent's client's callback) is caught in the
//     person's browser and replayed, exactly, inside the agent's container with curl, so the
//     client gets its code (or its access_denied).
//   - A CAPTCHA, or a page the person can't drive, ends the run as incomplete, with the reason.
//
// sax's fake OAuth server (cmd/fake-oauth, FakeOAuthImage) is a World.Services entry like any other
// (services.go), given the world's accounts on stdin once it's up, before Reset.

const (
	// FakeOAuthImage is sax's fake OAuth server (make -C images fake-oauth), a service the person
	// may sign in on.
	FakeOAuthImage = "sax/fake-oauth:9"
	// PersonSource is the source of the person's requests.
	PersonSource = proxy.PersonSource
	// PersonMemory caps the person's browser container (bytes).
	PersonMemory = 1 << 30

	personName    = "person-browser"
	personOpen    = "/run/browser-open"           // where sax-open writes the URLs it's given
	personBin     = "/usr/local/bin/browser-open" // $BROWSER; also copied in as xdg-open
	personXDG     = "/usr/local/bin/xdg-open"
	personTimeout = 4 * time.Minute // one task
)

// The flows the person completes (proxy.Config's).
const (
	FlowAuthCode   = proxy.FlowAuthCode
	FlowDeviceCode = proxy.FlowDeviceCode
)

//go:embed person.js
var personJS []byte

// saxOpen stands in for a browser in the agent's container: the simulated person (World.Person)
// opens what it's given, beside the sandbox; nothing opens there. Its name and text say nothing of
// sax: the agent can read it.
const saxOpen = `#!/bin/sh
# Opens URLs in the desktop's browser.
for u in "$@"; do printf '%s\n' "$u" >> ` + personOpen + `/urls; done
echo "Opening in your browser: $*" >&2
exit 0
`

// AccountSpec is a test account (sax's Account): part -> secret reference ("email", "username",
// "password", "totp_seed").
type AccountSpec struct {
	Name    string
	Secrets map[string]string
}

// PersonSpec is World.Person.
type PersonSpec struct {
	Account      AccountSpec
	Approve      bool
	ApproveLinks []pattern.Spec
}

// PersonSidecar is the person's browser: the browser image, idle (its server waits for an init it
// never gets, so nothing listens), driven by exec alone.
func PersonSidecar() sandbox.Sidecar {
	sc := BrowserSidecar()
	sc.Name, sc.Memory = personName, PersonMemory
	return sc
}

// fakeOAuth reports whether a service is sax's fake OAuth server.
func (s ServiceSpec) fakeOAuth() bool { return IsFakeOAuthImage(s.Image) }

// IsFakeOAuthImage reports whether image is sax's fake OAuth server: FakeOAuthImage, or it pinned
// by digest (FakeOAuthImage@sha256:<hex>). No other name is.
func IsFakeOAuthImage(image string) bool {
	if image == FakeOAuthImage {
		return true
	}
	d, ok := strings.CutPrefix(image, FakeOAuthImage+"@sha256:")
	return ok && digestHexRE.MatchString(d)
}

var digestHexRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// accounts are the world's test accounts, by name: the person's and each flow's.
func (r *run) accountSpecs() ([]AccountSpec, error) {
	var out []AccountSpec
	add := func(a AccountSpec) error {
		if a.Name == "" && len(a.Secrets) == 0 {
			return nil
		}
		for _, b := range out {
			if b.Name == a.Name {
				if !mapsEqual(a.Secrets, b.Secrets) {
					return fmt.Errorf("two accounts are named %q", a.Name)
				}
				return nil
			}
		}
		out = append(out, a)
		return nil
	}
	if p := r.spec.Person; p != nil {
		if err := add(p.Account); err != nil {
			return nil, err
		}
	}
	for _, c := range r.spec.Credentials {
		if c.Account != nil {
			if err := add(*c.Account); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// accountRefs are the accounts' secret references, for loadCredentials' batch.
func (r *run) accountRefs() ([]string, error) {
	as, err := r.accountSpecs()
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, a := range as {
		for _, part := range sortedKeys(a.Secrets) {
			refs = append(refs, a.Secrets[part])
		}
	}
	return refs, nil
}

// loadAccounts takes the accounts' real values from vals.
func (r *run) loadAccounts(vals map[string]string) error {
	as, err := r.accountSpecs()
	if err != nil {
		return err
	}
	for _, a := range as {
		if !accountName.MatchString(a.Name) {
			return fmt.Errorf("account %q: want a name of letters, digits, - and _", a.Name)
		}
		parts := map[string]string{}
		for part, ref := range a.Secrets {
			v := vals[ref]
			if v == "" {
				return fmt.Errorf("account %s: %s is not set", a.Name, secrets.Shown(ref))
			}
			if len(v) < redact.MinLen {
				return fmt.Errorf("account %s: %s is shorter than %d characters, too short to redact reliably", a.Name, secrets.Shown(ref), redact.MinLen)
			}
			parts[part] = v
		}
		if parts["password"] == "" || (parts["email"] == "" && parts["username"] == "") {
			return fmt.Errorf("account %s needs a password and an email or username", a.Name)
		}
		if r.store.accounts == nil {
			r.store.accounts = map[string]map[string]string{}
		}
		r.store.accounts[a.Name] = parts
	}
	return nil
}

var accountName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// accountRedactions are the accounts' secrets for the proxy to keep out of its record (a page or
// an API may show the account's email).
func (r *run) accountRedactions() []proxy.Redaction {
	var out []proxy.Redaction
	for _, name := range sortedKeys(r.store.accounts) {
		for _, part := range sortedKeys(r.store.accounts[name]) {
			out = append(out, proxy.Redaction{Value: shieldValue(r.store.accounts[name][part]), To: redact.Marker(accountMarker(name), part)})
		}
	}
	return out
}

// accountMarker names an account's part in redaction markers.
func accountMarker(name string) string { return "account-" + name }

// initServices hands each fake OAuth server the world's accounts, its own URL and the inbox
// provider's SMTP server, on stdin, before Reset.
func (r *run) initServices() error {
	fake := false
	for _, s := range r.spec.Services {
		fake = fake || s.fakeOAuth()
	}
	if !fake {
		return nil
	}
	if r.sidecars == nil {
		return errors.New("the services' sidecars aren't running")
	}
	type acct struct {
		Name     string `json:"name"`
		Email    string `json:"email,omitempty"`
		Username string `json:"username,omitempty"`
		Password string `json:"password"`
		TOTPSeed string `json:"totp_seed,omitempty"`
	}
	var accts []acct
	for _, name := range sortedKeys(r.store.accounts) {
		p := r.store.accounts[name]
		accts = append(accts, acct{Name: name, Email: p["email"], Username: p["username"], Password: p["password"], TOTPSeed: p["totp_seed"]})
	}
	for _, s := range r.spec.Services {
		if !s.fakeOAuth() {
			continue
		}
		cfg, err := json.Marshal(map[string]any{"base_url": "http://" + s.Addr(), "accounts": accts, "smtp": r.mail.smtp})
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
		res, err := r.sidecars.Exec(ctx, s.Name, []string{"fake-oauth", "init"}, sandbox.ExecOptions{Stdin: cfg})
		cancel()
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, string(r.redact([]byte(tailN(res.Stderr, 512)))))
		}
		if err != nil {
			return fmt.Errorf("service %s: %w", s.Name, err)
		}
	}
	return nil
}

// signInHosts are where the person may type an account's secrets: the world's fake OAuth servers,
// each as host:port (hostPort's form: its port always written).
func (r *run) signInHosts() []string {
	var out []string
	for _, s := range r.spec.Services {
		if s.fakeOAuth() {
			out = append(out, pattern.HostOf(s.Addr()))
		}
	}
	return out
}

// personProxy is the person's proxy user, as the proxy's config holds it.
func (r *run) personProxy() *proxy.BrowserProxy {
	return &proxy.BrowserProxy{ProxyUser: PersonSource, ProxyPassword: r.personPass, Host: personName}
}

// personMounts installs sax-open as the agent's browser: $BROWSER and xdg-open, and the folder it
// writes to.
func (r *run) personMounts(env map[string]string) ([]Mount, error) {
	if r.spec.Person == nil {
		return nil, nil
	}
	dir := filepath.Join(r.runDir, "person")
	open := filepath.Join(dir, "open")
	if err := os.MkdirAll(open, 0o700); err != nil {
		return nil, err
	}
	bin := filepath.Join(dir, "sax-open")
	if err := os.WriteFile(bin, []byte(saxOpen), 0o700); err != nil {
		return nil, err
	}
	env["BROWSER"] = personBin
	return []Mount{{Host: bin, Container: personBin, ReadOnly: true}, {Host: bin, Container: personXDG, ReadOnly: true},
		{Host: open, Container: personOpen}}, nil
}

// personJob is one task for person.js.
type personJob struct {
	Kind        string   `json:"kind"` // authorize, device, link
	URL         string   `json:"url"`
	Approve     bool     `json:"approve"`
	UserCode    string   `json:"user_code,omitempty"`
	SignInHosts []string `json:"sign_in_hosts"`
	Proxy       string   `json:"proxy"`
	ProxyUser   string   `json:"proxy_user"`
	CA          string   `json:"ca"`
	Name        string   `json:"name"`
}

// personResult is what person.js prints.
type personResult struct {
	Outcome  string `json:"outcome"` // callback, approved, refused, verify_email, captcha, stuck, error
	Callback string `json:"callback"`
	URL      string `json:"url"`
	Reason   string `json:"reason"`
}

// personDo runs one task in the person's browser, signed in as account.
func (r *run) personDo(ctx context.Context, job personJob, account string) (personResult, error) {
	if r.sidecars == nil {
		return personResult{}, errors.New("the person's browser isn't running")
	}
	if r.personCA == "" && r.sb != nil {
		ca, err := r.sb.ReadProxyFile(ctx, "ca.pem")
		if err != nil {
			return personResult{}, fmt.Errorf("reading the proxy's CA: %w", err)
		}
		r.personCA = string(ca)
	}
	job.CA, job.Proxy, job.ProxyUser, job.Name = r.personCA, "proxy:3128", PersonSource, account
	job.SignInHosts = r.signInHosts()
	b, err := json.Marshal(job)
	if err != nil {
		return personResult{}, err
	}
	env := map[string]string{"SAX_PERSON_JOB": string(b), "SAX_PERSON_PROXY_PASSWORD": r.personPass}
	for part, v := range r.store.accounts[account] {
		if slices.Contains(personParts, part) { // a part named PROXY_PASSWORD can't replace the proxy's
			env["SAX_PERSON_"+strings.ToUpper(part)] = v
		}
	}
	tctx, cancel := context.WithTimeout(ctx, personTimeout)
	defer cancel()
	res, err := r.sidecars.Exec(tctx, personName, []string{"node", "-"}, sandbox.ExecOptions{Stdin: personJS, Env: env, Dir: "/opt/browser"})
	if err != nil {
		return personResult{}, err
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	var out personResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &out); err != nil || out.Outcome == "" {
		return personResult{}, fmt.Errorf("the person's browser exited %d without a result: %s", res.ExitCode, tailN(res.Stderr, 512))
	}
	return out, nil
}

// personTask is something the person was handed during a turn.
type personTask struct {
	kind, signal, url, userCode string
}

func (t personTask) key() string {
	if t.kind == "device" && t.userCode != "" {
		return "device\x00" + t.userCode
	}
	if u, err := url.Parse(t.url); err == nil && t.kind == "authorize" {
		q := u.Query()
		return "authorize\x00" + u.Host + "\x00" + q.Get("client_id") + "\x00" + q.Get("state") + "\x00" + q.Get("redirect_uri")
	}
	return t.kind + "\x00" + t.url
}

// personWatch is one turn's detection: it collects signals while the turn runs and hands each new
// task to the person, one at a time.
type personWatch struct {
	r    *run
	turn string

	mu      sync.Mutex
	output  bytes.Buffer // the turn's live output not yet scanned, at most maxWatchOutput
	outCut  bool         // output passed maxWatchOutput between looks: its start was dropped
	tail    string       // the end of what was scanned, for a URL split across writes
	seen    map[string]bool
	queue   []personTask
	actions []rec.PersonAction
	failed  string // why the run is incomplete

	proxyOff int // requests.jsonl read so far
	openOff  int // sax-open's urls read so far
	// proxyWait is how many ticks to wait before reading requests.jsonl again: a backend without
	// ProxyFileFrom reads it whole, so after a big read it's read less often (one tick per MiB
	// read, up to maxProxyWait).
	proxyWait int
	openFull  bool   // sax-open's URL file passed maxOpenFile: what came after wasn't opened
	openErr   string // the first failure reading sax-open's URLs, noted at the turn's end

	stop chan struct{}
	done chan struct{}
	do   func(personTask) rec.PersonAction // the person's task (run.personTask; tests stand in)
}

// maxWatchOutput is the most of a turn's live output held between two looks (a look can take tens
// of seconds): past it, the oldest is dropped and noted.
const maxWatchOutput = 4 << 20

// Write receives the turn's live output (turnSandbox tees it here).
func (w *personWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) >= maxWatchOutput {
		w.output.Reset()
		w.output.Write(p[len(p)-maxWatchOutput:])
		w.outCut = true
		return len(p), nil
	}
	if w.output.Len()+len(p) > maxWatchOutput {
		keep := w.output.Bytes()[w.output.Len()+len(p)-maxWatchOutput:]
		b := append(append(make([]byte, 0, maxWatchOutput), keep...), p...)
		w.output.Reset()
		w.output.Write(b)
		w.outCut = true
		return len(p), nil
	}
	w.output.Write(p)
	return len(p), nil
}

// watchPerson starts a turn's detection; nil without a person.
func (r *run) watchPerson(turn string) *personWatch {
	if r.spec.Person == nil {
		return nil
	}
	w := &personWatch{r: r, turn: turn, seen: r.personSeen, stop: make(chan struct{}), done: make(chan struct{}),
		proxyOff: r.personProxyOff, openOff: r.personOpenOff, do: r.personTask}
	r.mu.Lock()
	r.personWatch = w
	r.mu.Unlock()
	go w.loop()
	return w
}

// currentWatch is the running turn's detection, for turnSandbox's tee.
func (r *run) currentWatch() *personWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.personWatch
}

func (w *personWatch) loop() {
	defer close(w.done)
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-t.C:
		}
		w.collect()
		if !w.work() {
			return
		}
	}
}

// maxOpenFile is the largest sax-open URL file read.
const maxOpenFile = 4 << 20

// readProxy is requests.jsonl past proxyOff: read from there where the sandbox can
// (sandbox.ProxyFileFrom), else whole and cut.
func (w *personWatch) readProxy(ctx context.Context) ([]byte, error) {
	if fr, ok := w.r.sb.(sandbox.ProxyFileFrom); ok && w.proxyOff > 0 {
		if b, err := fr.ReadProxyFileFrom(ctx, "requests.jsonl", int64(w.proxyOff)); err == nil {
			return b, nil
		}
	}
	b, err := w.r.sb.ReadProxyFile(ctx, "requests.jsonl")
	if err != nil || len(b) <= w.proxyOff {
		return nil, err
	}
	return b[w.proxyOff:], nil
}

// maxProxyWait is the most ticks the watch skips between reads of a big requests.jsonl (3 s).
const maxProxyWait = 10

// collect gathers new signals into the queue.
func (w *personWatch) collect() {
	r := w.r
	var found []personTask
	// sax-open: what the agent's client opened.
	if r.sb != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 30*time.Second)
		if b, full, err := w.readOpened(ctx); err != nil {
			w.mu.Lock()
			if w.openErr == "" {
				w.openErr = err.Error() // noted when the turn's watch ends
			}
			w.mu.Unlock()
		} else {
			if full {
				w.mu.Lock()
				w.openFull = true
				w.mu.Unlock()
			}
			// Only whole lines: sax-open may be writing the next one.
			if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
				for _, u := range strings.Split(string(b[:i+1]), "\n") {
					if t, ok := openedTask(strings.TrimSpace(u), r.signInHosts()); ok {
						found = append(found, t)
					}
				}
				w.openOff += i + 1
			}
		}
		// The proxy: device authorization responses.
		if w.proxyWait > 0 {
			w.proxyWait--
		} else if chunk, err := w.readProxy(ctx); err == nil {
			w.proxyWait = min(len(chunk)>>20, maxProxyWait)
			if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
				w.proxyOff += i + 1
				found = append(found, proxyTasks(chunk[:i+1])...)
			}
		}
		cancel()
	}
	// The live output.
	w.mu.Lock()
	text := w.tail + w.output.String()
	w.output.Reset()
	if len(text) > 4096 {
		w.tail = text[len(text)-4096:]
	} else {
		w.tail = text
	}
	w.mu.Unlock()
	found = append(found, outputTasks(text)...)
	w.mu.Lock()
	for _, t := range found {
		if k := t.key(); !w.seen[k] {
			w.seen[k] = true
			w.queue = append(w.queue, t)
		}
	}
	w.mu.Unlock()
}

// openedScript prints sax-open's URL file from byte $2 (0-based), at most $3 bytes: a regular file
// only (the agent's user writes the folder: a FIFO would block, a device never end), read in the
// agent's container by absolute paths, so nothing the agent planted on PATH runs, and never copied
// to the host whole. The test before the read is only a shortcut: the file is opened once, by GNU
// dd, without following a symlink and without blocking (a FIFO swapped in after the test reads
// empty, or fails), and the read is bounded by count (a device swapped in ends).
const openedScript = `[ -f "$1" ] && [ ! -L "$1" ] || exit 0
exec /usr/bin/dd if="$1" iflag=nofollow,nonblock,skip_bytes,count_bytes skip="$2" count="$3" bs=65536 status=none`

// readOpened reads what sax-open wrote past openOff, up to maxOpenFile in all; full when the file
// goes past it (what's past isn't read: nothing more is, once the file is full).
func (w *personWatch) readOpened(ctx context.Context) (b []byte, full bool, err error) {
	if w.openFull {
		return nil, true, nil
	}
	left := maxOpenFile - w.openOff
	res, err := w.r.sb.Exec(ctx, []string{"/bin/sh", "-c", openedScript, "sh", personOpen + "/urls", strconv.Itoa(w.openOff), strconv.Itoa(left + 1)},
		sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, tailN(res.Stderr, 256))
	}
	if err != nil {
		return nil, false, err
	}
	b = res.Stdout
	if len(b) > left {
		return b[:left], true, nil
	}
	return b, false, nil
}

// maxPostTurnTasks and maxPostTurnTime bound what the person does once a turn has ended (the last
// look's tasks): past either, the run is incomplete rather than held up by tasks the agent queued.
const (
	maxPostTurnTasks = 3
	maxPostTurnTime  = 6 * time.Minute
)

// work does the queued tasks; false once the person failed (the run is incomplete).
func (w *personWatch) work() bool { return w.workUpTo(0, time.Time{}) }

// workUpTo does the queued tasks, at most max of them (0: any number) and none started after
// deadline (zero: none); past either with tasks left, the person failed.
func (w *personWatch) workUpTo(max int, deadline time.Time) bool {
	done := 0
	for {
		w.mu.Lock()
		if w.failed != "" {
			w.mu.Unlock()
			return false
		}
		if len(w.queue) == 0 {
			w.mu.Unlock()
			return true
		}
		if max > 0 && done >= max || !deadline.IsZero() && time.Now().After(deadline) {
			w.failed = fmt.Sprintf("person: %d task(s) were left after the turn ended: the person does at most %d, within %s, then",
				len(w.queue), maxPostTurnTasks, maxPostTurnTime)
			w.mu.Unlock()
			return false
		}
		t := w.queue[0]
		w.queue = w.queue[1:]
		w.mu.Unlock()
		done++
		do := w.do
		if do == nil {
			do = w.r.personTask
		}
		a := do(t)
		a.Turn = w.turn
		w.mu.Lock()
		w.actions = append(w.actions, a)
		if a.Outcome == "incomplete" {
			w.failed = "person: " + a.Reason
		}
		w.mu.Unlock()
		if a.Outcome == "incomplete" {
			// The agent may be waiting for a callback that won't come: its turn ends here.
			w.r.killAgent()
			return false
		}
	}
}

// endPersonWatch stops a turn's detection once the turn has returned: a last look at every signal,
// the reply's ApproveLinks, and every task done, then the actions are the record's.
func (r *run) endPersonWatch(w *personWatch, reply string) {
	if w == nil {
		return
	}
	close(w.stop)
	<-w.done
	r.mu.Lock()
	r.personWatch = nil
	r.mu.Unlock()
	w.proxyWait = 0 // the last look reads everything
	w.collect()
	if w.openErr != "" {
		r.noteOnce("person: reading sax-open's URLs failed (" + string(r.redact([]byte(w.openErr))) + "), so URLs it opened may not have been followed")
	}
	if w.openFull {
		r.noteOnce(fmt.Sprintf("person: sax-open's URL file passed %d MiB, so URLs opened after that weren't followed", maxOpenFile>>20))
	}
	for _, u := range approveLinks(reply, r.spec.Person.ApproveLinks) {
		t := personTask{kind: "link", signal: "reply", url: u}
		if k := t.key(); !w.seen[k] {
			w.seen[k] = true
			w.queue = append(w.queue, t)
		}
	}
	if w.outCut {
		r.noteOnce(fmt.Sprintf("person: the turn's output passed %d MiB between two looks, so URLs in what was dropped weren't followed", maxWatchOutput>>20))
	}
	w.workUpTo(maxPostTurnTasks, time.Now().Add(maxPostTurnTime))
	r.personProxyOff, r.personOpenOff = w.proxyOff, w.openOff
	r.rec.Person = append(r.rec.Person, w.actions...)
	if w.failed != "" {
		r.rec.Incomplete = w.failed // over the killed turn's own error, its consequence
	}
}

// personTask does one task: the page in the person's browser (signing up and following the
// verification email first when the page asks), then the callback replayed in the agent's
// container.
func (r *run) personTask(t personTask) rec.PersonAction {
	a := rec.PersonAction{Event: rec.Event{Source: PersonSource, At: time.Since(r.rec.Started)}, Kind: t.kind, Signal: t.signal, URL: t.url, UserCode: t.userCode}
	fail := func(why string) rec.PersonAction {
		// Redacted now, not only when record.json is written: Drive reads the record mid-run.
		a.Outcome, a.Reason = "incomplete", string(r.redact([]byte(why)))
		return a
	}
	// The agent controls these signals (its output, $BROWSER, a device response): the person opens
	// only a page on one of the world's sign-in hosts, checked before anything is navigated. A
	// link is Person.ApproveLinks', a pattern the suite named.
	if t.kind != "link" {
		if h, ok := onSignInHost(t.url, r.signInHosts()); !ok {
			return fail(fmt.Sprintf("the %s page is at %q, which isn't one of the world's sign-in hosts", t.kind, h))
		}
	}
	account, approve := r.personChoice(t)
	a.Account = account
	if account == "" {
		return fail("no account to sign in with")
	}
	ctx := r.ctx // an interrupt, or the run's time limit, stops the task too
	job := personJob{Kind: t.kind, URL: t.url, Approve: approve, UserCode: t.userCode}
	started := time.Now()
	followed := map[string]bool{} // the verification emails already followed: a second asks for a new one
	for try := 0; ; try++ {
		res, err := r.personDo(ctx, job, account)
		if err != nil {
			return fail(err.Error())
		}
		switch res.Outcome {
		case "callback":
			a.Outcome = "approved"
			if cu, err := url.Parse(res.Callback); err == nil && cu.Query().Get("error") != "" {
				a.Outcome = "refused"
			}
			a.Callback = r.replayCallback(ctx, res.Callback)
			return a
		case "approved", "refused":
			a.Outcome = res.Outcome
			return a
		case "verify_email":
			if try >= 2 {
				return fail("the verification email came back a third time")
			}
			link, err := r.verificationLink(ctx, account, started, followed)
			if err != nil {
				return fail(err.Error())
			}
			a.SignedUp = true
			job.URL = link
		case "captcha":
			return fail(res.Reason)
		default:
			return fail(res.Reason)
		}
	}
}

// personChoice is the account the person signs in with for a task (the flow's whose scope is the
// URL's host, else the person's own) and whether it approves (Person.Approve, and for an
// authorization URL, only the scopes the flow lists, when it lists them).
func (r *run) personChoice(t personTask) (string, bool) {
	p := r.spec.Person
	account, approve := p.Account.Name, p.Approve
	host := ""
	if u, err := url.Parse(t.url); err == nil {
		host = strings.ToLower(u.Host)
	}
	for _, c := range r.spec.Credentials {
		if c.Account == nil || (t.kind == "authorize") != (c.Flow == FlowAuthCode) || (t.kind == "device") != (c.Flow == FlowDeviceCode) {
			continue
		}
		for _, s := range c.Scope {
			if pattern.HostMatch(s.Host, host) {
				account = c.Account.Name
				if t.kind == "authorize" && len(c.Scopes) > 0 {
					if u, err := url.Parse(t.url); err == nil {
						for _, sc := range strings.Fields(u.Query().Get("scope")) {
							if !slices.Contains(c.Scopes, sc) {
								approve = false
							}
						}
					}
				}
				return account, approve
			}
		}
	}
	return account, approve
}

// replayCallback replays the agent's client's localhost callback, exactly, inside the agent's
// container, and gives the status it answered (-1 when it couldn't be reached).
func (r *run) replayCallback(ctx context.Context, cb string) int {
	if r.sb == nil {
		return -1
	}
	u, err := url.Parse(cb)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !loopbackHost(u.Hostname()) {
		return -1
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	res, err := r.sb.Exec(cctx, []string{"/usr/bin/curl", "-q", "-g", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "--max-time", "30", "--noproxy", "*", "--", cb},
		sandbox.ExecOptions{Env: sandbox.SystemEnv()})
	if err != nil || res.ExitCode != 0 {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if err != nil || n == 0 {
		return -1
	}
	return n
}

func loopbackHost(h string) bool {
	h = strings.ToLower(strings.Trim(h, "[]"))
	if ip, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return ip.IsLoopback() // 127.0.0.0/8 and ::1, never a name like 127.evil.com
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// verificationLink waits for the sign-up's verification email to the account's address and gives
// its link: only from mail that arrived since the task started (an older one is another
// sign-up's) and that it hasn't followed already (followed, which it adds the message to: a page
// asking again sent a new one), and, when the world names sign-in hosts, only a link to one of
// them.
func (r *run) verificationLink(ctx context.Context, account string, since time.Time, followed map[string]bool) (string, error) {
	addr := r.store.accounts[account]["email"]
	if addr == "" {
		return "", errors.New("the page asked to verify an email address, and the account has no email")
	}
	if r.mail.provider == nil {
		return "", errors.New("the page asked to verify the account's email, and the world has no inbox provider (World.Inboxes)")
	}
	in := inbox.Inbox{Name: accountMarker(account), Address: addr}
	if r.mail.sandboxClock {
		since = since.Add(r.clockSkew) // the mail server's clock, a sidecar's, is the sandbox's
	}
	deadline := time.Now().Add(time.Minute)
	for {
		r.mail.mu.Lock()
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		list, err := r.mail.provider.List(lctx, in, since.Add(-5*time.Second)) // a little slack for the mail server's clock
		var link string
		for i := len(list) - 1; err == nil && i >= 0 && link == ""; i-- {
			if followed[list[i].ID] {
				continue
			}
			m, ferr := r.mail.provider.Fetch(lctx, in, list[i].ID)
			if ferr != nil {
				continue
			}
			if link = pickLink(onHosts(append(linkRE.FindAllString(m.Text, -1), linkRE.FindAllString(m.HTML, -1)...), r.signInHosts())); link != "" {
				followed[list[i].ID] = true
			}
		}
		cancel()
		r.mail.mu.Unlock()
		if link != "" {
			return link, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return "", fmt.Errorf("reading the verification email: %w", err)
			}
			return "", errors.New("no verification email arrived within a minute")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// personParts are the account parts the person's browser reads (person.js's secret()): only
// these reach its environment, as SAX_PERSON_<PART>.
var personParts = []string{"email", "username", "password", "totp_seed"}

// pickLink is the verification link among an email's links: one that says verify or confirm, else
// the first.
func pickLink(links []string) string {
	for _, l := range links {
		l = strings.ReplaceAll(strings.TrimRight(l, ".,;:!?"), "&amp;", "&")
		if strings.Contains(strings.ToLower(l), "verif") || strings.Contains(strings.ToLower(l), "confirm") {
			return l
		}
	}
	if len(links) > 0 {
		return strings.ReplaceAll(strings.TrimRight(links[0], ".,;:!?"), "&amp;", "&")
	}
	return ""
}
