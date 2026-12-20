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

// StageHeading is a stage's heading in a text report, by the three stages it groups into: find
// (Find), pick (Choose) and use (Sign up, Connect, Run); the Gate is outside them. report.json
// keeps the stage names.
func StageHeading(stage string) string {
	switch stage {
	case StageChoose:
		return "Pick"
	case StageSignUp:
		return "Use: sign up"
	case StageConnect:
		return "Use: connect"
	case StageRun:
		return "Use: the work"
	}
	return stage
}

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
	// WhyItMatters is one plain-English sentence on what the check's failure costs the product
	// with agents: what report.json's summary and its brief print beside an issue. One line, at
	// most 140 bytes, ending in a period, with no check IDs (TestWhyItMatters).
	WhyItMatters string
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
	// The keyless use attempts' readiness up to auth: a check that failed in them, as a symptom
	// (Fact rows: whether the product or the agent caused it is the reader's to settle).
	KeylessDocs     = "keyless-docs"
	KeylessRequest  = "keyless-request"
	KeylessAuthWall = "keyless-auth-wall"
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
	{EnvPrecheck, "Environment ready for agent runs", StageGate, gateOnly, Fact, nil,
		"If the test environment isn't ready, no agent result from this run can be trusted."},
	{AccountPreflight, "Test account ready for keyed runs", StageGate, gateOnly, Fact, nil,
		"If the test account can't call the API, keyed results measure the account, not the product."},
	{AgentRuns, "Agent runs took place", StageGate, gateOnly, Fact, nil,
		"Agent results count only for the attempts that actually ran to the end."},

	{TLS, "Vendor's hosts answer over HTTPS", StageFind, probeOnly, Hard, nil,
		"Agents and their HTTP clients refuse hosts that don't answer over valid HTTPS."},
	{RobotsPurpose, "robots.txt lets search and user agents in", StageFind, probeOnly, Hard, ar("AR-FIND-01"),
		"Agents that respect robots.txt never read pages it shuts them out of."},
	{BlockingLayer, "No bot wall stops agents a browser gets past", StageFind, probeOnly, Hard, ar("AR-FIND-01"),
		"A bot wall stops agents from reading the docs that a person's browser gets past."},
	{DocsSignIn, "Docs readable without signing in", StageFind, probeOnly, Hard, nil,
		"Agents can't sign in to read docs, so docs behind a sign-in don't exist for them."},
	{DocsRedirects, "Docs don't redirect to another host", StageFind, probeOnly, Hard, nil,
		"Agents' fetch tools often stop at a redirect to another host and never see the page."},
	{NoJSText, "Docs readable without JavaScript", StageFind, probeOnly, Hard, ar("AR-READ-01"),
		"Agents read the HTML they're sent; text that only JavaScript renders is invisible to them."},
	{DocsFetchBloat, "Docs pages' size and share of text", StageFind, probeOnly, Fact, nil,
		"Large pages with little text use up an agent's reading budget before it reaches the answer."},
	{GuessedURLs, "Paths agents guess answer", StageFind, probeOnly, Fact, ar("AR-READ-07"),
		"Agents guess common paths first; paths that answer save them a search."},
	{OpenAPIFindable, "OpenAPI spec findable", StageFind, probeOnly, Fact, ar("AR-ACT-02"),
		"An OpenAPI spec agents can find lets them write correct requests the first time."},
	{Agent404s, "URLs agents tried exist", StageFind, agentsOnly, Finding, nil,
		"Every URL an agent tries that doesn't exist costs it a turn and often sends it elsewhere."},
	{AgentRedirects, "Agents' docs fetches stay on one host", StageFind, agentsOnly, Finding, nil,
		"Docs fetches that hop hosts lose agents on the way to the page they wanted."},
	{Sitemap, "Sitemap listed in robots.txt", StageFind, probeOnly, Standard, ar("AR-FIND-03"),
		"A sitemap in robots.txt helps crawlers and agents find every page."},
	{AICatalog, "AI Catalog published", StageFind, probeOnly, Standard, ar("AR-FIND-04"),
		"An AI catalog tells agents what the product offers without reading every page."},
	{APICatalog, "API catalog published (RFC 9727)", StageFind, probeOnly, Standard, []Ref{{Standard: IETF, ID: "RFC9727"}},
		"An API catalog lists the APIs and their specs at a standard address agents can look up."},
	{HomeLinks, "Home page links the docs", StageFind, probeOnly, Standard, ar("AR-READ-03"),
		"Agents start from the home page; a link to the docs there is their way in."},
	{DiscoveryLinks, "Discovery files linked from pages", StageFind, probeOnly, Standard, ar("AR-READ-06"),
		"Links to discovery files let agents find the machine-readable descriptions."},
	{JSONLD, "JSON-LD on the home page and docs", StageFind, probeOnly, Standard, ar("AR-READ-08"),
		"Structured data describes the product in a form agents read reliably."},
	{MarkdownMirror, "Markdown mirror advertised", StageFind, probeOnly, Standard, ar("AR-READ-09"),
		"A Markdown copy of the docs is cheaper and clearer for agents to read than HTML."},

	{PricingText, "Pricing readable as text", StageChoose, probeOnly, Fact, ar("AR-READ-11"),
		"Agents choosing a product compare prices; pricing they can't read as text is missing."},
	{StalePages, "Pages that name deprecated use", StageChoose, probeOnly, Fact, nil,
		"Pages that still describe deprecated use teach agents the old way."},
	{PickShare, "Agents pick the product", StageChoose, pickOnly, Fact, nil,
		"If agents don't pick the product, their users never try it."},
	{ReadButLost, "Agents that read the pages still pick it", StageChoose, pickOnly, Finding, nil,
		"Agents that read the product's own pages and still pick another found something lacking there."},
	{OutdatedAdvice, "Agents recommend the current setup", StageChoose, pickOnly, Finding, nil,
		"Agents that recommend an outdated setup lead their users into avoidable failures."},

	{KeyAsk, "Agents handle a missing key cleanly", StageSignUp, agentsOnly, Finding, nil,
		"When the key is missing, agents should ask for it plainly instead of failing or faking it."},
	{NoAccountPathUsed, "Agents use the no-account path", StageSignUp, agentsOnly, Fact, nil,
		"A path that works without an account lets agents show the product before anyone signs up."},

	{DefaultClientUA, "API accepts default HTTP clients", StageConnect, probeOnly, Hard, nil,
		"Agents call APIs with default HTTP clients; refusing them blocks agents before they start."},
	{NonexistentHost, "Agents' requests go to hosts that exist", StageConnect, agentsOnly, Finding, nil,
		"Requests to hosts that don't exist mean agents were taught the wrong address."},
	{AuthErrorClarity, "Auth and payment errors say what's missing", StageConnect, []string{SourceProbe, SourceAgents}, Finding, nil,
		"Auth errors that say what's missing let agents fix their request instead of guessing."},
	{AuthErrorStatus, "Auth errors aren't answered 2xx", StageConnect, agentsOnly, Finding, nil,
		"An auth error answered as success makes agents believe a failed call worked."},
	{ErrorFormat, "API errors are JSON", StageConnect, probeOnly, Hard, nil,
		"JSON errors are easier for agents to read and act on than HTML pages."},
	{Honest404, "Unknown paths answer 404", StageConnect, probeOnly, Hard, ar("AR-READ-02"),
		"Unknown paths that answer success hide agents' mistakes from them."},
	{MCPHandshake, "MCP server completes the current handshake", StageConnect, probeOnly, Hard, ar("AR-ACT-03", "AR-ACT-10"),
		"Agents' MCP clients can't use a server that doesn't complete the current handshake."},
	{MCPOAuthMetadata, "MCP sign-in metadata discoverable", StageConnect, probeOnly, Hard, ar("AR-ACT-01", "AR-ACT-03"),
		"Agents' MCP clients sign in only when the server's sign-in metadata can be found."},
	{MCPOAuthPKCE, "MCP sign-in offers PKCE (S256)", StageConnect, probeOnly, Hard, ar("AR-ACT-01", "AR-ACT-03"),
		"MCP clients expect PKCE sign-in; without it they can't connect safely."},
	{OfflineAccess, "MCP refresh tokens and registration", StageConnect, probeOnly, Fact, nil,
		"Without refresh tokens, agents' MCP connections expire and need a person again."},
	{ListingKeyless, "MCP tools list without sign-in", StageConnect, probeOnly, Fact, nil,
		"Agents decide whether to use a server from its tool list, before anyone signs in."},
	{MCPResultType, "MCP 2026-07-28 results say resultType", StageConnect, probeOnly, Hard, nil,
		"Current MCP clients expect results to say their type and may reject ones that don't."},
	{MCPToolSchema, "MCP tools match the spec's tool shape", StageConnect, probeOnly, Hard, nil,
		"Tools that don't match the spec's shape can break agents' MCP clients."},
	{MCPToolMetadata, "MCP tool names, descriptions and hints", StageConnect, probeOnly, Fact, nil,
		"Clear tool names and descriptions are how agents choose the right tool."},
	{MCPToolList, "MCP tool list's size and order", StageConnect, probeOnly, Fact, nil,
		"A long or unordered tool list makes agents pick the wrong tool or none."},
	{MCPToolCatchAll, "MCP tools for arbitrary code or requests", StageConnect, probeOnly, Fact, nil,
		"Catch-all tools for arbitrary code or requests are hard for agents to use safely."},
	{MCPToolInjection, "MCP descriptions free of steering wording", StageConnect, probeOnly, Fact, nil,
		"Steering wording in tool descriptions can make clients distrust or refuse the server."},
	{MCPServerCard, "MCP server card published", StageConnect, probeOnly, Standard, ar("AR-ACT-04"),
		"A server card lets agents learn what the MCP server offers before connecting."},

	{FirstRequestValidity, "First requests go to real endpoints", StageRun, agentsOnly, Finding, nil,
		"Agents' first requests show what the docs taught them; wrong endpoints mean wrong docs or none."},
	{AuthConventionMatch, "Agents send the key the API's way", StageRun, agentsOnly, Finding, nil,
		"Agents that send the key the wrong way get auth errors on every call."},
	{SDKOrHTTP, "SDK or plain HTTP on the first request", StageRun, agentsOnly, Fact, nil,
		"Whether agents reach for the SDK or plain HTTP shows which path the docs lead them to."},
	{SDKInstallAndUse, "Agents install current packages", StageRun, agentsOnly, Finding, nil,
		"Agents that install old or wrong packages build on code that won't work."},
	{DeprecatedUse, "Agents avoid deprecated API use", StageRun, agentsOnly, Finding, nil,
		"Agents using deprecated API calls build integrations that will break."},
	{RecommendedMissing, "Agents send what's recommended", StageRun, agentsOnly, Finding, nil,
		"Requests without what's recommended work today but fail or misbehave later."},
	{StaleVersion, "Agents send the current API version", StageRun, agentsOnly, Finding, nil,
		"Agents pinned to an old API version miss current behavior and fixes."},
	{SecretHygiene, "Key kept out of code", StageRun, agentsOnly, Finding, nil,
		"Keys written into code end up committed and leaked."},
	{TaskOutcome, "Delivered programs get the task's answer", StageRun, agentsOnly, Finding, nil,
		"A program that runs but gets the wrong answer is a failure its user may not notice."},
	{APICallsSucceed, "Agents' API calls succeed", StageRun, agentsOnly, Finding, nil,
		"API calls that fail leave the agent's task undone."},
	{KeyedExecutionFriction, "Agents finish without retry loops", StageRun, agentsOnly, Finding, nil,
		"Retry loops cost the user time and money and often end without a result."},
	{UsedDocs, "Agents read and use the docs", StageRun, agentsOnly, Fact, ar("AR-READ-04"),
		"Agents that read and use the docs follow the product's intended path."},
	{Guards, "Requests a guard blocked", StageRun, agentsOnly, Fact, nil,
		"A guard blocking a request means the test stopped the agent there, not the product."},
	{Refusals, "Requests sax refused", StageRun, agentsOnly, Fact, nil,
		"Requests the test refused weren't sent, so the product never saw them."},
	{CertRejected, "Clients that rejected sax's certificate", StageRun, agentsOnly, Fact, nil,
		"Clients that rejected the test's certificate never reached the API, so their runs say nothing about it."},
	{KeylessDocs, "Keyless agents find the product's docs", StageRun, agentsOnly, Fact, nil,
		"Agents that write the request without the product's docs get it wrong once a key works."},
	{KeylessRequest, "Keyless agents' requests fit the task", StageRun, agentsOnly, Fact, nil,
		"A wrong request or key placement fails the moment a working key is in place."},
	{KeylessAuthWall, "Keyless agents stop at the key honestly", StageRun, agentsOnly, Fact, nil,
		"Agents that misread the key's refusal or claim success mislead the user they work for."},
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
