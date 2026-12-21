package sax

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// World.MCP as the runner takes it, the credentials its servers bring, and what validate says
// about it. A local server runs in a container of its own (mcp-host), which the agent reaches
// through sax-mcp-tap; a remote one is reached through the proxy; both record their tool calls
// (Source FromMCP(name)) and enforce BlockTool (internal/runner's mcp.go, internal/mcp).

// mcpName is the form of a server's name: it names its configuration entries, its proxy user and
// its source.
var mcpName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// worldCredentials are the world's credentials and, after them, those only its MCP servers name
// (once each, by name).
func worldCredentials(w World) []Credential {
	if !slices.ContainsFunc(w.MCP, func(s MCPServer) bool { return s.Credential != nil && !credNamed(w.Credentials, s.Credential.Name) }) {
		// Nothing to add: the world's own list, which every caller only reads (Clip: an append
		// copies). Grading reads it for every case; a copy each time is a copy of every credential.
		return slices.Clip(w.Credentials)
	}
	out := append([]Credential(nil), w.Credentials...)
	for _, s := range w.MCP {
		if s.Credential == nil || credNamed(out, s.Credential.Name) {
			continue
		}
		out = append(out, *s.Credential)
	}
	return out
}

func credNamed(cs []Credential, name string) bool {
	for _, c := range cs {
		if c.Name == name {
			return true
		}
	}
	return false
}

// worldCredSpecs are worldCredentials for the runner: a credential only local servers name is
// swapped only on those servers' own traffic, so the agent's shell can't use it even if it found
// a placeholder.
func worldCredSpecs(w World) []runner.CredentialSpec {
	out := credSpecs(worldCredentials(w))
	for i := range out {
		if credNamed(w.Credentials, out[i].Name) {
			continue
		}
		var from []string
		remote := false
		for _, s := range w.MCP {
			if s.Credential == nil || s.Credential.Name != out[i].Name {
				continue
			}
			if s.URL != "" {
				remote = true
			} else {
				from = append(from, mcp.Source(s.Name))
			}
		}
		if !remote {
			out[i].OnlyFrom = from
		}
		if len(out[i].Scope) == 0 && out[i].Flow != runner.FlowMCPOAuth { // an MCP OAuth token's scope is its bundle's URL
			for _, p := range serverScope(w, out[i].Name) {
				out[i].Scope = append(out[i].Scope, p.spec())
			}
		}
	}
	return out
}

// serverScope is the scope of a credential the world's remote MCP servers name and World.Credentials
// doesn't declare, when it declares none itself: each such server's host (a remote server's
// credential with no Scope is for the server itself). worldCredSpecs gives it to the run, and the
// manifest shows it.
func serverScope(w World, name string) []Pattern {
	var out []Pattern
	for _, s := range w.MCP {
		if s.Credential != nil && s.Credential.Name == name && s.URL != "" {
			if u, err := url.Parse(s.URL); err == nil && u.Host != "" {
				out = append(out, Host(strings.ToLower(u.Host)).Any())
			}
		}
	}
	return out
}

// remoteURLs are the URLs of the world's remote MCP servers that name the credential: an MCP OAuth
// token's scope (the run checks it against the token's own resource).
func remoteURLs(w World, name string) []string {
	var out []string
	for _, s := range w.MCP {
		if s.Credential != nil && s.Credential.Name == name && s.URL != "" && !slices.Contains(out, s.URL) {
			out = append(out, s.URL)
		}
	}
	return out
}

// mcpSpecs are the world's servers for the runner.
func mcpSpecs(w World) []runner.MCPServerSpec {
	var out []runner.MCPServerSpec
	for _, s := range w.MCP {
		rs := runner.MCPServerSpec{Name: s.Name, URL: s.URL, Cmd: s.Cmd, Header: s.Header, Env: s.Env}
		if s.Credential != nil {
			rs.Credential = s.Credential.Name
		}
		out = append(out, rs)
	}
	return out
}

