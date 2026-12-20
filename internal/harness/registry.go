package harness

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/sandbox"
)

// Default is the harness a run uses when it names none.
const Default = "claude-code"

// Defaults are a harness's built-in image, model and key variable ("" where it has none: Codex
// picks its own model). PickModel is the model its pick-study runs use when neither -model nor
// sax.lock names one ("" for Model): a cheaper one where Model would price a pick study out of
// reach (PickModel).
type Defaults struct {
	Image, Model, KeyEnv string
	PickModel            string
}

// Provider is one model provider a multi-provider harness runs on: the variable that names its key
// (the provider's usual one; the harness's WriteKey decides where the key is actually read from),
// and where the key may go.
type Provider struct {
	KeyVar string
	Scope  []Scope
	// Calls are the requests the key is swapped into (Call), each in Scope; a compatible
	// provider's are made from its base URL (CompatibleCalls).
	Calls []Call
	// Compatible is the API a provider at a base URL the run gives (-provider-url) speaks:
	// "openai" (chat completions) or "anthropic" (messages); "" for a provider at a fixed URL. Its
	// key's scope is the base URL's (ProviderScope), not Scope.
	Compatible string
}

// Scope is one place a harness's key may go: a host pattern and a path pattern, as the proxy's
// (pattern.Spec's Host and Path). A harness's key scope has no other constraint, so none can be
// dropped where it's made a pattern.Spec (Def.Key).
type Scope struct{ Host, Path string }

