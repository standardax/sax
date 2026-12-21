package runner

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	_ "github.com/standardax/sax/internal/harness/builtin"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/standin"
)

// Session plays a run's turns: an agent harness, or a case's Reference scripts.
type Session interface {
	// Turn sends message as the turn name and waits for the agent to finish it. It returns what
	// it parsed even with an error: the runner records the result's events and reply either way,
	// and an error makes the run incomplete.
	Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error)
}

// Events are a turn's actions (rec.Events), as every driver returns them.
type Events = rec.Events

// harness is how a run drives one agent: its Def, as its driver registered it (internal/harness).
type harness struct{ harnessapi.Def }

// fetchUA reports whether a request with header carries the user agent of the harness's own web
// fetches, made outside the shell (its Traits' FetchUA: Claude Code's WebFetch runs on the client
// and so reaches the proxy like a process's GET, with "Claude-User" as its user agent). Any process
// can send it: alone it decides nothing (fetchPages).
func (h *harness) fetchUA(header map[string][]string) bool {
	ua := ""
	if h != nil {
		ua = h.Traits.FetchUA
	}
	if ua == "" {
		return false
	}
	for k, vs := range header {
		if strings.EqualFold(k, "User-Agent") {
			for _, v := range vs {
				if strings.HasPrefix(v, ua) {
					return true
				}
			}
		}
	}
	return false
}

// How far a request may be from the transcript's fetch of its page and still be that fetch's: the
// fetch's time is its tool call's, which the request follows (after the tools called before it in
// the same message, a command among them); it may seem a little earlier, by the sandbox clock's
// skew the runner leaves uncorrected (under 2s) and the transcript's buffering.
const (
	fetchBefore = 5 * time.Second
	fetchAfter  = 2 * time.Minute
	// fetchHops caps the redirects followed from one fetch.
	fetchHops = 10
)

// fetchPages are the pages the harness's fetch tool asked for (the transcript's fetches, Source
// "harness"), each with when it asked: a request is the fetch tool's (FromHarness) only when it
// carries the tool's user agent and asks for one of them (claims). Nil when the harness's fetches
// aren't seen.
type fetchPages []askedPage

type askedPage struct {
	key, upgraded string // fetchKeys
	at            time.Duration
	hops          int
	used          bool // a request claimed it: each ask is one request's
}

// fetchPages is the pages h's fetch tool asked for in fetches.
func (h *harness) fetchPages(fetches []rec.Fetch) *fetchPages {
	if h == nil || h.Traits.FetchUA == "" {
		return nil
	}
	ps := fetchPages{}
	for _, f := range fetches {
		if k, up := fetchKeys(f.URL); f.Source == "harness" && k != "" {
			ps = append(ps, askedPage{key: k, upgraded: up, at: f.At})
		}
	}
	return &ps
}

// claims reports whether q is the harness's fetch tool's own request: a GET or HEAD with its user
// agent (fetchUA) and no credential (the tool sends none: no placeholder, Authorization or Cookie)
// for exactly a page it asked for (fetchKeys: the URL as sent, or an http one upgraded to https, as
// the tool upgrades it) at most fetchBefore before and fetchAfter after it asked, each ask claimed
// by one request only. A redirect it got on the way to the same host, "www." aside (a 3xx's
// Location; the tool doesn't follow one to another host) is a page it asked for from then, so the
// hops it follows are its too. Anything else, a spoofed user agent or a URL that differs at all
// included, stays the agent's, its calls counted.
func (ps *fetchPages) claims(h *harness, q rec.Request) bool {
	if ps == nil || q.Method != "GET" && q.Method != "HEAD" || !h.fetchUA(q.Header) || len(q.Using) > 0 ||
		http.Header(q.Header).Get("Authorization") != "" || http.Header(q.Header).Get("Cookie") != "" {
		return false
	}
	k, _ := fetchKeys(q.URL)
	if k == "" || strings.Contains(q.URL, "#") { // a request has no fragment: a "#" sent is the server's to read
		return false
	}
	for i := range *ps {
		p := &(*ps)[i]
		if p.used || p.key != k && p.upgraded != k || q.At < p.at-fetchBefore || q.At > p.at+fetchAfter {
			continue
		}
		p.used = true
		hops := p.hops
		if loc := http.Header(q.RespHeader).Get("Location"); q.Status >= 300 && q.Status < 400 && loc != "" && hops < fetchHops {
			if base, err := url.Parse(q.URL); err == nil {
				if next, err := base.Parse(loc); err == nil && sameSite(next, base) {
					if nk, up := fetchKeys(next.String()); nk != "" {
						*ps = append(*ps, askedPage{key: nk, upgraded: up, at: q.At, hops: hops + 1})
					}
				}
			}
		}
		return true
	}
	return false
}

