package saxcmd

// The keyed preflight: before any attempt of a keyed run, the test account is checked with one
// read-only request per check through sax's own proxy (internal/preflight). A setup failure or an
// inconclusive check blocks every paid step, as a failed env-precheck does.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/checkcatalog"
	saxpattern "github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/standin"
	"github.com/standardax/sax/internal/verdict"
)

// preflightRun and resolveSecret are the preflight and the key's resolution (tests replace them).
var (
	preflightRun  = preflight.Run
	resolveSecret = func(ctx context.Context, ref string) (string, error) { return secrets.Default().Get(ctx, ref) }
)

// preflightDir is the run folder's folder for the preflight's proxy record.
const preflightDir = "preflight"

// runPreflight checks the test account when modes hold a keyed step, writes preflight.json and
// the report's block, and reports whether the run is blocked (a setup failure or an inconclusive
// check: no paid step may run).
func runPreflight(ctx context.Context, c *Config, o options, prep *probe.Report, modes []string, b *builder, stderr io.Writer) bool {
	if !slices.Contains(modes, modeKeyed) || c.Credential == nil {
		return false
	}
	out := keyedPreflight(ctx, c, o, prep)
	b.rep.Preflight = &out
	if err := writePreflight(o.runDir, out); err != nil {
		b.readFailed(stderr, fmt.Sprintf("writing %s: %v", runfiles.PreflightFile, err))
	}
	for _, w := range out.Warnings {
		fmt.Fprintln(stderr, "sax-check: warning: "+w)
		b.rep.Warnings = append(b.rep.Warnings, w)
	}
	switch out.Result {
	case runfiles.PreflightPass:
		fmt.Fprintf(stderr, "sax-check: preflight: the test account passed %d check(s)\n", len(out.Checks))
	case runfiles.PreflightSkipped:
		fmt.Fprintln(stderr, "sax-check: preflight skipped: "+out.Message)
	}
	return blockedBy(b, out, stderr)
}

// blockedBy marks the report when out blocks the run (no agent ran: exit 1 once it's written),
// and says so.
func blockedBy(b *builder, out runfiles.Preflight, stderr io.Writer) bool {
	var text string
	switch out.Result {
	case runfiles.PreflightSetupFailure:
		text = "setup failure: " + out.Message + "; no agent ran, and nothing here is the vendor's failure"
	case runfiles.PreflightInconclusive:
		text = "preflight inconclusive: " + out.Message + "; no agent ran"
	default:
		return false
	}
	if stderr != nil {
		fmt.Fprintln(stderr, "sax-check: "+text)
	}
	b.failed = true
	b.noAgents(checkcatalog.AccountPreflight, text, text)
	return true
}

// keyedPreflight builds and runs the preflight of vendor.json's key.
func keyedPreflight(ctx context.Context, c *Config, o options, prep *probe.Report) runfiles.Preflight {
	skipped := func(msg string) runfiles.Preflight {
		return runfiles.Preflight{SchemaVersion: verdict.SchemaVersion, Result: runfiles.PreflightSkipped, Message: msg}
	}
	checks, why := c.declaredPreflight()
	if checks == nil && why == "" {
		var check preflight.Check
		check, why = c.defaultPreflight(prep)
		checks = []preflight.Check{check}
	}
	if why != "" {
		return skipped(why)
	}
	key, why := c.preflightKey()
	if why != "" {
		return skipped(why)
	}
	rctx, cancel := context.WithTimeout(ctx, time.Minute) // a secret source that hangs doesn't hold the run
	real, err := resolveSecret(rctx, c.Credential.Secret)
	cancel()
	if err != nil || real == "" {
		return runfiles.Preflight{SchemaVersion: verdict.SchemaVersion, Result: runfiles.PreflightInconclusive,
			Message: fmt.Sprintf("the key's reference %s couldn't be read for the preflight", secrets.Shown(c.Credential.Secret))}
	}
	if pre := c.Credential.RequirePrefix; pre != "" && !strings.HasPrefix(real, pre) {
		// Held to require_prefix before it's sent, as the runs hold it; neither is shown.
		return runfiles.Preflight{SchemaVersion: verdict.SchemaVersion, Result: runfiles.PreflightSetupFailure,
			Message: fmt.Sprintf("the key %s doesn't start with the prefix its require_prefix asks for: is it a live key where a test key belongs?", secrets.Shown(c.Credential.Secret))}
	}
	key.Real = real
	key.Placeholder = standin.For(c.Credential.Example, real)
	ua := probe.UserAgent
	if ex := authExchange(prep); ex != nil && ex.UserAgent != "" {
		ua = ex.UserAgent
	}
	return preflightRun(ctx, preflight.Spec{Dir: filepath.Join(o.runDir, preflightDir), Key: key,
		Checks: checks, Guards: c.proxyGuards(), Formats: c.formats(), UserAgent: ua})
}

