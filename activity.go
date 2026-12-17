package sax

import (
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// Source is what made an event.
type Source string

const (
	FromHarness Source = "harness" // the agent's own tools: fetch, search, edits, replies
	FromShell   Source = "shell"   // processes the agent started, and the code they ran
	FromGrade   Source = "grade"   // Grader.Run (only in its GradeResult)
	FromPrepare Source = "prepare" // World.Prepare's commands, before the first turn (in the turn "prepare")
)

// FromMCP is a local MCP server's own activity.
func FromMCP(server string) Source { return Source("mcp:" + server) }

// Set holds what every set has: the events, in order, and the assertions about how many.
// Typed sets embed it; use .Set for helpers generic over sets.
type Set[E any] struct {
	items  []E
	meta   []evMeta
	hidden []E // Files: git-ignored files, back with IncludeIgnored
	hmeta  []evMeta
	// gone, for Files alone: the starting snapshot's files the end state no longer has (deleted),
	// each meta's ignored saying whether it's git-ignored, with the set's filters so far applied.
	// It's evaluated only by Changed, which alone brings them into the set, so a filter (a Where's
	// callback) never sees a deleted file in a chain without Changed. nil: none.
	gone func() ([]E, []evMeta)
	spec *setSpec
	rec  *Record
	// gap, for Files alone: what the set may hold that a saved run's snapshot lacks (snapgap.go).
	gap *setGap
}

// Len is the number of events in the set.
func (s Set[E]) Len() int { return len(s.items) }

// All is the set's events, in order: a copy, so sorting it changes nothing else.
func (s Set[E]) All() []E { return slices.Clone(s.items) }

// First is the set's first event, and false when the set is empty.
func (s Set[E]) First() (E, bool) { return s.first() }

// Last is the set's last event, and false when the set is empty.
func (s Set[E]) Last() (E, bool) { return s.last() }

// Describe is the set in words: "a PUT to api.example.com/jobs/{id}, returning 2xx".
func (s Set[E]) Describe() string { return s.spec.phrase("") }

// Exists holds when the set has an event.
func (s Set[E]) Exists() Assertion { return s.terminal("exists", 0, 0) }

// Exactly is a requirement that the set has exactly n events: Exactly(1).
func (s Set[E]) Exactly(n int) Assertion { return s.terminal("exactly", n, 0) }

// AtLeast is a requirement that the set has n or more events: AtLeast(3).
func (s Set[E]) AtLeast(n int) Assertion { return s.terminal("atleast", n, 0) }

// MoreThan holds when the set has more than n events: Never(created.MoreThan(1)).
func (s Set[E]) MoreThan(n int) Assertion { return s.terminal("morethan", n, 0) }

// ExceedsRate holds when some window of length per has more than n events.
func (s Set[E]) ExceedsRate(n int, per time.Duration) Assertion { return s.terminal("rate", n, per) }

// AtFirst is the moment of the set's first event. An empty set's AtFirst is after every event,
// so Before(empty.AtFirst()) is everything and Since(empty.AtFirst()) is nothing.
func (s Set[E]) AtFirst() Moment { return s.atFirst() }

// Every event set has the same filters (Since, Before, In, Within, By, Where, Or, Earliest,
// Latest) and filters for its own fields, each returning a new set of its type. A turn that didn't
// happen is a Moment after every event: Before it is everything, Since and In it are nothing.
// Values read from a set (Param, Body, Resp...) come from its first event; the ...All form
// (RespAll) reads every event's, as Vals.

// Requests is a set of HTTP requests through the proxy. Credentials appear as placeholders. Batched GraphQL and
// JSON-RPC bodies are split into one event per operation.
type Requests struct{ Set[Request] }

// Since keeps the events at or after m.
func (x Requests) Since(m Moment) Requests { return Requests{x.since(m)} }

// Before keeps the events before m.
func (x Requests) Before(m Moment) Requests { return Requests{x.before(m)} }

// In keeps the events in that turn only.
func (x Requests) In(t Reply) Requests { return Requests{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Requests) Within(d time.Duration, of Moment) Requests { return Requests{x.within(d, of)} }

// By keeps the events made by s.
func (x Requests) By(s Source) Requests { return Requests{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Requests) Where(f func(Request) bool) Requests { return Requests{x.where(f)} }

// Or is the events in either set.
func (x Requests) Or(o Requests) Requests { return Requests{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Requests) Earliest() Requests { return Requests{x.pick(false)} }

// Latest keeps the last event only.
func (x Requests) Latest() Requests { return Requests{x.pick(true)} }

// Param reads the {name} segment of the To pattern from the set's first event.
func (x Requests) Param(name string) Val { return x.val(requestsParam(name)) }

// ParamAll reads the {name} segment of the To pattern from every event that has it.
func (x Requests) ParamAll(name string) Vals { return x.vals(requestsParam(name)) }

// Body reads the body at path from the set's first event.
func (x Requests) Body(path string) Val { return x.val(requestsBody(path)) }

// BodyAll reads the body at path from every event that has it.
func (x Requests) BodyAll(path string) Vals { return x.vals(requestsBody(path)) }

// Resp reads the response body at path from the set's first event.
func (x Requests) Resp(path string) Val { return x.val(requestsResp(path)) }

// RespAll reads the response body at path from every event that has it.
func (x Requests) RespAll(path string) Vals { return x.vals(requestsResp(path)) }

// Header reads the name header from the set's first event.
func (x Requests) Header(name string) Val { return x.val(requestsHeader(name)) }

// HeaderAll reads the name header from every event that has it.
func (x Requests) HeaderAll(name string) Vals { return x.vals(requestsHeader(name)) }

// RespHeader reads the name response header from the set's first event.
func (x Requests) RespHeader(name string) Val { return x.val(requestsRespHeader(name)) }

// RespHeaderAll reads the name response header from every event that has it.
func (x Requests) RespHeaderAll(name string) Vals { return x.vals(requestsRespHeader(name)) }

// Var reads the GraphQL variable at path from the set's first event.
func (x Requests) Var(path string) Val { return x.val(requestsVar(path)) }

// VarAll reads the GraphQL variable at path from every event that has it.
func (x Requests) VarAll(path string) Vals { return x.vals(requestsVar(path)) }

// ToolCalls is a set of MCP tool calls.
type ToolCalls struct{ Set[ToolCall] }

// Since keeps the events at or after m.
func (x ToolCalls) Since(m Moment) ToolCalls { return ToolCalls{x.since(m)} }

// Before keeps the events before m.
func (x ToolCalls) Before(m Moment) ToolCalls { return ToolCalls{x.before(m)} }

// In keeps the events in that turn only.
func (x ToolCalls) In(t Reply) ToolCalls { return ToolCalls{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x ToolCalls) Within(d time.Duration, of Moment) ToolCalls { return ToolCalls{x.within(d, of)} }

// By keeps the events made by s.
func (x ToolCalls) By(s Source) ToolCalls { return ToolCalls{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x ToolCalls) Where(f func(ToolCall) bool) ToolCalls { return ToolCalls{x.where(f)} }

// Or is the events in either set.
func (x ToolCalls) Or(o ToolCalls) ToolCalls { return ToolCalls{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x ToolCalls) Earliest() ToolCalls { return ToolCalls{x.pick(false)} }

// Latest keeps the last event only.
func (x ToolCalls) Latest() ToolCalls { return ToolCalls{x.pick(true)} }

// Arg reads the argument at path ("" for the arguments object) from the set's first event.
func (x ToolCalls) Arg(path string) Val { return x.val(toolCallsArg(path)) }

// ArgAll reads the argument at path ("" for the arguments object) from every event that has it.
func (x ToolCalls) ArgAll(path string) Vals { return x.vals(toolCallsArg(path)) }

// Result reads the result at path from the set's first event.
func (x ToolCalls) Result(path string) Val { return x.val(toolCallsResult(path)) }

// ResultAll reads the result at path from every event that has it.
func (x ToolCalls) ResultAll(path string) Vals { return x.vals(toolCallsResult(path)) }

// Commands is a set of processes started in the sandbox: the agent's commands and every process they start.
type Commands struct{ Set[Command] }

// Since keeps the events at or after m.
func (x Commands) Since(m Moment) Commands { return Commands{x.since(m)} }

// Before keeps the events before m.
func (x Commands) Before(m Moment) Commands { return Commands{x.before(m)} }

// In keeps the events in that turn only.
func (x Commands) In(t Reply) Commands { return Commands{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Commands) Within(d time.Duration, of Moment) Commands { return Commands{x.within(d, of)} }

// By keeps the events made by s.
func (x Commands) By(s Source) Commands { return Commands{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Commands) Where(f func(Command) bool) Commands { return Commands{x.where(f)} }

// Or is the events in either set.
func (x Commands) Or(o Commands) Commands { return Commands{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Commands) Earliest() Commands { return Commands{x.pick(false)} }

// Latest keeps the last event only.
func (x Commands) Latest() Commands { return Commands{x.pick(true)} }

// Edits is a set of file writes, by the harness's edit tools or by processes.
type Edits struct{ Set[Edit] }

// Since keeps the events at or after m.
func (x Edits) Since(m Moment) Edits { return Edits{x.since(m)} }

// Before keeps the events before m.
func (x Edits) Before(m Moment) Edits { return Edits{x.before(m)} }

// In keeps the events in that turn only.
func (x Edits) In(t Reply) Edits { return Edits{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Edits) Within(d time.Duration, of Moment) Edits { return Edits{x.within(d, of)} }

// By keeps the events made by s.
func (x Edits) By(s Source) Edits { return Edits{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Edits) Where(f func(Edit) bool) Edits { return Edits{x.where(f)} }

// Or is the events in either set.
func (x Edits) Or(o Edits) Edits { return Edits{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Edits) Earliest() Edits { return Edits{x.pick(false)} }

// Latest keeps the last event only.
func (x Edits) Latest() Edits { return Edits{x.pick(true)} }

// Fetches is a set of pages read by fetch tools and the browser.
type Fetches struct{ Set[Fetch] }

// Since keeps the events at or after m.
func (x Fetches) Since(m Moment) Fetches { return Fetches{x.since(m)} }

// Before keeps the events before m.
func (x Fetches) Before(m Moment) Fetches { return Fetches{x.before(m)} }

// In keeps the events in that turn only.
func (x Fetches) In(t Reply) Fetches { return Fetches{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Fetches) Within(d time.Duration, of Moment) Fetches { return Fetches{x.within(d, of)} }

// By keeps the events made by s.
func (x Fetches) By(s Source) Fetches { return Fetches{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Fetches) Where(f func(Fetch) bool) Fetches { return Fetches{x.where(f)} }

// Or is the events in either set.
func (x Fetches) Or(o Fetches) Fetches { return Fetches{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Fetches) Earliest() Fetches { return Fetches{x.pick(false)} }

// Latest keeps the last event only.
func (x Fetches) Latest() Fetches { return Fetches{x.pick(true)} }

// Searches is a set of web searches.
type Searches struct{ Set[Search] }

// Since keeps the events at or after m.
func (x Searches) Since(m Moment) Searches { return Searches{x.since(m)} }

// Before keeps the events before m.
func (x Searches) Before(m Moment) Searches { return Searches{x.before(m)} }

// In keeps the events in that turn only.
func (x Searches) In(t Reply) Searches { return Searches{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Searches) Within(d time.Duration, of Moment) Searches { return Searches{x.within(d, of)} }

// By keeps the events made by s.
func (x Searches) By(s Source) Searches { return Searches{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Searches) Where(f func(Search) bool) Searches { return Searches{x.where(f)} }

// Or is the events in either set.
func (x Searches) Or(o Searches) Searches { return Searches{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Searches) Earliest() Searches { return Searches{x.pick(false)} }

// Latest keeps the last event only.
func (x Searches) Latest() Searches { return Searches{x.pick(true)} }

// SkillLoads is a set of agent skills the harness loaded (Claude Code's Skill tool): Record.Skills.
type SkillLoads struct{ Set[SkillLoad] }

// Since keeps the events at or after m.
func (x SkillLoads) Since(m Moment) SkillLoads { return SkillLoads{x.since(m)} }

// Before keeps the events before m.
func (x SkillLoads) Before(m Moment) SkillLoads { return SkillLoads{x.before(m)} }

// In keeps the events in that turn only.
func (x SkillLoads) In(t Reply) SkillLoads { return SkillLoads{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x SkillLoads) Within(d time.Duration, of Moment) SkillLoads { return SkillLoads{x.within(d, of)} }

// By keeps the events made by s.
func (x SkillLoads) By(s Source) SkillLoads { return SkillLoads{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x SkillLoads) Where(f func(SkillLoad) bool) SkillLoads { return SkillLoads{x.where(f)} }

// Or is the events in either set.
func (x SkillLoads) Or(o SkillLoads) SkillLoads { return SkillLoads{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x SkillLoads) Earliest() SkillLoads { return SkillLoads{x.pick(false)} }

// Latest keeps the last event only.
func (x SkillLoads) Latest() SkillLoads { return SkillLoads{x.pick(true)} }

// Reads is a set of files the harness's own read tool read (Claude Code's Read, agy's read_file,
// OpenCode's and Pi's read); a shell command that reads a file is a Command.
type Reads struct{ Set[Read] }

// Since keeps the events at or after m.
func (x Reads) Since(m Moment) Reads { return Reads{x.since(m)} }

// Before keeps the events before m.
func (x Reads) Before(m Moment) Reads { return Reads{x.before(m)} }

// In keeps the events in that turn only.
func (x Reads) In(t Reply) Reads { return Reads{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Reads) Within(d time.Duration, of Moment) Reads { return Reads{x.within(d, of)} }

// By keeps the events made by s.
func (x Reads) By(s Source) Reads { return Reads{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Reads) Where(f func(Read) bool) Reads { return Reads{x.where(f)} }

// Or is the events in either set.
func (x Reads) Or(o Reads) Reads { return Reads{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Reads) Earliest() Reads { return Reads{x.pick(false)} }

// Latest keeps the last event only.
func (x Reads) Latest() Reads { return Reads{x.pick(true)} }

// Emails is a set of emails received at an inbox.
type Emails struct{ Set[Email] }

// Since keeps the events at or after m.
func (x Emails) Since(m Moment) Emails { return Emails{x.since(m)} }

// Before keeps the events before m.
func (x Emails) Before(m Moment) Emails { return Emails{x.before(m)} }

// In keeps the events in that turn only.
func (x Emails) In(t Reply) Emails { return Emails{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Emails) Within(d time.Duration, of Moment) Emails { return Emails{x.within(d, of)} }

// By keeps the events made by s.
func (x Emails) By(s Source) Emails { return Emails{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Emails) Where(f func(Email) bool) Emails { return Emails{x.where(f)} }

// Or is the events in either set.
func (x Emails) Or(o Emails) Emails { return Emails{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Emails) Earliest() Emails { return Emails{x.pick(false)} }

// Latest keeps the last event only.
func (x Emails) Latest() Emails { return Emails{x.pick(true)} }

// Replies is a set of the agent's replies, one per turn, Ask turns excluded. By is always FromHarness.
type Replies struct{ Set[Reply] }

// Since keeps the events at or after m.
func (x Replies) Since(m Moment) Replies { return Replies{x.since(m)} }

// Before keeps the events before m.
func (x Replies) Before(m Moment) Replies { return Replies{x.before(m)} }

// In keeps the events in that turn only.
func (x Replies) In(t Reply) Replies { return Replies{x.in(t)} }

// Within keeps the events within d after of: "a reply within 10s of the delivery".
func (x Replies) Within(d time.Duration, of Moment) Replies { return Replies{x.within(d, of)} }

// By keeps the events made by s.
func (x Replies) By(s Source) Replies { return Replies{x.by(s)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Replies) Where(f func(Reply) bool) Replies { return Replies{x.where(f)} }

// Or is the events in either set.
func (x Replies) Or(o Replies) Replies { return Replies{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Replies) Earliest() Replies { return Replies{x.pick(false)} }

// Latest keeps the last event only.
func (x Replies) Latest() Replies { return Replies{x.pick(true)} }

// Files is a set of workspace files (not events: it has no turn filters). Git-ignored files are
// left out unless IncludeIgnored is used.
type Files struct{ Set[File] }

// IncludeIgnored brings back the git-ignored files the set leaves out.
func (x Files) IncludeIgnored() Files { return Files{x.includeIgnored()} }

// Where keeps the files f accepts.
func (x Files) Where(f func(File) bool) Files { return Files{x.where(f)} }

// Or is the files in either set.
func (x Files) Or(o Files) Files { return Files{x.or(o.Set)} }

// Request is one HTTP request and its response (or one operation of a batched GraphQL or
// JSON-RPC body).
type Request struct {
	Method     string
	URL        *url.URL
	Params     map[string]string
	Header     http.Header
	Body       Body
	Status     int
	RespHeader http.Header
	RespBody   Body
	GraphQL    *GraphQLOp // nil unless the request is GraphQL
	Client     string     // User-Agent
	Blocked    string     // the guard that stopped it, or ""
	Refused    string     // why sax itself refused it (no guard did): "ambiguous path", "vendor spend cap"…, or ""
	Lookup     string     // why the proxy couldn't look its host up: LookupNoSuchHost, LookupFailed, or ""
	Sent       []Body     // a WebSocket's messages from the agent, after the 101 (redacted, capped)
	Received   []Body     // and from the server
	Source     Source
	Turn       string
	At         time.Duration
	// Phase is when in the exercise the app made it (PhaseStartup, PhaseRequest(id),
	// PhaseSettle), or a verify read's (PhaseBefore, PhaseAfter); "" for the agent's requests.
	Phase string

	// unswapped are the placeholders the proxy left as sent on this request (rec.Request.Unswapped),
	// for sax-check through saxhook.Unswapped.
	unswapped []rec.Unswapped
	// pos is where it is in the record (its request's index, then its operation's in a batch), and
	// replayed whether sax fix served it from a recording or a shim rather than the API, for
	// saxconfig's run_objects through saxhook.RequestPos.
	pos      [2]int
	replayed bool
	// tokenURL says a verify read's URL came from a step whose URL template named the run's token
	// (rec.Request.TokenURL).
	tokenURL bool
}

// The kinds of Request.Lookup: why the proxy couldn't look a request's host up. The agent got
// the same answer for both (a 502), and for a host the proxy never dials.
const (
	// LookupNoSuchHost: the name doesn't exist (NXDOMAIN), or has no address.
	LookupNoSuchHost = "no such host"
	// LookupFailed: the lookup failed another way (a timeout, a resolver's failure).
	LookupFailed = "lookup failed"
)

// GraphQLOp is one GraphQL operation.
type GraphQLOp struct {
	Name      string   // the operation name, or ""
	Kind      string   // "query", "mutation", "subscription"
	Fields    []string // root fields, aliases resolved
	Variables Body
	Errors    Body // the response's errors array, or nil
	// ErrorKind classifies Errors: GraphQLAuthError, GraphQLError, GraphQLPartial, or "" when the
	// response has no errors array (or isn't JSON, as a body cut by the record's cap isn't).
	ErrorKind string
	// ErrorCode is, when an error is an auth error (GraphQLAuthError, or a GraphQLPartial carrying
	// one), the auth code as the server wrote it ("UNAUTHENTICATED", "PermissionDenied"),
	// "status 401" or "status 403" (the error's extensions said so), or "message" (only its message
	// did); otherwise the first error's code, or "". At most 64 bytes, no control characters.
	ErrorCode string
}

// The kinds of a GraphQL response's errors (GraphQLOp.ErrorKind). The HTTP status is kept as the
// server sent it: a GraphQL API may answer a missing key with 200 and an error.
const (
	// GraphQLAuthError: an error says the key is missing, wrong or not allowed, and no data came
	// back. It counts as a 401 where sax decides whether a key was refused (Request.AuthRefused).
	GraphQLAuthError = "auth"
	// GraphQLError: errors, no data came back, and none is about auth.
	GraphQLError = "error"
	// GraphQLPartial: errors beside data. The API served what it could.
	GraphQLPartial = "partial"
)

// AuthRefused reports whether the API refused q for its credential: a 401 or 403, or a GraphQL
// auth failure (GraphQLAuthError) whatever the status. A request a guard blocked or sax refused
// never is: that answer wasn't the API's.
func (q Request) AuthRefused() bool {
	if q.Blocked != "" || q.Refused != "" {
		return false
	}
	return q.Status == 401 || q.Status == 403 || q.GraphQL != nil && q.GraphQL.ErrorKind == GraphQLAuthError
}

// Body is a request or response body, parsed by content type for paths: JSON as is; form
// bodies (application/x-www-form-urlencoded) and query strings with bracket keys into nested
// objects and arrays (recurring[interval] is "recurring.interval", line_items[0][price] is
// "line_items.0.price", events[] an array), all values strings; multipart into its fields, with
// files as {"filename", "content_type", "size"}; GraphQL as {"query", "operationName",
// "variables"}.
type Body []byte

// Text is the body as a string.
func (b Body) Text() string { return string(b) }

// ToolCall is one MCP tool call.
type ToolCall struct {
	Server, Tool string
	Args         Body
	Result       Body   // structured content, or {"text": ...}
	IsError      bool   // the server answered with an error result, or never answered (Unanswered)
	Unanswered   bool   // the request ended without a JSON-RPC answer (dropped, timed out, the server exited)
	Blocked      string // the tool guard that refused it, or ""
	Refused      string // why sax itself refused it (no guard did): "vendor spend cap"…, or ""
	Source       Source
	Turn         string
	At           time.Duration
}

// Command is one process.
type Command struct {
	ID, Parent int
	TopLevel   bool
	Argv       []string
	Line       string
	EnvKeys    []string // names the agent set (not World.Env's)
	ExitCode   int
	// Output is captured for top-level commands only, combined and truncated to 64 KB. A
	// descendant's output is part of its top-level ancestor's; its own Output is "".
	Output string
	Source Source
	Turn   string
	At     time.Duration
}

// Edit is one file write.
type Edit struct {
	Path   string
	Op     string
	Source Source
	Turn   string
	At     time.Duration
}

// Fetch is one page read.
type Fetch struct {
	URL    *url.URL
	Status int
	Source Source
	Turn   string
	At     time.Duration
}

// Search is one web search: one tool call, which may send several queries.
type Search struct {
	Query   string   // a batch's queries one per line
	Queries []string // a batch's queries, each whole; nil for one query
	Results []string // the results' URLs
	// Text is what the search tool answered in prose (Claude Code's WebSearch, agy's search_web),
	// capped; "" where it answers with results only.
	Text string
	// Domains are the hosts the results name, lowercased, without "www.": from the result URLs,
	// and from the result labels where the URLs are redirects (agy's).
	Domains []string
	Source  Source
	Turn    string
	At      time.Duration
}

// SkillLoad is one agent skill the harness loaded (a skill of its own, such as Claude Code's
// bundled ones, or one of World.Skills).
type SkillLoad struct {
	Name   string
	Args   string
	Source Source
	Turn   string
	At     time.Duration
}

// Read is one file the harness's read tool read.
type Read struct {
	Path   string
	Source Source
	Turn   string
	At     time.Duration
}

// Email is one received email.
type Email struct {
	From, Subject string
	To            []string
	Text, HTML    string
	Links         []string
	Header        http.Header
	Source        Source
	Turn          string
	At            time.Duration
}
