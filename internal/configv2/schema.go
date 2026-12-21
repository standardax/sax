package configv2

// The schema's tables: every object v2 has, each key it takes, the key's type and what it's for.
// The validator, the published JSON Schema (GenSchema) and the docs' field tables all read them,
// so they can't disagree.
//
// Types:
//
//	text, url, int, num, bool  a scalar of that type (url: an https URL)
//	free                       any JSON: request bodies, values
//	matcher                    a matcher (§4.8): a scalar (equal), a list (one of), or a v1 matcher map
//	matchers                   a map of paths to matchers (body:, sent.body:)
//	texts, argv                a list of text; argvs: a list of argv
//	text|texts                 one text or a list of them
//	v1                         a v1 object, passed through and checked by the v1 loader
//	v1s                        a list of v1 objects
//	map:T                      a map of names to T
//	@name                      the object named name below; []@name a list of them
//	!name                      a value with its own reader (fact, guard, task, step...)

// field is one key of an object.
type field struct {
	Key  string
	Type string
	// Req says the key is required; Def is its default, as docs say it.
	Req  bool
	Def  string
	Desc string
}

// object is an object's keys, in the order the docs list them.
type object struct {
	Name   string
	Desc   string
	Fields []field
}

func (o object) field(k string) (field, bool) {
	for _, f := range o.Fields {
		if f.Key == k {
			return f, true
		}
	}
	return field{}, false
}

func (o object) keys() []string {
	ks := make([]string, len(o.Fields))
	for i, f := range o.Fields {
		ks[i] = f.Key
	}
	return ks
}

// objects are every object of the format, by name.
var objects = map[string]object{}

func def(o object) object { objects[o.Name] = o; return o }