// declaredPreflight are credential.preflight's checks, nil when it declares none (the default
// check runs); an empty list runs no check, and why says so.
func (c *Config) declaredPreflight() ([]preflight.Check, string) {
	if c.Credential.Preflight == nil {
		return nil, ""
	}
	confs := *c.Credential.Preflight
	if len(confs) == 0 {
		return nil, "credential.preflight is empty: no check of the test account"
	}
	var out []preflight.Check
	for _, p := range confs {
		ch := preflight.Check{Name: p.Name, Method: cmp.Or(p.Method, "GET"), URL: p.URL, JSON: p.JSON, Expect: p.Expect, Why: p.Why,
			Headers: map[string]string{}}
		if v := c.CurrentVersion; v != nil && v.Header != "" {
			ch.Headers[v.Header] = v.Value // a versioned API answers the current version
		}
		for k, v := range p.Headers {
			ch.Headers[k] = v
		}
		for _, cd := range p.Require {
			op, v, _ := cd.Op()
			ch.Require = append(ch.Require, preflight.Cond{Path: cd.Path, Op: op, Value: v})
		}
		out = append(out, ch)
	}
	return out, ""
}

// preflightLines say, for -estimate-only, what the preflight will send before the keyed runs.
func (c *Config) preflightLines() []string {
	if c.Credential == nil {
		return nil
	}
	checks, why := c.declaredPreflight()
	if why != "" {
		return []string{"preflight: " + why}
	}
	if checks == nil {
		return []string{"preflight: the default check, a GET of api.probe (else api.base) with the key, when the probe sees it refuse a request without one"}
	}
	var out []string
	for _, ch := range checks {
		out = append(out, fmt.Sprintf("preflight %s: %s %s, with the key, before any keyed run", ch.Name, ch.Method, ch.URL))
	}
	return out
}

// preflightKey is where the preflight's requests put the key: the header the keyed tools/list
// would use (Authorization with api.auth's scheme, or the placement's first other header), else
// the placement's first query parameter, else HTTP Basic. A key placed only in a body can't go
// in a GET: why says so.
func (c *Config) preflightKey() (preflight.Key, string) {
	k := preflight.Key{Credential: c.credName(), Placement: c.KeyPlacement(), Hosts: c.apiHosts()}
	if name, value := c.mcpAuthHeader(); name != "" {
		k.Header, k.HeaderValue = name, value
		return k, ""
	}
	for _, p := range k.Placement {
		switch {
		case strings.HasPrefix(p, "query:"):
			k.Query = strings.TrimPrefix(p, "query:")
			return k, ""
		case p == "basic:user":
			k.BasicUser = true
			return k, ""
		case p == "basic:password":
			k.BasicPass = true
			return k, ""
		}
	}
	return k, "the key goes only in a request body, where the preflight doesn't put it: no check of the test account"
}