// Def is what a harness is, as its driver registers it (Register): everything sax needs to know
// about it besides how it plays a turn. A new harness gives at least its Name, Rank, Agent (true to
// be nameable by a run), CLI (the command its image runs, for its version), Defaults (its image,
// model and key variable), KeyVar and KeyScope (where its key may go) and Hosts (its own traffic,
// which the proxy marks as the harness's). A harness that runs on several model providers
// (OpenCode, Pi) gives Providers instead of KeyVar and KeyScope.
//
// The rule for a new field: Def holds what the runner and the proxy act on during a run (where
// keys go, which hosts are the harness's, what to write in its home, how to start a session);
// Traits holds what the readers of finished runs need (reports, studies, attribution of a fetch),
// a historical fact about a harness's old records included (PlainSearchedUnrecorded): code
// outside the drivers never names a harness (TestHarnessNamesOnlyInTable).
type Def struct {
	Name  string
	Rank  int  // orders the harnesses: Agents, and the order their hosts reach the proxy
	Agent bool // a harness a run may name (the reference scripts are chosen by Spec.Reference)
	CLI   string
	// Defaults are its built-in image, model and key variable.
	Defaults Defaults
	// KeyEnvFor, if set, is its key variable for a model ("" for the default's): chat's depends on
	// the model's provider.
	KeyEnvFor func(model string) string
	// ToolsOnly: its agent has only the world's MCP servers, reached through the tap, and no shell
	// (the chat harness). Its key stays on the host.
	ToolsOnly bool
	// SearchOff: its own web search can be turned off (Spec.NoWebSearch); NoSearch: it has none.
	SearchOff, NoSearch bool
	// SelfPriced: it reports its turns' cost in dollars (Claude Code), so it needs no price table.
	SelfPriced bool
	// ModelNaming, if set, says how a model is named for it when the name isn't a plain model's,
	// for -model's help: "is provider/model, e.g. …" (OpenCode, Pi), "provider follows the name:
	// …" (chat).
	ModelNaming string
	// PriceModel is the model it's known to use when none is asked for and it has no default of
	// its own (Codex chooses its own), for pricing a capped run before it starts.
	PriceModel string
	KeyVar     string  // the variable that names its key (in the agent's environment only with KeyInEnv)
	KeyScope   []Scope // where its key may be sent, as a real user's would be
	// KeyCalls are the requests its key is swapped into, each in KeyScope (Call): its CLI's model
	// calls and the CLI's own requests that carry the key, as recorded; the proxy refuses any
	// other request carrying the key's placeholder.
	KeyCalls []Call
	// ProviderTools are the provider-side tools (Tool*: tools the provider runs itself, reaching
	// hosts the proxy never sees) its model calls may declare, as recorded in use; the proxy refuses
	// a call declaring any other.
	ProviderTools []string
	// Providers, for a harness whose model names its provider (provider/model: OpenCode's and
	// Pi's), are the providers it may run on, by name: each one's key variable and scope stand in
	// for KeyVar and KeyScope. A model naming another provider is refused before the run.
	Providers map[string]Provider
	// ModelHosts are host patterns of its model API beyond its key's scope: where the tokens its
	// key is exchanged for go (Cursor's *.cursor.sh, beside the exchange its key alone reaches).
	// Each must be one of Hosts. Like the key's scope, a world reaching them is refused, and they
	// stay the harness's.
	ModelHosts []string
	// Hosts are its own traffic (model APIs, model catalogs, telemetry, plugin sync), "host" or
	// "host/path", which the proxy marks as the harness's in its own runs only; its key's scope is
	// added to them. A world reaching the key's scope is refused; one reaching another of these
	// hosts takes it from the harness for the run (the runner's harnessHosts).
	Hosts []string
	// State are the harness's own files under the agent's home (slash-separated, relative to
	// it): binary stores redaction can't clean. They're left out of the home snapshot and
	// removed from the run's home before the run folder is kept.
	State []string
	// ProviderNames are, for a multi-provider harness, its own names of providers where they
	// differ from sax's.
	ProviderNames map[string]string
	// APIModel, if set, is a model's name in its provider's API where the harness names it
	// otherwise (agy's), for a pick study's memory baseline.
	APIModel func(model string) string
	// Traits are what sets it apart for the code that reads its runs (checks, pick studies,
	// reports, the runner's attribution), read by name (Of).
	Traits Traits
	// CheckModel, if set, refuses a model the harness can't use (chat's: one whose provider can't
	// be told from its name). A multi-provider harness's models are checked against Providers.
	CheckModel func(model string) error

	// What it does for a run: an agent harness has NewSession, the rest none of these.

	// WriteHome, if set, writes the harness's configuration for the run (its settings) into the
	// agent's home before the sandbox starts, beside the skills.
	WriteHome func(f Files) error
	// Where the harness reads its own key, so the agent's shell doesn't see it (a driver of an
	// agent with a shell gives exactly one of these three, KeyWays; guarantees.md, "Credential
	// isolation"):
	//
	// WriteKey writes the run's key (its placeholder) into the harness's own configuration in the
	// agent's home, where it reads it as a signed-in user's agent does: the runner then leaves
	// the key's variable out of the agent's environment. KeyOnCommandLine: its session puts the
	// key (SessionEnv.Key) on its own command line, and the variable is left out too. KeyInEnv:
	// it reads its key only from its variable, which stays in the agent's environment; it's the
	// run's note saying so.
	WriteKey         func(f Files, key string) error
	KeyOnCommandLine bool
	KeyInEnv         string
	// WriteMCP writes its configuration of the world's MCP servers before the sandbox starts,
	// giving any mounts it needs (nil: it can't be given MCP servers, and a case with them is
	// refused).
	WriteMCP func(f Files, servers []MCPServer) ([]sandbox.Mount, error)
	// NewSession is its session for a run, which plays the run's turns.
	NewSession func(env SessionEnv) Session
}

var (
	mu       sync.RWMutex
	registry []Def // by Rank
)

// Register adds a harness, from its driver's init. It panics on a duplicate name or rank, or a
// malformed Def: a host that matches too much ("*", a bare top-level domain, "*.<one label>", in
// Hosts or a provider's scope), a key scope host none of Hosts matches, a state path that's
// absolute or leaves the home, or a tools-only harness with a CLI.
func Register(d Def) {
	d = d.clone() // the caller's slices and maps stay the caller's, checked and kept as they are now
	if err := check(d); err != nil {
		panic("harness.Register: " + err.Error())
	}
	mu.Lock()
	defer mu.Unlock()
	for _, o := range registry {
		if o.Name == d.Name || o.Rank == d.Rank {
			panic(fmt.Sprintf("harness.Register: %s and %s share a name or a rank (%d)", d.Name, o.Name, d.Rank))
		}
	}
	registry = append(registry, d)
	sort.SliceStable(registry, func(i, j int) bool { return registry[i].Rank < registry[j].Rank })
}

