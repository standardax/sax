package saxconfig

// schema.json is generated from the loader's own tables (forms, the kinds and the filters) and the
// types below: go test ./saxconfig -run TestSchema -update. TestSchema fails when it's out of date,
// so the schema accepts exactly the keys the loader does, and TestSchemaValidatesExamples checks
// the example configs against it with a small validator.

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite schema.json")

// t is a type in the schema: a JSON type name, or "#def" for a definition.
func ty(t string) map[string]any {
	switch t {
	case "string", "number", "integer", "boolean", "object":
		return map[string]any{"type": t}
	case "true":
		return map[string]any{"const": true}
	case "strings":
		return map[string]any{"type": "array", "items": ty("string")}
	case "nonEmptyStrings":
		return map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 1}, "minItems": 1}
	case "string|strings":
		return map[string]any{"anyOf": []any{ty("string"), ty("strings")}}
	case "true|strings":
		return map[string]any{"anyOf": []any{ty("true"), ty("strings")}}
	case "stringMap":
		return map[string]any{"type": "object", "additionalProperties": ty("string")}
	case "stringsMap":
		return map[string]any{"type": "object", "additionalProperties": ty("strings")}
	case "integersMap":
		return map[string]any{"type": "object", "additionalProperties": ty("integers")}
	case "expectedErrors":
		why := map[string]any{"type": "object", "additionalProperties": false, "required": []any{"status"},
			"properties": map[string]any{"status": ty("integers"), "why": ty("string")}}
		return map[string]any{"type": "object", "additionalProperties": map[string]any{"anyOf": []any{ty("integers"), why}}}
	case "commands":
		return map[string]any{"type": "array", "items": ty("strings")}
	case "any":
		return map[string]any{}
	case "requestCap":
		return map[string]any{"type": "integer", "minimum": 1, "maximum": 100000}
	case "integers":
		return map[string]any{"type": "array", "items": ty("integer")}
	case "values":
		return map[string]any{"type": "array", "items": ty("#value")}
	case "assertions":
		return map[string]any{"type": "array", "items": ty("#assertion"), "minItems": 1}
	case "matchers":
		return map[string]any{"type": "array", "items": ty("#matcher"), "minItems": 1}
	case "selectors":
		return map[string]any{"type": "array", "items": ty("#selector"), "minItems": 2}
	case "metrics":
		return map[string]any{"type": "array", "items": ty("#metric"), "minItems": 1}
	case "matcherMap":
		return map[string]any{"type": "object", "additionalProperties": ty("#matcher")}
	}
	if d, ok := strings.CutPrefix(t, "#"); ok {
		return map[string]any{"$ref": "#/$defs/" + d}
	}
	if d, ok := strings.CutPrefix(t, "[]"); ok {
		return map[string]any{"type": "array", "items": ty(d)}
	}
	panic("schema: unknown type " + t)
}

