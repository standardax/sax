// Package inbox is sax's test inboxes: World.Inboxes, through a provider chosen per suite
// (sax.InboxProvider), per run (-inbox) or by sax.lock. A provider makes an address for each of a
// run's inboxes, lists what arrived at it and fetches each message whole; the runner turns messages
// into the record's emails.
//
// A provider runs on the host. Its key is a secret reference resolved there (internal/secrets),
// never given to the agent. A provider may need sidecars on the run's private network (Mailpit,
// a local mail server); the runner starts them before Reset and reaches them only through the
// sandbox backend, so nothing is published on the host.
//
// Adapters: mailpit (the default; a local Mailpit sidecar that catches SMTP from the sandbox) and
// mailtrap (Mailtrap's Email Sandbox API). Mailosaur, MailSlurp and testmail.app are refused by
// name until an account exists to build and check them against.
package inbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/optin"
	"github.com/standardax/sax/internal/sandbox"
)

// Inbox is one of a run's inboxes.
type Inbox struct {
	Name    string // the world's name for it: "agent", "customer"
	Address string // the address mail is sent to
	Ref     string // the provider's own reference, if it needs one
}

// Message is one email. List fills ID, Received and whatever the provider's listing has; Fetch
// fills everything.
type Message struct {
	ID       string
	Received time.Time
	From     string // the address alone
	To, Cc   []string
	Subject  string
	Text     string
	HTML     string
	// Header is the message's headers, canonical keys.
	Header      map[string][]string
	Attachments []Attachment
}

// Attachment is an attachment as the record keeps it: never its content.
type Attachment struct {
	Name        string
	ContentType string
	Size        int64
	SHA256      string // hex
}

// Provider is an inbox provider opened for one run, on the host. The runner creates every inbox
// before Reset, lists and fetches whenever Drive looks at the record and once when the session
// ends, and fetches each message once; a failure is a note in the run, not an error. Its errors
// never carry its key.
type Provider interface {
	// Create makes the run's inbox name and gives its address, unique to the run.
	Create(ctx context.Context, runID, name string) (Inbox, error)
	// List is the messages that arrived at in since that time (the zero time: all of them),
	// oldest first, with at least their ID and Received.
	List(ctx context.Context, in Inbox, since time.Time) ([]Message, error)
	// Fetch is one message whole: from, to, cc, subject, text, HTML, headers, and attachments by
	// name, size and SHA-256 (never their content).
	Fetch(ctx context.Context, in Inbox, id string) (Message, error)
	// Close releases what Open took. The run's sidecars are stopped after it.
	Close(ctx context.Context) error
}

// Env is what a provider gets when it's opened for a run.
type Env struct {
	// Config is the provider spec's settings: "mailtrap?sandbox=123" gives sandbox=123.
	Config url.Values
	// Secret resolves a secret reference on the host (a variable name, op://, gcpsm://); what it
	// returns is redacted from the run's records.
	Secret func(ctx context.Context, ref string) (string, error)
	// Setting resolves a reference to a value that isn't secret (an account's numeric ID): read as
	// Secret is, but never redacted ("" with no error when it has no value). nil: Secret is used.
	Setting func(ctx context.Context, ref string) (string, error)
	// Sidecar runs a command in one of the provider's sidecars (nil when it has none).
	Sidecar func(ctx context.Context, name string, argv []string) (sandbox.ExecResult, error)
	// Endpoint, in tests, replaces a hosted provider's API base URL.
	Endpoint string
}

// Driver is a provider's kind. Drivers register by name (Register): Mailpit from this package's
// init, others from their integration's package, which a suite links by importing it.
type Driver interface {
	// Name is the provider's name in a spec ("mailpit", "mailtrap").
	Name() string
	// Check refuses settings the provider doesn't take, before a run (no network).
	Check(cfg url.Values) error
	// Sidecars are what the provider needs on the run's private network (nil for none). A
	// provider with sidecars is refused on a sandbox backend without Capabilities.Sidecars.
	Sidecars(cfg url.Values) []sandbox.Sidecar
	// SMTP is the host:port in the sandbox that mail for the inboxes is sent to ("" for none:
	// mail reaches the provider some other way).
	SMTP(cfg url.Values) string
	// Receives says, in a sentence, what mail reaches the provider's inboxes.
	Receives() string
	// Open opens the provider for one run, after its sidecars have started. Its key is a secret
	// reference resolved through env.Secret, on the host; it reaches a sidecar only through
	// env.Sidecar.
	Open(ctx context.Context, env Env) (Provider, error)
}

// Default is the provider when none is chosen.
const Default = "mailpit"

var (
	regMu   sync.Mutex
	drivers = map[string]Driver{}
	refused = map[string]string{
		"mailosaur":    "Mailosaur (receivable addresses on its own domain) needs an account: not built yet",
		"mailslurp":    "MailSlurp (receivable inboxes through its API) needs an account: not built yet",
		"testmail":     "testmail.app (receivable namespace addresses) needs an account: not built yet",
		"testmail.app": "testmail.app (receivable namespace addresses) needs an account: not built yet",
	}
)

// unlinked are the providers an integration package provides, by its name (integrations/<name>):
// one it didn't register is refused with the import line.
var unlinked = map[string]string{"mailtrap": "mailtrap"}

// Register adds a driver; a name registered twice panics (Unregister it first). Only this module
// can call it (the package is internal).
func Register(d Driver) {
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := drivers[d.Name()]; dup {
		panic("inbox: driver " + d.Name() + " registered twice")
	}
	drivers[d.Name()] = d
}