// check is Register's refusal of a malformed Def.
func check(d Def) error {
	if d.Name == "" {
		return fmt.Errorf("a harness with no name")
	}
	for _, h := range d.Hosts {
		host, _, _ := strings.Cut(h, "/")
		if broadHost(host) {
			return fmt.Errorf("%s: host %q matches too much", d.Name, h)
		}
	}
	for _, s := range d.KeyScope {
		if broadHost(s.Host) {
			return fmt.Errorf("%s: key scope %q matches too much", d.Name, s.Host)
		}
		covered := false
		for _, h := range d.Hosts {
			host, _, _ := strings.Cut(h, "/")
			covered = covered || pattern.HostMatch(host, s.Host)
		}
		if !covered {
			return fmt.Errorf("%s: key scope %q isn't one of its hosts", d.Name, s.Host)
		}
	}
	if err := checkCalls(d.Name, d.KeyScope, d.KeyCalls); err != nil {
		return err
	}
	for _, m := range d.ModelHosts {
		if broadHost(m) || !slices.Contains(d.Hosts, m) {
			return fmt.Errorf("%s: model host %q matches too much or isn't one of its hosts", d.Name, m)
		}
	}
	// A provider's scope need not be among Hosts: the runner adds the chosen provider's scope to
	// the run's harness hosts (harnessHosts), as it adds KeyScope, so it's checked only for breadth.
	for name, p := range d.Providers {
		if p.KeyVar == "" {
			return fmt.Errorf("%s: provider %s has no key variable", d.Name, name)
		}
		for _, s := range p.Scope {
			if broadHost(s.Host) {
				return fmt.Errorf("%s: provider %s's scope %q matches too much", d.Name, name, s.Host)
			}
		}
		if p.Compatible == "" {
			if err := checkCalls(d.Name+"'s provider "+name, p.Scope, p.Calls); err != nil {
				return err
			}
		}
	}
	for _, rel := range d.State {
		c := path.Clean(rel)
		if rel == "" || path.IsAbs(c) || c == "." || c == ".." || strings.HasPrefix(c, "../") {
			return fmt.Errorf("%s: state path %q isn't inside the home", d.Name, rel)
		}
	}
	if d.ToolsOnly && d.CLI != "" {
		return fmt.Errorf("%s: a tools-only harness runs no CLI", d.Name)
	}
	// An agent with no session couldn't play a run; a behavior on a name no run can choose is
	// never used.
	if d.Agent && d.NewSession == nil {
		return fmt.Errorf("%s: an agent harness with no NewSession", d.Name)
	}
	if !d.Agent && (d.NewSession != nil || d.WriteHome != nil || d.WriteMCP != nil) {
		return fmt.Errorf("%s: a behavior for a harness no run can name", d.Name)
	}
	// Where the key goes: at most one way, and none for a harness with no shell (a tools-only
	// harness's key stays on the host). Every driver gives one (harnesstest's contract checks it).
	if n := d.KeyWays(); n > 1 || (n > 0 && (!d.Agent || d.ToolsOnly)) {
		return fmt.Errorf("%s: WriteKey, KeyOnCommandLine and KeyInEnv: at most one, and only for an agent with a shell", d.Name)
	}
	return nil
}

// KeyWays is how many of WriteKey, KeyOnCommandLine and KeyInEnv d gives: one for every agent
// harness with a shell.
func (d Def) KeyWays() int {
	n := 0
	for _, set := range []bool{d.WriteKey != nil, d.KeyOnCommandLine, d.KeyInEnv != ""} {
		if set {
			n++
		}
	}
	return n
}

// Unregister removes a harness: for tests that register their own.
func Unregister(name string) {
	mu.Lock()
	defer mu.Unlock()
	registry = slices.DeleteFunc(registry, func(d Def) bool { return d.Name == name })
}

// broadHost reports whether a host pattern matches too much to be a harness's own: "*", a bare
// top-level domain ("com"), or a wildcard over one ("*.com"). It can't tell a public suffix
// ("*.co.uk"): the routing golden and review guard the rest.
func broadHost(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	h = strings.TrimPrefix(h, "*.")
	return h == "" || h == "*" || !strings.Contains(h, ".")
}

