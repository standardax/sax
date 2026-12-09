package sax

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// inboxReader is what Driver.Inbox and Setup.Inbox read an inbox through.
type inboxReader interface {
	Inbox(name string) (string, bool)
	InboxMessages(name string) ([]rec.Email, error)
}

// inboxOf is the run's inbox name; one the world doesn't declare panics, like other misuse in
// Drive and Reset. A read that fails is noted (note nil: it panics, failing Reset).
func inboxOf(h inboxReader, name, what string, note func(string)) *Inbox {
	addr, ok := h.Inbox(name)
	if !ok {
		panic("sax: " + what + ": no inbox " + strconv.Quote(name) + " in World.Inboxes")
	}
	return &Inbox{Address: addr, read: func() ([]rec.Email, error) { return h.InboxMessages(name) }, note: note}
}

// Messages returns the emails received so far, read from the inbox's provider now. A read that
// fails returns nothing: in Drive the run's notes say why; in Reset or Cleanup it panics.
func (i *Inbox) Messages() []Email {
	if i.read == nil {
		return nil
	}
	ms, err := i.read()
	if err != nil {
		msg := "reading the inbox " + i.Address + ": " + err.Error()
		if i.note == nil {
			panic("sax: " + msg)
		}
		i.note(msg)
		return nil
	}
	out := make([]Email, 0, len(ms))
	for _, m := range ms {
		out = append(out, emailOf(m))
	}
	return out
}

// emailOf is a recorded email as Check and Drive see it.
func emailOf(x rec.Email) Email {
	return Email{From: x.From, Subject: x.Subject, To: x.To, Text: x.Text, HTML: x.HTML, Links: x.Links, Header: cloneHeader(x.Header),
		Source: srcOf(x.Source, ""), Turn: x.Turn, At: x.At}
}

// InboxProvider chooses the provider of the suite's World.Inboxes: "mailpit" (the default; a
// local Mailpit beside the sandbox that catches mail the agent's code sends over SMTP to
// mailpit:1025, also in the agent's SMTP_HOST and SMTP_PORT) or "mailtrap" (Mailtrap's Email
// Sandbox, which catches mail sent through it; with its integration package,
// integrations/mailtrap), with settings after a ?:
// "mailtrap?sandbox=123&key=MY_MAILTRAP_TOKEN" (key is a secret reference, read on the host and
// never given to the agent). sax.lock (sax pin -inbox) and the -inbox flag take precedence.
// Mailosaur, MailSlurp and testmail.app are refused by name until they're built.
func InboxProvider(spec string) Option { return func(s *Suite) { s.inbox = spec } }

// inboxRefusals lists why a case's inboxes can't be served by the chosen provider on the chosen
// sandbox backend: an unknown or refused provider, settings it doesn't take, or a provider that
// needs a sidecar on a backend without them.
func inboxRefusals(c Case, spec string, b sandbox.Backend) []string {
	if len(c.World.Inboxes) == 0 {
		return nil
	}
	d, cfg, err := inbox.Lookup(spec)
	if err != nil {
		return []string{fmt.Sprintf("inboxes (%v)", err)}
	}
	if len(d.Sidecars(cfg)) > 0 && (b == nil || !b.Capabilities().Sidecars) {
		name := "the"
		if b != nil {
			name = "the " + b.Name()
		}
		return []string{fmt.Sprintf("inboxes (the %s inbox provider runs a sidecar, and %s sandbox backend has no sidecars)", d.Name(), name)}
	}
	return nil
}

// inboxFindings are validate's findings for what inboxRefusals refuses.
func inboxFindings(c Case, spec string, b sandbox.Backend) []string {
	var out []string
	for _, m := range inboxRefusals(c, spec, b) {
		out = append(out, fmt.Sprintf("%s: uses %s: a run refuses it", c.ID, m))
	}
	return out
}

// inboxNameFindings checks World.Inboxes' names: letters, digits and -, each once.
func inboxNameFindings(c Case) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range c.World.Inboxes {
		if _, err := inbox.Local("x", n); err != nil || n == "" {
			out = append(out, fmt.Sprintf("%s: World.Inboxes: the name %q: want letters, digits and -", c.ID, n))
		}
		if seen[strings.ToLower(n)] {
			out = append(out, fmt.Sprintf("%s: World.Inboxes: %q appears twice", c.ID, n))
		}
		seen[strings.ToLower(n)] = true
	}
	return out
}