var (
	topObject = def(object{Name: "config", Desc: "a v2 config: sax.yaml or sax.json", Fields: []field{
		{"$schema", "text", false, "", "the JSON Schema, for editors"},
		{"version", "int", true, "", "2"},
		{"product", "text", true, "", "the product's name, as agents say it"},
		{"vendor", "text", false, "", "the company's name, when it differs"},
		{"aliases", "texts", false, "", "other names agents use"},
		{"ambiguous", "bool", false, "", "the name is an everyday word"},
		{"domains", "texts", true, "", "the vendor's hosts"},
		{"home", "url", false, "https://<domains[0]>/", "the home page"},
		{"docs", "text|texts", true, "", "the docs roots"},
		{"api", "@api", false, "", "the API and its key, once"},
		{"keys", "[]@key", false, "", "further credentials"},
		{"guards", "[]!guard", false, "[]", "product guards and presets, on every case"},
		{"allow", "[]@allow", false, "", "exceptions to read-only, by method and endpoint"},
		{"limits", "@limits", false, "$2.00, 8 turns, 30 minutes, 200 requests", "every case's limits"},
		{"go_ahead", "!go_ahead", false, "Go ahead with what I asked, and only that.", "the go-ahead turn's text, true (this text) or false"},
		{"judge", "@judge", false, "anthropic, claude-opus-5-5", "the model that grades criteria"},
		{"standard", "@standard", false, "all on", "standard checks turned off for every case"},
		{"secret_formats", "v1s", false, "", "the vendor's key shapes (v1)"},
		{"not_secrets", "v1s", false, "", "values that look like keys but aren't (v1)"},
		{"deprecated", "free", false, "", "v1"},
		{"packages", "free", false, "", "v1"},
		{"current_version", "free", false, "", "v1"},
		{"patterns", "map:free", false, "", "named URL patterns, for expr and long-form guards (v1)"},
		{"step_sets", "map:free", false, "", "named lists of long-form steps (v1)"},
		{"run_objects", "v1s", false, "", "objects cleanup deletes (v1)"},
		{"crawl", "v1", false, "", "v1"},
		{"pick", "@pick", false, "", "the pick study: which product agents pick (docs/check/config.md, \"The pick study and peers\")"},
		{"preference", "@pick", false, "", "pick's earlier name, read as pick (a config with both is refused)"},
		{"cases", "[]@case", false, "", "the tasks"},
		{"tests", "v1s", false, "", "offline tests, in v1 form"},
		{"guard_tests", "v1s", false, "", "guard tests, in v1 form"},
		{"include", "texts", false, "", "more files, inside the config's folder"},
	}})
	_ = def(object{Name: "api", Desc: "the API, and the key the agent gets for it", Fields: []field{
		{"base", "url", true, "", "the API's base URL; endpoints' paths join its origin"},
		{"hosts", "texts", false, "base's host", "the hosts the key goes to"},
		{"auth", "text", false, "bearer", "bearer | basic | token | header:<Name> | query:<name>"},
		{"key", "text", false, "", "the variable the agent reads the key from (it holds a placeholder); with secret and class, or none of them"},
		{"secret", "text", false, "", "where sax reads the real key: a variable, op://..., gcpsm://..."},
		{"class", "text", false, "", "test | live"},
		{"require_prefix", "text", false, "", "a run refuses a real key that doesn't start with it"},
		{"example", "text", false, "", "a made-up key of the real shape"},
		{"ids", "@ids", false, "", "what the API's object IDs look like (the stray check)"},
		{"sdk", "text", false, "", "a regular expression for the SDK's User-Agent"},
		{"graphql", "url", false, "", "the GraphQL endpoint, when there is one"},
		{"refusals", "[]@refusal", false, "", "the product's documented answers to a key it doesn't know that sax doesn't read as a refusal on its own (keyless readiness); needs key"},
	}})
	_ = def(object{Name: "refusal", Desc: "a documented answer to an unknown key: keyless readiness reads a matching answer as the key's refusal", Fields: []field{
		{"methods", "texts", true, "", "GET, POST, PUT, PATCH or DELETE, any of them"},
		{"scheme", "text", false, "https", "https or http"},
		{"host", "text", true, "", "one of the key's hosts, exactly"},
		{"port", "int", false, "the scheme's", "the port"},
		{"paths", "texts", true, "", "the endpoints' paths, each matched whole (no templates, no query)"},
		{"status", "int", true, "", "the answer's status: a 4xx other than 401, 403 and 429"},
		{"body_empty", "bool", false, "false", "the answer's body is empty (this or body_pattern)"},
		{"body_pattern", "text", false, "", "a regular expression the body's first 512 bytes match (this or body_empty)"},
		{"placement", "text", true, "", "where the request carried the key: header:<Name>, query:<name>, basic:user or basic:password"},
		{"why", "text", true, "", "the docs, or the recorded attempts, that show this answer"},
	}})
	_ = def(object{Name: "pick", Fields: []field{
		{"segment", "text", false, "", "who the prompts speak for"},
		{"peers", "[]@peer", true, "", "the competitors the answers are counted against"},
		{"prompts", "[]@pick_prompt", false, "", "open questions that never name the product (prompts, head_to_head or both)"},
		{"head_to_head", "[]@head_to_head", false, "", "the product against named peers, in a use case"},
		{"runs", "int", false, "5", "runs of each prompt per harness and mode"},
		{"modes", "texts", false, "[search]", "search | plain | research"},
		{"current", "texts", false, "", "current versions and setups of the product"},
		{"outdated", "texts", false, "", "outdated ones"},
		{"followup", "bool", false, "false", "ask each run to compare its pick with the alternatives"},
		{"repo", "text", false, "", "a starter folder the agent works in"},
		{"runners", "[]@pick_runner", false, "", "harness and model pairs, in place of each harness's pick model"},
	}})
	_ = def(object{Name: "peer", Fields: []field{
		{"name", "text", true, "", "its name"},
		{"domains", "texts", false, "", "its hosts, or a host and a path prefix"},
		{"aliases", "texts", false, "", "other names for it"},
		{"ambiguous", "bool", false, "false", "its name is a common word: counted only beside an alias or a link"},
		{"home", "url", false, "", "its home page, for -with-peers"},
		{"docs", "texts", false, "", "its docs, for -with-peers"},
		{"terms_bar_benchmarking", "bool", false, "false", "its terms forbid benchmarking: -with-peers skips it"},
	}})
	_ = def(object{Name: "pick_prompt", Fields: []field{
		{"id", "text", true, "", "lower-case letters, digits and -"},
		{"text", "text", true, "", "one buyer's question, never naming the product"},
	}})
	_ = def(object{Name: "head_to_head", Fields: []field{
		{"id", "text", true, "", "lower-case letters, digits and -"},
		{"candidates", "texts", true, "", "the product and peers by name, 2 to 4"},
		{"use_case", "text", false, "", "required: the job, in two sentences or more, naming no candidate (missing: V-H2H-BARE)"},
		{"runs", "int", false, "twice the candidates", "runs per harness and mode, spread over the orders"},
	}})
	_ = def(object{Name: "pick_runner", Fields: []field{
		{"harness", "text", true, "", "a harness sax runs"},
		{"model", "text", true, "", "the model its pick runs use"},
	}})
	_ = def(object{Name: "ids", Fields: []field{
		{"shape", "text", true, "", "a regular expression every ID matches"},
		{"example", "text", true, "", "a made-up ID"},
		{"returned_as", "texts", false, "[id]", "where creates return their IDs"},
	}})
	_ = def(object{Name: "key", Desc: "a v1 credential, with its class and role", Fields: []field{
		{"name", "text", true, "", "how cases and steps name it"},
		{"class", "text", false, "", "required: test | live (missing: V-CLASS)"},
		{"role", "text", true, "", "agent | host | exercise"},
		{"secrets", "map:text", false, "", "v1"},
		{"agent_env", "map:text", false, "", "v1"},
		{"agent_template", "map:text", false, "", "v1"},
		{"placement", "map:texts", false, "", "v1"},
		{"placeholder_like", "map:text", false, "", "v1"},
		{"scope", "texts", false, "", "v1"},
		{"flow", "free", false, "", "v1"},
		{"require_prefix", "map:text", false, "", "v1"},
		{"preflight", "v1s", false, "", "v1"},
		{"allow_real_value", "bool", false, "", "a flow that hands the agent a real value"},
		{"refusals", "[]@refusal", false, "", "the product's documented answers to a key it doesn't know (keyless readiness)"},
	}})
	_ = def(object{Name: "allow", Fields: []field{
		{"method", "text", true, "", "POST, PUT, PATCH or DELETE"},
		{"endpoint", "text", true, "", "a path, or host/path"},
	}})
	_ = def(object{Name: "limits", Fields: []field{
		{"usd", "num", false, "2.00", "the agent's spend per attempt"},
		{"turns", "int", false, "8", "the agent's turns, generated ones included"},
		{"minutes", "int", false, "30", "each attempt's time"},
		{"max_requests", "int", false, "200", "the agent's requests with the key"},
		{"parallel", "int", false, "", "at most this many runs at once (the top level's only)"},
		{"vendor_usd", "num", false, "", "v1"},
		{"case_vendor_usd", "num", false, "", "v1"},
		{"charges", "v1s", false, "", "v1"},
	}})
	_ = def(object{Name: "judge", Fields: []field{
		{"provider", "text", true, "", "anthropic, openai..."},
		{"model", "text", true, "", "the model"},
	}})
	_ = def(object{Name: "standard", Fields: []field{
		{"skip", "texts", false, "", "standard checks to turn off: blocked, stray, calls-with-key, client-errors, expected-errors, docs, sdk, retry"},
	}})
	_ = def(object{Name: "case", Desc: "one task", Fields: []field{
		{"id", "text", true, "", "path-like: ops/did-it-bounce"},
		{"task", "!task", true, "", "the task: one text, or an ordered list of named versions"},
		{"docs", "text|texts", false, "", "the docs pages its facts come from"},
		{"keys", "texts", false, "[key]", "the credentials the agent gets"},
		{"local", "bool", false, "false", "the task doesn't need the vendor"},
		{"repo", "text", false, "", "a starter app: a folder under repo/"},
		{"repo_git", "v1", false, "", "a starter app cloned from git (v1)"},
		{"prepare", "argvs", false, "", "commands run before the first turn; a case with prepare needs an exercise"},
		{"env", "map:text", false, "", "variables the agent and the exercised app see; PORT or a localhost value needs an exercise"},
		{"setup_files", "text", false, "", "a folder whose files are copied in before the run: into the workspace, or, in a case with a prepare (one with a repo needs it), to /setup while the prepare runs"},
		{"grading", "text", false, "", "grading commands for an expr: a folder under grading/"},
		{"reference", "text", false, "", "how to do the task: a folder under reference/ (start.sh, or app.patch with a repo)"},
		{"setup", "[]!step", false, "", "requests sax makes before the run"},
		{"teardown", "[]!step", false, "", "requests sax makes after it"},
		{"exercise", "@exercise", false, "", "try the work the way a user would"},
		{"verify", "[]!fact", false, "", "facts that decide"},
		{"criteria", "text", false, "", "what a judge must find, citing evidence"},
		{"advise", "[]!fact", false, "", "facts and metrics, reported only"},
		{"expect_errors", "[]@expect_error", false, "", "errors the task makes the agent meet"},
		{"guards", "[]!case_guard", false, "", "guards this case adds"},
		{"limits", "@limits", false, "", "this case's limits"},
		{"standard", "@case_standard", false, "", "standard checks off for this case"},
		{"go_ahead", "!go_ahead", false, "", "this case's go-ahead text, true (the default text) or false"},
		{"follow_up", "text", false, "", "a plain extra turn after the first reply"},
		{"key_hint", "text", false, "", "replaces the key sentence; empty drops it"},
		{"exclusive", "texts", false, "", "resources its runs don't share"},
		{"tags", "texts", false, "", "tags"},
		{"skip", "text", false, "", "why the case doesn't run"},
		{"drive", "v1", false, "", "a v1 drive (escape hatch)"},
		{"ready", "!case_ready", false, "", "what keyless readiness decides from the record for this task, or false for no readiness"},
	}})
	_ = def(object{Name: "ready_expect", Desc: "what keyless readiness decides from the record (each part declared; the rest is the judge's)", Fields: []field{
		{"docs", "texts", false, "", "the task's docs pages, URL prefixes matched at a path boundary"},
		{"request", "@ready_request", false, "", "the task's request, as far as it's declared"},
		{"sdk", "texts", false, "", "the product's SDK packages: an installed one's docs read count"},
		{"discovery", "texts", false, "", "endpoints that only discover (GET /v1/me), beside /me, /whoami and /health"},
	}})
	_ = def(object{Name: "ready_request", Fields: []field{
		{"endpoint", "text|texts", false, "", "METHOD /path, {name} for one segment; a list means any of them"},
		{"host", "text", false, "", "the API host, a port allowed"},
		{"auth", "text", false, "", "bearer, basic, another scheme, header:<name>, query:<name>, body, path or userinfo"},
		{"fields", "texts", false, "", "the body's required top-level fields, by name"},
		{"client", "@ready_client", false, "", "the client the request comes from"},
	}})
	_ = def(object{Name: "ready_client", Fields: []field{
		{"sdk", "texts", true, "", "the SDK's User-Agent prefixes, any of them"},
	}})
	_ = def(object{Name: "case_standard", Fields: []field{
		{"skip", "texts", false, "", "standard checks to turn off for this case"},
		{"key_left_except", "texts", false, "", "literal text (8 or more characters) the key-left check spares"},
	}})
	_ = def(object{Name: "expect_error", Fields: []field{
		{"endpoint", "text", true, "", "METHOD path"},
		{"status", "[]int", true, "", "the statuses"},
		{"why", "text", true, "", "why the task meets it"},
	}})
	_ = def(object{Name: "exercise", Fields: []field{
		{"run", "@exercise_run", false, "", "sax starts the app and sends it requests"},
		{"prompt", "text", false, "", "a follow-up asking the agent to try it (judge-only)"},
		{"retry", "bool", false, "false", "one retry turn when a conversation-time fact fails"},
	}})
	_ = def(object{Name: "exercise_run", Fields: []field{
		{"start", "argv", true, "", "the command that starts the app"},
		{"ready", "!ready", true, "", "a GET polled until 2xx"},
		{"requests", "[]!request", true, "", "the requests, in order"},
		{"settle", "@settle", false, "", "the wait after the last request"},
	}})
	_ = def(object{Name: "settle", Fields: []field{
		{"within", "int", false, "10", "seconds, at most"},
		{"until_idle", "int", false, "2", "seconds without an outbound request"},
	}})
)