// all is every registered harness, by Rank. It panics with none: a binary that never linked
// internal/harness/builtin would otherwise answer every question about harnesses wrongly.
func all() []Def {
	mu.RLock()
	defer mu.RUnlock()
	if len(registry) == 0 {
		panic("no harness is registered: import github.com/standardax/sax/internal/harness/builtin")
	}
	return slices.Clone(registry) // Register sorts, and Unregister compacts, the registry in place
}

// All is every registered harness, by Rank, agents and not: copies, so no caller can change what
// another reads.
func All() []Def {
	var out []Def
	for _, d := range all() {
		out = append(out, d.clone())
	}
	return out
}

// Lookup is the harness named name, a copy.
func Lookup(name string) (Def, bool) {
	for _, d := range all() {
		if d.Name == name {
			return d.clone(), true
		}
	}
	return Def{}, false
}

// clone is d with its own copies of everything a caller could change: its hosts, key scope,
// state, providers and their scopes, and provider names.
func (d Def) clone() Def {
	d.Hosts, d.State, d.ModelHosts = slices.Clone(d.Hosts), slices.Clone(d.State), slices.Clone(d.ModelHosts)
	d.KeyScope, d.KeyCalls = slices.Clone(d.KeyScope), slices.Clone(d.KeyCalls)
	d.Traits.StateVars = slices.Clone(d.Traits.StateVars)
	if d.Providers != nil {
		ps := make(map[string]Provider, len(d.Providers))
		for name, p := range d.Providers {
			ps[name] = Provider{KeyVar: p.KeyVar, Scope: slices.Clone(p.Scope), Calls: slices.Clone(p.Calls), Compatible: p.Compatible}
		}
		d.Providers = ps
	}
	d.ProviderNames = maps.Clone(d.ProviderNames)
	return d
}

// CLIModel is a run's model as the harness's CLI names it: for provider/model, its provider's
// name in that harness (ProviderNames), then the model ID.
func (d Def) CLIModel(model string) string {
	p, ok := ProviderOf(model)
	if _, known := d.Providers[p]; !ok || !known {
		return model
	}
	name := p
	if n := d.ProviderNames[p]; n != "" {
		name = n
	}
	return name + "/" + ModelID(model)
}

// lookup is Lookup as a pointer, nil for none.
func lookup(name string) *Def {
	if d, ok := Lookup(name); ok {
		return &d
	}
	return nil
}

// Agents are the harnesses a run may name, by Rank.
func Agents() []string {
	var out []string
	for _, d := range all() {
		if d.Agent {
			out = append(out, d.Name)
		}
	}
	return out
}

// AgentList is Agents as a choice, for messages: "claude-code, codex, agy, opencode, pi or chat".
func AgentList() string {
	a := Agents()
	if len(a) < 2 {
		return strings.Join(a, "")
	}
	return strings.Join(a[:len(a)-1], ", ") + " or " + a[len(a)-1]
}

// CLI is the command a harness's image runs, for reading its version: "" for a harness with none
// (chat, whose loop runs on the host), whose version isn't probed.
func CLI(name string) (string, bool) {
	if d := lookup(name); d != nil && d.Agent {
		return d.CLI, true
	}
	return "", false
}

// DefaultsOf is a harness's built-in defaults: Claude Code's for "" or a name it doesn't know.
func DefaultsOf(name string) Defaults {
	if d := lookup(name); d != nil && d.Agent {
		return d.Defaults
	}
	if d := lookup(Default); d != nil {
		return d.Defaults
	}
	return Defaults{}
}

// PickModel is the model harness name's pick-study runs ask for: model when one is chosen (-model,
// else sax.lock's), else the harness's PickModel; "" when neither, for the caller's usual default.
func PickModel(name, model string) string {
	if d := lookup(name); model == "" && d != nil && d.Agent {
		return d.Defaults.PickModel
	}
	return model
}

// PriceModel is the model a harness's run is priced as: "" for one that reports its own cost in
// dollars (Claude Code), else model, its default model, or the model it's known to choose when
// none is asked for (Codex's).
func PriceModel(name, model string) string {
	d := lookup(name)
	switch {
	case d == nil || !d.Agent || d.SelfPriced:
		return ""
	case model != "":
		return model
	case d.Defaults.Model != "":
		return d.Defaults.Model
	}
	return d.PriceModel
}

