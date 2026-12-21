package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
)

// HarnessKey is what the harness's key (the HarnessCredential credential) may be used for: only
// its CLI's calls get the real key (Calls), and any other request on the harness's hosts carrying
// the key's placeholder is refused (rec.RefusedHarnessCall), never sent. A config with a harness
// credential needs it.
type HarnessKey struct {
	Calls []HarnessCall `json:"calls"`
	// Phased: the key is used only while the host's file (HostSpendFile) says the session is on
	// (HostSpend.HarnessKey), never before it (Prepare) or after it (the exercise, Grade).
	Phased bool `json:"phased,omitempty"`
	// CapUSD caps the harness's model spend as the proxy meters it (harnessmeter.go), from every
	// process in the sandbox: once its metered calls have spent it (or one couldn't be metered),
	// every later metered call is refused. 0: metered, no cap.
	CapUSD float64 `json:"cap_usd,omitempty"`
	// Closed: every metered call is refused (a suite's budget with nothing left), whatever CapUSD.
	Closed bool `json:"closed,omitempty"`
	// Prices are the models' prices by the names the provider's API uses (sax's table), and
	// Ceiling the price of a model they lack: the table's highest rates.
	Prices  map[string]HarnessPrice `json:"prices,omitempty"`
	Ceiling HarnessPrice            `json:"ceiling"`
	// ProviderTools are the provider-side tool families (Tool*) the harness's model calls may
	// declare: a call declaring any other (providerTools) is refused, rec.RefusedHarnessTool.
	ProviderTools []string `json:"provider_tools,omitempty"`
}

// The values of HostSpend.HarnessKey.
const (
	HarnessKeyOn  = "on"
	HarnessKeyOff = "off"
)

// HarnessCall is one request the harness's key is swapped into (harness.Call): Method to Host
// at Path, exactly, or with one {param} for the start of one segment up to the rest of its text. WebSocket calls are upgrades, and
// every other call must not be one. Meter is how its response's spend is read ("" bills nothing).
type HarnessCall struct {
	Method     string  `json:"method"`
	Host       string  `json:"host"`
	Path       string  `json:"path"`
	WebSocket  bool    `json:"websocket,omitempty"`
	Meter      string  `json:"meter,omitempty"`
	PerCallUSD float64 `json:"per_call_usd,omitempty"`
	// Body is the API whose request body an unmetered call carries (a Meter* name but
	// MeterPerCall: a token count's), read before the key goes into it as a metered call's is for
	// provider-side tools and content the provider would fetch itself; "" for a call whose body
	// isn't a model API's.
	Body string `json:"body,omitempty"`
}

// The meters a harness call may have (harness.Meter*).
const (
	MeterAnthropic       = "anthropic"
	MeterOpenAIResponses = "openai-responses"
	MeterOpenAIChat      = "openai-chat"
	MeterGemini          = "gemini"
	MeterPerCall         = "per-call"
)

var meters = []string{"", MeterAnthropic, MeterOpenAIResponses, MeterOpenAIChat, MeterGemini, MeterPerCall}

// bodyAPIs are the APIs an unmetered call's body may be read as (HarnessCall.Body).
var bodyAPIs = []string{MeterAnthropic, MeterOpenAIResponses, MeterOpenAIChat, MeterGemini}

