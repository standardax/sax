// Package proxy is sax's forward proxy: the agent's sandbox sends all its traffic through it.
// It terminates TLS with a per-run CA, records every request and response (credentials as
// placeholders or substitutes, never real values), swaps credential placeholders for real values
// on requests to each credential's scope, substitutes OAuth tokens it sees issued, and blocks
// requests that match a guard.
package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/hostnet"
	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// Flows a credential can have.
const (
	FlowStatic            = "static"
	FlowClientCredentials = "client_credentials"
	FlowSigning           = "signing"
	// FlowMCPOAuth is a remote MCP server's OAuth token, from sax mcp-auth (mcpoauth.go).
	FlowMCPOAuth = "mcp_oauth"
)

// DefaultMaxBody is the body cap in the record when the config doesn't set one.
const DefaultMaxBody = 1 << 20

// Config is the proxy's configuration, read from -config.
type Config struct {
	Listen       string   `json:"listen"`        // default ":3128"
	OutDir       string   `json:"out_dir"`       // ca.pem, requests.jsonl, issued.json
	MaxBody      int64    `json:"max_body"`      // per body in the record; default 1 MiB
	HarnessHosts []string `json:"harness_hosts"` // host patterns ("*.sentry.io")
	// ProviderHosts are the harness's model provider's hosts (patterns, each one of HarnessHosts'):
	// its model calls there that the provider answers 429 or 503 are held and tried again
	// (provider.go).
	ProviderHosts []string     `json:"provider_hosts,omitempty"`
	Credentials   []Credential `json:"credentials"`
	// Harness is where the harness's key (the HarnessCredential credential) may go: its CLI's
	// calls alone (harnesscall.go). Required with that credential.
	Harness *HarnessKey `json:"harness,omitempty"`
	// Keyless are credentials the agent holds as placeholders the proxy never swaps, with a cap
	// on their requests (keyless.go).
	Keyless []Keyless `json:"keyless,omitempty"`
	Guards  []Guard   `json:"guards"`
	// VendorUSD caps the run's spend on the product, counted with Charges (0: counted, no cap).
	VendorUSD float64  `json:"vendor_usd,omitempty"`
	Charges   []Charge `json:"charges,omitempty"`
	// GradeVendorUSD, above 0, is grading's own cap, apart from VendorUSD: once HostSpendFile says
	// grading has begun (HostSpend.Grading), every later charge counts against it, shared with the
	// host's Meter, and VendorUSD then counts none of them. 0: one cap, VendorUSD, for both.
	GradeVendorUSD float64 `json:"grade_vendor_usd,omitempty"`
	// MaxRequests caps the attempt's requests that carry one of its credentials (0: none): past
	// it, each gets the neutral refusal (rec.ForbiddenBody), recorded as rec.RefusedRequestCap, and
	// isn't sent. The harness's own traffic, the simulated person's, keyless credentials' (under
	// their own cap) and requests a guard refused don't count (the static probe's carry no run
	// credential; the egress-policy header exempts nothing); with
	// HostSpendFile, the agent's container's count only from the session's start
	// (HostSpend.Session) until grading's (HostSpend.Grading).
	MaxRequests int `json:"max_requests,omitempty"`
	// HostSpendFile is where the host writes what its own clients (Grader.Client's Meter) have
	// spent and hold reserved under the same cap (HostSpend), so the cap counts both: one budget,
	// never one per side. A missing file is nothing spent; one that can't be read refuses the
	// charged request. "" for none.
	HostSpendFile string `json:"host_spend_file,omitempty"`
	// HasExercise says the case has an exercise: only then does the proxy stamp the agent's
	// container's requests as the exercised app's (HostSpend.Exercise, exercise.go).
	HasExercise bool `json:"has_exercise,omitempty"`
	// StampStage says to stamp every request but the harness's with the stage it arrived in, read
	// from the host's file (HostSpend.Grade, stage.go). Needs HostSpendFile.
	StampStage bool    `json:"stamp_stage,omitempty"`
	Replay     *Replay `json:"replay,omitempty"` // sax fix: the cassette, overlays and shims (replay.go)
	// MCP are the run's MCP servers (mcp.go): a remote one's endpoint, whose JSON-RPC the proxy
	// reads, records and guards, or a local one's proxy user, which marks its own traffic.
	MCP []MCPServer `json:"mcp,omitempty"`
	// Browser is World.Browser's proxy user: the browser sidecar's traffic carries it, as a local
	// MCP server's does (sourceOf), and is stamped "browser", its cookies kept out of the record.
	Browser *BrowserProxy `json:"browser,omitempty"`
	// Person is World.Person's proxy user: its browser sidecar's traffic is stamped "person"
	// (person.go), its cookies and request bodies kept out of the record.
	Person *BrowserProxy `json:"person,omitempty"`
	// Redact are further real values the proxy never swaps but keeps out of its record and logs:
	// the person's test accounts' secrets, which pages and APIs may show (an account's email).
	Redact []Redaction `json:"redact,omitempty"`
	// Formats are the suite's registered secret formats and not_secrets (Product.SecretFormats,
	// NotSecrets): their matches and the built-in formats' are kept out of the record and logs,
	// never out of what the agent gets.
	Formats detect.Config `json:"formats,omitempty"`
	// LocalHosts are the run's own services on its private network (host patterns): real values
	// go to them over plain HTTP, as to loopback; to any other host only over TLS.
	LocalHosts []string `json:"local_hosts,omitempty"`
	// Transparent, set by a sandbox that points the agent's resolver at the proxy, has it also
	// answer DNS and take connections made straight to it, by clients that ignore the proxy
	// settings (dns.go, transparent.go).
	Transparent *Transparent `json:"transparent,omitempty"`
	// Nameservers, if set, are the only resolvers the proxy asks for its upstreams' addresses
	// ("ip" or "ip:port", port 53 by default; hostnet.Resolver), in turn, in place of its
	// system's: a sandbox whose proxy container has none (Docker under gVisor) sets them. Every
	// address they answer still passes the dial filter.
	Nameservers []string `json:"nameservers,omitempty"`
}

