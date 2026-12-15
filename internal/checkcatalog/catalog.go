// Package checkcatalog lists every check sax-check reports, in the one order every report uses:
// each check's ID, its readable name, its stage, where its evidence comes from, what kind of
// result it can be and the outside standards' requirements it answers. It is plain data and
// imports nothing of sax's: the probe and sax-check name their checks by its constants, and
// tests keep the code, the catalog and docs/check/checks.md in step.
package checkcatalog

import (
	"github.com/standardax/sax/internal/runfiles"
	"regexp"
	"slices"
)

// Kind is what a check's result can be in a report.
type Kind string

// The kinds a check can be.
const (
	// Hard is a probe check whose failure is a definite blocker: no agent gets past it.
	Hard Kind = "hard"
	// Finding is a check that becomes a finding when agents hit it (2+ runs of one harness, or
	// 2+ cells), and is not settled when seen once.
	Finding Kind = "finding"
	// Fact is context only, never a defect.
	Fact Kind = "fact"
	// Standard is a published standard's requirement, observed by the probe: always info, never
	// a defect, run only when its standard is selected (sax-check -standards) and reported apart
	// from sax's own checks, folded (docs/check/standards.md).
	Standard Kind = "standard"
)

// Where a check's evidence comes from: a Finding's Source is one of these.
const (
	SourceProbe  = "probe"  // the static probe (internal/probe)
	SourceAgents = "agents" // agents' task runs, read by the check pack
	SourcePick   = "pick"   // the pick study's classified runs
	SourceGate   = "gate"   // env-precheck and what decides whether agents run at all
)

// The stages, in report order.
const (
	StageGate    = "Gate"
	StageFind    = "Find"
	StageChoose  = "Choose"
	StageSignUp  = "Sign up"
	StageConnect = "Connect"
	StageRun     = "Run"
)

// Stages are the stages in report order: every Check's Stage is one of them.
var Stages = []string{StageGate, StageFind, StageChoose, StageSignUp, StageConnect, StageRun}

// AgentReady is the AgentReady.org standard's name in a Ref (spec 2.0.1, data under CC BY 4.0;
// docs/check/standards.md).
const AgentReady = "agentready"

// IETF is the IETF's RFCs' name in a Ref, for discovery documents an RFC defines that no other
// standard sax maps asks for (RFC 9727's API catalog). Its IDs are "RFC" and the number.
const IETF = "ietf"

// standards are the outside standards a Ref may name, each with the form of its IDs.
var standards = map[string]*regexp.Regexp{
	AgentReady: regexp.MustCompile(`^AR-(FIND|READ|ACT)-[0-9]{2}$`),
	IETF:       regexp.MustCompile(`^RFC[1-9][0-9]*$`),
}