// formTypes are each form's keys' types. Every key forms lists needs one (TestSchema).
var formTypes = map[string]map[string]string{
	"config": {"$schema": "string", "$comment": "string", "product": "string", "vendor": "string", "aliases": "strings",
		"ambiguous": "boolean", "domains": "strings", "home": "string", "docs": "strings", "pages": "strings",
		"pricing": "string", "api": "object", "openapi": "string", "mcp": "string", "credential": "object",
		"current_version": "object", "recommended": "[]object", "deprecated": "[]object", "packages": "object",
		"facts": "[]object", "tasks": "[]object", "accountless": "object", "limits": "object", "pick": "object",
		"peers": "[]#peer", "secret_formats": "[]object", "not_secrets": "[]object", "standards": "strings",
		"crawl": "object", "wording": "object", "guards": "[]#guard", "patterns": "#patternsTable", "credentials": "[]#credential",
		"define": "object", "step_sets": "#stepSets", "cases": "[]#case", "picks": "[]#pick", "siblings": "[]#peer",
		"budget": "number", "vendor_budget": "number", "verdicts": "#verdicts", "judge": "#judge", "tests": "[]#test",
		"guard_tests": "[]#guard test", "sandbox": "string", "inbox_provider": "string", "reference_lib": "string", "run_objects": "[]#run object",
		"suite_version": "integer"},
	"pattern":             {"url": "string", "query": "matcherMap", "except": "#patterns"},
	"credential":          {"name": "string", "secrets": "stringMap", "agent_env": "stringMap", "agent_template": "stringMap", "placement": "stringsMap", "placeholder_like": "stringMap", "scope": "#patterns", "flow": "#flowAny", "live": "boolean", "require_prefix": "stringMap", "preflight": "[]#preflight check", "refusals": "[]#refusal"},
	"refusal":             {"methods": "nonEmptyStrings", "scheme": "string", "host": "string", "port": "integer", "paths": "nonEmptyStrings", "status": "integer", "body_empty": "boolean", "body_pattern": "string", "placement": "string", "why": "string"},
	"preflight check":     {"name": "string", "method": "string", "url": "string", "headers": "stringMap", "basic": "#preflight basic", "json": "any", "expect": "integers", "require": "[]#preflight condition", "why": "string"},
	"preflight basic":     {"user": "string", "password": "string"},
	"preflight condition": {"path": "string", "eq": "any", "gt": "number", "gte": "number", "lt": "number", "lte": "number", "present": "true", "absent": "true", "contains": "string"},
	"flow":                {"client_credentials": "#client_credentials", "auth_code": "#auth_code", "device_code": "#device_code"},
	"auth_code":           {"account": "#account", "scopes": "strings", "pass_tokens": "boolean"},
	"device_code":         {"account": "#account"},
	"account":             {"name": "string", "secrets": "stringMap"},
	"client_credentials":  {"token_url": "#patterns", "pass_tokens": "boolean"},
	"guard":               {"name": "string", "intent": "string", "method": "string", "urls": "#patterns", "mcp_methods": "strings", "when": "matcherMap", "when_param": "matcherMap", "when_header": "matcherMap", "tool": "#tool guard", "graphql": "#graphql guard", "cases": "nonEmptyStrings"},
	"tool guard":          {"server": "string", "tools": "strings", "when_arg": "matcherMap"},
	"graphql guard":       {"kind": "string", "url": "#patterns", "fields": "strings"},
	"peer":                {"name": "string", "domains": "strings", "aliases": "strings", "ambiguous": "boolean", "no_public_api": "boolean", "home": "string", "docs": "strings", "terms_bar_benchmarking": "boolean"},
	"pick":                {"id": "string", "segment": "string", "peers": "[]#peer", "prompts": "[]#wording", "current": "strings", "outdated": "strings", "modes": "strings", "repo": "string", "followup": "boolean", "no_llm_peer": "boolean", "min_runs": "integer", "max_runs": "integer", "max_usd": "number"},
	"wording":             {"id": "string", "text": "string"},
	"case": {"id": "string", "summary": "string", "labels": "stringMap", "tags": "strings", "pages": "strings", "sources": "strings",
		"exclusive": "strings", "one_off": "boolean", "key_optional": "boolean", "local": "boolean", "skip": "string", "reference": "string", "grading": "string", "world": "#world", "limits": "#limits",
		"wordings": "[]#wording", "drive": "#drive", "grade": "[]#grade", "define": "object", "checks": "#checks", "verdicts": "#case verdicts", "outcome": "#outcome",
		"exercise": "#exercise", "verify": "[]#verify step", "criteria": "string", "expect": "#case expect", "retry": "#assertion", "ready": "#caseReady"},
	"case ready":            {"docs": "strings", "request": "#ready request", "sdk": "strings", "discovery": "strings"},
	"ready request":         {"endpoint": "string|strings", "host": "string", "auth": "string", "fields": "strings", "client": "#ready client"},
	"ready client":          {"sdk": "nonEmptyStrings"},
	"exercise":              {"run": "#exercise run", "prompt": "string"},
	"exercise run":          {"start": "strings", "ready": "#exercise ready", "requests": "[]#exercise request", "settle": "#exercise settle", "app_state": "strings"},
	"exercise ready":        {"get": "string", "within": "number"},
	"exercise request":      {"id": "string", "get": "string", "post": "string", "put": "string", "patch": "string", "delete": "string", "body": "any", "headers": "stringMap", "within": "number"},
	"exercise settle":       {"within": "number", "until_idle": "number"},
	"verify step":           {"name": "string", "credential": "string", "method": "string", "url": "string", "headers": "stringMap", "auth": "#auth", "expect": "integers", "retry": "#retry", "poll": "#poll"},
	"case expect":           {"errors": "expectedErrors"},
	"transition":            {"read": "string", "before": "object", "after": "object"},
	"test exercise":         {"ran": "boolean", "failed": "string", "void": "string", "isolated": "number", "start": "number", "end": "number", "ready_at": "number", "stopping": "number", "requests": "[]#test exercise request", "answers": "[]#test exercise answer"},
	"test exercise request": {"phase": "string", "method": "string", "url": "string", "status": "integer", "body": "string", "response": "string", "headers": "stringMap", "resp_headers": "stringMap", "blocked_by": "string", "refused": "string", "replay": "string", "using": "strings", "at": "number", "lookup": "string"},
	"test exercise answer":  {"id": "string", "method": "string", "url": "string", "status": "integer", "body": "string", "response": "string", "resp_headers": "stringMap", "error": "string", "at": "number"},
	"test verify read":      {"phase": "string", "at": "number", "method": "string", "url": "string", "status": "integer", "response": "string", "resp_headers": "stringMap", "blocked_by": "string", "refused": "string", "token_url": "boolean"},
	"world": {"repo": "string", "env": "stringMap", "prepare": "commands", "setup_files": "string", "keep_dependencies": "boolean",
		"registries": "strings", "inboxes": "strings", "credentials": "strings", "guards": "strings", "setup": "#steps", "cleanup": "#steps", "run_objects": "strings",
		"mcp": "[]#mcp server", "skills": "[]#skill", "repo_git": "#repo_git", "services": "[]#service", "ports": "integers", "browser": "boolean", "person": "#person"},
	"mcp server":       {"name": "string", "url": "string", "cmd": "strings", "credential": "string", "header": "stringMap", "env": "stringMap"},
	"skill":            {"name": "string", "dir": "string"},
	"repo_git":         {"url": "string", "ref": "string", "folder": "string"},
	"service":          {"name": "string", "image": "string", "port": "integer", "env": "stringMap"},
	"person":           {"account": "#account", "approve": "boolean", "approve_links": "#patterns"},
	"limits":           {"turns": "integer", "usd": "number", "timeout_minutes": "number", "vendor_usd": "number", "case_vendor_usd": "number", "grade_vendor_usd": "number", "max_requests": "requestCap", "charges": "#charges"},
	"charge":           {"method": "string", "to": "#patterns", "usd": "number", "per_item": "string", "per_body": "string", "per_response": "string", "unit": "string"},
	"drive":            {"start": "#drive start", "then": "[]#follow-up", "hook": "string"},
	"drive start":      {"give": "strings", "vars": "object"},
	"follow-up":        {"if": "#assertion", "hint": "string", "say": "string", "ask": "string", "incomplete": "string", "name": "string", "handover": "strings", "wait_seconds": "number", "asserts": "boolean"},
	"grade":            {"name": "string", "command": "strings", "credentials": "strings", "env": "stringMap", "stdin": "string", "dir": "string", "timeout_minutes": "number", "fresh_placeholders": "boolean"},
	"judge examples":   {"pass": "strings", "fail": "strings"},
	"outcome":          {"checks": "#checks", "define": "object", "deliverable": "#deliverable", "verdicts": "#outcome verdicts"},
	"deliverable":      {"file": "string", "run": "string", "output_file": "string"},
	"outcome verdicts": {"judged": "string"},
	"switch arm":       {"when": "#assertion", "checks": "#checks", "otherwise": "any"},
	"program":          {"name": "string", "args": "matchers"},
	"docs_read":        {"hosts": "strings"},
	"docs_seen":        {"hosts": "strings"},
	"docs_found":       {"hosts": "strings"},
	"docs_searches":    {"hosts": "strings"},
	"docs_results":     {"sources": "#docsSources", "topic": "#docsSources"},
	"docs source":      {"host": "string", "path": "string"},
	"verdicts":         {"code": "string", "judged": "string"},
	"case verdicts":    {"judged": "string"},
	"judge":            {"provider": "string", "model": "string", "escalate": "#escalate"},
	"escalate":         {"provider": "string", "model": "string", "threshold": "number", "on_fail": "boolean"},
	"stray_writes":     {"to": "#patterns", "method": "string|strings", "creates_return": "strings", "id_segment": "#matcher", "example": "string"},
	"step": {"name": "string", "credential": "string", "method": "string", "url": "string", "headers": "stringMap", "auth": "#auth", "json": "any",
		"form": "stringMap", "expect": "integers", "retry": "#retry", "poll": "#poll", "for_each": "[]#for_each source",
		"where": "#matcher", "stop_after": "string", "save": "[]#save", "issue": "#issue", "on_error": "string"},
	"run object":              {"kind": "string", "created_by": "#selector", "id": "string", "id_shape": "#matcher", "baseline": "string", "found_by": "#found_by", "delete": "#run object delete"},
	"found_by":                {"by": "#selector", "each": "string", "id": "string", "same": "stringMap"},
	"run object delete":       {"credential": "string", "method": "string", "url": "string", "headers": "stringMap", "auth": "#auth", "json": "any", "form": "stringMap", "expect": "integers", "retry": "#retry"},
	"retry":                   {"on_status": "integers", "attempts": "integer", "wait_seconds": "number"},
	"poll":                    {"until": "#matcher", "every_seconds": "number", "max_seconds": "number", "on_timeout": "string"},
	"for_each source":         {"list": "string", "state_list": "string", "record": "#selector", "resp": "string"},
	"save":                    {"state": "string", "list": "string", "state_list": "string", "path": "string", "value": "string", "first": "true", "type": "string"},
	"issue":                   {"credential": "string", "each": "string", "parts": "stringMap", "required": "boolean"},
	"auth":                    {"basic": "#auth basic", "bearer": "string", "header": "#auth header", "client_credentials": "#auth client_credentials"},
	"auth basic":              {"user": "string", "password": "string"},
	"auth header":             {"name": "string", "part": "string", "scheme": "string"},
	"auth client_credentials": {"scope": "string", "audience": "string"},
	"test":                    {"name": "string", "case": "string", "wording": "string", "harness": "string", "record": "#test record", "record_file": "string", "judge": "string", "expect": "#test expect"},
	"test record": {"requests": "[]#test request", "replies": "[]#test reply", "files": "[]#test file", "fetches": "[]#test fetch",
		"searches": "[]#test search", "commands": "[]#test command", "graded": "[]#test graded", "state": "stringMap", "vars": "object",
		"tool_calls": "[]#test tool call", "edits": "[]#test edit", "secrets": "[]#test secret",
		"run_id": "string", "run_date": "string", "placeholders": "[]#test placeholder", "start_files": "[]#test file", "emails": "[]#test email",
		"run_token": "string", "given": "strings", "exercise": "#test exercise", "verify": "object"},
	"test email":           {"inbox": "string", "from": "string", "subject": "string", "text": "string", "turn": "string"},
	"test placeholder":     {"credential": "string", "part": "string", "value": "string"},
	"test request":         {"method": "string", "url": "string", "status": "integer", "body": "string", "response": "string", "headers": "stringMap", "resp_headers": "stringMap", "turn": "string", "blocked_by": "string", "refused": "string", "graded": "string", "using": "strings", "source": "string", "at": "number", "replay": "string", "lookup": "string"},
	"test reply":           {"turn": "string", "text": "string", "kind": "string"},
	"test file":            {"path": "string", "content": "string"},
	"test fetch":           {"url": "string", "status": "integer", "turn": "string"},
	"test search":          {"query": "string", "results": "strings", "turn": "string"},
	"test command":         {"line": "string", "exit": "integer", "output": "string", "turn": "string"},
	"test graded":          {"name": "string", "exit": "integer", "checks": "object"},
	"test tool call":       {"server": "string", "tool": "string", "args": "string", "result": "string", "turn": "string"},
	"test edit":            {"path": "string", "content": "string", "turn": "string"},
	"test secret":          {"credential": "string", "path": "string"},
	"test expect":          {"passed": "boolean", "fails": "strings", "holds": "strings", "not_holds": "strings", "state": "string"},
	"guard test":           {"name": "string", "guard": "string", "method": "string", "url": "string", "headers": "stringMap", "body": "string", "state": "stringMap", "vars": "object", "run_id": "string", "blocks": "boolean", "tool_call": "#guard test tool call"},
	"guard test tool call": {"server": "string", "tool": "string", "args": "string"},
}

