package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// MailpitImage is the Mailpit sidecar's image, pinned by digest.
const MailpitImage = "axllent/mailpit:v1.34.1@sha256:1c0beb8db617aa61841cfcbb166529a6c246f606059038e3b0bf08d609fbfb3d"

// The Mailpit sidecar's host name and SMTP port on the run's private network.
const (
	MailpitHost = "mailpit"
	MailpitSMTP = "1025"
)

// mailpitAPI is Mailpit's HTTP API, bound to the sidecar's loopback: only a command run in the
// sidecar reaches it, never the agent.
const mailpitAPI = "http://127.0.0.1:8025/api/v1"

func init() { Register(Mailpit{}) }

// Mailpit is the default provider: a Mailpit sidecar on the run's private network that accepts
// SMTP from the sandbox at mailpit:1025, for any recipient, and relays nothing. Addresses are
// <name>-<runid>@<domain>: the domain setting (a reserved name, such as shop.test), else
// DefaultDomain. The runner reads its API by running wget in the sidecar.
type Mailpit struct{}

// Name is "mailpit".
func (Mailpit) Name() string { return "mailpit" }

// Check takes only domain, a reserved name.
func (Mailpit) Check(cfg url.Values) error {
	if err := CheckKeys(cfg, "domain"); err != nil {
		return err
	}
	return CheckDomain(cfg)
}

// SMTP is mailpit:1025.
func (Mailpit) SMTP(url.Values) string { return MailpitHost + ":" + MailpitSMTP }

// Receives says Mailpit takes SMTP from the sandbox, for any recipient, and nothing else.
func (Mailpit) Receives() string {
	return "mail sent over SMTP from inside the sandbox to " + MailpitHost + ":" + MailpitSMTP + ", for any recipient; nothing from the internet, and nothing is relayed"
}

// MailpitMemory caps Mailpit's container (bytes), like every sidecar's: it holds at most
// MP_MAX_MESSAGES messages, so the agent can't take the host's memory through it.
const MailpitMemory = 512 << 20

// Sidecars is the Mailpit sidecar: SMTP open on the private network, its API on its loopback.
func (Mailpit) Sidecars(url.Values) []sandbox.Sidecar {
	return []sandbox.Sidecar{{
		Name:  MailpitHost,
		Image: MailpitImage,
		Env: map[string]string{
			"MP_UI_BIND_ADDR":   "127.0.0.1:8025",
			"MP_SMTP_BIND_ADDR": "0.0.0.0:" + MailpitSMTP,
			// Any SMTP login is accepted (apps that always authenticate), and none is needed.
			"MP_SMTP_AUTH_ACCEPT_ANY":     "true",
			"MP_SMTP_AUTH_ALLOW_INSECURE": "true",
			"MP_MAX_MESSAGES":             "5000",
			"MP_DISABLE_VERSION_CHECK":    "true",
		},
		Health:        []string{"/mailpit", "readyz"},
		HealthTimeout: 60 * time.Second,
		Memory:        MailpitMemory,
	}}
}

// Open reads the sidecar's API through env.Sidecar, which it needs.
func (Mailpit) Open(ctx context.Context, env Env) (Provider, error) {
	if env.Sidecar == nil {
		return nil, fmt.Errorf("mailpit needs its sidecar")
	}
	return &mailpit{exec: env.Sidecar, domain: Domain(env.Config)}, nil
}

type mailpit struct {
	exec   func(ctx context.Context, name string, argv []string) (sandbox.ExecResult, error)
	domain string
}

func (m *mailpit) Create(ctx context.Context, runID, name string) (Inbox, error) {
	l, err := Local(runID, name)
	if err != nil {
		return Inbox{}, err
	}
	return Inbox{Name: name, Address: l + "@" + m.domain}, nil
}

// get reads one API path through the sidecar.
func (m *mailpit) get(ctx context.Context, path string) ([]byte, error) {
	res, err := m.exec(ctx, MailpitHost, []string{"wget", "-q", "-O", "-", mailpitAPI + path})
	if err != nil {
		return nil, fmt.Errorf("mailpit: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("mailpit: GET %s: exit %d: %s", path, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return res.Stdout, nil
}

type mailpitAddr struct{ Address string }

type mailpitSummary struct {
	ID          string
	From        mailpitAddr
	To, Cc, Bcc []mailpitAddr
	Subject     string
	Created     time.Time
}

func addrs(as []mailpitAddr) []string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, a.Address)
	}
	return out
}

func (m *mailpit) List(ctx context.Context, in Inbox, since time.Time) ([]Message, error) {
	var out []Message
	const page = 500
	for start := 0; ; start += page {
		b, err := m.get(ctx, "/messages?limit="+strconv.Itoa(page)+"&start="+strconv.Itoa(start))
		if err != nil {
			return nil, err
		}
		var resp struct {
			Total    int
			Messages []mailpitSummary
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, fmt.Errorf("mailpit: the message list: %w", err)
		}
		for _, s := range resp.Messages {
			if !Addressed(in.Address, addrs(s.To), addrs(s.Cc), addrs(s.Bcc)) || s.Created.Before(since) {
				continue
			}
			out = append(out, Message{ID: s.ID, Received: s.Created, From: s.From.Address, To: addrs(s.To), Cc: addrs(s.Cc), Subject: s.Subject})
		}
		if len(resp.Messages) < page || start+page >= resp.Total {
			break
		}
	}
	// Mailpit lists newest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

var mailpitID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (m *mailpit) Fetch(ctx context.Context, in Inbox, id string) (Message, error) {
	if !mailpitID.MatchString(id) {
		return Message{}, fmt.Errorf("mailpit: message ID %q: %w", id, ErrNotFound)
	}
	b, err := m.get(ctx, "/message/"+id)
	if err != nil {
		return Message{}, err
	}
	var s mailpitSummary
	if err := json.Unmarshal(b, &s); err != nil {
		return Message{}, fmt.Errorf("mailpit: message %s: %w", id, err)
	}
	raw, err := m.get(ctx, "/message/"+id+"/raw")
	if err != nil {
		return Message{}, err
	}
	msg, err := ParseRaw(raw)
	if err != nil {
		return Message{}, fmt.Errorf("mailpit: message %s: %w", id, err)
	}
	msg.ID, msg.Received = id, s.Created
	// Bcc'd recipients are in the envelope, not the headers: the inbox is added when Mailpit's
	// Bcc list holds it.
	if Addressed(in.Address, addrs(s.Bcc)) && !Addressed(in.Address, msg.To, msg.Cc) {
		msg.To = append(msg.To, in.Address)
	}
	return msg, nil
}

func (m *mailpit) Close(context.Context) error { return nil }
