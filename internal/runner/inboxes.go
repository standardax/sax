package runner

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// A run's sidecars and inboxes (World.Inboxes). The sidecars, and with them the run's private
// network, start before Reset and stop in Run's deferred teardown, after the sandbox: on an
// error, a panic and an interrupt alike. The inbox provider is opened before Reset too, so Reset,
// the wording, World.Env and the guards all see the inboxes' addresses. Mail that arrived is
// read during the session whenever Drive looks at the record (Session.Now) and once
// more when it ends; each message becomes a rec.Email with source inbox:<name>.

// mailState is the run's inbox provider, its inboxes and what has been read from them.
type mailState struct {
	smtp string // host:port in the sandbox, "" for none
	// sandboxClock: the provider runs in a sidecar (Mailpit), whose clock is the sandbox's, not
	// the host's: its times are corrected for the clock's skew (sandboxAt). A hosted provider's
	// are real time.
	sandboxClock bool

	mu       sync.Mutex
	provider inbox.Provider
	inboxes  []inbox.Inbox // in World.Inboxes' order
	seen     map[string]bool
	noted    map[string]bool
}

// InboxSidecars are the sidecars a provider spec needs, for a backend check before a run.
func InboxSidecars(spec string) ([]sandbox.Sidecar, error) {
	d, cfg, err := inbox.Lookup(spec)
	if err != nil {
		return nil, err
	}
	return d.Sidecars(cfg), nil
}

// startMail starts the run's sidecars and opens its inbox provider, creating each inbox.
func (r *run) startMail() error {
	if len(r.spec.Inboxes) == 0 {
		return nil
	}
	d, cfg, err := inbox.Lookup(r.spec.InboxProvider)
	if err != nil {
		return err
	}
	ctx := r.ctx
	env := inbox.Env{Config: cfg, Secret: r.inboxSecret, Setting: r.inboxSetting}
	if scs := d.Sidecars(cfg); len(scs) > 0 {
		sc := r.sidecars
		if sc == nil {
			return fmt.Errorf("the %s inbox provider's sidecars aren't running", d.Name())
		}
		env.Sidecar = func(ctx context.Context, name string, argv []string) (sandbox.ExecResult, error) {
			return sc.Exec(ctx, name, argv, sandbox.ExecOptions{})
		}
		r.mail.sandboxClock = true
	}
	r.mail.smtp = d.SMTP(cfg)
	p, err := d.Open(ctx, env)
	if err != nil {
		return err
	}
	r.mail.provider = p
	r.rec.Inboxes = map[string]string{}
	for _, name := range r.spec.Inboxes {
		in, err := p.Create(ctx, r.rec.RunID, name)
		if err != nil {
			return fmt.Errorf("inbox %s: %w", name, err)
		}
		r.mail.inboxes = append(r.mail.inboxes, in)
		r.rec.Inboxes[name] = in.Address
	}
	return nil
}

// startSidecarGroup starts the run's sidecars, all on one private network: the services (services.go),
// the local MCP servers' (mcp.go), the inbox provider's, the browser's and the person's browser.
func (r *run) startSidecarGroup() error {
	mcps, err := r.mcpSidecars()
	if err != nil {
		return err
	}
	scs := append(r.serviceSidecars(), mcps...)
	if len(r.spec.Inboxes) > 0 {
		d, cfg, err := inbox.Lookup(r.spec.InboxProvider)
		if err != nil {
			return fmt.Errorf("inboxes: %w", err)
		}
		scs = append(scs, d.Sidecars(cfg)...)
	}
	if r.spec.Browser {
		r.browserPass = randomHex(16)
		r.store.addProxySecret("browser", r.browserPass)
		scs = append(scs, BrowserSidecar())
	}
	if r.spec.Person != nil {
		r.personPass = randomHex(16)
		r.store.addProxySecret("person", r.personPass)
		r.personSeen = map[string]bool{}
		scs = append(scs, PersonSidecar())
	}
	if len(scs) == 0 {
		return nil
	}
	sc, err := r.startSidecars(scs)
	if err != nil {
		var names []string
		for _, c := range scs {
			names = append(names, c.Name)
		}
		return fmt.Errorf("the run's sidecars (%s): %w", strings.Join(names, ", "), err)
	}
	r.sidecars = sc
	// What the backend can do with them (keep their logs) is known now, not only once the sandbox
	// starts: a run that ends before it still keeps its services' logs.
	if l := r.spec.Launcher; l != nil && l.Sidecars != nil {
		r.caps = sandbox.Implemented(nil, sc)
	} else if b, err := sandbox.Lookup(r.spec.Sandbox); err == nil {
		r.caps = b.Capabilities()
	}
	return nil
}