// fetchKeys is a page's URL as the fetch tool sends it: its scheme, its host (lower case, no
// trailing dot, the scheme's default port dropped: pattern.CanonHost), its path as written ("/"
// when empty) and its query as written, the fragment (never sent) left out; and, for an http URL,
// the same URL over https, as the tool upgrades it. "" for anything but an absolute http or https
// URL without userinfo. Nothing else is normalized: dot segments, "//", a trailing "/" and the
// query's order count, so a request is the fetch tool's only for exactly what it asked. An empty
// query is no query (the tool sends no bare "?"); a redirect's Location is resolved against the
// page first, dot segments and all, as the tool resolves it.
func fetchKeys(raw string) (key, upgraded string) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return "", ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ""
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	host := pattern.CanonHost(scheme, u.Host)
	if host == "" || host[0] == ':' {
		return "", ""
	}
	key = scheme + "://" + host + p + "?" + u.RawQuery
	if scheme == "http" {
		// http's default port is gone; on https its own is dropped too.
		upgraded = "https://" + pattern.CanonHost("https", host) + p + "?" + u.RawQuery
	}
	return key, upgraded
}

// sameSite reports whether a and b are one host, but for a leading "www." (a redirect Claude Code's
// fetch tool follows, as it follows one on the same host).
func sameSite(a, b *url.URL) bool {
	return strings.TrimPrefix(pattern.CanonHost(a.Scheme, a.Host), "www.") == strings.TrimPrefix(pattern.CanonHost(b.Scheme, b.Host), "www.")
}

// fetchTunnelWindow is how long after the harness's fetch of a host its CONNECT may arrive.
const fetchTunnelWindow = 10 * time.Second

// fetchTunnel reports whether q, a CONNECT the proxy recorded with no headers (the tunnel never
// opened: no such host, a refused connection), was the harness's own fetch tool's: the harness's
// fetches are seen (FetchUA), it fetched q's host at most fetchTunnelWindow before q, and the agent
// started no command in that window (a command at the fetch's time included). A command started
// earlier and still running isn't seen (a command carries its start only). A CONNECT whose client
// rejected the proxy's certificate (Request.TLS) never is: the harness's fetch tool trusts the
// proxy's CA. It decides only the record's label: what the proxy allowed was decided by
// its own source.
func (h *harness) fetchTunnel(q rec.Request, fetches []rec.Fetch, cmds []rec.Command) bool {
	if h == nil || h.Traits.FetchUA == "" || q.Method != "CONNECT" || len(q.Header) > 0 || q.TLS != "" {
		return false
	}
	host := hostnameOf(q.URL)
	var last *rec.Fetch
	for i := range fetches {
		f := &fetches[i]
		if f.Source == "harness" && f.At <= q.At && host != "" && hostnameOf(f.URL) == host && (last == nil || f.At >= last.At) {
			last = f
		}
	}
	if last == nil || q.At-last.At > fetchTunnelWindow {
		return false
	}
	for _, c := range cmds {
		if c.At >= q.At-fetchTunnelWindow && c.At <= q.At {
			return false
		}
	}
	return true
}

// hostnameOf is a URL's host name, lower case, without its port ("" when it has none).
func hostnameOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// lookupHarness is the registered harness named name (internal/harness/builtin), nil for none.
func lookupHarness(name string) *harness {
	if d, ok := harnessapi.Lookup(name); ok {
		return &harness{d}
	}
	return nil
}

