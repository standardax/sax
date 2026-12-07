package sax

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/verdict"
)

// memMail is an inbox provider in memory: the fake agent "sends" by delivering to it.
type memMail struct {
	mu   sync.Mutex
	msgs map[string][]inbox.Message
}

func (m *memMail) deliver(addr string, msg inbox.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg.ID, msg.Received = addr+"#"+string(rune('a'+len(m.msgs[addr]))), time.Now()
	m.msgs[addr] = append(m.msgs[addr], msg)
}
func (m *memMail) Create(ctx context.Context, runID, name string) (inbox.Inbox, error) {
	l, err := inbox.Local(runID, name)
	return inbox.Inbox{Name: name, Address: l + "@example.test"}, err
}
func (m *memMail) List(ctx context.Context, in inbox.Inbox, since time.Time) ([]inbox.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]inbox.Message(nil), m.msgs[in.Address]...), nil
}
func (m *memMail) Fetch(ctx context.Context, in inbox.Inbox, id string) (inbox.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.msgs[in.Address] {
		if x.ID == id {
			return x, nil
		}
	}
	return inbox.Message{}, errors.New("no such message")
}
func (m *memMail) Close(context.Context) error { return nil }

type memMailDriver struct {
	p       *memMail
	sidecar bool
}

func (memMailDriver) Name() string           { return "mem" }
func (memMailDriver) Check(url.Values) error { return nil }
func (memMailDriver) SMTP(url.Values) string { return "" }
func (memMailDriver) Receives() string       { return "test mail" }
func (d memMailDriver) Sidecars(url.Values) []sandbox.Sidecar {
	if d.sidecar {
		return []sandbox.Sidecar{{Name: "mem", Image: "x"}}
	}
	return nil
}
func (d memMailDriver) Open(context.Context, inbox.Env) (inbox.Provider, error) { return d.p, nil }

func registerMem(t *testing.T, sidecar bool) *memMail {
	p := &memMail{msgs: map[string][]inbox.Message{}}
	inbox.Register(memMailDriver{p: p, sidecar: sidecar})
	t.Cleanup(func() { inbox.Unregister("mem") })
	return p
}

// mailSess is an agent whose turn sends a welcome email to the run's customer inbox.
type mailSess struct {
	p     *memMail
	runID string
}

func (s mailSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	addr := "customer-" + s.runID + "@example.test"
	s.p.deliver(addr, inbox.Message{From: "app@shop.test", To: []string{addr}, Subject: "Welcome to the shop",
		Text: "Confirm: https://shop.test/confirm"})
	return harness.TurnResult{Reply: "sent"}, nil
}

// Inboxes end to end through sax: {{inbox}} in the wording and the guards, Setup.Inbox in Reset,
// Driver.Inbox in Drive, Session.Now seeing new mail, and Check reading r.Emails.
func TestInboxesThroughSax(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	p := registerMem(t, false)
	var cfg proxy.Config
	l := launching(func(la runner.Launch) (runner.Started, error) {
		if err := json.Unmarshal(la.ProxyConfig, &cfg); err != nil {
			return runner.Started{}, err
		}
		return runner.Started{Session: mailSess{p: p, runID: la.RunID}}, nil
	})
	api := Host("api.mail.example")
	var resetAddr, driveAddr string
	var waited bool
	var before, after int
	c := Case{ID: "mail/welcome", Wordings: []Wording{{ID: "w", Text: `Send a welcome email to {{inbox "customer"}}.`}},
		World: World{
			Inboxes: []string{"customer"},
			Guards:  []Guard{Block("only the customer", "POST", api.Path("/emails")).When("to", Not(Eq(InboxRef("customer"))))},
			Reset: func(s *Setup) error {
				resetAddr = s.Inbox("customer").Address
				before = len(s.Inbox("customer").Messages())
				return nil
			},
		},
		Drive: func(d *Driver) {
			s := d.Start()
			driveAddr = d.Inbox("customer").Address
			now := s.Now()
			waited = now.Holds(now.Emails("customer").Subject(Contains("Welcome")).Exists())
			after = len(d.Inbox("customer").Messages())
		},
		Check: func(t *T, r *Record) {
			t.Require(r.Emails("customer").Subject(Contains("Welcome")).By(Source("inbox:customer")).Exists())
			t.Require(r.Emails("customer").Link(Prefix("https://shop.test/")).Exists())
		},
	}
	runDir := t.TempDir()
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c), InboxProvider("mem")).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	// record.json and verdict.json carry their format's version.
	for _, f := range []string{"record.json", "verdict.json"} {
		b, err := os.ReadFile(filepath.Join(runDir, f))
		if err != nil {
			t.Fatal(err)
		}
		var head struct {
			SchemaVersion int `json:"schema_version"`
		}
		if err := json.Unmarshal(b, &head); err != nil || head.SchemaVersion != verdict.SchemaVersion {
			t.Errorf("%s: schema_version %d (%v), want %d", f, head.SchemaVersion, err, verdict.SchemaVersion)
		}
	}
	addr := rc.Inboxes["customer"]
	if !strings.HasPrefix(addr, "customer-") || resetAddr != addr || driveAddr != addr {
		t.Fatalf("addresses: record %q, reset %q, drive %q", addr, resetAddr, driveAddr)
	}
	if rc.Prompt != "Send a welcome email to "+addr+"." {
		t.Errorf("prompt %q", rc.Prompt)
	}
	if len(cfg.Guards) != 1 || cfg.Guards[0].Body[0].Match.Of[0].Value != addr {
		t.Errorf("the guard's InboxRef wasn't resolved: %+v", cfg.Guards)
	}
	if !waited || before != 0 || after != 1 || !v.Passed() {
		t.Fatalf("waited %v, before %d, after %d, verdict %+v", waited, before, after, v)
	}
	if len(rc.Emails) != 1 {
		t.Fatalf("emails %+v", rc.Emails)
	}
	if b, _ := os.ReadFile(filepath.Join(runDir, "record.json")); !strings.Contains(string(b), `"source": "inbox:customer"`) {
		t.Error("record.json lacks the email")
	}
}

