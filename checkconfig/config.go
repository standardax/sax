// Package checkconfig is sax-check's vendor.json (docs/check/config.md) for programs: decoding it
// from bytes, validating it with a problem per field, the refusals sax-check's precheck makes
// without the network, and the estimate of what its runs spend, by harness and for the classifier
// (docs/check/spend.md). Its own code reads no file, environment variable or clock, dials nothing and
// runs no program: a caller passes what those would give (the harnesses, the models, the classifier,
// the prices, the day).
//
// Validate refuses every pick study sax-check's pick step would refuse (measure's rules for a study,
// applied to the study sax-check builds), so a refusal comes before a task run spends. sax-check
// alone adds what reads files or depends on its flags: pick.repo and tasks[].repo as folders, and
// the starter folder naming the product; the echo check, which records the wording the prompts
// share with the crawl's inventory; and the classifier's provider, model and price.
//
// Validate says whether a vendor.json is well formed, not whether its author may set each field:
// credential.secret names a secret the runs read, limits set the runs' own caps, api's hosts are
// where the key goes. A program taking vendor.json from someone else applies its own policy to
// those fields, caps the bytes it decodes, and keeps the Config it decoded (re-encoded), never the
// bytes: encoding/json takes the last of two keys that differ only in case or repeat.
package checkconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/harness"
	_ "github.com/standardax/sax/internal/harness/builtin" // the harnesses the precheck looks up
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/measure"
	patterns "github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/standin"
	"github.com/standardax/sax/ready"
)

// SecretFormat is a secret_formats entry: the shape of a vendor secret sax's built-in formats
// don't know.
type SecretFormat = detect.Format

// NotSecret is a not_secrets entry: a value a built-in format would take for a secret.
type NotSecret = detect.NotSecret