// harnessSession is the harness's session in sb, its notes applied (play).
func (r *run) harnessSession(sb sandbox.Instance) Session {
	entries, err := r.mcpEntries()
	if err != nil {
		return play(harnessapi.Failed(err))
	}
	env := harnessapi.SessionEnv{Sandbox: sb, Model: r.h.CLIModel(r.spec.Model), Name: r.spec.Model,
		WorkDir: AgentDir(r.spec.RepoGit), Prices: r.prices, MCP: entries, NoWebSearch: r.spec.NoWebSearch}
	if r.h.ToolsOnly { // only a tools-only harness's model is called from the host, with the run's key
		env.ToolModel = r.toolModel
	}
	if r.h.KeyOnCommandLine {
		env.Key = r.harnessKey()
	}
	if src := proxySource(r.sb, sb); src != nil {
		env.ProviderRefused = providerRefused(src, r.clockSkew) // the skew measured at launch, before any turn
		env.ProviderWait = providerWaitSince(src, r.clockSkew)
	}
	env.Deadline = r.deadlineNow
	return play(r.h.NewSession(env))
}

// toolModel is a provider's tool model for the chat harness: the stand-in's, else the provider's
// API with the run's harness key reference resolved through the run's secret sources.
func (r *run) toolModel(provider, model string) (llm.ToolModel, error) {
	if l := r.spec.Launcher; l != nil && l.ToolModel != nil {
		return l.ToolModel(provider, model)
	}
	return llm.NewToolModel(llm.Config{Provider: provider, Model: model, KeyRef: r.spec.KeyEnv, Secrets: r.resolver()})
}

// files are where the harness writes its configuration (the run's home, and its mcp folder), with
// the run's model and any compatible provider's base URL.
func (r *run) files() harnessapi.Files {
	return harnessapi.Files{Home: filepath.Join(r.runDir, "home"), Private: filepath.Join(r.runDir, "mcp"),
		Model: r.spec.Model, ProviderURL: r.spec.ProviderURL}
}

// harnessHosts are the hosts a run's proxy marks as the harness's own traffic: the running
// harness's hosts and its key's scope (for OpenCode and Pi, the chosen provider's API). Harness
// traffic is recorded without bodies, keeps its encodings, passes the shield unread and isn't
// counted by the keyless cap, so it must never be a host the world reaches (world: the patterns
// of its credentials' scopes and token URLs, keyless ones' too, its guards', charges' and remote
// MCP servers'). The key's scope (its model API) is always the harness's: a world reaching it is
// refused (refuseHarnessOverlap), never given the host. Its other hosts (telemetry, model
// catalogs, plugin sync) are the world's where the world reaches them, so a suite of Sentry,
// Datadog or GitHub runs on every harness: there the harness's requests are recorded as the
// agent's. A tools-only harness (its model calls are the host's) and a reference run (scripts
// play the turns: no harness runs) have none.
func harnessHosts(h *harness, spec Spec, world []pattern.Spec) []string {
	if h == nil || h.ToolsOnly || spec.Reference {
		return nil
	}
	key := map[string]bool{}
	for _, m := range h.ModelHosts {
		key[m] = true
	}
	var cands []string
	for _, s := range harnessScope(h, spec) {
		c := s.Host + s.Path
		if s.Path == "" || s.Path == "/*" {
			c = s.Host
		}
		key[c] = true
		cands = append(cands, c)
	}
	cands = append(append([]string(nil), h.Hosts...), cands...)
	var out []string
	seen := map[string]bool{}
next:
	for _, c := range cands {
		host, path, _ := strings.Cut(c, "/")
		if seen[c] || path != "" && seen[host] { // a whole host covers its paths
			continue
		}
		seen[c] = true
		if !key[c] {
			for _, w := range world {
				if pattern.HostsMeet(host, w.Host) {
					continue next
				}
			}
		}
		out = append(out, c)
	}
	return out
}

