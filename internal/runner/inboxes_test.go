package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// fakeMail is an inbox provider holding messages in memory, by address.
type fakeMail struct {
	mu      sync.Mutex
	key     string
	msgs    map[string][]inbox.Message
	created []string
	closed  bool
	listErr error
}

func (f *fakeMail) deliver(addr string, m inbox.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.ID = fmt.Sprintf("m%d", len(f.msgs[addr])+1)
	if m.Received.IsZero() {
		m.Received = time.Now()
	}
	f.msgs[addr] = append(f.msgs[addr], m)
}

func (f *fakeMail) Create(ctx context.Context, runID, name string) (inbox.Inbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, name)
	l, err := inbox.Local(runID, name)
	return inbox.Inbox{Name: name, Address: l + "@" + inbox.DefaultDomain}, err
}

func (f *fakeMail) List(ctx context.Context, in inbox.Inbox, since time.Time) ([]inbox.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []inbox.Message
	for _, m := range f.msgs[in.Address] {
		if !since.IsZero() && !m.Received.IsZero() && m.Received.Before(since) {
			continue // as the providers do
		}
		out = append(out, inbox.Message{ID: m.ID, Received: m.Received})
	}
	return out, nil
}

func (f *fakeMail) Fetch(ctx context.Context, in inbox.Inbox, id string) (inbox.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs[in.Address] {
		if m.ID == id {
			return m, nil
		}
	}
	return inbox.Message{}, errors.New("no such message")
}