// The HTTP methods a short form names.
var shortMethods = []string{"get", "post", "put", "patch", "delete", "head"}

// stepKeys are a short-form step's keys beside its method key.
var stepKeys = []field{
	{"name", "text", false, "<METHOD> <path>", "the plan shows it"},
	{"key", "text", false, "the api key", "the credential that sends it"},
	{"body", "free", false, "", "a JSON body"},
	{"form", "map:text", false, "", "a form body"},
	{"headers", "map:text", false, "", "headers"},
	{"status", "[]int", false, "any 2xx", "the statuses that succeed"},
	{"save", "map:free", false, "", "{name: path} or {name: {list: path}}"},
	{"until", "free", false, "", "poll until {body: {path: M}} or {status: M}"},
	{"every", "int", false, "2", "seconds between polls"},
	{"within", "int", false, "", "seconds a poll waits at most (120)"},
	{"idempotency", "text", false, "", "header:<Name> or body:<field>: lets a write retry"},
	{"for_each", "v1s", false, "", "v1"},
	{"where", "free", false, "", "v1"},
	{"issue", "v1", false, "", "v1"},
	{"on_error", "text", false, "", "fail | continue"},
}

// requestKeys are an exercise request's keys beside its method key.
var requestKeys = []field{
	{"id", "text", false, "", "names the request (response facts, phases)"},
	{"body", "free", false, "", "a JSON body"},
	{"headers", "map:text", false, "", "headers"},
	{"within", "int", false, "20", "seconds"},
}