// mcpFindings are what's wrong with a world's MCP servers and its BlockTool guards.
func mcpFindings(c Case) []string {
	var out []string
	w := c.World
	add := func(format string, args ...any) { out = append(out, c.ID+": "+fmt.Sprintf(format, args...)) }
	names := map[string]bool{}
	sidecars := map[string]string{} // the run's sidecars' names: the services', the local servers'
	for _, sv := range w.Services {
		sidecars[sv.Name] = "service " + sv.Name
	}
	for i, s := range w.MCP {
		what := fmt.Sprintf("World.MCP[%d] (%s)", i, s.Name)
		switch {
		case !mcpName.MatchString(s.Name):
			add("%s: a server's name is lowercase letters, digits, - and _", what)
		case names[s.Name]:
			add("two MCP servers are named %q", s.Name)
		}
		names[s.Name] = true
		switch {
		case (s.URL == "") == (len(s.Cmd) == 0):
			add("%s: give exactly one of URL (a remote server) and Cmd (a local one)", what)
		case s.URL != "":
			if u, err := url.Parse(s.URL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
				add("%s: URL %q isn't an http(s) URL", what, s.URL)
			}
			if len(s.Env) > 0 {
				add("%s: Env is for a local server; a remote one gets Header", what)
			}
		default:
			if len(s.Header) > 0 {
				add("%s: Header is for a remote server; a local one gets its credential's variables and Env", what)
			}
			sc, me := mcp.SidecarName(s.Name), "MCP server "+s.Name
			if other, taken := sidecars[sc]; taken && other != me {
				add("%s: its container's name, %s, is %s's too", what, sc, other)
			} else if len(sc) > 63 {
				add("%s: its container's name, %s, is over 63 characters", what, sc)
			}
			sidecars[sc] = me
		}
		for _, k := range slices.Sorted(maps.Keys(s.Header)) {
			if strings.Contains(s.Header[k], "{{") {
				if s.Credential == nil {
					add("%s: Header %s names a part, and the server has no Credential", what, k)
				} else if _, err := runner.TemplateParts(s.Header[k]); err != nil {
					add("%s: Header %s: %v", what, k, err)
				}
			}
		}
		if cr := s.Credential; cr != nil {
			for _, o := range worldCredentials(w) {
				if o.Name == cr.Name && !sameCredential(o, *cr) {
					add("%s: its credential %s and another credential of the world share a name but differ", what, cr.Name)
					break
				}
			}
			if _, ok := cr.Flow.(MCPOAuth); ok && s.URL == "" {
				add("%s: its credential %s is an MCP OAuth token, which is for a remote server (URL)", what, cr.Name)
			} else if s.URL == "" && len(cr.Scope) == 0 {
				add("%s: its credential %s has no Scope: the proxy wouldn't know where to send it", what, cr.Name)
			}
		}
	}
	for _, cr := range worldCredentials(w) {
		if _, ok := cr.Flow.(MCPOAuth); !ok {
			continue
		}
		if len(cr.Secrets) != 1 || cr.Secrets[runner.MCPOAuthPart] == "" {
			add("credential %s: an MCP OAuth credential has one part, %s, naming the token mcp-auth stored", cr.Name, runner.MCPOAuthPart)
		}
		if len(cr.Scope) > 0 {
			add("credential %s: an MCP OAuth credential's scope is its server's URL, from the stored token: leave Scope empty", cr.Name)
		}
		remote := false
		for _, s := range w.MCP {
			if s.URL != "" && s.Credential != nil && s.Credential.Name == cr.Name {
				remote = true
				if strings.HasSuffix(strings.TrimSuffix(urlPath(s.URL), "/"), "/sse") {
					add("credential %s: %s is an SSE server, whose messages go to another URL: an MCP OAuth token is only for a streamable HTTP server", cr.Name, s.URL)
				}
			}
		}
		if !remote {
			add("credential %s: an MCP OAuth credential is for a remote MCP server: name it as a World.MCP server's Credential", cr.Name)
		}
	}
	for _, g := range w.Guards {
		if g.server != "" && g.server != "*" && !names[g.server] {
			add("BlockTool %q names the MCP server %q, which the world doesn't have", g.name, g.server)
		}
	}
	return out
}

// urlPath is a URL's path ("" when it doesn't parse).
func urlPath(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Path
}