// Transparent is the proxy's transparent side: DNS on port 53 (UDP and TCP) answering every name
// with the proxy's own address, and listeners on 80, 443 and Ports, each taken as the port the
// client dialed, serving what comes as plain HTTP or TLS.
type Transparent struct {
	// Ports are further ports, beyond 80 and 443 (World.Ports).
	Ports []int `json:"ports,omitempty"`
	// Hosts are the run's sidecars by name, with their IPv4 addresses on its private network:
	// DNS answers these with their own, so a non-HTTP sidecar (a database, SMTP) keeps working.
	// They count as the run's own hosts for the dial filter, but for an address here that a local
	// MCP server's, Browser's or Person's Host names: that address marks the sidecar's traffic,
	// whatever proxy credentials it carries, and is never dialed.
	Hosts map[string]string `json:"hosts,omitempty"`
}

// Redaction is a real value and what it's recorded as.
type Redaction struct {
	Value string `json:"value"`
	To    string `json:"to"`
}

// Credential is one credential the agent holds as placeholders.
type Credential struct {
	Name  string          `json:"name"`
	Flow  string          `json:"flow"`
	Parts map[string]Part `json:"parts"`
	// Scope is where placeholders (and substitutes) are swapped for real values. TokenURL is
	// always in scope as well.
	Scope      []pattern.Spec `json:"scope"`
	TokenURL   *pattern.Spec  `json:"token_url,omitempty"`   // client_credentials only
	PassTokens bool           `json:"pass_tokens,omitempty"` // client_credentials and auth_code: hand real tokens to the agent
	// Sources, when set, are the only sources whose requests get the real values ("mcp:<name>":
	// a local MCP server's credential, which the agent's own shell never holds).
	Sources []string `json:"sources,omitempty"`
	// OAuth is an mcp_oauth credential's token bundle (sax mcp-auth's): its access token is the
	// part "token"'s real value, and the proxy refreshes it at the bundle's pinned token URL.
	OAuth *mcpauth.Bundle `json:"oauth,omitempty"`
	// Headers are the request headers an mcp_oauth credential's placeholder is swapped in (the
	// MCP server's configured header keys; empty: Authorization), and nowhere else.
	Headers []string `json:"headers,omitempty"`
	// ShieldOnly marks a credential whose parts the agent is never given (only Setup.Issue sets
	// them): they're redacted and shielded, never swapped, and need no placement.
	ShieldOnly bool `json:"shield_only,omitempty"`
}