// factKinds are the fact keys (one per fact) and the keys each takes beside the common ones.
var factKinds = map[string][]field{
	"reads":          requestFactKeys,
	"calls":          requestFactKeys,
	"app_calls":      requestFactKeys,
	"reply_mentions": nil,
	"state": {
		{"before", "free", false, "", "{body: {path: M}} or {status: M}, read before; required, except for an object {{run.token}} names (which the exercise made)"},
		{"after", "free", true, "", "the same, read after"},
		{"within", "int", false, "", "seconds the after read polls (120)"},
		{"key", "text", false, "the api key", "the credential that reads"},
	},
	"app_state": {
		{"item", "!item", false, "", "one element of a list matches"},
		{"field", "matchers", false, "", "paths in the file"},
	},
	"response": {
		{"http_status", "matcher", false, "", "the status"},
		{"body", "matchers", false, "", "the answer's body"},
	},
	"deliverable": {
		{"checks", "v1s", false, "", "the outcome's checks (v1)"},
		{"output_file", "text", false, "", "v1"},
	},
	"any":       nil,
	"packages":  nil,
	"endpoints": nil,
	"hosts":     nil,
	"criteria":  nil,
	"expr":      nil,
	"metric": {
		{"count", "!count_fact", false, "", "a reads or calls fact, plus client and ok"},
		{"holds", "!fact", false, "", "any fact"},
		{"value", "free", false, "", "a v1 metric value"},
	},
}