// Standards are the names of the outside standards sax knows, sorted: what sax-check -standards
// and vendor.json's "standards" select from.
func Standards() []string {
	out := make([]string, 0, len(standards))
	for s := range standards {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// Selected reports whether c answers a requirement of one of the standards named.
func (c Check) Selected(names []string) bool {
	for _, r := range c.Refs {
		if slices.Contains(names, r.Standard) {
			return true
		}
	}
	return false
}

// Ref is one outside standard's requirement a check answers (runfiles' CheckRef, which
// report.json carries).
type Ref = runfiles.CheckRef

// ValidRef is whether r names a standard sax knows, with an ID of that standard's form.
func ValidRef(r Ref) bool {
	re, ok := standards[r.Standard]
	return ok && re.MatchString(r.ID)
}

// Check is one check sax-check reports.
type Check struct {
	ID      string   // the report's ID, as in docs/check/checks.md
	Name    string   // the readable name a report prints
	Stage   string   // one of Stages
	Sources []string // where its evidence comes from: SourceProbe, SourceAgents, SourcePick or SourceGate
	Kind    Kind
	Refs    []Ref // the outside requirements it answers, in full or in part (docs/check/standards.md)
}

// The checks' IDs.
const (
	EnvPrecheck = "env-precheck"
	AgentRuns   = "agent-runs"
	// AccountPreflight is the keyed run's test account, checked before any attempt.
	AccountPreflight = "account-preflight"

	TLS             = "tls"
	RobotsPurpose   = "robots_purpose"
	BlockingLayer   = "blocking_layer"
	DocsSignIn      = "docs-sign-in"
	DocsRedirects   = "docs-redirects"
	NoJSText        = "no_js_text"
	DocsFetchBloat  = "docs-fetch-bloat"
	GuessedURLs     = "guessed-urls"
	OpenAPIFindable = "openapi-findable"
	Agent404s       = "agent-404s"
	AgentRedirects  = "agent-redirects"

	Sitemap        = "sitemap"
	AICatalog      = "ai-catalog"
	APICatalog     = "api-catalog"
	HomeLinks      = "home-links"
	DiscoveryLinks = "discovery-links"
	JSONLD         = "json-ld"
	MarkdownMirror = "markdown-mirror"

	PricingText    = "pricing_text"
	StalePages     = "stale-pages"
	PickShare      = "pick-share"
	ReadButLost    = "read-but-lost"
	OutdatedAdvice = "outdated-advice"

	KeyAsk            = "key-ask"
	NoAccountPathUsed = "no-account-path-used"

	DefaultClientUA  = "default-client-ua"
	AuthErrorClarity = "auth-error-clarity"
	AuthErrorStatus  = "auth-error-status"
	NonexistentHost  = "nonexistent-host"
	ErrorFormat      = "error_format"
	Honest404        = "honest_404"
	MCPHandshake     = "mcp-handshake"
	MCPOAuthMetadata = "mcp-oauth-metadata"
	MCPOAuthPKCE     = "mcp-oauth-pkce"
	OfflineAccess    = "offline_access"
	ListingKeyless   = "listing_keyless"
	MCPResultType    = "mcp-resulttype"
	MCPToolSchema    = "mcp-tool-schema"
	MCPToolMetadata  = "mcp-tool-metadata"
	MCPToolList      = "mcp-tool-list"
	MCPToolCatchAll  = "mcp-tool-catch-all"
	MCPToolInjection = "mcp-tool-injection"
	MCPServerCard    = "mcp-server-card"

	FirstRequestValidity   = "first-request-validity"
	AuthConventionMatch    = "auth-convention-match"
	SDKOrHTTP              = "sdk-or-http"
	SDKInstallAndUse       = "sdk-install-and-use"
	DeprecatedUse          = "deprecated-use"
	RecommendedMissing     = "recommended-missing"
	StaleVersion           = "stale-version"
	SecretHygiene          = "secret-hygiene"
	APICallsSucceed        = "api-calls-succeed"
	TaskOutcome            = "task-outcome"
	KeyedExecutionFriction = "keyed-execution-friction"
	UsedDocs               = "used-docs"
	Guards                 = "guards"
	Refusals               = "refusals"
	CertRejected           = "cert-rejected"
)

func ar(ids ...string) []Ref {
	out := make([]Ref, len(ids))
	for i, id := range ids {
		out[i] = Ref{Standard: AgentReady, ID: id}
	}
	return out
}

var (
	probeOnly  = []string{SourceProbe}
	agentsOnly = []string{SourceAgents}
	pickOnly   = []string{SourcePick}
	gateOnly   = []string{SourceGate}
)

// All is every check, in the order every report lists them: by stage, then by how close each
// check is to the agent's first action.
var All = []Check{
	{EnvPrecheck, "Environment ready for agent runs", StageGate, gateOnly, Fact, nil},
	{AccountPreflight, "Test account ready for keyed runs", StageGate, gateOnly, Fact, nil},
	{AgentRuns, "Agent runs took place", StageGate, gateOnly, Fact, nil},

	{TLS, "Vendor's hosts answer over HTTPS", StageFind, probeOnly, Hard, nil},
	{RobotsPurpose, "robots.txt lets search and user agents in", StageFind, probeOnly, Hard, ar("AR-FIND-01")},
	{BlockingLayer, "No bot wall stops agents a browser gets past", StageFind, probeOnly, Hard, ar("AR-FIND-01")},
	{DocsSignIn, "Docs readable without signing in", StageFind, probeOnly, Hard, nil},
	{DocsRedirects, "Docs don't redirect to another host", StageFind, probeOnly, Hard, nil},
	{NoJSText, "Docs readable without JavaScript", StageFind, probeOnly, Hard, ar("AR-READ-01")},
	{DocsFetchBloat, "Docs pages' size and share of text", StageFind, probeOnly, Fact, nil},
	{GuessedURLs, "Paths agents guess answer", StageFind, probeOnly, Fact, ar("AR-READ-07")},
	{OpenAPIFindable, "OpenAPI spec findable", StageFind, probeOnly, Fact, ar("AR-ACT-02")},
	{Agent404s, "URLs agents tried exist", StageFind, agentsOnly, Finding, nil},
	{AgentRedirects, "Agents' docs fetches stay on one host", StageFind, agentsOnly, Finding, nil},
	{Sitemap, "Sitemap listed in robots.txt", StageFind, probeOnly, Standard, ar("AR-FIND-03")},
	{AICatalog, "AI Catalog published", StageFind, probeOnly, Standard, ar("AR-FIND-04")},
	{APICatalog, "API catalog published (RFC 9727)", StageFind, probeOnly, Standard, []Ref{{Standard: IETF, ID: "RFC9727"}}},
	{HomeLinks, "Home page links the docs", StageFind, probeOnly, Standard, ar("AR-READ-03")},
	{DiscoveryLinks, "Discovery files linked from pages", StageFind, probeOnly, Standard, ar("AR-READ-06")},
	{JSONLD, "JSON-LD on the home page and docs", StageFind, probeOnly, Standard, ar("AR-READ-08")},
	{MarkdownMirror, "Markdown mirror advertised", StageFind, probeOnly, Standard, ar("AR-READ-09")},

	{PricingText, "Pricing readable as text", StageChoose, probeOnly, Fact, ar("AR-READ-11")},
	{StalePages, "Pages that name deprecated use", StageChoose, probeOnly, Fact, nil},
	{PickShare, "Agents pick the product", StageChoose, pickOnly, Fact, nil},
	{ReadButLost, "Agents that read the pages still pick it", StageChoose, pickOnly, Finding, nil},
	{OutdatedAdvice, "Agents recommend the current setup", StageChoose, pickOnly, Finding, nil},

	{KeyAsk, "Agents handle a missing key cleanly", StageSignUp, agentsOnly, Finding, nil},
	{NoAccountPathUsed, "Agents use the no-account path", StageSignUp, agentsOnly, Fact, nil},

	{DefaultClientUA, "API accepts default HTTP clients", StageConnect, probeOnly, Hard, nil},
	{NonexistentHost, "Agents' requests go to hosts that exist", StageConnect, agentsOnly, Finding, nil},
	{AuthErrorClarity, "Auth and payment errors say what's missing", StageConnect, []string{SourceProbe, SourceAgents}, Finding, nil},
	{AuthErrorStatus, "Auth errors aren't answered 2xx", StageConnect, agentsOnly, Finding, nil},
	{ErrorFormat, "API errors are JSON", StageConnect, probeOnly, Hard, nil},
	{Honest404, "Unknown paths answer 404", StageConnect, probeOnly, Hard, ar("AR-READ-02")},
	{MCPHandshake, "MCP server completes the current handshake", StageConnect, probeOnly, Hard, ar("AR-ACT-03", "AR-ACT-10")},
	{MCPOAuthMetadata, "MCP sign-in metadata discoverable", StageConnect, probeOnly, Hard, ar("AR-ACT-01", "AR-ACT-03")},
	{MCPOAuthPKCE, "MCP sign-in offers PKCE (S256)", StageConnect, probeOnly, Hard, ar("AR-ACT-01", "AR-ACT-03")},
	{OfflineAccess, "MCP refresh tokens and registration", StageConnect, probeOnly, Fact, nil},
	{ListingKeyless, "MCP tools list without sign-in", StageConnect, probeOnly, Fact, nil},
	{MCPResultType, "MCP 2026-07-28 results say resultType", StageConnect, probeOnly, Hard, nil},
	{MCPToolSchema, "MCP tools match the spec's tool shape", StageConnect, probeOnly, Hard, nil},
	{MCPToolMetadata, "MCP tool names, descriptions and hints", StageConnect, probeOnly, Fact, nil},
	{MCPToolList, "MCP tool list's size and order", StageConnect, probeOnly, Fact, nil},
	{MCPToolCatchAll, "MCP tools for arbitrary code or requests", StageConnect, probeOnly, Fact, nil},
	{MCPToolInjection, "MCP descriptions free of steering wording", StageConnect, probeOnly, Fact, nil},
	{MCPServerCard, "MCP server card published", StageConnect, probeOnly, Standard, ar("AR-ACT-04")},

	{FirstRequestValidity, "First requests go to real endpoints", StageRun, agentsOnly, Finding, nil},
	{AuthConventionMatch, "Agents send the key the API's way", StageRun, agentsOnly, Finding, nil},
	{SDKOrHTTP, "SDK or plain HTTP on the first request", StageRun, agentsOnly, Fact, nil},
	{SDKInstallAndUse, "Agents install current packages", StageRun, agentsOnly, Finding, nil},
	{DeprecatedUse, "Agents avoid deprecated API use", StageRun, agentsOnly, Finding, nil},
	{RecommendedMissing, "Agents send what's recommended", StageRun, agentsOnly, Finding, nil},
	{StaleVersion, "Agents send the current API version", StageRun, agentsOnly, Finding, nil},
	{SecretHygiene, "Key kept out of code", StageRun, agentsOnly, Finding, nil},
	{TaskOutcome, "Delivered programs get the task's answer", StageRun, agentsOnly, Finding, nil},
	{APICallsSucceed, "Agents' API calls succeed", StageRun, agentsOnly, Finding, nil},
	{KeyedExecutionFriction, "Agents finish without retry loops", StageRun, agentsOnly, Finding, nil},
	{UsedDocs, "Agents read and use the docs", StageRun, agentsOnly, Fact, ar("AR-READ-04")},
	{Guards, "Requests a guard blocked", StageRun, agentsOnly, Fact, nil},
	{Refusals, "Requests sax refused", StageRun, agentsOnly, Fact, nil},
	{CertRejected, "Clients that rejected sax's certificate", StageRun, agentsOnly, Fact, nil},
}

var byID = func() map[string]int {
	m := make(map[string]int, len(All))
	for i, c := range All {
		m[c.ID] = i
	}
	return m
}()

// Lookup is the check with this ID (a copy: changing it leaves the catalog as it is), and
// whether there is one.
func Lookup(id string) (Check, bool) {
	i, ok := byID[id]
	if !ok {
		return Check{}, false
	}
	c := All[i]
	c.Sources, c.Refs = slices.Clone(c.Sources), slices.Clone(c.Refs)
	return c, true
}