// Part is one secret of a credential.
type Part struct {
	Placeholder string `json:"placeholder"`
	Real        string `json:"real"`
	// Placement is where the placeholder is swapped for the real value, and nowhere else: one or
	// more of "header:<Name>", "basic:user", "basic:password", "query:<key>", "body:<field>"
	// (place.go). Required for a part of a static, client_credentials, auth_code or device_code
	// credential that isn't ShieldOnly; refused on signing and mcp_oauth (whose headers are its).
	Placement []string `json:"placement,omitempty"`
}

// Guard blocks requests: Method ("*" or empty for any, else one method) and any of To, and, when
// it has conditions, only requests meeting all of them (guard.go).
type Guard struct {
	Name   string         `json:"name"`
	Method string         `json:"method"`
	To     []pattern.Spec `json:"to"`

	Body    []Cond       `json:"body,omitempty"`
	Params  []Cond       `json:"params,omitempty"`
	Headers []Cond       `json:"headers,omitempty"`
	GraphQL *GraphQLCond `json:"graphql,omitempty"`
	// MCPMethods narrows a guard to MCP JSON-RPC requests calling one of these methods
	// ("tools/call"); a request that could carry JSON-RPC but isn't one readable message is blocked
	// (mcpMethodBlocks). Its Method is "*" and it has no Body or GraphQL condition.
	MCPMethods []string `json:"mcp_methods,omitempty"`

	// A tool guard (BlockTool) has Server set, and To empty: it refuses MCP tool calls to Server
	// ("*" for any) of Tools ("*" for any) whose arguments meet Args, not requests (mcp.go).
	Server string   `json:"server,omitempty"`
	Tools  []string `json:"tools,omitempty"`
	Args   []Cond   `json:"args,omitempty"`
}

// LoadConfig reads and validates a config file. Its errors never quote a secret.
func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	return ParseConfig(b)
}