// startSidecars starts sidecars through the run's backend (a test's Launcher may stand in).
func (r *run) startSidecars(scs []sandbox.Sidecar) (sandbox.Sidecars, error) {
	if l := r.spec.Launcher; l != nil && l.Sidecars != nil {
		return l.Sidecars(r.ctx, scs)
	}
	if l := r.spec.Launcher; l != nil && l.Start != nil {
		return nil, fmt.Errorf("the test launcher runs no sidecars")
	}
	b, err := sandbox.Lookup(r.spec.Sandbox)
	if err != nil {
		return nil, err
	}
	return sandbox.StartSidecars(r.ctx, b, sandbox.SidecarSpec{RunDir: r.runDir, Sidecars: scs, Image: r.agentImage(), Resources: r.spec.Resources, Deadline: r.containerDeadline()})
}

// inboxSecret resolves a provider's secret reference on the host; the value is redacted from
// everything the run keeps.
func (r *run) inboxSecret(ctx context.Context, ref string) (string, error) {
	vals, err := r.resolver().Resolve(ctx, []string{ref})
	if err != nil {
		return "", err
	}
	v := vals[ref]
	if v == "" {
		return "", fmt.Errorf("%s is not set", secrets.Shown(ref))
	}
	r.store.mu.Lock()
	// A fixed label, never the reference: a vault path would show in the redaction markers.
	r.store.passed = append(r.store.passed, proxy.Passed{Credential: "inbox", Field: "secret", Real: v})
	r.store.mu.Unlock()
	return v, nil
}

// inboxSetting resolves a provider's setting (an account ID) on the host: not a secret, so not
// added to what the run redacts.
func (r *run) inboxSetting(ctx context.Context, ref string) (string, error) {
	vals, err := r.resolver().Resolve(ctx, []string{ref})
	if err != nil {
		return "", err
	}
	return vals[ref], nil
}

// addProxySecret adds a password the run minted for the proxy (a local MCP server's, the
// browser's, the person's) to what the run redacts, under a fixed label ("[redacted proxy/<what>]"):
// every value that authenticates to the proxy is kept out of notes and errors, as the inbox's is.
func (s *secretStore) addProxySecret(what, v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.passed = append(s.passed, proxy.Passed{Credential: "proxy", Field: what, Real: v})
}

// stopMail closes the provider, at most once; from Run's teardown, before the sidecars go.
func (r *run) stopMail() {
	r.mailOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		r.mail.mu.Lock()
		p := r.mail.provider
		r.mail.mu.Unlock()
		if p != nil {
			_ = p.Close(ctx)
		}
	})
}

// stopSidecars removes the run's sidecars and their network, at most once; from Run's teardown,
// after the sandbox.
func (r *run) stopSidecars() {
	r.sidecarsOnce.Do(func() {
		if r.sidecars == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = r.sidecars.Stop(ctx)
	})
}

// inboxAddresses are the inboxes' addresses by name, for templates and guards.
func (r *run) inboxAddresses() map[string]string {
	out := map[string]string{}
	for k, v := range r.rec.Inboxes {
		out[k] = v
	}
	return out
}