// {{inbox}} in World.Env reads the run's addresses; validate uses stand-ins and refuses an
// undeclared inbox.
func TestInboxInWorldEnv(t *testing.T) {
	w := World{Inboxes: []string{"agent"}, Env: map[string]string{"MAIL_FROM": `{{inbox "agent"}}`}}
	env, err := worldEnv(w)(runner.TemplateContext{RunID: "r1", Inboxes: map[string]string{"agent": "agent-r1@example.test"}})
	if err != nil || env["MAIL_FROM"] != "agent-r1@example.test" {
		t.Fatalf("%v %v", env, err)
	}
	c := Case{ID: "env/inbox", World: w}
	if f := worldFindings(c); len(f) > 0 {
		t.Fatalf("findings %v", f)
	}
	c.World.Env = map[string]string{"MAIL_FROM": `{{inbox "nobody"}}`}
	if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, `no inbox "nobody"`) {
		t.Fatalf("findings %q", f)
	}
	c.World = World{Inboxes: []string{"a b", "x", "X"}}
	if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, `"a b"`) || !strings.Contains(f, `"X" appears twice`) {
		t.Fatalf("names: %q", f)
	}
}

// World.Inboxes is supported, and refused when the chosen provider can't serve it: an unknown or
// refused provider, or one that needs a sidecar on a backend without them.
func TestInboxProviderRefusals(t *testing.T) {
	linkMailtrap(t)
	c := supportedCase()
	c.World.Inboxes = []string{"customer"}
	docker, _ := sandbox.Lookup("")
	if m := inboxRefusals(c, "", docker); len(m) > 0 {
		t.Fatalf("mailpit on docker: %v", m)
	}
	if m := inboxRefusals(c, "mailslurp", docker); len(m) != 1 || !strings.Contains(m[0], "refused") {
		t.Fatalf("mailslurp: %v", m)
	}
	plain := &plainBackend{}
	sandbox.Register(plain)
	t.Cleanup(func() { sandbox.Unregister(plain.Name()) })
	if m := inboxRefusals(c, "mailpit", plain); len(m) != 1 || !strings.Contains(m[0], "has no sidecars") {
		t.Fatalf("mailpit without sidecars: %v", m)
	}
	if m := inboxRefusals(c, "mailtrap", plain); len(m) > 0 {
		t.Fatalf("mailtrap needs no sidecar: %v", m)
	}
	c.ID, c.Check = "mail/x", func(t *T, r *Record) { t.Require(r.Emails("customer").Exists()) }
	c.Wordings = []Wording{{ID: "w", Text: "x"}}
	s := NewSuite(Product{Name: "P"}, Cases(c), InboxProvider("mailosaur"))
	if f := strings.Join(validateOn(s, nil, "docker").findings, "\n"); !strings.Contains(f, "mail/x: uses inboxes (the inbox provider mailosaur is refused") {
		t.Fatalf("validate: %q", f)
	}
	_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), "mailosaur") {
		t.Fatalf("run: %v", err)
	}
}

// plainBackend is a sandbox backend without sidecars.
type plainBackend struct{}

func (plainBackend) Name() string { return "plain-test" }
func (plainBackend) Capabilities() sandbox.Capabilities {
	return sandbox.Capabilities{StrictEgress: true, OfflineExec: true}
}
func (plainBackend) Start(context.Context, sandbox.Spec) (sandbox.Instance, error) {
	return nil, errors.New("not here")
}
func (plainBackend) RunOffline(context.Context, sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

// The provider comes from the flag, then sax.lock, then the suite; pin records it, and the
// default isn't written.
func TestInboxProviderChoice(t *testing.T) {
	linkMailtrap(t)
	dir := t.TempDir()
	s := NewSuite(Product{Name: "P"}, InboxProvider("mailtrap"))
	if got := resolveInbox(s.lower(), dir, ""); got != "mailtrap" {
		t.Fatalf("suite's: %q", got)
	}
	l := &saxlock.File{}
	if err := saxlock.PinInbox(l, "mailtrap?sandbox=5"); err != nil || l.Inbox != "mailtrap?sandbox=5" {
		t.Fatalf("%v %q", err, l.Inbox)
	}
	if err := saxlock.Write(dir, l); err != nil {
		t.Fatal(err)
	}
	if got := resolveInbox(s.lower(), dir, ""); got != "mailtrap?sandbox=5" {
		t.Fatalf("lock's: %q", got)
	}
	if got := resolveInbox(s.lower(), dir, "mailpit"); got != "mailpit" {
		t.Fatalf("flag's: %q", got)
	}
	if err := saxlock.PinInbox(l, "mailpit"); err != nil || l.Inbox != "" {
		t.Fatalf("the default is pinned as nothing: %v %q", err, l.Inbox)
	}
	if err := saxlock.PinInbox(l, "testmail"); err == nil {
		t.Fatal("a refused provider was pinned")
	}
}