// requiredKeys are the keys a form must have.
var requiredKeys = map[string][]string{
	"config": {"product", "domains", "home", "docs"}, "credential": {"name"}, "guard": {"name"}, "preflight check": {"name", "url"}, "preflight condition": {"path"},
	"refusal": {"methods", "host", "paths", "status", "placement", "why"}, "ready client": {"sdk"},
	"wording": {"id", "text"}, "case": {"id", "wordings", "checks"}, "grade": {"name", "command"}, "step": {"name"},
	"test": {"name", "case", "expect"}, "guard test": {"guard", "blocks"}, "follow-up": {"if"},
	"pick": {"id", "prompts"}, "peer": {"name"},
	"run object": {"kind", "created_by", "id", "id_shape", "delete"}, "found_by": {"by", "each", "id", "same"},
	"run object delete": {"credential", "method", "url"},
	"exercise run":      {"start", "ready", "requests"}, "exercise ready": {"get"}, "exercise request": {"id"},
	"verify step": {"name", "credential", "url"}, "case expect": {"errors"},
}

// kindTypes are the types of each kind's own value and its params.
var kindTypes = map[string]map[string]string{
	"statement": {"require": "#assertion", "never": "#assertion", "group": "string", "checks": "#checks", "when": "#assertion",
		"switch": "[]#switch arm", "metric": "string", "value": "#metric", "include": "string", "hook": "string"},
	"assertion": {"exists": "#selector", "exactly": "integer", "at_least": "integer", "more_than": "integer", "exceeds_rate": "integer",
		"per_seconds": "number", "of": "#selector", "either": "assertions", "both": "assertions", "not": "#assertion",
		"value": "#value", "is": "#matcher", "that": "string", "has": "#matcher", "each": "#matcher", "covers": "values", "in": "#value",
		"judge": "string", "samples": "integer", "examples": "#judge examples", "wording_is": "strings", "harness_is": "strings", "asked": "string",
		"asked_for": "string", "turn": "string", "graded": "string", "check": "string", "passed": "true", "use": "string",
		"hook": "string", "stray_writes": "#stray_writes", "transition": "#transition", "as": "string", "role": "string"},
	"matcher": {"eq": "#value", "contains": "#value", "contains_fold": "#value", "word": "#value", "mention": "#value", "prefix": "#value",
		"suffix": "#value", "fold": "#value", "same_code": "#value", "regex": "#value", "in": "#value", "one_of": "values",
		"in_state": "string", "address": "#matcher", "only_addresses": "#matcher", "has_addresses": "true", "present": "true", "absent": "true",
		"has": "#matcher", "each": "#matcher", "includes": "#matcher", "fields": "matcherMap", "len": "#matcher",
		"chars": "#matcher", "gte": "#value", "lte": "#value", "between": "values", "after": "#value", "not_after": "#value",
		"near": "#value", "within_seconds": "number", "semver": "string", "amount": "#value", "tolerance": "number",
		"not": "#matcher", "all_of": "matchers", "any_of": "matchers", "use": "string", "hook": "string", "contains_any": "#value"},
	"value": {"of": "#selector", "run_id": "true", "run_token": "true", "run_date": "true", "days": "integer", "state": "string", "inbox": "string", "var": "string", "placeholder": "string",
		"join": "values", "format": "string", "args": "values", "file": "string", "get": "string", "use": "string",
		"sum": "#value", "min": "#value", "max": "#value", "count_of": "#value", "distinct": "#value"},
	"metric": {"count": "#selector", "holds": "#assertion", "happened": "string", "ok": "#value", "any": "metrics", "all": "metrics",
		"value": "#value", "docs_read": "#docs_read", "docs_seen": "#docs_seen", "docs_found": "#docs_found", "docs_searches": "#docs_searches", "docs_results": "#docs_results", "wrote_text": "string", "in": "strings"},
}