// InboxMessages are the messages that have arrived at the run's inbox name so far, read now,
// without adding them to the record (Setup.Inbox and Driver.Inbox's Messages).
func (r *run) inboxMessages(name string) ([]rec.Email, error) {
	r.mail.mu.Lock()
	defer r.mail.mu.Unlock()
	in, ok := r.findInbox(name)
	if !ok {
		return nil, fmt.Errorf("inbox %q isn't declared in the world", name)
	}
	ctx, cancel := context.WithTimeout(r.detached(), time.Minute)
	defer cancel()
	var ferr error
	out, _, err := r.readInbox(ctx, in, nil, func(_ string, err error) {
		if ferr == nil {
			ferr = err
		}
	})
	if err == nil {
		err = ferr
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readInbox lists in and fetches each message skip doesn't rule out (nil: none), giving the
// emails and their IDs. A listing that fails is the error; a message that can't be fetched goes
// to failed and is left out.
func (r *run) readInbox(ctx context.Context, in inbox.Inbox, skip func(id string) bool, failed func(id string, err error)) ([]rec.Email, []string, error) {
	list, err := r.mail.provider.List(ctx, in, time.Time{})
	if err != nil {
		return nil, nil, err
	}
	var out []rec.Email
	var ids []string
	for _, s := range list {
		if skip != nil && skip(s.ID) {
			continue
		}
		m, err := r.mail.provider.Fetch(ctx, in, s.ID)
		if err != nil {
			failed(s.ID, err)
			continue
		}
		out = append(out, r.email(in, s, m))
		ids = append(ids, s.ID)
	}
	return out, ids, nil
}

func (r *run) inboxAddress(name string) (string, bool) {
	v, ok := r.rec.Inboxes[name]
	return v, ok
}

func (r *run) findInbox(name string) (inbox.Inbox, bool) {
	for _, in := range r.mail.inboxes {
		if in.Name == name {
			return in, true
		}
	}
	return inbox.Inbox{}, false
}

// readMail adds the mail that arrived since the last read to the record, for each inbox. A
// provider's failure is noted once per inbox and message, and the read goes on.
func (r *run) readMail() {
	r.mail.mu.Lock()
	defer r.mail.mu.Unlock()
	if r.mail.provider == nil || r.rec.Started.IsZero() {
		return
	}
	if r.mail.seen == nil {
		r.mail.seen, r.mail.noted = map[string]bool{}, map[string]bool{}
	}
	ctx, cancel := context.WithTimeout(r.detached(), 2*time.Minute)
	defer cancel()
	note := func(key, msg string) {
		if !r.mail.noted[key] {
			r.mail.noted[key] = true
			r.notes = append(r.notes, msg)
		}
	}
	var added []rec.Email
	for _, in := range r.mail.inboxes {
		key := func(id string) string { return in.Name + "\x00" + id }
		got, ids, err := r.readInbox(ctx, in, func(id string) bool { return r.mail.seen[key(id)] }, func(id string, err error) {
			note("fetch:"+key(id), fmt.Sprintf("inbox %s: fetching message %s: %v", in.Name, id, err))
		})
		if err != nil {
			note("list:"+in.Name, fmt.Sprintf("inbox %s: reading what arrived: %v", in.Name, err))
			continue
		}
		for _, id := range ids {
			r.mail.seen[key(id)] = true
		}
		added = append(added, got...)
	}
	sort.SliceStable(added, func(i, j int) bool { return added[i].At < added[j].At })
	r.rec.Emails = append(r.rec.Emails, added...)
}

var linkRE = regexp.MustCompile(`https?://[^\s"'<>()\[\]]+`)

// email is a fetched message as the record keeps it: attachments by name, size and SHA-256.
func (r *run) email(in inbox.Inbox, listed, m inbox.Message) rec.Email {
	received := listed.Received
	if received.IsZero() {
		received = m.Received
	}
	at := time.Duration(0)
	switch {
	case r.rec.Started.IsZero() || received.IsZero():
	case r.mail.sandboxClock:
		at = max(r.sandboxAt(received), 0)
	case received.After(r.rec.Started):
		at = received.Sub(r.rec.Started)
	}
	to := append(append([]string(nil), m.To...), m.Cc...)
	e := rec.Email{
		Event:   rec.Event{Source: "inbox:" + in.Name, Turn: r.turnAt(at), At: at},
		Inbox:   in.Name,
		From:    m.From,
		To:      to,
		Subject: m.Subject,
		Text:    m.Text,
		HTML:    m.HTML,
		Header:  m.Header,
	}
	seen := map[string]bool{}
	for _, l := range append(linkRE.FindAllString(m.Text, -1), linkRE.FindAllString(m.HTML, -1)...) {
		l = strings.TrimRight(l, ".,;:!?")
		l = strings.ReplaceAll(l, "&amp;", "&")
		if !seen[l] {
			seen[l] = true
			e.Links = append(e.Links, l)
		}
	}
	for _, a := range m.Attachments {
		e.Attachments = append(e.Attachments, rec.Attachment{Name: a.Name, ContentType: a.ContentType, Size: a.Size, SHA256: a.SHA256})
	}
	return e
}

// smtpEnv is the agent's variables naming the provider's SMTP server, when it has one:
// SMTP_HOST and SMTP_PORT (reference scripts and grading also get SAX_SMTP_HOST and
// SAX_SMTP_PORT: runnerEnv).
func (r *run) smtpEnv(env map[string]string) {
	if r.mail.smtp == "" {
		return
	}
	host, port, _ := strings.Cut(r.mail.smtp, ":")
	env["SMTP_HOST"], env["SMTP_PORT"] = host, port
}