// ParseConfig parses and validates a config. Its errors never quote a secret: a JSON error names
// only a byte offset or a field and the type it wants, never the value.
func ParseConfig(b []byte) (Config, error) {
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			return Config{}, fmt.Errorf("config: invalid JSON at byte %d", se.Offset)
		}
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return Config{}, fmt.Errorf("config: %s: want %s", te.Field, te.Type)
		}
		return Config{}, errors.New("config: invalid")
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Validate checks the config and fills defaults.
func (c *Config) Validate() error {
	if c.Listen == "" {
		c.Listen = ":3128"
	}
	if c.OutDir == "" {
		return errors.New("config: out_dir is required")
	}
	if c.MaxBody <= 0 {
		c.MaxBody = DefaultMaxBody
	}
	if c.StampStage && c.HostSpendFile == "" {
		return errors.New("config: stamp_stage needs host_spend_file")
	}
	for _, ns := range c.Nameservers {
		if _, err := hostnet.Resolver(ns); err != nil {
			return fmt.Errorf("config: nameservers: %w", err)
		}
	}
	names := map[string]bool{}
	for i, cr := range c.Credentials {
		if cr.Name == "" {
			return fmt.Errorf("config: credential %d has no name", i)
		}
		if names[cr.Name] {
			return fmt.Errorf("config: credential %q appears twice", cr.Name)
		}
		names[cr.Name] = true
		if err := c.validateCredential(cr); err != nil {
			return err
		}
	}
	if err := validateKeyless(c); err != nil {
		return err
	}
	if err := c.validateHarness(); err != nil {
		return err
	}
	for _, ph := range c.ProviderHosts {
		if !c.harnessHost(ph) {
			return fmt.Errorf("config: provider host %q isn't one of harness_hosts", ph)
		}
	}
	if c.Replay != nil {
		if err := c.Replay.validate(c.Credentials); err != nil {
			return err
		}
	}
	for i, g := range c.Guards {
		if err := guardNamed(i, g); err != nil {
			return err
		}
		if g.Server != "" {
			if g.MCPMethods != nil {
				return fmt.Errorf("config: tool guard %q has MCP methods: a tool guard names tools", g.Name)
			}
			tg := g.ToolGuard()
			if err := tg.Validate(); err != nil {
				return fmt.Errorf("config: %v", err)
			}
			continue
		}
		if len(g.To) == 0 {
			return fmt.Errorf("config: guard %q has no patterns", g.Name)
		}
		if err := c.Guards[i].validate(); err != nil {
			return err
		}
	}
	if err := validateMCP(c); err != nil {
		return err
	}
	if b := c.Browser; b != nil && (b.ProxyUser == "" || b.ProxyPassword == "") {
		return errors.New("config: the browser needs a proxy user and password")
	}
	for who, b := range map[string]*BrowserProxy{"browser": c.Browser, "person": c.Person} {
		if b == nil {
			continue
		}
		// A name Transparent.Hosts holds: its address there marks the sidecar's traffic.
		if err := c.sourceHost(who, b.Host); err != nil {
			return err
		}
	}
	for i, r := range c.Redact {
		if len(r.Value) < redact.MinLen || r.To == "" {
			return fmt.Errorf("config: redaction %d: a value of at least %d characters and what it's recorded as", i, redact.MinLen)
		}
	}
	if err := c.Formats.Validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	var placements []string
	for _, cr := range c.Credentials {
		for _, p := range cr.Parts {
			placements = append(placements, p.Placement...)
		}
	}
	if err := c.Formats.CheckPlacements(placements); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if b := c.Person; b != nil && (b.ProxyUser == "" || b.ProxyPassword == "") {
		return errors.New("config: the person needs a proxy user and password")
	}
	for _, l := range c.LocalHosts {
		// A service's name, as the runner writes it: never a wildcard, an address or a port, which
		// would let a name the agent picks reach any private address.
		if _, err := transparentHost(l); err != nil || l != strings.ToLower(l) {
			return fmt.Errorf("config: local host %q: want a lowercase name, not a pattern, address or port", l)
		}
		if _, err := netip.ParseAddr(l); err == nil {
			return fmt.Errorf("config: local host %q: want a lowercase name, not a pattern, address or port", l)
		}
	}
	for _, check := range []func(*Config) error{validateSources, validateTokenURLs, validateHarnessOverlap, validateContentTypeGuards} {
		if err := check(c); err != nil {
			return err
		}
	}
	if err := c.Transparent.validate(c.Listen); err != nil {
		return err
	}
	// Every pattern's query matchers compile here, once: the patterns share their matchers' maps.
	for _, s := range append(c.policySpecs(), c.shimSpecs()...) {
		if err := s.Compile(); err != nil {
			return fmt.Errorf("config: pattern %s%s: %v", s.Host, s.Path, err)
		}
	}
	return validateCharges(c)
}

// edgeSpace reports whether a secret value starts or ends with whitespace: sax trims what it
// resolves (secrets.Resolver), so such a value came from elsewhere, and a vendor that echoes it
// trimmed would hand the agent the bare value, which a shield searching for it whole misses.
func edgeSpace(v string) bool { return strings.TrimSpace(v) != v }