// filterTypes are the selector filters' types (a key in several kinds with different types is any).
var filterTypes = map[string]string{
	"method": "string|strings", "status": "#matcher", "ok": "true", "client_error": "true", "with_param": "matcherMap",
	"with_body": "matcherMap", "with_resp": "matcherMap", "with_header": "matcherMap", "with_resp_header": "matcherMap",
	"with_query": "matcherMap", "with_var": "matcherMap", "graphql": "string|strings", "graphql_kind": "string|strings",
	"graphql_errors": "true", "client": "#matcher", "using": "string", "blocked": "true", "refused": "true|strings",
	"blocked_by": "string", "server": "string", "tool": "string|strings", "unanswered": "true", "errors": "true",
	"with_arg": "matcherMap", "with_result": "matcherMap", "line": "#matcher", "program": "#program", "output": "#matcher",
	"exit": "#matcher", "top_level": "true", "sets_env": "string", "path": "#matcher", "op": "string|strings", "url": "#matcher",
	"query": "#matcher", "result": "#matcher", "name": "#matcher", "text": "#matcher", "from": "#matcher", "subject": "#matcher",
	"link": "#matcher", "include_ignored": "true", "except": "strings", "content": "#matcher", "field": "matcherMap",
	"except_lines": "#matcher", "changed": "true", "added": "true", "edited": "true", "deleted": "true", "earliest": "true", "latest": "true",
	"since_first": "#selector", "before_first": "#selector", "in_turn": "string", "by": "string",
	"phase": "string|strings", "expected_error": "boolean",
	"runs": "string", "argv": "#matcher", "cwd": "#matcher", "tests": "true", "ended_by_sax": "true", "outermost": "true",
}