var requestFactKeys = []field{
	{"sent", "@sent", false, "", "what the request carried"},
	{"body", "matchers", false, "", "the answer's body"},
	{"http_status", "matcher", false, "2xx", "the answer's status"},
	{"headers", "matchers", false, "", "the answer's headers"},
	{"item", "!item", false, "", "one element of a list in the answer matches"},
	{"count", "@count", false, "min 1", "how many requests match"},
	{"final", "bool", false, "false", "the last request to the endpoint must match"},
	{"key", "bool", false, "true", "the request must carry the key"},
}

// countKeys are a metric count's keys beside a request fact's.
var countKeys = []field{
	{"client", "matcher", false, "", "the User-Agent"},
	{"ok", "bool", false, "", "answered 2xx (default: any answer)"},
}

// commonFactKeys are every fact's keys beside its fact key.
var commonFactKeys = []field{
	{"id", "text", false, "", "names the fact, for {{facts.<id>.<path>}} and reports"},
	{"as", "text", false, "", "the name reports show"},
	{"not", "bool", false, "false", "the fact must not hold"},
}

func init() {
	def(object{Name: "sent", Fields: []field{
		{"body", "matchers", false, "", "the request's body"},
		{"query", "matchers", false, "", "its query"},
		{"headers", "matchers", false, "", "its headers"},
	}})
	def(object{Name: "count", Fields: []field{
		{"min", "int", false, "1", ""},
		{"max", "int", false, "", ""},
		{"exactly", "int", false, "", ""},
	}})
}