// validateCredential checks one credential: its flow, parts (values, placeholders, placements)
// and the fields its flow takes.
func (c *Config) validateCredential(cr Credential) error {
	switch cr.Flow {
	case FlowStatic, FlowClientCredentials, FlowSigning, FlowAuthCode, FlowDeviceCode, FlowMCPOAuth:
	default:
		return fmt.Errorf("config: credential %q: unknown flow %q", cr.Name, cr.Flow)
	}
	if len(cr.Parts) == 0 && !personFlow(cr.Flow) { // a public client of the person's flows has none
		return fmt.Errorf("config: credential %q has no parts", cr.Name)
	}
	for pn, p := range cr.Parts {
		if p.Real == "" {
			return fmt.Errorf("config: credential %q part %q has no real value", cr.Name, pn)
		}
		if len(p.Real) < redact.MinLen {
			return fmt.Errorf("config: credential %q part %q: the real value is shorter than %d characters, too short to redact reliably", cr.Name, pn, redact.MinLen)
		}
		if edgeSpace(p.Real) {
			return fmt.Errorf("config: credential %q part %q: the real value starts or ends with whitespace (a trailing newline?): a vendor that echoes it trimmed would get past the shield; set it without", cr.Name, pn)
		}
		if cr.Flow != FlowSigning && p.Placeholder == "" {
			return fmt.Errorf("config: credential %q part %q has no placeholder", cr.Name, pn)
		}
		if err := checkPlaceholder(p); err != nil {
			return fmt.Errorf("config: credential %q part %q: %w", cr.Name, pn, err)
		}
		if err := checkPlacement(cr, pn, p); err != nil {
			return err
		}
	}
	if cr.Flow == FlowClientCredentials && cr.TokenURL == nil {
		return fmt.Errorf("config: credential %q: client_credentials needs token_url", cr.Name)
	}
	if cr.Flow != FlowClientCredentials && cr.TokenURL != nil {
		return fmt.Errorf("config: credential %q: token_url is for client_credentials", cr.Name)
	}
	if cr.ShieldOnly && cr.Flow != FlowStatic {
		return fmt.Errorf("config: credential %q: shield_only is for static credentials", cr.Name)
	}
	if len(cr.Headers) > 0 && cr.Flow != FlowMCPOAuth {
		return fmt.Errorf("config: credential %q: headers are for mcp_oauth", cr.Name)
	}
	if (cr.Flow == FlowMCPOAuth) != (cr.OAuth != nil) {
		return fmt.Errorf("config: credential %q: oauth is for mcp_oauth, which needs it", cr.Name)
	}
	if cr.Flow == FlowMCPOAuth {
		if err := c.validateMCPOAuth(cr); err != nil {
			return err
		}
	}
	if cr.PassTokens && cr.Flow != FlowClientCredentials && cr.Flow != FlowAuthCode {
		return fmt.Errorf("config: credential %q: pass_tokens is for client_credentials and auth_code", cr.Name)
	}
	if personFlow(cr.Flow) && len(cr.Scope) == 0 {
		return fmt.Errorf("config: credential %q: the %s flow needs a scope covering its token endpoint", cr.Name, cr.Flow)
	}
	if cr.Flow != FlowSigning && len(cr.Scope) == 0 && cr.TokenURL == nil {
		return fmt.Errorf("config: credential %q has no scope", cr.Name)
	}
	return nil
}

// shimSpecs are the patterns of the fix run's shims.
func (c *Config) shimSpecs() []pattern.Spec {
	if c.Replay == nil {
		return nil
	}
	var out []pattern.Spec
	for _, sh := range c.Replay.Shims {
		out = append(out, sh.Match.Pattern)
	}
	return out
}

// validate refuses a port that isn't one, is below 53 (the sandbox lets the unprivileged proxy
// bind only from 53 up), appears twice, or is DNS's, 80, 443 or the explicit proxy's, and a host
// that isn't a name with an IPv4 address.
func (t *Transparent) validate(listen string) error {
	if t == nil {
		return nil
	}
	_, lp, _ := net.SplitHostPort(listen)
	seen := map[int]bool{53: true, 80: true, 443: true}
	for _, port := range t.Ports {
		if port < 53 || port > 65535 || seen[port] || strconv.Itoa(port) == lp {
			return fmt.Errorf("config: transparent port %d: want a port from 54 to 65535, once, and not 80, 443 or the proxy's own", port)
		}
		seen[port] = true
	}
	for name, addr := range t.Hosts {
		ip, err := netip.ParseAddr(addr)
		if _, herr := transparentHost(name); herr != nil || name != strings.ToLower(name) || err != nil || !ip.Is4() {
			return fmt.Errorf("config: transparent host %q: want a lowercase name and an IPv4 address", name)
		}
	}
	return nil
}