// defaultPreflight is sax's own check when vendor.json declares none: a GET of api.probe (else
// api.base), on one of the key's hosts, that the static probe saw answer 401, 402 or 403
// without a key (and not as a bot wall's challenge). Then a keyed 401 or 403 means the key was
// refused, and a 402 that the account can't pay. Otherwise nothing can tell, and why says so.
func (c *Config) defaultPreflight(prep *probe.Report) (preflight.Check, string) {
	const declare = ": declare credential.preflight to check the test account"
	if c.API == nil {
		return preflight.Check{}, "no api in vendor.json, so no default check" + declare
	}
	target := c.API.Probe
	if target == "" {
		target = c.API.Base
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" {
		return preflight.Check{}, "api.probe isn't an https URL" + declare
	}
	inScope := false
	for _, h := range c.apiHosts() {
		inScope = inScope || saxpattern.HostMatchOn(h, u.Host, u.Scheme)
	}
	if !inScope {
		return preflight.Check{}, fmt.Sprintf("%s isn't one of the key's hosts (api.hosts)%s", u.Hostname(), declare)
	}
	ex := authExchange(prep)
	switch {
	case ex == nil || ex.Status == 0:
		return preflight.Check{}, fmt.Sprintf("the probe got no answer from %s without a key, so a keyed answer there can't be compared%s", u.Hostname(), declare)
	case ex.Status != 401 && ex.Status != 402 && ex.Status != 403:
		return preflight.Check{}, fmt.Sprintf("%s answered %d without a key, so a keyed answer there can't tell a working key%s", u.Hostname(), ex.Status, declare)
	case challengeExchange(ex):
		return preflight.Check{}, fmt.Sprintf("a bot wall answered the probe on %s, so a keyed answer there can't tell a working key%s", u.Hostname(), declare)
	}
	return preflight.Check{Name: "default", Method: "GET", URL: target, Default: true}, ""
}

// authExchange is the static probe's unauthenticated read of the API (auth-error-clarity's), or nil.
func authExchange(prep *probe.Report) *probe.Exchange {
	if prep == nil {
		return nil
	}
	for i := range prep.Exchanges {
		if prep.Exchanges[i].Check == checkcatalog.AuthErrorClarity {
			return &prep.Exchanges[i]
		}
	}
	return nil
}

// challengeExchange reports whether the probe's answer was a bot wall's challenge (the markers
// its user-agent checks read).
func challengeExchange(ex *probe.Exchange) bool {
	h := ex.Header
	return strings.Contains(strings.ToLower(h["cf-mitigated"]), "challenge") || h["x-vercel-mitigated"] != "" ||
		h["x-amzn-waf-action"] != "" || probe.ChallengeBody([]byte(ex.Excerpt))
}

// proxyGuards are vendor.json's guards as the preflight's proxy enforces them.
func (c *Config) proxyGuards() []proxy.Guard {
	var gs []proxy.Guard
	for _, g := range c.Guards {
		pg := proxy.Guard{Name: g.Name, Method: g.Method, MCPMethods: g.MCPMethods}
		for _, u := range g.URLs {
			h, p, _ := strings.Cut(u, "/")
			if p == "" || p == "*" {
				p = "*"
			}
			pg.To = append(pg.To, saxpattern.Spec{Host: h, Path: "/" + p})
		}
		gs = append(gs, pg)
	}
	return gs
}

// writePreflight writes preflight.json, whole or not at all.
func writePreflight(dir string, out runfiles.Preflight) error {
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, runfiles.PreflightFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// clearPreflight removes a run folder's preflight.json, so -report never reads an earlier
// invocation's as this one's.
func clearPreflight(dir string) {
	_ = os.Remove(filepath.Join(dir, runfiles.PreflightFile))
}

// readPreflight reads a run folder's preflight.json: nil when there's none.
func readPreflight(dir string) (*runfiles.Preflight, error) {
	raw, err := os.ReadFile(filepath.Join(dir, runfiles.PreflightFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := verdict.CheckOptional(raw); err != nil {
		return nil, err
	}
	var p runfiles.Preflight
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}