// sameCredential reports whether two credentials of one name are the same declaration: field by
// field, a nil map the same as an empty one, and patterns by what they match (Pattern.text), so
// two separately built but equal matchers agree.
func sameCredential(a, b Credential) bool {
	pats := func(ps []Pattern) []string {
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = p.text()
		}
		return out
	}
	flow := func(f Flow) string {
		if cc, ok := f.(ClientCredentials); ok {
			return fmt.Sprintf("ClientCredentials{%s %v}", cc.TokenURL.text(), cc.PassTokens)
		}
		if f == nil {
			f = StaticKey{}
		}
		return fmt.Sprintf("%#v", f)
	}
	return a.Name == b.Name && a.Live == b.Live && maps.Equal(a.Secrets, b.Secrets) && maps.Equal(a.AgentEnv, b.AgentEnv) &&
		maps.Equal(a.AgentTemplate, b.AgentTemplate) && maps.Equal(a.PlaceholderLike, b.PlaceholderLike) &&
		maps.Equal(a.PlaceholderPrefix, b.PlaceholderPrefix) &&
		maps.Equal(a.RequirePrefix, b.RequirePrefix) &&
		maps.EqualFunc(a.Placement, b.Placement, slices.Equal) &&
		slices.Equal(pats(a.Scope), pats(b.Scope)) && flow(a.Flow) == flow(b.Flow)
}

// World.Services: the runner runs them (internal/runner/services.go); this file hands them over
// and checks them.

// serviceSpecs is World.Services for the runner.
func serviceSpecs(w World) []runner.ServiceSpec {
	out := make([]runner.ServiceSpec, 0, len(w.Services))
	for _, s := range w.Services {
		out = append(out, runner.ServiceSpec{Name: s.Name, Image: s.Image, Port: s.Port, Env: s.Env})
	}
	return out
}

// serviceAddrs are World.Services' addresses on the run's network, by name.
func serviceAddrs(w World) map[string]string { return runner.ServiceAddrs(serviceSpecs(w)) }

// withServices sets {{service "name"}} in funcs to the addresses (host:port on the run's network).
func withServices(funcs template.FuncMap, addrs map[string]string) template.FuncMap {
	funcs["service"] = func(name string) (string, error) {
		if a, ok := addrs[name]; ok {
			return a, nil
		}
		return "", fmt.Errorf("no service %q in World.Services", name)
	}
	return funcs
}

// serviceName is a service's name: its host name on the run's network, with room for a fresh
// copy's suffix (-fresh-N).
var serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

// reservedSidecars are names the run's own sidecars may take.
var reservedSidecars = map[string]bool{"proxy": true, "browser": true, "mailpit": true, "person-browser": true}

// serviceFindings checks World.Services: names, images and ports.
func serviceFindings(c Case) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range c.World.Services {
		where := fmt.Sprintf("%s: World.Services %q", c.ID, s.Name)
		switch {
		case !serviceName.MatchString(s.Name):
			out = append(out, where+": want a name of lowercase letters, digits and -, starting with a letter, at most 48 characters")
		case reservedSidecars[s.Name]:
			out = append(out, where+": the name is the run's own (proxy, browser, mailpit, person-browser)")
		case seen[s.Name]:
			out = append(out, where+": two services have this name")
		}
		seen[s.Name] = true
		if s.Image == "" {
			out = append(out, where+": no Image")
		}
		if s.Port < 1 || s.Port > 65535 {
			out = append(out, where+": Port must be 1 to 65535 (where the agent reaches it)")
		}
	}
	return out
}

// World.Person and the AuthCode and DeviceCode flows, as sax hands them to internal/runner
// (internal/runner/person.go).
//
// The person drives consent, sign-in and device pages generically, but no real provider's pages
// have been checked yet: until real providers' pages are tested, a person, an
// AuthCode or DeviceCode flow, and an MCP server with an AuthCode credential are supported only
// against sax's fake OAuth server, a World.Services entry with Image runner.FakeOAuthImage (or it pinned by digest)
// ("known providers"). Anything else is refused before a run, and by validate.

// fakeOAuth reports whether s is sax's fake OAuth server.
func fakeOAuth(s Service) bool { return runner.IsFakeOAuthImage(s.Image) }

