// Package mailtrap is the Mailtrap Email Sandbox inbox provider (-inbox mailtrap). A suite links it
// with the integrations/mailtrap package, whose init calls Register.
package mailtrap

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// Register registers Mailtrap with the inbox providers, once: a second call, concurrent or not,
// does nothing.
func Register() {
	registerMu.Lock()
	defer registerMu.Unlock()
	if !inbox.Registered("mailtrap") {
		inbox.Register(Mailtrap{})
	}
}

// registerMu makes Register's check and registration one step.
var registerMu sync.Mutex

// Mailtrap is Mailtrap's Email Sandbox, through its API (https://mailtrap.io/api), with one
// sandbox ("inbox" in the API) shared by the runs: each run's inboxes are addresses in it,
// told apart by recipient, so runs never clear it.
//
// Settings: key (a secret reference for the API token; default MAILTRAP_API_TOKEN), account (the
// account ID; default MAILTRAP_ACCOUNT_ID, else the token's only account), sandbox (the sandbox's
// ID; default MAILTRAP_SANDBOX_ID, else the account's only sandbox) and domain (see below). The
// account and sandbox defaults are variable names read as settings (env.Setting: IDs, not secrets,
// never redacted), through the secret resolver only when no setting reader is given.
//
// What a sandbox receives: mail sent through it, over its SMTP credentials
// (sandbox.smtp.mailtrap.io) or its send API (sandbox.api.mailtrap.io/api/send/<sandbox>),
// whatever the recipient; and, when the sandbox's own email address is enabled (paid plans),
// mail from anyone on the internet to <email_username>+<tag>@inbox.mailtrap.io. With the address
// enabled, inboxes are <email_username>+<name>-<runid>@inbox.mailtrap.io; without it,
// <name>-<runid>@<domain> (the domain setting, a reserved name, else inbox.DefaultDomain), which only
// mail sent through the sandbox reaches.
type Mailtrap struct{}

// Name is "mailtrap".
func (Mailtrap) Name() string { return "mailtrap" }

// Check takes only key, account, sandbox and domain: the account and sandbox numeric, the domain a
// reserved name.
func (Mailtrap) Check(cfg url.Values) error {
	if err := inbox.CheckKeys(cfg, "key", "account", "sandbox", "domain"); err != nil {
		return err
	}
	if err := inbox.CheckDomain(cfg); err != nil {
		return err
	}
	for _, k := range []string{"account", "sandbox"} {
		if v := cfg.Get(k); v != "" && !digits.MatchString(v) {
			return fmt.Errorf("%s %q: want a numeric ID or nothing", k, v)
		}
	}
	return nil
}

// Sidecars is nil: Mailtrap is hosted.
func (Mailtrap) Sidecars(url.Values) []sandbox.Sidecar { return nil }

// SMTP is "": the agent sends through Mailtrap's own SMTP or send API.
func (Mailtrap) SMTP(url.Values) string { return "" }

// Receives says Mailtrap takes mail sent through the sandbox, and internet mail only with its
// email address enabled.
func (Mailtrap) Receives() string {
	return "mail sent through the sandbox (its SMTP credentials or its send API), for any recipient; " +
		"mail from the internet only when the sandbox's email address is enabled (a paid plan)"
}

var digits = regexp.MustCompile(`^[0-9]+$`)

// MailtrapAPI is Mailtrap's API.
const MailtrapAPI = "https://mailtrap.io"