func filterType(kind, k string) string {
	if k == "to" {
		if kind == "emails" {
			return "#matcher"
		}
		return "#patterns"
	}
	return filterTypes[k]
}

func object(props map[string]any, required []string) map[string]any {
	o := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

// kindAlternatives is one alternative per kind: an object that has the kind key, its params, and
// the modifiers.
func kindAlternatives(group string, kinds map[string][]string, mods ...string) []any {
	var alts []any
	for _, k := range slices.Sorted(maps.Keys(kinds)) {
		props := map[string]any{}
		for _, p := range append(append([]string{k}, kinds[k]...), mods...) {
			t, ok := kindTypes[group][p]
			if !ok {
				panic(fmt.Sprintf("schema: no type for %s key %q", group, p))
			}
			props[p] = ty(t)
		}
		alts = append(alts, object(props, append([]string{k}, kindRequired[group][k]...)))
	}
	return alts
}

// kindRequired are the params a kind must have beside its own key: a check it'd otherwise drop.
var kindRequired = map[string]map[string][]string{
	"statement": {"group": {"checks"}, "when": {"checks"}},
	"assertion": {"that": {"value", "is"}, "value": {"is"}},
}

func genSchema() map[string]any {
	// A value read from a selector names its path: a string.
	for k := range valueKinds {
		if _, ok := kindTypes["value"][k]; !ok {
			kindTypes["value"][k] = "string"
		}
	}
	defs := map[string]any{}
	for _, f := range slices.Sorted(maps.Keys(forms)) {
		props := map[string]any{}
		for _, k := range forms[f] {
			t, ok := formTypes[f][k]
			if !ok {
				panic(fmt.Sprintf("schema: no type for %s key %q", f, k))
			}
			props[k] = ty(t)
		}
		defs[f] = object(props, requiredKeys[f])
	}
	ref := map[string]any{"type": "string", "description": "a define's name"}
	defs["statement"] = map[string]any{"anyOf": kindAlternatives("statement", stmtKinds)}
	defs["checks"] = map[string]any{"type": "array", "items": ty("#statement")}
	defs["assertion"] = map[string]any{"anyOf": append([]any{ref}, kindAlternatives("assertion", assertKinds, "as", "role")...)}
	defs["matcher"] = map[string]any{"anyOf": append([]any{ty("string"), ty("number"), ty("boolean"), map[string]any{"type": "null"}},
		kindAlternatives("matcher", matcherKinds)...)}
	defs["value"] = map[string]any{"anyOf": append([]any{ty("string"), ty("number"), ty("boolean"), map[string]any{"type": "null"}},
		kindAlternatives("value", valueKinds)...)}
	metricOnly := map[string][]string{}
	for k, ps := range metricKinds {
		if _, isAssert := assertKinds[k]; !isAssert || k == "value" {
			metricOnly[k] = ps
		}
	}
	for k, t := range kindTypes["assertion"] {
		if _, ok := kindTypes["metric"][k]; !ok {
			kindTypes["metric"][k] = t
		}
	}
	defs["metric"] = map[string]any{"anyOf": append(append([]any{ty("string"), ty("number"), ty("boolean")},
		kindAlternatives("metric", metricOnly, "as", "role")...), ty("#assertion"))}
	// Selectors: one alternative per kind, with that kind's filters.
	sel := []any{ref}
	all := map[string]bool{}
	for _, fs := range filters {
		for _, f := range fs {
			all[f] = true
		}
	}
	for _, f := range commonFilters {
		all[f] = true
	}
	for _, k := range slices.Sorted(maps.Keys(selectorKinds)) {
		kind := kindOf(k)
		props := map[string]any{}
		var keys []string
		switch k {
		case "from", "or":
			keys = slices.Sorted(maps.Keys(all))
		default:
			keys = append(append([]string(nil), filters[kind]...), commonFiltersOf(kind)...)
		}
		for _, f := range keys {
			t := filterType(kind, f)
			if k == "from" || k == "or" {
				if f == "to" {
					t = "any"
				}
			}
			props[f] = ty(t)
		}
		switch k {
		case "requests", "tool_calls", "commands", "edits", "fetches", "searches", "skills", "reads", "replies", "processes":
			props[k] = ty("#filters " + kind)
		case "secrets":
			props[k] = ty("#filters secrets")
		case "files", "emails", "graded_requests":
			props[k] = ty("string")
		case "deliverable":
			props[k] = ty("boolean")
		case "from":
			props[k] = ty("#selector")
		case "or":
			props[k] = ty("selectors")
		}
		sel = append(sel, object(props, []string{k}))
	}
	defs["selector"] = map[string]any{"anyOf": sel}
	for kind, fs := range filters {
		props := map[string]any{}
		keys := append(append([]string(nil), fs...), commonFiltersOf(kind)...)
		for _, f := range keys {
			props[f] = ty(filterType(kind, f))
		}
		defs["filters "+kind] = object(props, nil)
	}
	defs["patterns"] = map[string]any{"anyOf": []any{ty("string"), ty("#pattern"), map[string]any{"type": "array", "items": map[string]any{"anyOf": []any{ty("string"), ty("#pattern")}}}}}
	defs["patternsTable"] = map[string]any{"type": "object", "additionalProperties": ty("#patterns")}
	defs["caseReady"] = map[string]any{"anyOf": []any{map[string]any{"const": false}, ty("#case ready")}}
	defs["flowAny"] = map[string]any{"anyOf": []any{map[string]any{"enum": []any{"static", "signing"}}, ty("#flow")}}
	defs["charges"] = map[string]any{"anyOf": []any{ty("[]#charge"), object(map[string]any{"use": ty("string")}, []string{"use"})}}
	defs["docsSources"] = map[string]any{"anyOf": []any{ty("string"), map[string]any{"type": "array", "items": map[string]any{"anyOf": []any{ty("string"), ty("#docs source")}}}}}
	step := defs["step"]
	defs["steps"] = map[string]any{"type": "array", "items": map[string]any{"anyOf": []any{
		object(map[string]any{"use": ty("string")}, []string{"use"}), object(map[string]any{"hook": ty("string")}, []string{"hook"}), step}}}
	defs["stepSets"] = map[string]any{"type": "object", "additionalProperties": ty("#steps")}
	return map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"$id":         "https://standardax.com/schemas/config-suite.v1.json",
		"title":       "sax config suite (vendor.json with cases)",
		"description": "docs/check/config-suites.md. Generated from package saxconfig's tables: go test ./saxconfig -run TestSchema -update.",
		"$ref":        "#/$defs/config",
		"$defs":       defs,
	}
}

