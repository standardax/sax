package saxconfig

import (
	"github.com/standardax/sax"
)

// forms are the object forms the loader reads, each with every key it takes: the loader refuses
// any other, and TestSchemaMatchesLoader holds schema.json to the same keys. Forms whose keys are
// a kind and its params (assertions, matchers, values, metrics, statements) are in their own
// tables (assertKinds, matcherKinds, valueKinds, metricKinds, stmtKinds) and selectors in filters.
var forms = map[string][]string{
	"config": append(append([]string(nil), vendorKeys...), "$schema", "$comment", "guards", "patterns", "credentials", "define",
		"step_sets", "cases", "picks", "siblings", "budget", "vendor_budget", "verdicts", "judge", "tests", "guard_tests",
		"sandbox", "inbox_provider", "reference_lib", "run_objects", "suite_version"),
	"pattern":             {"url", "query", "except"},
	"credential":          {"name", "secrets", "agent_env", "agent_template", "placement", "placeholder_like", "scope", "flow", "live", "require_prefix", "preflight", "refusals"},
	"refusal":             {"methods", "scheme", "host", "port", "paths", "status", "body_empty", "body_pattern", "placement", "why"},
	"preflight check":     {"name", "method", "url", "headers", "basic", "json", "expect", "require", "why"},
	"preflight basic":     {"user", "password"},
	"preflight condition": {"path", "eq", "gt", "gte", "lt", "lte", "present", "absent", "contains"},
	"flow":                {"client_credentials", "auth_code", "device_code"},
	"auth_code":           {"account", "scopes", "pass_tokens"},
	"device_code":         {"account"},
	"account":             {"name", "secrets"},
	"client_credentials":  {"token_url", "pass_tokens"},
	"guard":               {"name", "intent", "method", "urls", "mcp_methods", "when", "when_param", "when_header", "tool", "graphql", "cases"},
	"tool guard":          {"server", "tools", "when_arg"},
	"graphql guard":       {"kind", "url", "fields"},
	"peer":                {"name", "domains", "aliases", "ambiguous", "no_public_api", "home", "docs", "terms_bar_benchmarking"},
	"pick":                {"id", "segment", "peers", "prompts", "current", "outdated", "modes", "repo", "followup", "no_llm_peer", "min_runs", "max_runs", "max_usd"},
	"wording":             {"id", "text"},
	"case": {"id", "summary", "labels", "tags", "pages", "sources", "exclusive", "one_off", "key_optional", "local", "skip", "reference", "grading",
		"world", "limits", "wordings", "drive", "grade", "define", "checks", "verdicts", "outcome",
		"exercise", "verify", "criteria", "expect", "retry", "ready"},
	"case ready":       {"docs", "request", "sdk", "discovery"},
	"ready request":    {"endpoint", "host", "auth", "fields", "client"},
	"ready client":     {"sdk"},
	"exercise":         {"run", "prompt"},
	"exercise run":     {"start", "ready", "requests", "settle", "app_state"},
	"exercise ready":   {"get", "within"},
	"exercise request": {"id", "get", "post", "put", "patch", "delete", "body", "headers", "within"},
	"exercise settle":  {"within", "until_idle"},
	"verify step":      {"name", "credential", "method", "url", "headers", "auth", "expect", "retry", "poll"},
	"case expect":      {"errors"},
	"transition":       {"read", "before", "after"},
	"world": {"repo", "env", "prepare", "setup_files", "keep_dependencies", "registries", "inboxes", "credentials",
		"guards", "setup", "cleanup", "run_objects", "mcp", "skills", "repo_git", "services", "ports", "browser", "person"},
	"mcp server":       {"name", "url", "cmd", "credential", "header", "env"},
	"skill":            {"name", "dir"},
	"repo_git":         {"url", "ref", "folder"},
	"service":          {"name", "image", "port", "env"},
	"person":           {"account", "approve", "approve_links"},
	"limits":           {"turns", "usd", "timeout_minutes", "vendor_usd", "case_vendor_usd", "grade_vendor_usd", "max_requests", "charges"},
	"charge":           {"method", "to", "usd", "per_item", "per_body", "per_response", "unit"},
	"drive":            {"start", "then", "hook"},
	"drive start":      {"give", "vars"},
	"follow-up":        {"if", "hint", "say", "ask", "incomplete", "name", "handover", "wait_seconds", "asserts"},
	"grade":            {"name", "command", "credentials", "env", "stdin", "dir", "timeout_minutes", "fresh_placeholders"},
	"judge examples":   {"pass", "fail"},
	"switch arm":       {"when", "checks", "otherwise"},
	"program":          {"name", "args"},
	"docs_read":        {"hosts"},
	"docs_seen":        {"hosts"},
	"docs_found":       {"hosts"},
	"docs_searches":    {"hosts"},
	"docs_results":     {"sources", "topic"},
	"docs source":      {"host", "path"},
	"verdicts":         {"code", "judged"},
	"case verdicts":    {"judged"},
	"outcome":          {"checks", "define", "deliverable", "verdicts"},
	"deliverable":      {"file", "run", "output_file"},
	"outcome verdicts": {"judged"},
	"judge":            {"provider", "model", "escalate"},
	"escalate":         {"provider", "model", "threshold", "on_fail"},
	"stray_writes":     {"to", "method", "creates_return", "id_segment", "example"},
	"step": {"name", "credential", "method", "url", "headers", "auth", "json", "form", "expect", "retry", "poll", "for_each",
		"where", "stop_after", "save", "issue", "on_error"},
	"run object":              {"kind", "created_by", "id", "id_shape", "baseline", "found_by", "delete"},
	"found_by":                {"by", "each", "id", "same"},
	"run object delete":       {"credential", "method", "url", "headers", "auth", "json", "form", "expect", "retry"},
	"auth":                    {"basic", "bearer", "header", "client_credentials"},
	"auth basic":              {"user", "password"},
	"auth header":             {"name", "part", "scheme"},
	"auth client_credentials": {"scope", "audience"},
	"retry":                   {"on_status", "attempts", "wait_seconds"},
	"poll":                    {"until", "every_seconds", "max_seconds", "on_timeout"},
	"for_each source":         {"list", "state_list", "record", "resp"},
	"save":                    {"state", "list", "state_list", "path", "value", "first", "type"},
	"issue":                   {"credential", "each", "parts", "required"},
	"test":                    {"name", "case", "wording", "harness", "record", "record_file", "judge", "expect"},
	"test record":             {"requests", "replies", "files", "fetches", "searches", "commands", "graded", "state", "vars", "tool_calls", "edits", "secrets", "run_id", "run_date", "placeholders", "start_files", "emails", "run_token", "given", "exercise", "verify"},
	"test email":              {"inbox", "from", "subject", "text", "turn"},
	"test placeholder":        {"credential", "part", "value"},
	"test request":            {"method", "url", "status", "body", "response", "headers", "resp_headers", "turn", "blocked_by", "refused", "graded", "using", "source", "at", "replay", "lookup"},
	"test secret":             {"credential", "path"},
	"guard test":              {"name", "guard", "method", "url", "headers", "body", "state", "vars", "run_id", "blocks", "tool_call"},
	"guard test tool call":    {"server", "tool", "args"},
	"test reply":              {"turn", "text", "kind"},
	"test file":               {"path", "content"},
	"test fetch":              {"url", "status", "turn"},
	"test search":             {"query", "results", "turn"},
	"test command":            {"line", "exit", "output", "turn"},
	"test graded":             {"name", "exit", "checks"},
	"test tool call":          {"server", "tool", "args", "result", "turn"},
	"test edit":               {"path", "content", "turn"},
	"test expect":             {"passed", "fails", "holds", "not_holds", "state"},
	"test exercise":           {"ran", "failed", "void", "isolated", "start", "end", "ready_at", "stopping", "requests", "answers"},
	"test exercise request":   {"phase", "method", "url", "status", "body", "response", "headers", "resp_headers", "blocked_by", "refused", "replay", "using", "at", "lookup"},
	"test exercise answer":    {"id", "method", "url", "status", "body", "response", "resp_headers", "error", "at"},
	"test verify read":        {"phase", "at", "method", "url", "status", "response", "resp_headers", "blocked_by", "refused", "token_url"},
}