func (f *fakeMail) Close(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

// fakeMailDriver opens p, reading its key through the run's resolver; with sidecars, it needs
// them running.
type fakeMailDriver struct {
	name     string
	p        *fakeMail
	sidecars []sandbox.Sidecar
}

func (d fakeMailDriver) Name() string                          { return d.name }
func (d fakeMailDriver) Check(url.Values) error                { return nil }
func (d fakeMailDriver) Sidecars(url.Values) []sandbox.Sidecar { return d.sidecars }
func (d fakeMailDriver) SMTP(url.Values) string                { return "fakemail:2525" }
func (d fakeMailDriver) Receives() string                      { return "test mail" }
func (d fakeMailDriver) Open(ctx context.Context, env inbox.Env) (inbox.Provider, error) {
	if ref := env.Config.Get("key"); ref != "" {
		k, err := env.Secret(ctx, ref)
		if err != nil {
			return nil, err
		}
		d.p.key = k
	}
	if len(d.sidecars) > 0 {
		if env.Sidecar == nil {
			return nil, errors.New("no sidecar")
		}
		if _, err := env.Sidecar(ctx, d.sidecars[0].Name, []string{"true"}); err != nil {
			return nil, err
		}
	}
	return d.p, nil
}

func registerFakeMail(t *testing.T, name string, sidecars ...sandbox.Sidecar) *fakeMail {
	p := &fakeMail{msgs: map[string][]inbox.Message{}}
	inbox.Register(fakeMailDriver{name: name, p: p, sidecars: sidecars})
	t.Cleanup(func() { inbox.Unregister(name) })
	return p
}

// Inboxes exist before Reset; Drive's reads of the record see new mail once, collect fetches what
// came after; emails are inbox:<name> events with attachments by hash, redacted like everything
// else, and the provider's key never reaches the run folder.
func TestInboxMailIsRecorded(t *testing.T) {
	p := registerFakeMail(t, "fake-mail")
	const providerKey = "mailkey_0123456789abcdef_SECRET"
	const harnessKey = "sk-ant-api03-kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"
	t.Setenv("FAKE_MAIL_KEY", providerKey)
	spec := testSpec(t, "x/mail")
	spec.Inboxes, spec.InboxProvider = []string{"customer", "agent"}, "fake-mail?key=FAKE_MAIL_KEY"
	var guardInboxes map[string]string
	spec.RenderGuards = func(tc TemplateContext) ([]proxy.Guard, error) { guardInboxes = tc.Inboxes; return nil, nil }

	var resetAddr string
	attachment := []byte("%PDF-1.7 the invoice")
	sum := sha256.Sum256(attachment)
	var seenInDrive int
	hooks := Hooks{
		Reset: func(h SetupHandle) error {
			a, ok := h.Inbox("customer")
			if !ok {
				return errors.New("no customer inbox in Reset")
			}
			resetAddr = a
			if _, ok := h.Inbox("nobody"); ok {
				return errors.New("an undeclared inbox exists")
			}
			return nil
		},
		Drive: func(h Handle) {
			h.Start("Email {{customer}}", nil, nil)
			addr, _ := h.Inbox("customer")
			p.deliver(addr, inbox.Message{From: "app@shop.test", To: []string{addr}, Subject: "Welcome!",
				Text:        "Hi! Your key is " + providerKey + " and " + harnessKey + ". Visit https://shop.test/verify?t=1.",
				HTML:        `<a href="https://shop.test/verify?t=1&amp;u=2">verify</a>`,
				Attachments: []inbox.Attachment{{Name: "invoice.pdf", ContentType: "application/pdf", Size: int64(len(attachment)), SHA256: hex.EncodeToString(sum[:])}}})
			seenInDrive = len(h.Now().Emails)
			if again := len(h.Now().Emails); again != seenInDrive {
				h.SetIncomplete(fmt.Sprintf("reading twice recorded the mail twice: %d then %d", seenInDrive, again))
			}
			if ms, err := h.InboxMessages("customer"); err != nil || len(ms) != 1 {
				h.SetIncomplete(fmt.Sprintf("InboxMessages: %v %v", ms, err))
			}
			// This one arrives after Drive's last look: collect fetches it.
			p.deliver(addr, inbox.Message{From: "app@shop.test", To: []string{addr}, Subject: "Receipt"})
		},
	}
	sess := &fakeSess{}
	res := runFake(t, spec, hooks, sess)
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if !strings.HasPrefix(resetAddr, "customer-") || !strings.HasSuffix(resetAddr, "@example.test") || r.Inboxes["customer"] != resetAddr {
		t.Fatalf("addresses: reset %q, record %v", resetAddr, r.Inboxes)
	}
	if guardInboxes["agent"] != r.Inboxes["agent"] {
		t.Errorf("guards were rendered with %v", guardInboxes)
	}
	if seenInDrive != 1 || len(r.Emails) != 2 {
		t.Fatalf("Drive saw %d, the record has %d: %+v", seenInDrive, len(r.Emails), r.Emails)
	}
	e := r.Emails[0]
	if e.Source != "inbox:customer" || e.Inbox != "customer" || e.Subject != "Welcome!" || e.Turn != "start" {
		t.Errorf("email %+v", e)
	}
	if len(e.Attachments) != 1 || e.Attachments[0].SHA256 != hex.EncodeToString(sum[:]) || e.Attachments[0].Size != int64(len(attachment)) {
		t.Errorf("attachments %+v", e.Attachments)
	}
	if strings.Join(e.Links, " ") != "https://shop.test/verify?t=1 https://shop.test/verify?t=1&u=2" {
		t.Errorf("links %q", e.Links)
	}
	saved, _ := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
	for _, secret := range []string{providerKey, harnessKey} {
		if strings.Contains(string(saved), secret) || strings.Contains(e.Text, secret) {
			t.Errorf("a real value survived in the email: %s", secret)
		}
	}
	if strings.Contains(string(saved), "the invoice") {
		t.Error("an attachment's content was recorded")
	}
	if !p.closed {
		t.Error("the provider wasn't closed")
	}
	if strings.Join(p.created, ",") != "customer,agent" {
		t.Errorf("created %v", p.created)
	}
}

// A provider that fails to list is noted once, and the run goes on.
func TestInboxReadFailureIsNoted(t *testing.T) {
	p := registerFakeMail(t, "fake-mail-broken")
	p.listErr = errors.New("the API is down")
	spec := testSpec(t, "x/mail-broken")
	spec.Inboxes, spec.InboxProvider = []string{"customer"}, "fake-mail-broken"
	res := runFake(t, spec, Hooks{Drive: func(h Handle) {
		h.Start("go", nil, nil)
		h.Now()
		h.Now()
	}}, &fakeSess{})
	n := 0
	for _, note := range res.Verdict.Notes {
		if strings.Contains(note, "the API is down") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("notes %q", res.Verdict.Notes)
	}
}

// An unknown or refused provider fails the run before Reset.
func TestInboxProviderRefused(t *testing.T) {
	for spec, want := range map[string]string{"mailosaur": "refused", "nope": "unknown inbox provider"} {
		s := testSpec(t, "x/refused")
		s.Inboxes, s.InboxProvider = []string{"customer"}, spec
		reset := false
		_, err := Run(context.Background(), s, Hooks{Reset: func(SetupHandle) error { reset = true; return nil }, Drive: startOnly})
		if err == nil || !strings.Contains(err.Error(), want) || reset {
			t.Errorf("%s: err %v, reset %v", spec, err, reset)
		}
	}
}

// fakeSidecarBackend is fakeBackend with sidecars: it logs what starts and stops, in order.
type fakeSidecarBackend struct {
	*fakeBackend
	mu       sync.Mutex
	log      []string
	execs    [][]string
	startErr error
	image    string                                  // the agent's image, as StartSidecars was told it
	health   func(n int) (sandbox.ExecResult, error) // the nth health check
	// exec, if set, answers Sidecars.Exec (else exit 0, no output).
	exec func(name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error)
}

func (b *fakeSidecarBackend) logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, fmt.Sprintf(format, args...))
}