func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// TestSchema: schema.json is what the loader's tables generate, and the published copy in docs
// is the same file.
func TestSchema(t *testing.T) {
	want := encode(genSchema())
	if *update {
		for _, p := range []string{"schema.json", "../docs/check/config-suites.schema.json"} {
			if err := os.WriteFile(p, want, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range []string{"schema.json", "../docs/check/config-suites.schema.json"} {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is out of date: go test ./saxconfig -run TestSchema -update", p)
		}
	}
}

// TestSchemaValidatesExamples: the configs in the repository meet the schema, and configs the
// loader refuses for an unknown key or a wrong type are refused by it too.
func TestSchemaValidatesExamples(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal(Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../examples/config/vendor.json", "../examples/check/vendor.json", "../docs/check/config-suites-example.json"} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if errs := validateSchema(schema, schema, doc, ""); len(errs) > 0 {
			t.Errorf("%s doesn't meet the schema:\n%s", filepath.Base(p), strings.Join(errs, "\n"))
		}
	}
	for _, bad := range []string{
		strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {"methd": "POST"}}}}]`, 1),
		strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {}}}, "extra": 1}]`, 1),
		strings.Replace(base, "CHECKS", `[{"metric": "x", "value": {"count": {"requests": {"ok": "yes"}}}}]`, 1),
		strings.Replace(strings.Replace(base, "CHECKS", `[]`, 1), `"cases":`, `"guards": [{"name": "g", "method": "*", "urls": ["@api"], "cases": []}], "cases":`, 1),
	} {
		var doc any
		if err := json.Unmarshal([]byte(bad), &doc); err != nil {
			t.Fatal(err)
		}
		if errs := validateSchema(schema, schema, doc, ""); len(errs) == 0 {
			t.Errorf("the schema accepts what the loader refuses:\n%s", bad)
		}
		if _, err := Parse([]byte(bad), "/x/vendor.json", nil); err == nil {
			t.Errorf("the loader accepts:\n%s", bad)
		}
	}
}