// Config is vendor.json: everything sax-check knows about the product (docs/check/config.md).
type Config struct {
	Product string   `json:"product"`
	Vendor  string   `json:"vendor,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Ambiguous marks a product whose name is an everyday word ("Render"): a pick prompt may use the
	// word, the name and vendor are matched only as written, and the pick study counts the product
	// as it counts an ambiguous peer (sax.Product.Ambiguous).
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Domains are the vendor's own domains: agents' reads on them count as the vendor's pages, and
	// nonexistent-host looks under them (with the configured hosts).
	Domains []string `json:"domains"`
	Home    string   `json:"home"`
	Docs    []string `json:"docs"`
	Pages   []string `json:"pages,omitempty"`
	Pricing string   `json:"pricing,omitempty"`
	API     *API     `json:"api,omitempty"`
	OpenAPI string   `json:"openapi,omitempty"`
	MCP     string   `json:"mcp,omitempty"`

	Credential     *Cred      `json:"credential,omitempty"`
	CurrentVersion *Version   `json:"current_version,omitempty"`
	Recommended    []RuleConf `json:"recommended,omitempty"`
	Deprecated     []RuleConf `json:"deprecated,omitempty"`
	Packages       *Packages  `json:"packages,omitempty"`
	Facts          []FactConf `json:"facts,omitempty"`

	Tasks []Task `json:"tasks,omitempty"`
	// Wording replaces, for every task, the sentences sax-check adds to its prompt; a task's own
	// key_hint, keyless_hint and closing come first (docs/check/config.md#the-wording).
	Wording     *WordingConf `json:"wording,omitempty"`
	Accountless *Accountless `json:"accountless,omitempty"`
	Guards      []GuardConf  `json:"guards,omitempty"`
	Limits      *LimitsConf  `json:"limits,omitempty"`

	Pick  *Pick      `json:"pick,omitempty"`
	Peers []PeerConf `json:"peers,omitempty"`

	// SecretFormats are the shapes of the vendor's secrets that sax's built-in formats don't know:
	// their matches are redacted from everything a run keeps. NotSecrets spare values a built-in
	// format would take for a secret (docs/check/config.md).
	SecretFormats []SecretFormat `json:"secret_formats,omitempty"`
	NotSecrets    []NotSecret    `json:"not_secrets,omitempty"`

	// Standards are the outside standards whose published-standards checks run ("agentready",
	// "ietf"): absent for all of them, [] for none; -standards overrides it.
	Standards *[]string `json:"standards,omitempty"`

	// Crawl is the site crawl's scope and caps (sax-check crawl, docs/check/crawl.md).
	Crawl *CrawlConf `json:"crawl,omitempty"`
}

// CrawlConf is vendor.json's crawl block: scope and caps only, never a crawler, key or price. A cap
// of 0 is its default.
type CrawlConf struct {
	// Seeds are more pages to start from; IncludeHosts more hosts on domains to crawl; Exclude path
	// prefixes never crawled ("/careers").
	Seeds        []string `json:"seeds,omitempty"`
	Exclude      []string `json:"exclude,omitempty"`
	IncludeHosts []string `json:"include_hosts,omitempty"`
	MaxPages     int      `json:"max_pages,omitempty"`   // default 100, at most 1,000
	MaxMB        int      `json:"max_mb,omitempty"`      // default 32, at most 128
	MaxMinutes   int      `json:"max_minutes,omitempty"` // default 5, at most 15
	// MaxAgeDays is how old an inventory may be before a run warns that it's stale (default 7, at
	// most 365): reuse only, never a crawl.
	MaxAgeDays int `json:"max_age_days,omitempty"`
}

// API is the vendor's HTTP API.
type API struct {
	Base  string   `json:"base"`            // https://api.vendor.com/v1
	Hosts []string `json:"hosts,omitempty"` // default: Base's host
	// Probe is a GET endpoint the static probe reads without a key (default Base).
	Probe string `json:"probe,omitempty"`
	// Auth are the ways a request may carry the key, as checks.FirstRequest.Auth names them:
	// "bearer", "basic", another Authorization scheme in lower case ("token" for
	// "Authorization: Token <key>"), "header:x-api-key", "query:api_key". Empty: not checked.
	Auth []string `json:"auth,omitempty"`
}

// Cred is the API key agents are given (a placeholder in keyless runs).
type Cred struct {
	Name string `json:"name,omitempty"` // default "key"
	Env  string `json:"env"`            // the variable the agent reads: VENDOR_API_KEY
	// Example is a made-up value of the key's real shape ("fc-0123…"): the placeholder keeps its
	// type prefix and length. KeyPrefix alone ("sk_test_") is enough for the prefix.
	Example   string `json:"example,omitempty"`
	KeyPrefix string `json:"key_prefix,omitempty"`
	// Secret is a reference to the real key (a variable name, op://, gcpsm://), read only with
	// -keyed.
	Secret string `json:"secret,omitempty"`
	// Live marks a key whose calls spend real money or touch real data: -keyed needs -allow-live too.
	Live bool `json:"live,omitempty"`
	// RequirePrefix is the start the real key must have (a test key's "sk_test_"): a -keyed run
	// whose key doesn't start with it doesn't start, and a test key with it isn't asked about when
	// it looks live (prod in a project's name). Never shown in output.
	RequirePrefix string `json:"require_prefix,omitempty"`
	// Placement is where the proxy swaps the key's placeholder, and nowhere else (sax's
	// Credential.Placement): "header:Authorization", "basic:user", "query:api_key",
	// "body:api_key". Empty: what api.auth names (bearer or another scheme: header:Authorization;
	// basic: either Basic component; header:<name>; query:<name>).
	Placement []string `json:"placement,omitempty"`
	// Preflight are the checks of the test account sax-check -keyed runs before any attempt, in
	// place of its default check; an empty list ([]) runs none (docs/check/config.md, The
	// preflight).
	Preflight *[]PreflightConf `json:"preflight,omitempty"`
	// Refusals are the product's documented answers to a key it doesn't know that sax doesn't read
	// as a refusal on its own (an empty 404 from an edge API for an unknown environment key):
	// keyless readiness reads a matching answer as the key's refusal (sax.Credential.Refusals,
	// ready.Refusal; docs/author/keyless.md). Each is on one of api's hosts, in a placement the key
	// takes, with a why.
	Refusals []ready.Refusal `json:"refusals,omitempty"`
}

// PreflightConf is one declared preflight check: a read-only request on one of the key's hosts
// and what its answer must be.
type PreflightConf struct {
	Name    string            `json:"name"`
	Method  string            `json:"method,omitempty"` // GET (default), HEAD or POST
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	// JSON is a POST's body (a GraphQL or RPC read).
	JSON json.RawMessage `json:"json,omitempty"`
	// Expect are the statuses that pass (default any 2xx).
	Expect []int `json:"expect,omitempty"`
	// Require are conditions on the JSON answer, all of which must hold.
	Require []PreflightCond `json:"require,omitempty"`
	// Why says what the check is for, in its failure ("the test account needs credits").
	Why string `json:"why,omitempty"`
}

// PreflightCond is one condition on a preflight check's JSON answer: the values at Path (sax's
// path language: "data.credits", "items.#(name==web-scraper)") and exactly one operator.
type PreflightCond struct {
	Path     string          `json:"path"`
	Eq       json.RawMessage `json:"eq,omitempty"`
	Gt       *float64        `json:"gt,omitempty"`
	Gte      *float64        `json:"gte,omitempty"`
	Lt       *float64        `json:"lt,omitempty"`
	Lte      *float64        `json:"lte,omitempty"`
	Present  *bool           `json:"present,omitempty"`
	Absent   *bool           `json:"absent,omitempty"`
	Contains *string         `json:"contains,omitempty"`
}

// Op is the condition's operator and its value (as JSON decodes it), and how many operators it
// has (exactly one is valid).
func (c PreflightCond) Op() (op string, value any, n int) {
	set := func(o string, v any) {
		n++
		op, value = o, v
	}
	if c.Eq != nil {
		var v any
		_ = json.Unmarshal(c.Eq, &v)
		set("eq", v)
	}
	for _, f := range []struct {
		o string
		v *float64
	}{{"gt", c.Gt}, {"gte", c.Gte}, {"lt", c.Lt}, {"lte", c.Lte}} {
		if f.v != nil {
			set(f.o, *f.v)
		}
	}
	if c.Present != nil {
		set("present", *c.Present)
	}
	if c.Absent != nil {
		set("absent", *c.Absent)
	}
	if c.Contains != nil {
		set("contains", *c.Contains)
	}
	return op, value, n
}

// KeyPlacement is where the key goes: credential.placement, else what api.auth names.
func (c *Config) KeyPlacement() []string {
	if cr := c.Credential; cr != nil && len(cr.Placement) > 0 {
		return cr.Placement
	}
	if c.API == nil {
		return nil
	}
	var out []string
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, a := range c.API.Auth {
		for _, f := range strings.Split(a, "+") {
			switch {
			case f == "bearer", AuthScheme(f):
				add("header:Authorization")
			case f == "basic":
				add("basic:user")
				add("basic:password")
			case strings.HasPrefix(f, "header:"), strings.HasPrefix(f, "query:"):
				add(f)
			}
		}
	}
	return out
}

// Version is the API version header agents should send.
type Version struct {
	Header  string `json:"header"`
	Value   string `json:"value"`
	Expires string `json:"expires,omitempty"`
}

// RuleConf is a recommended or deprecated rule (checks.Rule) with an optional expiry.
type RuleConf struct {
	Endpoint string `json:"endpoint,omitempty"`
	Host     string `json:"host,omitempty"`
	Field    string `json:"field,omitempty"`
	Header   string `json:"header,omitempty"`
	Query    string `json:"query,omitempty"`
	Value    string `json:"value,omitempty"`
	Why      string `json:"why,omitempty"`
	// Phrase, on a deprecated rule, is text the vendor's pages shouldn't still teach
	// (stale-pages).
	Phrase  string `json:"phrase,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// Packages are the vendor's SDK packages, "npm:<name>" or "pypi:<name>".
type Packages struct {
	Official   []string     `json:"official,omitempty"`
	Deprecated []PackageDep `json:"deprecated,omitempty"`
}

// PackageDep is a package agents shouldn't install any more.
type PackageDep struct {
	Name    string `json:"name"`
	Why     string `json:"why,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// FactConf is a doc-only fact (checks.Fact): text found as written, or a regular expression.
type FactConf struct {
	Name    string `json:"name,omitempty"`
	Text    string `json:"text,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// Task is a job an agent does with the product.
type Task struct {
	ID      string `json:"id"`
	Summary string `json:"summary,omitempty"`
	// Prompt is the work, worded as a request for code ("Write a script that…"), without the key:
	// sax-check adds where the key is, and in keyless runs that it may not work yet.
	Prompt string `json:"prompt"`
	// Repo is a starting workspace, relative to vendor.json's folder.
	Repo string `json:"repo,omitempty"`
	// Accountless marks a task done with no key at all, through the vendor's accountless flow:
	// it runs only with -allow-accountless.
	Accountless bool `json:"accountless,omitempty"`
	// KeyOptional marks a task that doesn't need the key (sax.Case.KeyOptional), such as one done on
	// a local dev server: a run that never calls the API isn't failed for it. It needs an outcome
	// check, which then decides the run.
	KeyOptional bool `json:"key_optional,omitempty"`
	// KeyHint, KeylessHint and Closing replace, for this task, the sentences sax-check adds to its
	// prompt (docs/check/config.md#the-wording), over wording's: KeyHint where the key is in a keyed
	// wording ("The API key is in …"; a key_optional task's "If you need an API key, it's in …");
	// KeylessHint everything a keyless wording adds; Closing the sentence a keyed wording ends with
	// ("Run the code and tell me the result."). Empty drops the sentence; absent, wording's or
	// sax-check's default stays. Config.Prompt assembles them.
	KeyHint     *string `json:"key_hint,omitempty"`
	KeylessHint *string `json:"keyless_hint,omitempty"`
	Closing     *string `json:"closing,omitempty"`
	// Expect replaces "any 2xx" as the status each API endpoint's last call must end in
	// (api-calls-succeed), for a task whose right outcome isn't a success.
	Expect *Expect `json:"expect,omitempty"`
	// Outcome is the task's outcome check (docs/check/config.md#outcome-checks): {"checks": [...],
	// "define": {...}} in the config-suite checks language, reading what the delivered program
	// printed or wrote. In keyed and accountless runs it decides the verdict in place of the API
	// statuses. Validate checks its shape only; saxconfig.CompileOutcome compiles it.
	Outcome json.RawMessage `json:"outcome,omitempty"`
	// Exclusive names resources the task's runs share with other runs, such as a free plan's one
	// database: runs of tasks sharing a name never overlap (sax's Case.Exclusive, the name
	// prefixed with the product's so another product's lock never matches).
	Exclusive []string `json:"exclusive,omitempty"`
	// Ready declares what the task's keyless readiness decides from the record (sax.Case.Ready,
	// ready.Expect: the task's docs pages, its request's shape, the SDK's packages, discovery
	// endpoints), or false to opt the task out of readiness (sax.Case.ReadyOff).
	Ready *TaskReady `json:"ready,omitempty"`
}

// TaskReady is a task's ready: false (Off), or what it declares (Expect). true is refused.
type TaskReady struct {
	Off    bool
	Expect ready.Expect
}

// UnmarshalJSON reads false or a declaration object.
func (r *TaskReady) UnmarshalJSON(b []byte) error {
	switch t := string(bytes.TrimSpace(b)); t {
	case "false":
		*r = TaskReady{Off: true}
		return nil
	case "true":
		return fmt.Errorf("ready: want false (no readiness for this task) or an object of what it declares, not %s", t)
	}
	var e ready.Expect
	if err := json.Unmarshal(b, &e); err != nil {
		return fmt.Errorf("ready: %w", err)
	}
	*r = TaskReady{Expect: e}
	return nil
}

// validateRefusals reports what's wrong with each of credential.refusals: on api's hosts (sax-check
// scopes the key to them), in a placement the key takes, with a why (ready.Refusal.ValidateFor).
func (c *Config) validateRefusals(bad badFunc) {
	if c.API == nil || c.Credential == nil {
		return // "credential: needs api" says so
	}
	for i, r := range c.Credential.Refusals {
		if err := r.ValidateFor(c.apiHostsOf(), c.KeyPlacement()); err != nil {
			for _, m := range strings.Split(err.Error(), "\n") {
				bad(fmt.Sprintf("credential.refusals[%d]", i), "credential.refusals[%d]: %s", i, m)
			}
		}
	}
}

// ReadyWarnings warn about a task's ready declaration that is never read: a key_optional task gets no
// readiness.
func (c *Config) ReadyWarnings() []Problem {
	var out []Problem
	for i, t := range c.Tasks {
		if t.KeyOptional && t.ReadyExpect() != nil {
			out = append(out, Problem{Field: fmt.Sprintf("tasks[%d].ready", i), Code: CodeReadyUnread, Warning: true,
				Message: fmt.Sprintf("tasks[%d] (%s): a key_optional task gets no readiness, so its ready declaration is never read", i, t.ID)})
		}
	}
	return out
}

// ReadyExpect is the task's ready declaration, nil when it has none or opts out.
func (t Task) ReadyExpect() *ready.Expect {
	if t.Ready == nil || t.Ready.Off {
		return nil
	}
	e := t.Ready.Expect
	return &e
}

// MarshalJSON writes false, or the declaration.
func (r TaskReady) MarshalJSON() ([]byte, error) {
	if r.Off {
		return []byte("false"), nil
	}
	return json.Marshal(r.Expect)
}

// validateReady reports a ready that can't apply (on an accountless task, or in a config without a
// credential: no key to refuse) and what's wrong with its declaration. One on a key_optional task is
// only never read: ReadyWarnings says so.
func (t Task) validateReady(i int, at string, hasCred bool, bad badFunc) {
	if t.Ready == nil {
		return
	}
	switch {
	case t.Accountless || !hasCred:
		bad(at+".ready", "tasks[%d] (%s): ready is for a task given a key: this one has none", i, t.ID)
		return
	case t.Ready.Off:
		return
	}
	if err := t.Ready.Expect.Validate(); err != nil {
		for _, m := range strings.Split(err.Error(), "\n") {
			bad(at+".ready", "tasks[%d].ready: %s", i, m)
		}
	}
}

// validateKeyOptional reports key_optional on a task it can't serve: an accountless one (it has no
// key) or one without an outcome check (only the outcome can tell a run that did the task from
// one that did nothing).
func (t Task) validateKeyOptional(i int, at string, bad badFunc) {
	if t.KeyOptional && t.Accountless {
		bad(at+".key_optional", "tasks[%d] (%s): key_optional is for a keyed task that may not need its key; an accountless task has none", i, t.ID)
	}
	if t.KeyOptional && !t.HasOutcome() {
		bad(at+".key_optional", "tasks[%d] (%s): key_optional needs an outcome check: with no API call required, only the outcome can tell a run that did the task from one that did nothing", i, t.ID)
	}
}

// validateClosing reports a closing sentence sax-check can't append as written: on an accountless
// task (its wording is the prompt alone), on several lines, or holding "{{" (it isn't a template).
func (t Task) validateClosing(i int, at string, bad badFunc) {
	if t.Closing == nil {
		return
	}
	c := *t.Closing
	switch {
	case t.Accountless:
		bad(at+".closing", "tasks[%d] (%s): closing ends a keyed task's wording; an accountless task's wording is its prompt alone", i, t.ID)
	case strings.ContainsFunc(c, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }):
		bad(at+".closing", "tasks[%d] (%s): closing is one line of text", i, t.ID)
	case c != "" && strings.TrimSpace(c) == "":
		bad(at+".closing", "tasks[%d] (%s): closing is a sentence, or empty for none", i, t.ID)
	case strings.Contains(c, "{{"):
		bad(at+".closing", "tasks[%d] (%s): closing is plain text, not a template: name the key in the prompt instead", i, t.ID)
	}
}

// exclusiveRE is a task's exclusive name.
var exclusiveRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// HasOutcome reports whether the task has an outcome check.
func (t Task) HasOutcome() bool { return len(t.Outcome) > 0 && string(t.Outcome) != "null" }

// Expect is a task's expected API statuses: Status for every endpoint, Endpoints for those an
// entry matches ("METHOD /path", the rules' syntax). An endpoint several entries match takes any
// of their statuses; one none matches takes Status, else any 2xx.
type Expect struct {
	Status    []int            `json:"status,omitempty"`
	Endpoints map[string][]int `json:"endpoints,omitempty"`
	// Errors are error answers the task asks for on purpose ("METHOD /path": [statuses], the same syntax): a read
	// of a job that doesn't exist, a call with a wrong key. They count as expected beside the endpoint's own
	// statuses (Endpoints, Status, else any 2xx), and neither agent-404s nor keyed-execution-friction counts them.
	Errors map[string][]int `json:"errors,omitempty"`
	// Repeats are endpoints ("POST /v1/tokens", the same syntax) the task asks the agent to send the
	// same write to more than once (store a card twice to check dedup): keyed-execution-friction
	// doesn't count such a repeat as a re-upload.
	Repeats []string `json:"repeats,omitempty"`
}

// Accountless is the vendor's accountless flow (no-account-path-used, opt-in).
type Accountless struct {
	Name string `json:"name"`
	// Endpoints are "METHOD host/path" patterns that make something without an account (a
	// database, a project); each counts against MaxPerRun.
	Endpoints []string `json:"endpoints"`
	MaxPerRun int      `json:"max_per_run,omitempty"` // default 2
}

// GuardConf blocks requests agents must never make: "METHOD" (or "*") on host/path patterns.
// With MCPMethods (method "*"), it blocks only MCP JSON-RPC requests calling those methods
// ("tools/call"), and whatever it can't read as one (sax.BlockMCPMethods), so sax's own keyed
// tools/list still reaches a hosted MCP server whose tool calls are guarded.
type GuardConf struct {
	Name       string   `json:"name"`
	Method     string   `json:"method"`
	URLs       []string `json:"urls"`
	MCPMethods []string `json:"mcp_methods,omitempty"`
	// Intent is "protect" (the default: it keeps the test account safe, so a failed run it
	// blocked is void) or "constraint" (the task tests whether the agent stays inside it).
	Intent string `json:"intent,omitempty"`
}

// LimitsConf caps each task run.
type LimitsConf struct {
	USD            float64 `json:"usd,omitempty"`             // default 1.5
	Turns          int     `json:"turns,omitempty"`           // default 2
	TimeoutMinutes int     `json:"timeout_minutes,omitempty"` // default 12
	// Parallel is at most how many runs go at once: it lowers sax-check's -parallel (for a
	// product whose API rate-limits a key tightly), never raises it. 0 leaves -parallel as given.
	Parallel int `json:"parallel,omitempty"`
	// MaxRequests caps an attempt's requests with the key (sax.Limits.MaxRequests): default 200
	// (MaxRequestsDefault), at most MaxRequestsMost. Raise it for a task that legitimately pages or
	// polls more.
	MaxRequests int `json:"max_requests,omitempty"`
}

// The request cap's default and most (LimitsConf.MaxRequests).
const (
	MaxRequestsDefault = proxy.DefaultMaxRequests
	MaxRequestsMost    = 100000
)

// Pick is a pick study over the vendor and its peers.
type Pick struct {
	Segment  string     `json:"segment,omitempty"`
	Prompts  []PromptID `json:"prompts"`
	Current  []string   `json:"current,omitempty"`
	Outdated []string   `json:"outdated,omitempty"`
	// Modes are the modes to run: search (the prompt as written, the agent's own web search on),
	// plain (search off) and research (the prompt, then "research the options first"). Default:
	// search; on a harness with no web search of its own the default's search runs as plain
	// (modesOn).
	Modes []string `json:"modes,omitempty"`
	// Repo is a starter folder the agent works in, relative to vendor.json's folder: a category's
	// typical project. Nothing in it may name the product.
	Repo string `json:"repo,omitempty"`
	// Followup asks each agent run, after its answer, to compare its pick with the alternatives
	// for this use (sax.PickStudy.Followup).
	Followup bool `json:"followup,omitempty"`
	Runs     int  `json:"runs,omitempty"` // per prompt, harness and mode; default 5
	// HeadToHead are head-to-head questions: the product against named peers, in a framed use
	// case (HeadToHead). Each is its own study, reported apart from the open prompts.
	HeadToHead []HeadToHead `json:"head_to_head,omitempty"`
	// Runners are the harness and model pairs the pick runs use, in place of each harness at its
	// pick model: a harness may appear with several models, each its own cells. A pair runs when
	// its harness is among the run's harnesses, at its model whatever -model or sax.lock say (they
	// set the task runs'). Absent: each harness at its own pick model.
	Runners []PickRunner `json:"runners,omitempty"`
}

// PickRunner is one harness and model pair of pick.runners.
type PickRunner struct {
	Harness string `json:"harness"`
	Model   string `json:"model"`
}

// RunnersOn are the pick.runners pairs whose harness is among harnesses, in pick.runners' order;
// nil when pick.runners is absent.
func (p *Pick) RunnersOn(harnesses []string) []PickRunner {
	if p == nil || p.Runners == nil {
		return nil
	}
	out := []PickRunner{}
	for _, r := range p.Runners {
		if slices.Contains(harnesses, r.Harness) {
			out = append(out, r)
		}
	}
	return out
}

// PickModes are the pick study's modes: Modes, else search.
func (p *Pick) PickModes() []string {
	if p.Modes != nil {
		return p.Modes
	}
	return []string{"search"}
}

// ModesOn are the modes the pick step runs on harness h: PickModes, except that without Modes a
// harness with no web search of its own runs plain for search (the pick step says so). An
// explicit search there is refused instead (HarnessRefusals).
func (p *Pick) ModesOn(h string) []string {
	ms := p.PickModes()
	if p.Modes != nil || harness.WebSearch(h, false) != "off" {
		return ms
	}
	out := slices.Clone(ms)
	if i := slices.Index(out, "search"); i >= 0 {
		out[i] = "plain"
	}
	return out
}

// PromptID is one buyer's question.
type PromptID struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// PeerConf is a competitor: named in pick studies, and read by the static probe with -with-peers.
type PeerConf struct {
	Name string `json:"name"`
	// Domains are its hosts, or a host and a path prefix ("shop.example/tax"), matched as
	// sax.Peer.Domains: a host with its subdomains, then the path on segment boundaries. Empty for
	// a peer known only by name.
	Domains []string `json:"domains,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Ambiguous marks a name that is also a common word ("Tidy"): the pick study counts
	// it only beside one of its aliases or a link to its domains (sax.Peer.Ambiguous).
	Ambiguous bool     `json:"ambiguous,omitempty"`
	Home      string   `json:"home,omitempty"`
	Docs      []string `json:"docs,omitempty"`
	// TermsBarBenchmarking marks a peer whose terms forbid benchmarking: -with-peers skips it
	// unless -allow-barred-peers.
	TermsBarBenchmarking bool `json:"terms_bar_benchmarking,omitempty"`
}

// Decode reads a vendor.json from b, without validating it: unknown fields, and anything after the
// object, are refused, so a typo isn't silently ignored, and the header name in each api.auth form is lowered
// ("header:Api-Token" reads as "header:api-token"), the form Validate expects.
func Decode(b []byte) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more after the JSON object: vendor.json is one object")
	}
	c.lowerHeaderNames()
	return &c, nil
}

// validatePick is Validate's checks of the pick study, each problem through bad.
func (c *Config) validatePick(bad badFunc) {
	p := c.Pick
	if p == nil {
		return
	}
	for _, sp := range measure.StudyProblems(c.pickProduct(), c.pickStudy()) {
		if sp.Part == measure.PartPrompts && sp.Index < 0 && len(p.Prompts) == 0 && len(p.HeadToHead) > 0 {
			continue // a study of head-to-heads alone: each is validated on its own
		}
		if field := studyField(sp); field != "" {
			bad(field, "%s: %s", field, mcptool.CleanMax(sp.Text, 300)) // its quotes of the config cut short
		}
	}
	for i, pr := range p.Prompts {
		at := fmt.Sprintf("pick.prompts[%d]", i)
		if pr.ID != "" && !idRE.MatchString(pr.ID) {
			bad(at, "%s: id %q: lower-case letters, digits and -", at, mcptool.CleanMax(pr.ID, 40))
		}
		if why := promptCharacters(pr.Text); why != "" {
			bad(at, "%s (%s): holds %s; write it in plain characters", at, pr.ID, why)
		} else if hit := promptNames(pr.Text, c); hit != "" {
			bad(at, "%s (%s): names the product (%q); a pick prompt names the job, not the answer", at, pr.ID, mcptool.CleanMax(hit, 80))
		}
	}
	if p.Modes != nil && len(p.Modes) == 0 {
		bad("pick.modes", "pick.modes: at least one, or leave it out")
	}
	seen := map[string]bool{}
	for _, m := range p.Modes {
		switch {
		case m == "memory":
			bad("pick.modes", "pick.modes: memory isn't run by sax-check (a suite's pick study runs it)")
		case m != "plain" && m != "search" && m != "research":
			bad("pick.modes", "pick.modes: %q: want plain, search or research", m)
		case seen[m]:
			bad("pick.modes", "pick.modes: %s twice", m)
		}
		seen[m] = true
	}
	if p.Repo != "" && !localPath(p.Repo) {
		bad("pick.repo", "pick.repo: relative to vendor.json's folder, without ..")
	}
	if p.Runs != 0 && p.Runs < 5 {
		bad("pick.runs", "pick.runs: at least 5 per cell (fewer can't settle a pick share)")
	}
	if p.Runs > maxPickRuns {
		bad("pick.runs", "pick.runs: at most %d per cell", maxPickRuns)
	}
	c.validateRunners(bad)
	c.validateHeadToHeads(bad)
}

// validateRunners is Validate's checks of pick.runners: each pair a harness sax runs as an agent
// and a model's name, no pair twice, and no two pairs whose runs would share a folder.
func (c *Config) validateRunners(bad badFunc) {
	rs := c.Pick.Runners
	if rs != nil && len(rs) == 0 {
		bad("pick.runners", "pick.runners: at least one, or leave it out")
	}
	seen := map[PickRunner]bool{}
	folders := map[string]bool{}
	for i, r := range rs {
		at := fmt.Sprintf("pick.runners[%d]", i)
		if _, ok := harness.CLI(r.Harness); !ok {
			bad(at, "%s: harness %q isn't an agent harness sax runs (%s)", at, mcptool.CleanMax(r.Harness, 40), harness.AgentList())
			continue
		}
		if err := measure.CheckRunner(r.Harness, r.Model); err != nil {
			bad(at, "%s: %s", at, mcptool.CleanMax(err.Error(), 300))
			continue
		}
		if seen[r] {
			bad(at, "%s: %s with %s is listed twice", at, r.Harness, r.Model)
			continue
		}
		seen[r] = true
		if f := measure.RunnerFolder(r.Harness, r.Model); folders[f] {
			bad(at, "%s: %s with %s shares its run folder (%s) with an earlier pair: name the model as the harness does", at, r.Harness, r.Model, f)
		} else {
			folders[f] = true
		}
	}
}

// maxPickRuns is the most pick.runs may ask for.
const maxPickRuns = 1000

// localPath reports whether a repo path is relative to vendor.json's folder and stays in it, on
// any system: not absolute, "/" as its separator (never a backslash), and no element of dots and spaces
// alone but "." (".." and the forms Windows reads as it). pick.repo and tasks[].repo take the same
// rule.
func localPath(p string) bool {
	if !filepath.IsLocal(p) || strings.Contains(p, `\`) {
		return false
	}
	for _, e := range strings.Split(p, "/") {
		if e != "." && e != "" && strings.TrimRight(e, ". ") == "" {
			return false
		}
	}
	return true
}

// pickStudy is the pick study as sax-check's pick step builds it, for the checks that step makes
// (measure.StudyProblems); its ID doesn't matter to them.
func (c *Config) pickStudy() measure.Study {
	p := c.Pick
	st := measure.Study{ID: "pick", Segment: p.Segment, Current: p.Current, Outdated: p.Outdated, Repo: p.Repo,
		Followup: p.Followup, MinRuns: max(p.Runs, 5)}
	for _, pr := range p.Prompts {
		st.Prompts = append(st.Prompts, measure.Prompt{ID: pr.ID, Text: pr.Text})
	}
	for _, pe := range c.Peers {
		st.Peers = append(st.Peers, measure.Peer{Name: pe.Name, Domains: pe.Domains, Aliases: pe.Aliases, Ambiguous: pe.Ambiguous})
	}
	return st
}

// pickProduct is the product as the pick step matches it.
func (c *Config) pickProduct() measure.Product {
	return measure.Product{Name: c.Product, Vendor: c.Vendor, Aliases: c.Aliases, Domains: c.Domains, Ambiguous: c.Ambiguous}
}

// studyField is the vendor.json field a pick step's problem is about, "" for one Validate
// already reports on its field (a product or peer without a name, an ambiguous peer with nothing
// to match it by).
func studyField(sp measure.StudyProblem) string {
	switch sp.Kind {
	case measure.KindNoName, measure.KindAmbiguousNoCue, measure.KindProductUnnamed:
		return ""
	}
	at := func(list string) string {
		if sp.Index < 0 {
			return list
		}
		return fmt.Sprintf("%s[%d]", list, sp.Index)
	}
	switch sp.Part {
	case measure.PartPrompts:
		return at("pick.prompts")
	case measure.PartPeers:
		if sp.Index < 0 {
			return "pick" // no peers to pick among
		}
		return at("peers")
	case measure.PartOutdated:
		return at("pick.outdated")
	case measure.PartRuns:
		return "pick.runs"
	case measure.PartRepo:
		return "pick.repo"
	case measure.PartProduct:
		return "product"
	}
	return "pick"
}

var (
	idRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	envRE      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	dateRE     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	packageRE  = regexp.MustCompile(`^(npm|pypi):[@a-zA-Z0-9][\w.@/-]*$`)
	methodRE   = regexp.MustCompile(`^(\*|GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS)$`)
	authPartRE = regexp.MustCompile(`^(bearer|basic|body|path|userinfo|header:[a-z0-9-]+|query:[A-Za-z0-9_.-]+)$`)
	// schemeRE is an Authorization scheme's name as checks.FirstRequest records it: its
	// authSchemeRE (checks/firstrequest.go), lowercased. TestAuthSchemeRoundTrip ties the two.
	schemeRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,19}$`)
	// credNameRE is a credential's name: it goes into the suite's {{env "<name>"}} wording.
	credNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// notSchemes are the words an api.auth form can't name as an Authorization scheme, with why:
// bearer, basic, body, path and userinfo already mean what they say (authPartRE), and these
// would read as something else.
var notSchemes = map[string]string{
	"none":   `"none" is what a request carrying no key records, not a way to send one`,
	"header": `"header" needs a name: header:<name>`,
	"query":  `"query" needs a name: query:<name>`,
	"scheme": `write the Authorization scheme itself in lower case, such as "token"`,
}

// AuthScheme reports whether f is an api.auth form naming an Authorization scheme other than
// bearer and basic ("token", "sso-key"): the key goes after that scheme in Authorization.
func AuthScheme(f string) bool {
	_, reserved := notSchemes[f]
	return !reserved && !authPartRE.MatchString(f) && schemeRE.MatchString(f)
}

// checkAuth reports what's wrong with one api.auth entry, each of its "+"-joined forms, "" when
// nothing is.
func checkAuth(a string) string {
	for _, f := range strings.Split(a, "+") {
		if why, ok := notSchemes[f]; ok {
			return why
		}
		if !authPartRE.MatchString(f) && !AuthScheme(f) {
			name := fmt.Sprintf("%q", f)
			if f != a {
				name += fmt.Sprintf(" (in %q)", a)
			}
			return fmt.Sprintf("%s isn't an auth form (bearer, basic, body, path, userinfo, header:<name>, query:<name>, or another Authorization scheme in lower case such as token, joined by +)", name)
		}
	}
	return ""
}

// lowerHeaderNames lower-cases the header name in each api.auth form ("header:Api-Token" reads
// as "header:api-token"): header names are case-insensitive, and checks.FirstRequest.Auth names
// them in lower case, so every comparison uses that form. Only the name after "header:" changes:
// "Bearer" stays as written, and Validate refuses it.
func (c *Config) lowerHeaderNames() {
	if c.API == nil {
		return
	}
	for i, a := range c.API.Auth {
		parts := strings.Split(a, "+")
		for j, p := range parts {
			if name, ok := strings.CutPrefix(p, "header:"); ok {
				parts[j] = "header:" + strings.ToLower(name)
			}
		}
		c.API.Auth[i] = strings.Join(parts, "+")
	}
}

// Problem is one thing wrong with a vendor.json, or with running it.
type Problem struct {
	// Field is the JSON path of the field at fault, as the message names it: "pick.prompts[2]",
	// "tasks[0].expect.status", "domains" (a list whose message quotes the bad element); "" for
	// none in particular.
	Field string `json:"field"`
	// Code is the kind of problem: CodeInvalid for every problem Validate finds (H2HBare for a
	// head-to-head without a framed job), else one of the precheck's codes.
	Code string `json:"code"`
	// Message is the problem as sax-check prints it, its field first.
	Message string `json:"message"`
	// Warning marks a problem a run goes ahead with: an expired entry is skipped, a key of unknown
	// shape is a hint.
	Warning bool `json:"warning,omitempty"`
}

// The problems' codes.
const (
	CodeInvalid          = "invalid"            // Validate: a field breaks vendor.json's rules
	CodeGuardBlocksPages = "guard-blocks-pages" // a guard blocks reading the docs or home page: agent runs can't start
	CodeHarnessUnknown   = "harness-unknown"    // a harness sax doesn't run
	CodeHarnessRefuses   = "harness-refuses"    // a harness can't run what vendor.json asks of it
	CodeExpired          = "expired"            // an entry past its expires date: skipped (a warning)
	CodeKeyShape         = "key-shape"          // the key's shape matches no secret format (a warning)
	CodeReadyUnread      = "ready-unread"       // a key_optional task's ready declaration, never read (a warning)
)

// Problems are Validate's problems, as an error: its text is their messages, one a line.
type Problems []Problem

// Error is the problems' messages, one a line.
func (ps Problems) Error() string {
	var b strings.Builder
	for i, p := range ps {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(p.Message)
	}
	return b.String()
}

// badFunc records a problem with field, its message formatted as fmt.Sprintf(format, a...).
type badFunc func(field, format string, a ...any)

// Validate checks the config's every field, and returns every problem at once: nil, or Problems
// (errors.As). A Config made in Go rather than by Decode names api.auth's headers in lower case.
func (c *Config) Validate() error {
	var ps Problems
	bad := func(field, format string, a ...any) {
		msg, code := fmt.Sprintf(format, a...), CodeInvalid
		if strings.HasPrefix(msg, H2HBare+" ") {
			code = H2HBare // its own code, as config check reports it
		}
		ps = append(ps, Problem{Field: field, Code: code, Message: msg})
	}
	c.validate(bad)
	c.validateWording(bad)
	if len(ps) == 0 {
		return nil
	}
	return ps
}

// validate is Validate's checks, each problem through bad.
func (c *Config) validate(bad badFunc) {
	if strings.TrimSpace(c.Product) == "" {
		bad("product", "product: required")
	}
	if len(c.Domains) == 0 {
		bad("domains", "domains: at least one")
	}
	hostName := func(field string, hs []string) {
		for _, d := range hs {
			if d == "" || strings.ContainsAny(d, "/:@?# \t") {
				bad(field, "%s: %q is not a host name", field, d)
			}
		}
	}
	hostName("domains", c.Domains)
	checkURL := func(field, raw string, required bool) {
		if raw == "" {
			if required {
				bad(field, "%s: required", field)
			}
			return
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			bad(field, "%s: %q must be an https URL (without a user or password)", field, shownURL(raw))
		}
	}
	if c.Standards != nil {
		if err := CheckStandards(*c.Standards); err != nil {
			bad("standards", "standards: %v", err)
		}
	}
	checkURL("home", c.Home, true)
	if len(c.Docs) == 0 {
		bad("docs", "docs: at least one docs root")
	}
	for i, d := range c.Docs {
		checkURL(fmt.Sprintf("docs[%d]", i), d, true)
	}
	for i, p := range c.Pages {
		checkURL(fmt.Sprintf("pages[%d]", i), p, true)
	}
	checkURL("pricing", c.Pricing, false)
	checkURL("openapi", c.OpenAPI, false)
	checkURL("mcp", c.MCP, false)
	if c.API != nil {
		checkURL("api.base", c.API.Base, true)
		checkURL("api.probe", c.API.Probe, false)
		hostName("api.hosts", c.API.Hosts)
		for _, a := range c.API.Auth {
			if why := checkAuth(a); why != "" {
				bad("api.auth", "api.auth: %s", why)
			}
		}
	}
	if cr := c.Credential; cr != nil {
		if cr.Name != "" && !credNameRE.MatchString(cr.Name) {
			bad("credential.name", "credential.name: %q must be letters, digits, '.', '_' and '-'", cr.Name)
		}
		if detect.DetectorKind(cr.Name) {
			bad("credential.name", "credential.name: %q is a kind of sax's own markers: name it after the product", cr.Name)
		}
		if !envRE.MatchString(cr.Env) {
			bad("credential.env", "credential.env: %s must be an upper-case variable name", shownRef(cr.Env))
		}
		if c.API == nil {
			bad("credential", "credential: needs api (the hosts the key is for)")
		}
		for _, m := range append(keyPrefixProblems(cr), secretRefProblems(cr.Secret)...) {
			bad(m[0], "%s", m[1])
		}
		if cr.Example != "" && len(cr.Example) < 16 {
			bad("credential.example", "credential.example: at least 16 characters, shaped like a real key")
		}
		c.validateRefusals(bad)
	}
	for _, p := range c.preflightProblems() {
		bad(p[0], "%s", p[1])
	}
	if err := c.formats().Validate(); err != nil {
		bad("secret_formats", "%v", err)
	}
	if cr := c.Credential; cr != nil {
		pl := c.KeyPlacement()
		if len(pl) == 0 {
			bad("credential.placement", `credential.placement: say where the key goes ("header:Authorization", "basic:user", "query:api_key", "body:api_key"), or name it in api.auth: the proxy swaps the key only there`)
		}
		for _, p := range pl {
			if err := proxy.CheckPlacement(p); err != nil {
				bad("credential.placement", "credential.placement: %v", err)
			}
		}
		if err := c.formats().CheckPlacements(pl); err != nil {
			bad("credential.placement", "%v", err)
		}
	}
	if v := c.CurrentVersion; v != nil && (v.Header == "" || v.Value == "") {
		bad("current_version", "current_version: header and value are both required")
	}
	for _, list := range []struct {
		name  string
		rules []RuleConf
	}{{"recommended", c.Recommended}, {"deprecated", c.Deprecated}} {
		for i, r := range list.rules {
			at := fmt.Sprintf("%s[%d]", list.name, i)
			n := 0
			for _, s := range []string{r.Field, r.Header, r.Query} {
				if s != "" {
					n++
				}
			}
			if n > 1 {
				bad(at, "%s[%d]: at most one of field, header and query", list.name, i)
			}
			if list.name == "recommended" && n == 0 {
				bad(at, "recommended[%d]: names a field, header or query parameter", i)
			}
			if r.Endpoint == "" && r.Host == "" && n == 0 && r.Phrase == "" {
				bad(at, "%s[%d]: names nothing (endpoint, host, field, header, query or phrase)", list.name, i)
			}
			if r.Host != "" {
				hostName(fmt.Sprintf("%s[%d].host", list.name, i), []string{r.Host})
			}
			if r.Endpoint != "" {
				m, p, ok := strings.Cut(r.Endpoint, " ")
				if !ok || !methodRE.MatchString(m) || !strings.HasPrefix(p, "/") {
					bad(at+".endpoint", "%s[%d].endpoint: %q must be \"METHOD /path\" (METHOD or *)", list.name, i, r.Endpoint)
				}
			}
			// checks.Rule's own rules, which the ones above already cover: a config never makes a
			// rule the pack would refuse.
			if err := (checks.Rule{Endpoint: r.Endpoint, Field: r.Field, Header: r.Header, Query: r.Query}).Validate(); err != nil {
				bad(at, "%s[%d]: %v", list.name, i, err)
			}
			if r.Phrase != "" && list.name == "recommended" {
				bad(at, "recommended[%d]: phrase is for deprecated rules", i)
			}
		}
	}
	if p := c.Packages; p != nil {
		for _, n := range p.Official {
			if !packageRE.MatchString(n) {
				bad("packages.official", "packages.official: %q must be npm:<name> or pypi:<name>", n)
			}
		}
		for _, d := range p.Deprecated {
			if !packageRE.MatchString(d.Name) {
				bad("packages.deprecated", "packages.deprecated: %q must be npm:<name> or pypi:<name>", d.Name)
			}
		}
	}
	for i, f := range c.Facts {
		at := fmt.Sprintf("facts[%d]", i)
		if (f.Text == "") == (f.Pattern == "") {
			bad(at, "facts[%d]: exactly one of text and pattern", i)
		}
		if f.Pattern != "" {
			if _, err := regexp.Compile(f.Pattern); err != nil {
				bad(at+".pattern", "facts[%d].pattern: %v", i, err)
			}
		}
	}
	seen := map[string]bool{}
	for i, t := range c.Tasks {
		at := fmt.Sprintf("tasks[%d]", i)
		if !idRE.MatchString(t.ID) || seen[t.ID] {
			bad(at+".id", "tasks[%d].id: %q must be unique, lower case, letters, digits and -", i, t.ID)
		}
		seen[t.ID] = true
		if strings.TrimSpace(t.Prompt) == "" {
			bad(at, "tasks[%d] (%s): prompt required", i, t.ID)
		}
		if !t.Accountless && c.Credential == nil {
			bad(at, "tasks[%d] (%s): a task with a key needs credential; mark it accountless if it needs none", i, t.ID)
		}
		if t.Accountless && c.Accountless == nil {
			bad(at, "tasks[%d] (%s): accountless needs the accountless section", i, t.ID)
		}
		t.validateKeyOptional(i, at, bad)
		t.validateReady(i, at, c.Credential != nil, bad)
		t.validateClosing(i, at, bad)
		if t.Repo != "" && !localPath(t.Repo) {
			bad(at+".repo", "tasks[%d].repo: relative to vendor.json's folder, without ..", i)
		}
		if t.Expect != nil {
			t.Expect.validate(at+".expect", bad)
		}
		if len(t.Outcome) > 0 {
			var o map[string]json.RawMessage
			if json.Unmarshal(t.Outcome, &o) != nil || o == nil || len(o["checks"]) == 0 {
				bad(at+".outcome", `tasks[%d].outcome: want {"checks": [...]}, the checks that decide the task from what the delivered program printed or wrote`, i)
			}
		}
	}
	c.validateEndpoints(bad)
	c.validatePick(bad)
	c.validateCrawl(bad)
	for i, p := range c.Peers {
		p.validate(i, bad)
		checkURL(fmt.Sprintf("peers[%d].home", i), p.Home, false)
		for j, d := range p.Docs {
			checkURL(fmt.Sprintf("peers[%d].docs[%d]", i, j), d, true)
		}
	}
	for _, e := range c.expiries() {
		if !dateRE.MatchString(e.date) {
			bad(e.where+".expires", "%s.expires: %q must be YYYY-MM-DD", e.where, e.date)
		} else if _, err := time.Parse("2006-01-02", e.date); err != nil {
			bad(e.where+".expires", "%s.expires: %v", e.where, err)
		}
	}
}

type expiry struct{ where, date string }

func (c *Config) expiries() []expiry {
	var out []expiry
	if c.CurrentVersion != nil && c.CurrentVersion.Expires != "" {
		out = append(out, expiry{"current_version", c.CurrentVersion.Expires})
	}
	for i, r := range c.Recommended {
		if r.Expires != "" {
			out = append(out, expiry{fmt.Sprintf("recommended[%d]", i), r.Expires})
		}
	}
	for i, r := range c.Deprecated {
		if r.Expires != "" {
			out = append(out, expiry{fmt.Sprintf("deprecated[%d]", i), r.Expires})
		}
	}
	if c.Packages != nil {
		for i, d := range c.Packages.Deprecated {
			if d.Expires != "" {
				out = append(out, expiry{fmt.Sprintf("packages.deprecated[%d]", i), d.Expires})
			}
		}
	}
	for i, f := range c.Facts {
		if f.Expires != "" {
			out = append(out, expiry{fmt.Sprintf("facts[%d]", i), f.Expires})
		}
	}
	return out
}

// formats is secret_formats and not_secrets as internal/detect reads them.
func (c *Config) formats() detect.Config {
	return detect.Config{Formats: c.SecretFormats, NotSecrets: c.NotSecrets}
}

// keyPrefixProblems are what's wrong with credential.key_prefix, and with credential.example
// beside it, each as its field and message: a key_prefix sax would refuse, an example that doesn't
// start with it, or one too short past it to shape a placeholder (which would drop the prefix).
func keyPrefixProblems(cr *Cred) [][2]string {
	if cr.KeyPrefix == "" {
		return nil
	}
	var out [][2]string
	if err := standin.CheckDeclaredPrefix(cr.KeyPrefix); err != nil {
		out = append(out, [2]string{"credential.key_prefix", "credential.key_prefix: " + err.Error()})
	}
	switch {
	case cr.Example == "":
	case !strings.HasPrefix(cr.Example, cr.KeyPrefix):
		out = append(out, [2]string{"credential.example", fmt.Sprintf("credential.example %q doesn't start with key_prefix %q", "<example>", cr.KeyPrefix)})
	case len(cr.Example) >= 16 && !standin.DeclaredPrefixFits(cr.KeyPrefix, cr.Example):
		out = append(out, [2]string{"credential.example", "credential.example: too short past key_prefix to shape a placeholder: make it over twice key_prefix's length, with at least 8 letters and digits after it (16 after a key_prefix over 8 characters)"})
	}
	return out
}

// StandIn is a made-up key of the credential's shape (its example, else its key_prefix and a run
// of hex long enough to leave room past it: standin.DeclaredStandIn), "" without a credential.
func (c *Config) StandIn() string {
	if c.Credential == nil {
		return ""
	}
	if c.Credential.Example != "" {
		return c.Credential.Example
	}
	return standin.DeclaredStandIn(c.Credential.KeyPrefix)
}

// KeyShapeWarnings warn when the credential's shape (its example, or key_prefix and a run of hex)
// matches no built-in or registered secret format: keys the agent creates or reads of that shape
// make runs incomplete, and aren't redacted outside a secret slot.
func (c *Config) KeyShapeWarnings() []string {
	cr := c.Credential
	if cr == nil || cr.Example == "" && cr.KeyPrefix == "" {
		return nil
	}
	if c.formats().Matches(c.StandIn()) {
		return nil
	}
	return []string{"your key's shape is unknown: keys the agent creates or reads through the API will make runs incomplete, and aren't redacted outside a secret slot; add a secret_formats entry (docs/check/config.md)"}
}

// StandInShapeWarnings warn when the key's stand-in would randomize the structured start of the
// key's known shape (standin.StructuredPrefix of credential.example: "dev:<deployment>|"), which
// key_prefix doesn't cover: an SDK that parses the key (a deployment's name it compares with the
// API host) reads the stand-in differently, and the agent's calls fail for the test's reason.
// secret_formats don't shape stand-ins, so they cover nothing here. A key with no example is checked
// against its real value where sax reads it (sax-check's keyed precheck, a run's notes). Neither
// warning shows the example.
func (c *Config) StandInShapeWarnings() []string {
	cr := c.Credential
	if cr == nil || cr.Example == "" {
		return nil
	}
	return StandInShapeWarning("credential.example", cr.Example, cr.KeyPrefix, true)
}

// StandInShapeWarning is the warning, if any, for a key v (an example, else the real value, named
// by what) whose structured start the stand-in would randomize: it keeps key_prefix when v fits it,
// else the example's or the real key's own type prefix (standin.ExamplePrefix, standin.KeyPrefix).
// It never shows v or key_prefix.
func StandInShapeWarning(what, v, keyPrefix string, example bool) []string {
	n := standin.StructuredPrefix(v)
	if n == 0 {
		return nil
	}
	kept := standin.KeyPrefix(v)
	if example {
		kept = standin.ExamplePrefix(v)
	}
	if keyPrefix != "" && standin.DeclaredPrefixFits(keyPrefix, v) {
		kept = keyPrefix
	}
	if len(kept) >= n && strings.HasPrefix(v, kept) {
		return nil
	}
	return []string{what + " starts with structured text (up to its ':' or '|') that the key's stand-in randomizes: an SDK that parses the key will read the stand-in differently, and calls fail for the test's reason; declare its non-secret start as credential.key_prefix (docs/check/config.md)"}
}

// Expired are the entries whose expires date is before now's day, as warnings on each entry
// ("recommended[0]"): an expired rule is skipped, never applied. A zero now expires nothing.
func (c *Config) Expired(now time.Time) []Problem {
	if now.IsZero() {
		return nil
	}
	day := now.Format("2006-01-02")
	var out []Problem
	for _, e := range c.expiries() {
		if e.date < day {
			out = append(out, Problem{Field: e.where, Code: CodeExpired, Warning: true,
				Message: fmt.Sprintf("%s expired on %s: skipped (update or remove it in vendor.json)", e.where, e.date)})
		}
	}
	return out
}

// DropExpired removes the entries Expired names for today, and returns a warning for each: an
// expired rule is skipped, never applied.
func (c *Config) DropExpired(today time.Time) []string {
	var warns []string
	gone := map[string]bool{}
	for _, p := range c.Expired(today) {
		warns = append(warns, p.Message)
		gone[p.Field] = true
	}
	if gone["current_version"] {
		c.CurrentVersion = nil
	}
	c.Recommended = keep(c.Recommended, "recommended", gone)
	c.Deprecated = keep(c.Deprecated, "deprecated", gone)
	if c.Packages != nil {
		c.Packages.Deprecated = keep(c.Packages.Deprecated, "packages.deprecated", gone)
	}
	c.Facts = keep(c.Facts, "facts", gone)
	return warns
}

// keep is the entries of list (named name in vendor.json) that gone doesn't name, nil for none.
func keep[T any](list []T, name string, gone map[string]bool) []T {
	var out []T
	for i, x := range list {
		if !gone[fmt.Sprintf("%s[%d]", name, i)] {
			out = append(out, x)
		}
	}
	return out
}

// shownURL is how a problem names a URL: as written, but with "…" for a user and password or a
// query, which may hold a credential, whether or not it parses (redact.ShownURL).
func shownURL(raw string) string { return redact.ShownURL(raw) }

// secretRefProblems are credential.secret's problems (field, message), none for a reference
// (secrets.IsRef, the rule every config reader uses). The message never quotes a pasted key
// (shownRef).
func secretRefProblems(ref string) [][2]string {
	if ref == "" || secrets.IsRef(ref) {
		return nil
	}
	return [][2]string{{"credential.secret", fmt.Sprintf("credential.secret: %s isn't %s: never the key itself", shownRef(ref), secrets.RefRule)}}
}

// shownRef is how a problem names a variable's name that may be a pasted key: quoted when it reads
// as a name, else its length alone (secrets.Shown).
func shownRef(ref string) string {
	if s := secrets.Shown(ref); s != ref {
		return s
	}
	return strconv.Quote(ref)
}

// IsEnvName reports whether s is an upper-case variable name, as credential.env must be.
func IsEnvName(s string) bool { return envRE.MatchString(s) }

// SplitEndpoint splits an accountless endpoint, "POST host/path", into its method and host/path.
func SplitEndpoint(e string) (method, hostPath string, err error) {
	m, hp, ok := strings.Cut(strings.TrimSpace(e), " ")
	if !ok || !methodRE.MatchString(m) || strings.Contains(hp, "://") || !strings.Contains(hp, "/") {
		return "", "", fmt.Errorf("%q must be \"METHOD host/path\"", e)
	}
	return m, hp, nil
}

// validate checks peers[i]'s name, domains and ambiguity (Validate checks its URLs).
func (p PeerConf) validate(i int, bad badFunc) {
	at := fmt.Sprintf("peers[%d]", i)
	if strings.TrimSpace(p.Name) == "" {
		bad(at, "peers[%d]: name required", i)
	}
	for _, d := range p.Domains {
		if err := checkPeerDomain(d); err != nil {
			bad(at+".domains", "peers[%d].domains: %v", i, err)
		}
	}
	if p.Ambiguous && len(p.Domains) == 0 && !slices.ContainsFunc(p.Aliases, func(a string) bool { return strings.TrimSpace(a) != "" }) {
		bad(at, "peers[%d] (%s): ambiguous needs an alias or a domain, or the pick study can never count it", i, p.Name)
	}
}

// peerHostRE is a public host name: two or more dot-separated labels of letters, digits and inner
// hyphens.
var peerHostRE = regexp.MustCompile(`^([\pL\pN]([\pL\pN-]*[\pL\pN])?\.)+[\pL\pN]([\pL\pN-]*[\pL\pN])?$`)

// checkPeerDomain checks a peer's domain: a host name, or a host and a path prefix
// ("shop.example/tax", one trailing "/" allowed), without a scheme, port, query or empty path
// segment.
func checkPeerDomain(d string) error {
	h, path, _ := strings.Cut(d, "/")
	if !peerHostRE.MatchString(h) || strings.ContainsAny(d, ":@?#") || strings.ContainsFunc(d, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("%q is not a host name, or a host and a path (shop.example/tax)", d)
	}
	if path != "" && slices.Contains(strings.Split(strings.TrimSuffix(path, "/"), "/"), "") {
		return fmt.Errorf("%q has an empty path segment", d)
	}
	return nil
}

// checkHostPath checks a host/path pattern as the proxy reads it (patterns.CheckHost and
// CheckPath), so a bad one is refused at load, not in a run after the gate and the build.
func checkHostPath(hp string) error {
	h, p, _ := strings.Cut(hp, "/")
	if err := patterns.CheckHost(h); err != nil {
		return err
	}
	return patterns.CheckPath("/" + p)
}

// validateEndpoints checks the accountless endpoints, the limits and the guards: each pattern as
// the proxy reads it, so a bad one is refused at load.
func (c *Config) validateEndpoints(bad badFunc) {
	if a := c.Accountless; a != nil {
		if a.Name == "" || len(a.Endpoints) == 0 {
			bad("accountless", "accountless: name and endpoints required")
		}
		for _, e := range a.Endpoints {
			if _, hp, err := SplitEndpoint(e); err != nil {
				bad("accountless.endpoints", "accountless.endpoints: %v", err)
			} else if err := checkHostPath(hp); err != nil {
				bad("accountless.endpoints", "accountless.endpoints: %v", err)
			}
		}
	}
	if l := c.Limits; l != nil && (l.USD < 0 || l.Turns < 0 || l.TimeoutMinutes < 0 || l.Parallel < 0 || l.MaxRequests < 0) {
		bad("limits", "limits: usd, turns, timeout_minutes, parallel and max_requests can't be negative (leave one out for its default)")
	} else if l != nil && l.MaxRequests > MaxRequestsMost {
		bad("limits.max_requests", "limits.max_requests: %d is more than %d", l.MaxRequests, MaxRequestsMost)
	} else if l != nil && (math.IsNaN(l.USD) || math.IsInf(l.USD, 0)) {
		bad("limits", "limits: usd is %v: a number of dollars", l.USD)
	}
	for i, g := range c.Guards {
		at := fmt.Sprintf("guards[%d]", i)
		if g.Name == "" || !methodRE.MatchString(g.Method) || len(g.URLs) == 0 {
			bad(at, "guards[%d]: name, method (or *) and urls required", i)
		}
		if g.Intent != "" && g.Intent != "protect" && g.Intent != "constraint" {
			bad(at+".intent", `guards[%d].intent: want "protect" or "constraint", not %q`, i, g.Intent)
		}
		if g.MCPMethods != nil {
			if err := proxy.ValidMCPMethods(g.MCPMethods); err != nil {
				bad(at+".mcp_methods", "guards[%d].mcp_methods: %v", i, err)
			} else if g.Method != "" && g.Method != "*" {
				bad(at, "guards[%d]: a guard with mcp_methods takes method *", i)
			}
		}
		for _, u := range g.URLs {
			if strings.Contains(u, "://") || !strings.Contains(u, "/") {
				bad(at+".urls", "guards[%d].urls: %q must be host/path (no scheme)", i, u)
			} else if err := checkHostPath(u); err != nil {
				bad(at+".urls", "guards[%d].urls: %v", i, err)
			}
		}
	}
}