// Open resolves the API token (the key setting, default MAILTRAP_API_TOKEN) and finds the
// account and sandbox.
func (Mailtrap) Open(ctx context.Context, env inbox.Env) (inbox.Provider, error) {
	if env.Secret == nil {
		return nil, fmt.Errorf("mailtrap: no secret resolver")
	}
	keyRef := cmp.Or(env.Config.Get("key"), "MAILTRAP_API_TOKEN")
	key, err := env.Secret(ctx, keyRef)
	if err != nil {
		return nil, fmt.Errorf("mailtrap: the API token %s: %w", keyRef, err)
	}
	if key == "" {
		return nil, fmt.Errorf("mailtrap: the API token %s is not set", secrets.Shown(keyRef))
	}
	m := &mailtrap{base: cmp.Or(env.Endpoint, MailtrapAPI), key: key, domain: inbox.Domain(env.Config), hc: &http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirects}}
	setting := func(k, ref string) (string, error) {
		if v := env.Config.Get(k); v != "" {
			return v, nil
		}
		lookup := env.Setting
		if lookup == nil {
			lookup = env.Secret
		}
		v, err := lookup(ctx, ref) // an ID, not a secret: never redacted where its digits appear
		if err != nil {
			// An unset default is no setting: it's found from the token.
			return "", nil
		}
		if v != "" && !digits.MatchString(v) {
			return "", fmt.Errorf("mailtrap: %s (%s) isn't a numeric ID", k, ref)
		}
		return v, nil
	}
	if m.account, err = setting("account", "MAILTRAP_ACCOUNT_ID"); err != nil {
		return nil, err
	}
	if m.sandbox, err = setting("sandbox", "MAILTRAP_SANDBOX_ID"); err != nil {
		return nil, err
	}
	if m.account == "" {
		var accts []struct{ ID int64 }
		if err := m.get(ctx, "/api/accounts", &accts); err != nil {
			return nil, err
		}
		if len(accts) != 1 {
			return nil, fmt.Errorf("mailtrap: the token has %d accounts: choose one with account=<id>", len(accts))
		}
		m.account = strconv.FormatInt(accts[0].ID, 10)
	}
	var boxes []mailtrapSandbox
	if err := m.get(ctx, "/api/accounts/"+m.account+"/inboxes", &boxes); err != nil {
		return nil, err
	}
	for _, b := range boxes {
		if m.sandbox == "" && len(boxes) == 1 || strconv.FormatInt(b.ID, 10) == m.sandbox {
			m.box = b
		}
	}
	if m.box.ID == 0 {
		if m.sandbox == "" {
			return nil, fmt.Errorf("mailtrap: the account has %d sandboxes: choose one with sandbox=<id>", len(boxes))
		}
		return nil, fmt.Errorf("mailtrap: the account has no sandbox %s", m.sandbox)
	}
	m.sandbox = strconv.FormatInt(m.box.ID, 10)
	return m, nil
}

type mailtrapSandbox struct {
	ID                   int64  `json:"id"`
	EmailUsername        string `json:"email_username"`
	EmailUsernameEnabled bool   `json:"email_username_enabled"`
	EmailDomain          string `json:"email_domain"`
}

type mailtrap struct {
	base, key        string
	account, sandbox string
	domain           string
	box              mailtrapSandbox
	hc               *http.Client
}

// get calls the API. Its errors name the path, never the token.
func (m *mailtrap) get(ctx context.Context, path string, out any) error {
	b, err := m.raw(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("mailtrap: GET %s: %w", redactPath(path), err)
	}
	return nil
}

func (m *mailtrap) raw(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", m.base+path, nil)
	if err != nil {
		return nil, fmt.Errorf("mailtrap: GET %s: bad request", redactPath(path))
	}
	req.Header.Set("Authorization", "Bearer "+m.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "sax-inbox/1")
	resp, err := m.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL may hold an address in its query
		}
		return nil, fmt.Errorf("mailtrap: GET %s: %v", redactPath(path), err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, inbox.MaxRaw+1))
	if err != nil {
		return nil, fmt.Errorf("mailtrap: GET %s: %v", redactPath(path), err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("mailtrap: GET %s: status %d", redactPath(path), resp.StatusCode)
	}
	return b, nil
}

// redactPath drops a query, which may hold an address.
func redactPath(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		return p[:i]
	}
	return p
}

func (m *mailtrap) Create(ctx context.Context, runID, name string) (inbox.Inbox, error) {
	l, err := inbox.Local(runID, name)
	if err != nil {
		return inbox.Inbox{}, err
	}
	if m.box.EmailUsernameEnabled && m.box.EmailUsername != "" {
		return inbox.Inbox{Name: name, Address: m.box.EmailUsername + "+" + l + "@" + cmp.Or(m.box.EmailDomain, "inbox.mailtrap.io"), Ref: m.sandbox}, nil
	}
	return inbox.Inbox{Name: name, Address: l + "@" + m.domain, Ref: m.sandbox}, nil
}