// PriceName is the name prices prices d's run of model under, before the run: "" for a harness
// that reports its own cost (Claude Code) or isn't an agent. The model is the one asked for, else
// d's default, else the one it's known to choose (Codex's). A tools-only harness's (chat's) loses
// its provider prefix ("anthropic:"). A harness whose model names its provider (OpenCode, Pi) is
// priced under provider/model when the table has it, else under the model ID alone: Anthropic's
// and OpenAI's models are priced under their own names, for every harness. A model is never
// stripped to nothing, so a malformed one stays unpriced rather than unnamed.
func (d Def) PriceName(model string, prices map[string]price.Price) string {
	if !d.Agent || d.SelfPriced {
		return ""
	}
	model = cmp.Or(model, d.Defaults.Model, d.PriceModel)
	if d.ToolsOnly {
		if _, bare := llm.ProviderOf(model); bare != "" {
			model = bare
		}
	}
	if d.Providers == nil {
		return model
	}
	if _, ok := prices[model]; ok {
		return model
	}
	return cmp.Or(ModelID(model), model)
}

// KeyEnv is a harness's default key variable for a model: chat's is its provider's.
func KeyEnv(name, model string) string {
	if d := lookup(name); d != nil && d.Agent && d.KeyEnvFor != nil {
		if k := d.KeyEnvFor(model); k != "" {
			return k
		}
	}
	return DefaultsOf(name).KeyEnv
}

// WebSearch is a harness's own web search in a run that asks for it off (off) or doesn't: "off"
// when it has none (chat) or it's turned off, "on" when it stays (agy has no switch).
func WebSearch(name string, off bool) string {
	d := lookup(name)
	if d == nil || d.NoSearch || (off && d.SearchOff) {
		return "off"
	}
	return "on"
}

// APIModel is model's name in its provider's API, for a harness that names it otherwise (agy's
// "gemini-4-neon-medium" is the API's "gemini-4-neon"); "" for any other.
func APIModel(name, model string) string {
	if d := lookup(name); d != nil && d.APIModel != nil {
		return d.APIModel(model)
	}
	return ""
}

// ToolsOnly reports whether a harness's agent has only the world's MCP servers (chat): no shell,
// no files.
func ToolsOnly(name string) bool {
	d := lookup(name)
	return d != nil && d.ToolsOnly
}

// CheckModel refuses a model a harness can't use: for OpenCode and Pi, one that doesn't name a
// provider sax runs them on (provider/model); for the others, what their CheckModel refuses.
func CheckModel(name, model string) error {
	d := lookup(name)
	if d != nil && d.Providers != nil {
		if p, ok := ProviderOf(model); !ok || d.Providers[p].KeyVar == "" || ModelID(model) == "" {
			return fmt.Errorf("the %s harness's model is provider/model, with the provider one of %s (e.g. anthropic/claude-sonnet-5-5): %q names none of them",
				d.Name, strings.Join(d.ProviderList(), ", "), model)
		}
		return nil
	}
	if d == nil || d.CheckModel == nil {
		return nil
	}
	return d.CheckModel(model)
}