// Unregister removes a driver (for tests).
func Unregister(name string) {
	regMu.Lock()
	defer regMu.Unlock()
	delete(drivers, name)
}

// Registered reports whether a driver is registered (an integration's Register is idempotent
// with it).
func Registered(name string) bool {
	regMu.Lock()
	defer regMu.Unlock()
	return drivers[name] != nil
}

// Usage is the providers for a flag's help: the registered ones, then those an unlinked
// integration provides, with the integration each needs.
func Usage() string {
	return strings.Join(Names(), ", ") + optin.Usage(nil, unlinked, Registered, "")
}

// Names are the registered drivers' names, sorted.
func Names() []string {
	regMu.Lock()
	defer regMu.Unlock()
	return slices.Sorted(maps.Keys(drivers))
}

// RefusedError is a provider sax knows of and refuses.
type RefusedError struct{ Name, Why string }

// Error names the provider and why it's refused.
func (e *RefusedError) Error() string {
	return fmt.Sprintf("the inbox provider %s is refused: %s", e.Name, e.Why)
}

// Parse splits a provider spec, name[?key=value&…], into its name and settings.
func Parse(spec string) (string, url.Values, error) {
	if spec == "" {
		spec = Default
	}
	name, query, _ := strings.Cut(spec, "?")
	cfg, err := url.ParseQuery(query)
	if err != nil {
		return "", nil, fmt.Errorf("inbox provider %q: %w", spec, err)
	}
	return name, cfg, nil
}

// Lookup is the driver a spec names, with its settings checked ("" for the default).
func Lookup(spec string) (Driver, url.Values, error) {
	name, cfg, err := Parse(spec)
	if err != nil {
		return nil, nil, err
	}
	regMu.Lock()
	d := drivers[name]
	why, isRefused := refused[name]
	regMu.Unlock()
	if d == nil {
		if isRefused {
			return nil, nil, &RefusedError{Name: name, Why: why}
		}
		if pkg := unlinked[name]; pkg != "" {
			return nil, nil, &optin.Error{What: "the inbox provider " + name, Package: pkg}
		}
		return nil, nil, fmt.Errorf("unknown inbox provider %q: %s", name, strings.Join(Names(), ", "))
	}
	if err := d.Check(cfg); err != nil {
		return nil, nil, fmt.Errorf("inbox provider %s: %w", name, err)
	}
	return d, cfg, nil
}

// CheckKeys refuses settings outside allowed.
func CheckKeys(cfg url.Values, allowed ...string) error {
	for k := range cfg {
		ok := false
		for _, a := range allowed {
			ok = ok || a == k
		}
		if !ok {
			if len(allowed) == 0 {
				return fmt.Errorf("it takes no settings, and %q was given", k)
			}
			return fmt.Errorf("unknown setting %q (it takes %s)", k, strings.Join(allowed, ", "))
		}
	}
	return nil
}

var localPart = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Local is the local part an inbox's address uses for a run: <name>-<runid>, lowercased. An
// inbox name outside letters, digits and - is refused.
func Local(runID, name string) (string, error) {
	l := strings.ToLower(name + "-" + runID)
	if !localPart.MatchString(l) || len(l) > 64 {
		return "", fmt.Errorf("inbox name %q: want letters, digits and -", name)
	}
	return l, nil
}

// DefaultDomain is the domain of a run's inbox addresses when the provider spec doesn't choose one
// (domain=). It's a reserved name (.test, RFC 2606), so mail to it can never reach a real person,
// and it names no tool: an address a wording hands the agent says nothing of who's measuring.
const DefaultDomain = "example.test"

// reservedTLDs are the top-level domains RFC 2606 and RFC 6761 keep from the internet: a domain=
// setting must end in one, so no inbox address can reach a real mailbox.
var reservedTLDs = []string{".test", ".example", ".invalid", ".localhost"}

var domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]+$`)

// Domain is the domain a provider's settings choose for addresses without one of the provider's
// own: domain=, else DefaultDomain.
func Domain(cfg url.Values) string {
	if d := cfg.Get("domain"); d != "" {
		return d
	}
	return DefaultDomain
}

// CheckDomain refuses a domain= setting that isn't a lowercase name under a reserved top-level
// domain (shop.test, mail.example).
func CheckDomain(cfg url.Values) error {
	if len(cfg["domain"]) > 1 {
		return fmt.Errorf("domain is given %d times: give it once", len(cfg["domain"]))
	}
	d := cfg.Get("domain")
	if d == "" {
		return nil
	}
	if !domainRE.MatchString(d) || len(d) > 253 {
		return fmt.Errorf("domain %q: want a lowercase domain name such as shop.test", d)
	}
	for _, tld := range reservedTLDs {
		if strings.HasSuffix(d, tld) {
			return nil
		}
	}
	return fmt.Errorf("domain %q: want a reserved domain (under %s), which mail can't leave", d, strings.Join(reservedTLDs, ", "))
}

// ErrNotFound is a message a provider doesn't have.
var ErrNotFound = errors.New("no such message")

// Addressed reports whether addr is among the recipients (case-insensitive).
func Addressed(addr string, rcpts ...[]string) bool {
	for _, rs := range rcpts {
		for _, r := range rs {
			if strings.EqualFold(strings.TrimSpace(r), addr) {
				return true
			}
		}
	}
	return false
}