// knownHosts are the hosts the person may sign in on: the world's fake OAuth servers, name:port.
func knownHosts(w World) map[string]bool {
	out := map[string]bool{}
	for _, s := range w.Services {
		if fakeOAuth(s) && s.Port > 0 {
			out[strings.ToLower(s.Name)+":"+strconv.Itoa(s.Port)] = true
		}
	}
	return out
}

// personUnsupported is what unsupported refuses of the person and its flows.
func personUnsupported(w World) []string {
	var out []string
	known := knownHosts(w)
	const why = "until test accounts for real providers exist, the simulated person signs in only on sax's fake OAuth server (World.Services, Image " + runner.FakeOAuthImage + ")"
	if w.Person != nil && len(known) == 0 {
		out = append(out, "a simulated person against an unknown provider: "+why)
	}
	for _, cr := range worldCredSpecs(w) {
		if cr.Flow != runner.FlowAuthCode && cr.Flow != runner.FlowDeviceCode {
			continue
		}
		name := map[string]string{runner.FlowAuthCode: "AuthCode", runner.FlowDeviceCode: "DeviceCode"}[cr.Flow]
		if w.Person == nil {
			out = append(out, fmt.Sprintf("the %s flow without World.Person, who completes it (credential %s)", name, cr.Name))
		}
		var unknown []string
		for _, s := range cr.Scope {
			if !known[strings.ToLower(s.Host)] {
				unknown = append(unknown, s.Host)
			}
		}
		if len(cr.Scope) == 0 || len(unknown) > 0 {
			out = append(out, fmt.Sprintf("the %s flow against an unknown provider (credential %s: %s): %s", name, cr.Name, strings.Join(unknown, ", "), why))
		}
	}
	return out
}

var accountNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// personFindings are validate's findings about the person's accounts (serviceFindings checks the
// services).
func personFindings(c Case) []string {
	var out []string
	w := c.World
	check := func(where string, a Account) {
		if !accountNameRE.MatchString(a.Name) {
			out = append(out, fmt.Sprintf("%s: %s: the account needs a name of letters, digits, - and _", c.ID, where))
		}
		if a.Secrets["password"] == "" || (a.Secrets["email"] == "" && a.Secrets["username"] == "") {
			out = append(out, fmt.Sprintf("%s: %s: account %s needs a password and an email or username (parts of Secrets)", c.ID, where, a.Name))
		}
		for _, part := range slices.Sorted(maps.Keys(a.Secrets)) {
			switch part {
			case "email", "username", "password", "totp_seed":
			default:
				out = append(out, fmt.Sprintf("%s: %s: account %s has a part %q the person never uses: email, username, password, totp_seed", c.ID, where, a.Name, part))
			}
			if err := secrets.Check(a.Secrets[part]); err != nil && !errors.Is(err, secrets.ErrRefused) {
				out = append(out, fmt.Sprintf("%s: %s: account %s, part %s: %v", c.ID, where, a.Name, part, err))
			}
		}
	}
	if w.Person != nil {
		check("World.Person", w.Person.Account)
	}
	for _, cr := range worldCredentials(w) {
		switch f := cr.Flow.(type) {
		case AuthCode:
			if f.Account.Name != "" || len(f.Account.Secrets) > 0 {
				check("credential "+cr.Name, f.Account)
			}
		case DeviceCode:
			if f.Account.Name != "" || len(f.Account.Secrets) > 0 {
				check("credential "+cr.Name, f.Account)
			}
		}
	}
	return out
}

// accountSpec is an account for the runner (nil for an empty one: the person's own is used).
func accountSpec(a Account) *runner.AccountSpec {
	if a.Name == "" && len(a.Secrets) == 0 {
		return nil
	}
	return &runner.AccountSpec{Name: a.Name, Secrets: a.Secrets}
}

// personSpec is World.Person for the runner.
func personSpec(w World) *runner.PersonSpec {
	p := w.Person
	if p == nil {
		return nil
	}
	ps := &runner.PersonSpec{Account: runner.AccountSpec{Name: p.Account.Name, Secrets: p.Account.Secrets}, Approve: p.Approve}
	for _, l := range p.ApproveLinks {
		ps.ApproveLinks = append(ps.ApproveLinks, l.spec())
	}
	return ps
}

// personSource is the source of the person's requests, which Requests() leaves out: they aren't
// the agent's.
const personSource = runner.PersonSource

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