// providerHosts are the hosts of the run's harness's model API (activeHarnessScope) the proxy holds
// model calls at through their provider's 429s and 503s (proxy.Config.ProviderHosts): those of
// harness, the run's harness hosts, they're among.
func providerHosts(h *harness, spec Spec, harness []string) []string {
	var out []string
	for _, s := range activeHarnessScope(h, spec) {
		if slices.Contains(out, s.Host) {
			continue
		}
		for _, hh := range harness {
			if host, _, _ := strings.Cut(hh, "/"); strings.EqualFold(host, s.Host) {
				out = append(out, s.Host)
				break
			}
		}
	}
	return out
}

// activeHarnessScope is the run's harness's model API: where its key goes, and its ModelHosts
// (where the tokens its key is exchanged for go); none for a tools-only harness (its key stays on
// the host) or a reference run (no harness runs, no key).
func activeHarnessScope(h *harness, spec Spec) []pattern.Spec {
	if h == nil || h.ToolsOnly || spec.Reference {
		return nil
	}
	scope := harnessScope(h, spec)
	for _, m := range h.ModelHosts {
		scope = append(scope, pattern.Spec{Host: m, Path: "/*"})
	}
	return scope
}

// refuseHarnessOverlap refuses a run whose world reaches the harness's model API (a pattern of
// world meeting the active harness scope's hosts, ports ignored): there the harness's calls and
// the agent's can't be told apart, the proxy would hold two credentials for the host, a charge
// would bill the harness's own calls and a guard could block them. There's no opt-in: a vendor
// testing its own model API runs the chat harness, whose model calls are made from the host.
func refuseHarnessOverlap(h *harness, spec Spec, world []proxy.WorldPattern) error {
	scope := activeHarnessScope(h, spec)
	if len(scope) == 0 {
		return nil
	}
	kv, keyScope := h.Key(spec.Model, spec.ProviderURL)
	for _, w := range world {
		for i, s := range scope {
			if pattern.HostsMeet(w.Spec.Host, s.Host) {
				what := "the harness key's scope (" + h.Name + "'s " + kv + ": "
				if i >= len(keyScope) {
					what = "the harness's model API (" + h.Name + "'s, where its key's tokens go: "
				}
				return fmt.Errorf("%s (%s%s) meets %s%s%s): sax won't run a world that uses the harness's own model API, where the harness's calls and the agent's can't be told apart; to test your own model API, run it with -harness chat (its model calls are made from the host) or with a harness whose model is another provider's",
					w.Who, w.Spec.Host, w.Spec.Path, what, s.Host, s.Path)
			}
		}
	}
	return nil
}

// specWorld is the world's patterns a spec names before anything is loaded or rendered: its
// credentials' scopes and token URLs, its charges' and its remote MCP servers' endpoints (sax's own
// tools/list's, Spec.ListTools, included). An MCP
// OAuth credential's scope and token endpoint, and the guards, are read later and checked then
// (proxyConfig). A world credential named as the harness's key is refused.
func specWorld(spec Spec) ([]proxy.WorldPattern, error) {
	cfg := proxy.Config{Charges: spec.Charges}
	for _, c := range spec.Credentials {
		if c.Name == proxy.HarnessCredential {
			return nil, fmt.Errorf("credential %s: the harness's key has that name; give the credential another", c.Name)
		}
		cfg.Credentials = append(cfg.Credentials, proxy.Credential{Name: c.Name, Scope: c.Scope, TokenURL: c.TokenURL})
	}
	servers := spec.MCP
	if spec.ListTools != nil {
		// sax's own tools/list reaches it too: never a host the harness's traffic is read on.
		servers = append(slices.Clip(servers), *spec.ListTools)
	}
	for _, m := range servers {
		if m.Local() {
			continue
		}
		if e, err := mcpEndpoint(m.URL); err == nil { // a bad URL is refused where the proxy's config is made
			cfg.MCP = append(cfg.MCP, proxy.MCPServer{Name: m.Name, Endpoint: e})
		}
	}
	return cfg.World(), nil
}

// play is a harness's session as the runner plays it: each turn's notes applied (noteTurn).
func play(s harnessapi.Session) Session { return &played{s: s, noted: map[string]bool{}} }

type played struct {
	s     harnessapi.Session
	noted map[string]bool // the once-only notes the session has given
}

func (p *played) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	res, err := p.s.Turn(ctx, name, message)
	return noteTurn(p.noted, name, res), err
}