// KeyVars are the variables every harness reads its key from.
func KeyVars() []string {
	var out []string
	add := func(v string) {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, d := range all() {
		add(d.KeyVar)
		for _, p := range d.ProviderList() {
			add(d.Providers[p].KeyVar)
		}
	}
	return out
}

// Key is the harness's key variable and the key's scope for model: its provider's, for a
// multi-provider harness (a compatible provider's scope is its base URL's, base: ProviderScope).
func (d Def) Key(model, base string) (string, []pattern.Spec) {
	if d.Providers != nil {
		if p, ok := ProviderOf(model); ok {
			if pr, ok := d.Providers[p]; ok {
				if pr.Compatible != "" {
					return pr.KeyVar, ProviderScope(base)
				}
				return pr.KeyVar, specs(pr.Scope)
			}
		}
		return "", nil
	}
	return d.KeyVar, specs(d.KeyScope)
}

// specs is scopes as the proxy's patterns, a new slice (nil for nil).
func specs(scopes []Scope) []pattern.Spec {
	if scopes == nil {
		return nil
	}
	out := make([]pattern.Spec, len(scopes))
	for i, s := range scopes {
		out[i] = pattern.Spec{Host: s.Host, Path: s.Path}
	}
	return out
}

// ProviderList is a multi-provider harness's providers, in order, for messages.
func (d Def) ProviderList() []string {
	var out []string
	for p := range d.Providers {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// ProviderOf is the provider a provider/model names, and whether it names one.
func ProviderOf(model string) (string, bool) {
	p, _, ok := strings.Cut(model, "/")
	return p, ok && p != ""
}

// ProviderScope is where a compatible provider's key may go: the base URL's host and everything
// under its path (nil for a URL with no host). CheckProviderURL refuses any URL whose scope could
// read wider than it's written.
func ProviderScope(base string) []pattern.Spec {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil
	}
	return []pattern.Spec{{Host: pattern.CanonHost(u.Scheme, u.Host), Path: strings.TrimSuffix(u.Path, "/") + "/*"}}
}

// CheckProviderURL checks a compatible provider's base URL (-provider-url) for a run of harness
// name on model: required for a model whose provider is Compatible and refused for any other on a
// multi-provider harness, an absolute https URL with no credentials, query or fragment.
func CheckProviderURL(name, model, base string) error {
	d := lookup(name)
	compat := ""
	if d != nil && d.Providers != nil {
		if p, ok := ProviderOf(model); ok {
			compat = d.Providers[p].Compatible
		}
	}
	switch {
	case compat == "" && (base == "" || d == nil || d.Providers == nil):
		return nil // a URL given for a run of several harnesses is for the ones that take it
	case compat == "":
		return fmt.Errorf("-provider-url is for an openai-compatible/ or anthropic-compatible/ model on opencode or pi, not %s on %s", model, name)
	case base == "":
		return fmt.Errorf("the model %s is at a base URL the run gives: add -provider-url https://…", model)
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return fmt.Errorf("-provider-url %q: give the API's base URL as https://host/path, with no credentials, query or fragment", base)
	}
	// The key's scope is the URL's host and path as written (ProviderScope): no form the proxy
	// could read otherwise (escapes, dot segments) and no * (a pattern's wildcard) may widen it.
	segs := strings.Split(u.Path, "/")
	if u.Opaque != "" || u.RawPath != "" || strings.ContainsAny(base, "%*\\;") || strings.Contains(u.Host, "..") ||
		slices.Contains(segs, "..") || slices.Contains(segs, ".") {
		return fmt.Errorf("-provider-url %q: give the base URL plainly, with no escapes, dot segments, ; or *", base)
	}
	// The host is a public DNS name, and any port a number in range written in full: the proxy's
	// scope then names exactly the host the harness calls. No IP literal in any spelling (127.0.0.1,
	// 2130706433, 0x7f000001, [::1]) and no localhost: the key is never handed to this machine, a
	// private network or the cloud's metadata service by an address. A DNS name is at least two
	// labels whose last (the top-level domain) is letters, as every real one is; what a name
	// resolves to is the proxy's to refuse (internal/netguard) when it dials.
	if !publicHostName(u.Hostname()) || u.Host != u.Hostname() && !validPort(u.Host, u.Hostname(), u.Port()) {
		return fmt.Errorf("-provider-url %q: give the API's public host name (not an IP address or localhost), and a port from 1 to 65535 if any", base)
	}
	return nil
}

// dnsNameRE is a DNS name of at least two labels whose last is letters (or an IDN's xn-- form):
// never an IP address in any of the spellings resolvers accept (dotted, octal, hex, one number).
var dnsNameRE = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?\.)+([A-Za-z]{2,63}|xn--[A-Za-z0-9-]{1,59})$`)

// publicHostName reports whether name is a DNS name (dnsNameRE) that isn't localhost or under it.
func publicHostName(name string) bool {
	n := strings.ToLower(name)
	return dnsNameRE.MatchString(name) && n != "localhost" && !strings.HasSuffix(n, ".localhost")
}

// validPort reports whether host is name:port with port a number from 1 to 65535.
func validPort(host, name, port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && host == name+":"+port && n >= 1 && n <= 65535 && port[0] != '0'
}

// ModelID is a provider/model's model ID.
func ModelID(model string) string {
	_, m, _ := strings.Cut(model, "/")
	return m
}