func (b *fakeSidecarBackend) StartSidecars(ctx context.Context, s sandbox.SidecarSpec) (sandbox.Sidecars, error) {
	if b.startErr != nil {
		return nil, b.startErr
	}
	sc := &fakeSidecars{b: b}
	b.mu.Lock()
	b.image = s.Image
	b.mu.Unlock()
	for _, c := range s.Sidecars {
		b.logf("start %s", c.Name)
		n := 0
		err := sandbox.WaitHealthy(ctx, c, func(ctx context.Context, argv []string) (sandbox.ExecResult, error) {
			n++
			if b.health != nil {
				return b.health(n)
			}
			return sandbox.ExecResult{}, nil
		}, nil)
		if err != nil {
			_ = sc.Stop(ctx)
			return nil, err
		}
	}
	return sc, nil
}

func (b *fakeSidecarBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	if s.Sidecars == nil {
		return nil, errors.New("the sandbox wasn't given the sidecars")
	}
	b.logf("sandbox start")
	inst, err := b.fakeBackend.Start(ctx, s)
	if err != nil {
		return nil, err
	}
	return stopLoggingInstance{fakeInstance: inst.(*fakeInstance), b: b}, nil
}

type fakeSidecars struct{ b *fakeSidecarBackend }

func (s *fakeSidecars) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	s.b.mu.Lock()
	s.b.execs = append(s.b.execs, append([]string{name}, argv...))
	s.b.mu.Unlock()
	if s.b.exec != nil {
		return s.b.exec(name, argv, opt)
	}
	return sandbox.ExecResult{}, nil
}

func (s *fakeSidecars) Stop(ctx context.Context) error { s.b.logf("sidecars stop"); return nil }

// stopLoggingInstance logs the sandbox's Stop.
type stopLoggingInstance struct {
	*fakeInstance
	b *fakeSidecarBackend
}

func (i stopLoggingInstance) Stop(ctx context.Context) error {
	i.b.logf("sandbox stop")
	return i.fakeInstance.Stop(ctx)
}

func sidecarRun(t *testing.T, name string, caps sandbox.Capabilities) (*fakeSidecarBackend, Spec) {
	t.Helper()
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
	b := &fakeSidecarBackend{fakeBackend: &fakeBackend{name: name, caps: caps}}
	b.fakeBackend.inst = inst
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(name) })
	registerFakeMail(t, name+"-mail", sandbox.Sidecar{Name: "fakemail", Image: "fake/mail:1", Health: []string{"ready"}, HealthTimeout: time.Second})
	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, "x/sidecar")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", name
	spec.Inboxes, spec.InboxProvider = []string{"customer"}, name+"-mail"
	b.fakeBackend.inst = inst
	return b, spec
}