type mailtrapMessage struct {
	ID        int64     `json:"id"`
	Subject   string    `json:"subject"`
	FromEmail string    `json:"from_email"`
	ToEmail   string    `json:"to_email"`
	CreatedAt time.Time `json:"created_at"`
}

func (m *mailtrap) messagesPath() string {
	return "/api/accounts/" + m.account + "/inboxes/" + m.sandbox + "/messages"
}

// mailtrapPages bounds a listing: past it, List fails rather than miss older mail silently.
const mailtrapPages = 100

// List finds the inbox's messages by Mailtrap's search on the recipient, confirmed against the
// message's to_email (Mailtrap's listing shows one recipient: mail that names the inbox only in
// Cc or Bcc isn't found). It reads page after page (from the last ID seen) until one brings no
// message it hasn't seen, so it doesn't depend on Mailtrap's page size, or one reaches back past
// since (Mailtrap lists newest first).
func (m *mailtrap) List(ctx context.Context, in inbox.Inbox, since time.Time) ([]inbox.Message, error) {
	var out []inbox.Message
	lastID := ""
	seen := map[int64]bool{}
	for page := 0; ; page++ {
		if page == mailtrapPages {
			return nil, fmt.Errorf("mailtrap: the listing for an inbox runs past %d pages", mailtrapPages)
		}
		q := url.Values{"search": {in.Address}}
		if lastID != "" {
			q.Set("last_id", lastID)
		}
		var msgs []mailtrapMessage
		if err := m.get(ctx, m.messagesPath()+"?"+q.Encode(), &msgs); err != nil {
			return nil, err
		}
		fresh, older := false, false
		for _, x := range msgs {
			if seen[x.ID] {
				continue // a server that ignores last_id repeats its page
			}
			seen[x.ID], fresh = true, true
			if !since.IsZero() && !x.CreatedAt.IsZero() && x.CreatedAt.Before(since) {
				older = true // newest first: every later page is older still
			}
			to := recipients(x.ToEmail)
			if !inbox.Addressed(in.Address, to) || x.CreatedAt.Before(since) {
				continue
			}
			out = append(out, inbox.Message{ID: strconv.FormatInt(x.ID, 10), Received: x.CreatedAt, From: x.FromEmail, To: to, Subject: x.Subject})
		}
		if !fresh || older {
			break
		}
		lastID = strconv.FormatInt(msgs[len(msgs)-1].ID, 10)
	}
	// Mailtrap lists newest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// recipients reads a to_email field: one or more addresses, bare or with display names.
func recipients(v string) []string {
	if as, err := mail.ParseAddressList(v); err == nil {
		out := make([]string, 0, len(as))
		for _, a := range as {
			out = append(out, a.Address)
		}
		return out
	}
	return strings.Split(v, ",")
}

func (m *mailtrap) Fetch(ctx context.Context, in inbox.Inbox, id string) (inbox.Message, error) {
	if !digits.MatchString(id) {
		return inbox.Message{}, fmt.Errorf("mailtrap: message ID %q: %w", id, inbox.ErrNotFound)
	}
	var meta mailtrapMessage
	if err := m.get(ctx, m.messagesPath()+"/"+id, &meta); err != nil {
		return inbox.Message{}, err
	}
	raw, err := m.raw(ctx, m.messagesPath()+"/"+id+"/body.raw")
	if err != nil {
		return inbox.Message{}, err
	}
	msg, err := inbox.ParseRaw(raw)
	if err != nil {
		return inbox.Message{}, fmt.Errorf("mailtrap: message %s: %w", id, err)
	}
	msg.ID, msg.Received = id, meta.CreatedAt
	return msg, nil
}

func (m *mailtrap) Close(context.Context) error { return nil }

// noRedirects hands back a 3xx instead of following it: Go resends the Authorization header across
// a redirect to the same host (any port).
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