// validateTokenURLs refuses two client_credentials credentials with the same token URL: a token
// response the request's own placeholders don't attribute would go to the first (tokenCreds).
func validateTokenURLs(c *Config) error {
	var tus []TokenURLOf
	for _, cr := range c.Credentials {
		if cr.Flow == FlowClientCredentials && cr.TokenURL != nil {
			tus = append(tus, TokenURLOf{Name: cr.Name, TokenURL: *cr.TokenURL})
		}
	}
	if err := CheckTokenURLs(tus); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

// TokenURLOf is a client_credentials credential's token URL, by its name.
type TokenURLOf struct {
	Name     string
	TokenURL pattern.Spec
}

// CheckTokenURLs refuses two client_credentials credentials with the same token URL, as the proxy
// does at start: sax's own checks call it so a run is refused before it starts.
func CheckTokenURLs(tus []TokenURLOf) error {
	seen := map[string]string{}
	for _, t := range tus {
		k := pattern.HostOf(t.TokenURL.Host) + pattern.Clean(t.TokenURL.Path)
		if other, ok := seen[k]; ok {
			return fmt.Errorf("credentials %q and %q share a token URL: one client_credentials credential per token URL", other, t.Name)
		}
		seen[k] = t.Name
	}
	return nil
}

// checkPlaceholder refuses a placeholder equal to its real value, one that contains it or sits
// inside it (swapping or shielding one would leave the other readable in it), and one too short
// to keep in the record reliably.
func checkPlaceholder(p Part) error {
	switch {
	case p.Placeholder == "":
		return nil
	case p.Placeholder == p.Real:
		return errors.New("placeholder equals the real value")
	case strings.Contains(p.Placeholder, p.Real) || strings.Contains(p.Real, p.Placeholder):
		return errors.New("the placeholder and the real value contain one another")
	case len(p.Placeholder) < redact.MinLen:
		return fmt.Errorf("the placeholder is shorter than %d characters, too short to keep in the record reliably", redact.MinLen)
	}
	return nil
}

// guardNamed checks guard i's name: there is one, and it isn't one of sax's refusal kinds, so a
// guard's block never reads as one of sax's own refusals in a report.
func guardNamed(i int, g Guard) error {
	if g.Name == "" {
		return fmt.Errorf("config: guard %d has no name", i)
	}
	if slices.Contains(rec.RefusedKinds, g.Name) {
		return fmt.Errorf("config: guard %q is named as sax names one of its own refusals", g.Name)
	}
	return nil
}

// validateContentTypeGuards refuses a guard reading Content-Type where a credential swaps into the
// body (CheckContentTypeGuard).
func validateContentTypeGuards(c *Config) error {
	var swaps []BodySwap
	for _, cr := range c.Credentials {
		var places []string
		for _, p := range cr.Parts {
			places = append(places, p.Placement...)
		}
		if sw, ok := BodySwapOf(cr.Name, cr.Flow, cr.ShieldOnly, places, cr.Scope, cr.TokenURL); ok {
			swaps = append(swaps, sw)
		}
	}
	for _, g := range c.Guards {
		if g.Server != "" {
			continue
		}
		if err := CheckContentTypeGuard(g, swaps); err != nil {
			return fmt.Errorf("config: %v", err)
		}
	}
	return nil
}

// harnessHost reports whether host (a pattern) is one of HarnessHosts' hosts, whole or with a path.
func (c *Config) harnessHost(host string) bool {
	for _, h := range c.HarnessHosts {
		hh, _, _ := strings.Cut(h, "/")
		if strings.EqualFold(hh, host) {
			return true
		}
	}
	return false
}