// The sidecars start before Reset, the sandbox joins them, and they're removed after the sandbox:
// on a normal run, a panic in Cleanup, and an interrupt.
func TestSidecarLifecycle(t *testing.T) {
	caps := sandbox.Capabilities{StrictEgress: true, Sidecars: true}
	for _, how := range []string{"normal", "panic", "interrupt"} {
		t.Run(how, func(t *testing.T) {
			b, spec := sidecarRun(t, "fake-sc-"+how, caps)
			b.fakeBackend.inst = &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hooks := Hooks{
				Reset: func(SetupHandle) error { b.logf("reset"); return nil },
				Drive: func(h Handle) {
					h.Start("go", nil, nil)
					if how == "interrupt" {
						cancel()
					}
				},
				Judge: passIfReplies,
			}
			if how == "panic" {
				hooks.Cleanup = func(SetupHandle, *rec.Record) error { panic("cleanup blew up") }
			}
			func() {
				defer func() {
					p := recover()
					if (p != nil) != (how == "panic") {
						t.Errorf("panic %v", p)
					}
				}()
				_, _ = Run(ctx, spec, hooks)
			}()
			b.mu.Lock()
			got := strings.Join(b.log, ", ")
			b.mu.Unlock()
			// The sidecars are told the agent's image (a backend may start the agent's environment with them).
			if !strings.HasPrefix(got, "start fakemail, reset, sandbox start") || !strings.HasSuffix(got, "sandbox stop, sidecars stop") {
				t.Errorf("order: %s", got)
			}
			if !b.fakeBackend.inst.stopped {
				t.Error("the sandbox wasn't stopped")
			}
			// The sidecars are told the agent's image: a backend may start the agent's environment with them.
			if b.image == "" || b.image != b.fakeBackend.spec.Image {
				t.Errorf("StartSidecars' image %q, the sandbox's %q", b.image, b.fakeBackend.spec.Image)
			}
			if len(b.execs) == 0 || b.execs[0][0] != "fakemail" {
				t.Errorf("the provider didn't reach its sidecar: %v", b.execs)
			}
			if b.fakeBackend.spec.Env["SMTP_HOST"] != "fakemail" || b.fakeBackend.spec.Env["SMTP_PORT"] != "2525" || b.fakeBackend.spec.Env["SAX_SMTP_HOST"] != "" {
				t.Errorf("the agent's SMTP variables: %v", b.fakeBackend.spec.Env)
			}
		})
	}
}

// A sidecar that never gets healthy fails the run before Reset, and what started is removed.
func TestSidecarHealthTimeout(t *testing.T) {
	b, spec := sidecarRun(t, "fake-sc-unhealthy", sandbox.Capabilities{StrictEgress: true, Sidecars: true})
	b.health = func(int) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("not yet")}, nil
	}
	reset := false
	start := time.Now()
	_, err := Run(context.Background(), spec, Hooks{Reset: func(SetupHandle) error { reset = true; return nil }, Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "wasn't healthy within 1s") || !strings.Contains(err.Error(), "not yet") || reset {
		t.Fatalf("err %v, reset %v", err, reset)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the health check didn't time out")
	}
	if got := strings.Join(b.log, ", "); got != "start fakemail, sidecars stop" {
		t.Fatalf("log %s", got)
	}
}

// A backend without sidecars refuses a provider that needs one.
func TestSidecarsNeedTheCapability(t *testing.T) {
	_, spec := sidecarRun(t, "fake-sc-none", sandbox.Capabilities{StrictEgress: true})
	_, err := Run(context.Background(), spec, Hooks{Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "has no sidecars") {
		t.Fatalf("err %v", err)
	}
}

// A provider that fails to open after its sidecars started fails the run before Reset, and the
// run's teardown removes the sidecars.
func TestSidecarsStoppedWhenTheProviderFails(t *testing.T) {
	b, spec := sidecarRun(t, "fake-sc-openfail", sandbox.Capabilities{StrictEgress: true, Sidecars: true})
	spec.InboxProvider += "?key=SAX_TEST_UNSET_MAIL_KEY"
	reset := false
	_, err := Run(context.Background(), spec, Hooks{Reset: func(SetupHandle) error { reset = true; return nil }, Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "SAX_TEST_UNSET_MAIL_KEY") || reset {
		t.Fatalf("err %v, reset %v", err, reset)
	}
	if got := strings.Join(b.log, ", "); got != "start fakemail, sidecars stop" {
		t.Fatalf("log %s", got)
	}
}

// An inbox provider's secret is redacted under a fixed label, never its reference (a vault path
// would show in every redaction marker).
func TestInboxSecretLabel(t *testing.T) {
	t.Setenv("SAX_TEST_INBOX_TOKEN", "inbox-token-0123456789")
	r := &run{rec: &rec.Record{}}
	v, err := r.inboxSecret(context.Background(), "SAX_TEST_INBOX_TOKEN")
	if err != nil || v != "inbox-token-0123456789" {
		t.Fatalf("%q %v", v, err)
	}
	for _, p := range r.store.passed {
		if p.Field != "secret" || strings.Contains(p.Field, "SAX_TEST") {
			t.Errorf("passed under %q", p.Field)
		}
	}
	if len(r.store.passed) != 1 {
		t.Fatalf("%d passed", len(r.store.passed))
	}
}