// validateHarness checks the harness key's calls: a config with a harness credential needs at
// least one, each a GET or POST on a host the credential's scope names, with a plain path and a
// known meter; a config without one has none.
func (c *Config) validateHarness() error {
	var cred *Credential
	for i := range c.Credentials {
		if c.Credentials[i].Name == HarnessCredential {
			cred = &c.Credentials[i]
		}
	}
	switch {
	case cred == nil && c.Harness != nil && len(c.Harness.Calls) > 0:
		return fmt.Errorf("config: harness calls without a %s credential", HarnessCredential)
	case cred == nil:
		return nil
	case c.Harness == nil || len(c.Harness.Calls) == 0:
		return fmt.Errorf("config: the %s credential has no calls: its key would go anywhere in its scope", HarnessCredential)
	case c.Harness.Phased && c.HostSpendFile == "":
		return fmt.Errorf("config: a phased harness key needs host_spend_file")
	}
	if err := c.Harness.validateMeter(); err != nil {
		return err
	}
	for _, t := range c.Harness.ProviderTools {
		if !slices.Contains(ToolFamilies, t) {
			return fmt.Errorf("config: harness provider tool %q isn't one of %v", t, ToolFamilies)
		}
	}
	for _, hc := range c.Harness.Calls {
		what := fmt.Sprintf("config: harness call %s %s%s", hc.Method, hc.Host, hc.Path)
		if hc.Method != "GET" && hc.Method != "POST" || hc.WebSocket && hc.Method != "GET" {
			return fmt.Errorf("%s: the method must be GET or POST, and a WebSocket's GET", what)
		}
		if err := pattern.CheckHost(hc.Host); err != nil || hc.Host == "" || strings.Contains(hc.Host, "*") {
			return fmt.Errorf("%s: the host must be one name", what)
		}
		if err := checkCallPath(hc.Path); err != nil {
			return fmt.Errorf("%s: %v", what, err)
		}
		if !slices.Contains(meters, hc.Meter) || (hc.Meter == MeterPerCall) != (hc.PerCallUSD > 0) || hc.PerCallUSD < 0 {
			return fmt.Errorf("%s: meter %q with a per-call price of %v", what, hc.Meter, hc.PerCallUSD)
		}
		if hc.Body != "" && (hc.Meter != "" || hc.WebSocket || hc.Method != "POST" || !slices.Contains(bodyAPIs, hc.Body)) {
			return fmt.Errorf("%s: body %q: only an unmetered call's, one of %v", what, hc.Body, bodyAPIs)
		}
		in := false
		probe := hc.Path
		if i, j := strings.Index(probe, "{"), strings.Index(probe, "}"); i >= 0 && j > i {
			probe = probe[:i] + "p" + probe[j+1:]
		}
		for _, s := range cred.Scope {
			if _, ok := s.Match(hc.Host, probe, nil); ok {
				in = true
			}
		}
		if !in {
			return fmt.Errorf("%s: not in the %s credential's scope", what, HarnessCredential)
		}
	}
	return nil
}

// checkCallPath refuses a call path that isn't plain (harness.CheckCallPath's rule).
func checkCallPath(p string) error {
	switch {
	case !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "%?#\\;*"):
		return fmt.Errorf("the path must be absolute, with no escapes, query, fragment or \"*\"")
	case path.Clean(p) != p:
		return fmt.Errorf("the path must be plain, with no dot or empty segments")
	}
	open := strings.Count(p, "{")
	if open > 1 || open != strings.Count(p, "}") {
		return fmt.Errorf("the path may hold one {param}")
	}
	if open == 1 {
		i, j := strings.Index(p, "{"), strings.Index(p, "}")
		if p[i-1] != '/' || j < i+2 || strings.Contains(p[i:j], "/") {
			return fmt.Errorf("the path's {param} must start a segment")
		}
	}
	return nil
}

// harnessCall is the harness call a request is, or nil: the agent's own (not a sidecar's, the
// browser's, the person's or the static probe's), its method with no header overriding it, a
// WebSocket upgrade exactly when the call is one, over HTTPS (or to this machine or the run's own
// services, where real values go over plain HTTP too), on the call's host, at a path written
// plainly as sent (no escapes, ";", dot or empty segments: read as the call's by every server)
// that the call's path matches.
func (p *Proxy) harnessCall(e *entry, r *http.Request, ws bool) *HarnessCall {
	if p.cfg.Harness == nil || e.source != "" || e.strict || e.u.RawPath != "" || rawPath(r) != e.u.Path || !plainPath(e.u.Path) ||
		e.scheme != "https" && !p.localHost(e.host) {
		return nil
	}
	// A header a server could read as the request's method (Google's APIs honor
	// X-HTTP-Method-Override) would make a call another request.
	for _, h := range overrideHeaders {
		if len(headerValues(e.orig, h)) > 0 {
			return nil
		}
	}
	method := r.Method
	for i := range p.cfg.Harness.Calls {
		c := &p.cfg.Harness.Calls[i]
		if c.Matches(method, e.scheme, e.host, e.u.Path, ws) {
			return c
		}
	}
	return nil
}