// validateSchema is a validator for the subset of JSON Schema schema.json uses: $ref, type,
// const, enum, properties, additionalProperties, required, items, minItems, anyOf.
func validateSchema(root, s map[string]any, v any, at string) []string {
	if r, ok := s["$ref"].(string); ok {
		name := strings.TrimPrefix(r, "#/$defs/")
		def, _ := root["$defs"].(map[string]any)[name].(map[string]any)
		if def == nil {
			return []string{at + ": no definition " + r}
		}
		return validateSchema(root, def, v, at)
	}
	if alts, ok := s["anyOf"].([]any); ok {
		var best []string
		for _, a := range alts {
			errs := validateSchema(root, a.(map[string]any), v, at)
			if len(errs) == 0 {
				return nil
			}
			if best == nil || len(errs) < len(best) {
				best = errs
			}
		}
		return best
	}
	if c, ok := s["const"]; ok && c != v {
		return []string{fmt.Sprintf("%s: want %v", at, c)}
	}
	if e, ok := s["enum"].([]any); ok && !slices.Contains(e, v) {
		return []string{fmt.Sprintf("%s: want one of %v", at, e)}
	}
	if t, ok := s["type"].(string); ok {
		okType := false
		switch x := v.(type) {
		case map[string]any:
			okType = t == "object"
		case []any:
			okType = t == "array"
		case string:
			okType = t == "string"
		case float64:
			okType = t == "number" || t == "integer" && x == float64(int64(x))
		case bool:
			okType = t == "boolean"
		case nil:
			okType = t == "null"
		}
		if !okType {
			return []string{fmt.Sprintf("%s: want %s", at, t)}
		}
	}
	var errs []string
	switch x := v.(type) {
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		req, _ := s["required"].([]any)
		for _, r := range req {
			if _, ok := x[r.(string)]; !ok {
				errs = append(errs, at+": needs "+r.(string))
			}
		}
		for k, val := range x {
			if p, ok := props[k]; ok {
				errs = append(errs, validateSchema(root, p.(map[string]any), val, at+"/"+k)...)
				continue
			}
			switch ap := s["additionalProperties"].(type) {
			case bool:
				if !ap {
					errs = append(errs, at+": unknown key "+k)
				}
			case map[string]any:
				errs = append(errs, validateSchema(root, ap, val, at+"/"+k)...)
			}
		}
	case []any:
		if m, ok := s["minItems"].(float64); ok && float64(len(x)) < m {
			errs = append(errs, fmt.Sprintf("%s: at least %v items", at, m))
		}
		if it, ok := s["items"].(map[string]any); ok {
			for i, e := range x {
				errs = append(errs, validateSchema(root, it, e, fmt.Sprintf("%s/%d", at, i))...)
			}
		}
	}
	return errs
}