// strayWrites is P1's stray_writes: checks.StrayWrites.
func (l *loader) strayWrites(n *node) assertB {
	if !l.object(n, "stray_writes") {
		return nil
	}
	w := sax.StrayWrite{To: l.patternList(n.get("to")), CreatesReturn: l.strs(n.get("creates_return"))}
	if m := n.get("method"); m != nil {
		w.Methods = l.strs(m)
	}
	if e := n.get("example"); e != nil {
		w.Example, _ = l.str(e)
	}
	if len(w.To) == 0 || len(w.CreatesReturn) == 0 || n.get("id_segment") == nil || w.Example == "" {
		l.bad(n.path, `stray_writes needs "to", "creates_return", "id_segment" and "example"`)
		return nil
	}
	// id_segment's values are refs StrayWrites binds to the run it checks (ctxSegment): it's
	// built once here, and its example checked with them empty.
	l.sawRef = false
	before := len(l.problems)
	mb := l.matcher(n.get("id_segment"), ctxSegment)
	if mb == nil || len(l.problems) > before {
		return nil
	}
	seg := mb(env{})
	if !seg.Match(w.Example) {
		hint := ""
		if l.sawRef {
			hint = " (run_id, state, var, inbox and in_state values are empty when it's checked)"
		}
		l.bad(n.at("example"), "id_segment doesn't match the example %q%s", w.Example, hint)
		return nil
	}
	w.IDSegment = seg
	a := sax.StrayWrites(w)
	return func(env) sax.Assertion { return a }
}