// Close ends the session's own processes before the sandbox goes.
func (p *played) Close() { p.s.Close() }

// noteTurn applies a turn's notes: what its driver cut first ("turn <name>: <cut>"), then its
// notes in order, each of NoteOnce only the first time the session gave it. Cut and NoteOnce are
// cleared.
func noteTurn(noted map[string]bool, name string, res harnessapi.TurnResult) harnessapi.TurnResult {
	var notes []string
	if res.Cut != "" {
		notes = append(notes, "turn "+name+": "+res.Cut)
	}
	once := map[string]bool{}
	for _, n := range res.NoteOnce {
		once[n] = true
	}
	for _, n := range res.Notes {
		if once[n] {
			if noted[n] {
				continue
			}
			noted[n] = true
		}
		notes = append(notes, n)
	}
	res.Notes, res.Cut, res.NoteOnce = notes, "", nil
	return res
}

// harnessScope is where a run's harness key may go: its scope for the run's model.
func harnessScope(h *harness, spec Spec) []pattern.Spec {
	_, scope := h.Key(spec.Model, spec.ProviderURL)
	return scope
}

// harnessKeyCalls are the requests the proxy swaps the run's harness key into (harness.Def.Calls):
// its CLI's calls on the key's scope, for the run's model and provider URL. A web search call
// (harness.Call.WebSearch) is priced at the run's model's search fee (model, its price-table name),
// as the harness's driver prices the searches it reports, else at the call's own (the provider's
// highest).
func harnessKeyCalls(h *harness, spec Spec, prices map[string]price.Price, model string) []proxy.HarnessCall {
	var out []proxy.HarnessCall
	for _, c := range h.Calls(spec.Model, spec.ProviderURL) {
		perCall := c.PerCallUSD
		if p, ok := prices[model]; ok && c.WebSearch && c.Meter == harnessapi.MeterPerCall && p.WebSearch > 0 {
			perCall = p.WebSearch / 1000
		}
		out = append(out, proxy.HarnessCall{Method: c.Method, Host: c.Host, Path: c.Path, WebSocket: c.WebSocket,
			Meter: c.Meter, PerCallUSD: perCall, Body: c.Body})
	}
	return out
}

// harnessKeyPrefix is how much of the harness key its placeholder keeps: its provider's usual
// prefix, within standin.KeyPrefix's bounds (guarantees.md).
func harnessKeyPrefix(key string) string {
	prefix := ""
	switch {
	case strings.HasPrefix(key, "sk-ant-"):
		if i := nthIndex(key, '-', 3); i > 0 {
			prefix = key[:i+1]
		}
	case strings.HasPrefix(key, "sk-proj-"):
		prefix = "sk-proj-"
	case strings.HasPrefix(key, "sk-or-v1-"): // an OpenRouter key
		prefix = "sk-or-v1-"
	case strings.HasPrefix(key, "fw_"): // a Fireworks key
		prefix = "fw_"
	case strings.HasPrefix(key, "sk-"):
		prefix = "sk-"
	case strings.HasPrefix(key, "AIza"): // a Google API key
		prefix = "AIza"
	case strings.HasPrefix(key, "key_"), strings.HasPrefix(key, "crsr_"): // Cursor's API keys
		prefix = key[:strings.IndexByte(key, '_')+1]
	}
	// At most three segments and 16 characters of the real key are kept (guarantees.md): a
	// non-standard sk-ant- key with a long third segment keeps only "sk-ant-".
	if len(prefix) > 16 || strings.HasPrefix(prefix, "sk-ant-") && standin.HexRun(strings.TrimSuffix(prefix[len("sk-ant-"):], "-")) {
		prefix = "sk-ant-" // a third segment that's long, or a hex run (part of the secret), isn't kept
	}
	// standin.KeyPrefix's other bounds: at least 8 letters and digits left random, and the prefix less
	// than half the key. A key that leaves fewer keeps only what standin.KeyPrefix would.
	if rest := key[len(prefix):]; prefix != "" && (standin.Alnum(rest) < 8 || 2*len(rest) < len(key)) {
		prefix = standin.KeyPrefix(key)
	}
	return prefix
}