// Matches reports whether a request is the call: its method, a WebSocket upgrade exactly when
// the call is one, on its host (pattern.HostMatchOn's rule for ports), at a plain path (no
// empty, "." or ".." segment; escapes are the caller's to refuse) the call's path matches.
func (c HarnessCall) Matches(method, scheme, host, p string, ws bool) bool {
	return c.Method == method && c.WebSocket == ws && pattern.HostMatchOn(c.Host, host, scheme) && plainPath(p) && callPathMatch(c.Path, p)
}

// plainPath reports whether p is an absolute path with no empty, "." or ".." segment.
func plainPath(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) == p
}

// callPathMatch matches a call's path pattern (HarnessCall.Path) against a plain path: exactly, or
// with its {param} standing for a non-empty run of letters, digits, ".", "_" and "-".
func callPathMatch(pat, p string) bool {
	i, j := strings.Index(pat, "{"), strings.Index(pat, "}")
	if i < 0 || j < i {
		return p == pat
	}
	pre, post := pat[:i], pat[j+1:]
	if !strings.HasPrefix(p, pre) || !strings.HasSuffix(p, post) || len(p) < len(pre)+len(post)+1 {
		return false
	}
	return modelSegment(p[len(pre) : len(p)-len(post)])
}

// modelSegment reports whether s is a model's name as a path segment holds it: letters, digits,
// ".", "_" and "-".
func modelSegment(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// inHarnessScope reports whether e is in the harness key's scope: where its real key could be
// swapped.
func (p *Proxy) inHarnessScope(e *entry) bool {
	return slices.ContainsFunc(p.sec.scoped(e.scheme, e.host, e.u.Path, e.q, e.source), func(c *cred) bool { return c.Name == HarnessCredential })
}

// callBody is a harness call's JSON body's top-level fields, decoded from its Content-Encoding
// (gzip, deflate, br, zstd): false when the body isn't whole in the head (past swapLimit), can't
// be decoded, isn't one JSON object, or names a field twice in any case (servers differ on which
// one counts).
func callBody(e *entry) (map[string]json.RawMessage, bool) {
	if e.rest != nil || e.readErr != nil {
		return nil, false
	}
	b, ok := decodeRequest(e.orig, e.head, swapLimit)
	if !ok {
		return nil, false
	}
	return callFields(b)
}

// callFields is a JSON object's top-level fields, by their names lowercased: false for anything but
// one object, or one naming a field twice in any case.
func callFields(b []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return nil, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		k = strings.ToLower(k)
		if _, dup := out[k]; dup {
			return nil, false
		}
		out[k] = v
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

// requestMaxOut is the most output tokens a model call's body asks for: Anthropic's and Chat
// Completions' max_tokens (max_completion_tokens), the Responses API's max_output_tokens, Gemini's
// generationConfig.maxOutputTokens; 0 when it names none.
func requestMaxOut(f map[string]json.RawMessage) int64 {
	var n int64
	for _, k := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		var v int64
		if json.Unmarshal(f[k], &v) == nil {
			n = max(n, v)
		}
	}
	for _, k := range []string{"generationconfig", "generation_config"} {
		if g, ok := callFields(f[k]); ok {
			for _, gk := range []string{"maxoutputtokens", "max_output_tokens"} {
				var v int64
				if json.Unmarshal(g[gk], &v) == nil {
					n = max(n, v)
				}
			}
		}
	}
	return n
}

// startsBackgroundWork reports whether a Responses call may start work that outlives its answer
// (OpenAI's background mode, which keeps spending after the run): a body that can't be read for
// it, or one whose "background" is anything but false or null.
func startsBackgroundWork(e *entry) bool {
	f, ok := callBody(e)
	if !ok {
		return true
	}
	v, ok := f["background"]
	if !ok {
		return false
	}
	s := string(bytes.TrimSpace(v))
	return s != "false" && s != "null"
}

// harnessKeyOn reports whether the harness's key may be used now: always, unless it's phased
// (HarnessKey.Phased); then only once the host's file says the session is on, and never again once
// it said off (latched) or can't be read.
func (p *Proxy) harnessKeyOn() bool {
	if p.cfg.Harness == nil || !p.cfg.Harness.Phased {
		return true
	}
	p.harnessKeyMu.Lock()
	defer p.harnessKeyMu.Unlock()
	if p.harnessKeyEnded {
		return false
	}
	h, ok := p.host.read()
	if ok && h.HarnessKey == HarnessKeyOff {
		p.harnessKeyEnded = true
	}
	return ok && h.HarnessKey == HarnessKeyOn
}
