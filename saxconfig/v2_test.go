package saxconfig

import (
	"strings"
	"testing"
)

// v2Config is base with suite_version top (none when 0) and the case's extra keys.
func v2Config(version string, caseKeys string) string {
	return v2ConfigChecks(version, caseKeys, `[{"require": {"exists": {"requests": {"to": "@notes", "ok": true}, "with_resp": {"id": {"present": true}}}}}]`)
}

// v2ConfigChecks is v2Config with the case's checks.
func v2ConfigChecks(version, caseKeys, checks string) string {
	cfg := strings.Replace(base, "CHECKS", checks, 1)
	if version != "" {
		cfg = strings.Replace(cfg, `"product":`, `"suite_version": `+version+`, "product":`, 1)
	}
	if caseKeys != "" {
		cfg = strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note", `+caseKeys+`,`, 1)
	}
	return cfg
}

// A config without suite_version, or with 1, is version 1 and loads as always; another version is
// refused, and so is a version-2 key in a config that doesn't declare version 2.
func TestSuiteVersion(t *testing.T) {
	const exercise = `"exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health"},
	  "requests": [{"id": "signup", "post": "http://localhost:3000/signup", "body": {"email": "pat+{{run.token}}@example.com"}}]}}`
	for _, tc := range []struct{ name, version, keys, want string }{
		{"none", "", "", ""},
		{"one", "1", "", ""},
		{"two, nothing new", "2", "", ""},
		{"three", "3", "", "suite_version 3 isn't one this sax knows (1 or 2)"},
		{"three, and an exercise: one error", "3", `"criteria": "x"`, "suite_version 3 isn't one this sax knows"},
		{"two point oh", "2.0", "", ""},
		{"text", `"2"`, "", "/suite_version"},
		{"exercise in v1", "", exercise, `/cases/0/exercise: a case's "exercise" needs "suite_version": 2`},
		{"exercise in an explicit v1", "1", exercise, `a case's "exercise" needs "suite_version": 2`},
		{"criteria in v1", "", `"criteria": "the app signed Pat up"`, `a case's "criteria" needs "suite_version": 2`},
		{"verify in v1", "", `"verify": [{"name": "sub", "credential": "acme", "url": "https://api.notes.example/v1/notes/1"}]`, `a case's "verify" needs "suite_version": 2`},
		{"expect in v1", "", `"expect": {"errors": {"GET /v1/notes/{id}": [404]}}`, `a case's "expect" needs "suite_version": 2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(v2Config(tc.version, tc.keys)), "/suite/vendor.json", nil)
			if got := problems(err); tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The run's token is made only for an app's exercise: a check of a case without one can't read it.
func TestRunTokenNeedsAnExercise(t *testing.T) {
	cfg := v2ConfigChecks("2", "", `[{"require": {"exists": {"requests": {"to": "@notes", "ok": true, "with_body": {"ref": {"eq": {"run_token": true}}}}, "with_resp": {"id": {"present": true}}}}}]`)
	if _, err := Parse([]byte(cfg), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), "no run token is made") {
		t.Errorf("got %v", err)
	}
}

// Well-formed version-2 keys load; criteria, which this build can't grade yet, is refused.
func TestV2KeysLoad(t *testing.T) {
	for _, keys := range []string{
		`"exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health", "within": 60},
		  "requests": [{"id": "signup", "post": "http://localhost:3000/signup?ref={{run.token}}", "body": {"email": "pat+{{run.token}}@example.com"}, "within": 20}],
		  "settle": {"within": 10, "until_idle": 2}}}`,
		`"verify": [{"name": "sub", "credential": "acme", "method": "GET", "url": "https://api.notes.example/v1/notes/1"}]`,
		`"expect": {"errors": {"GET /v1/notes/{id}": [404]}}`,
		`"criteria": "the note holds Pat's name"`,
	} {
		if _, err := Parse([]byte(v2Config("2", keys)), "/suite/vendor.json", nil); err != nil {
			t.Errorf("%s: %v", keys, err)
		}
	}
}

// A version-2 case key is validated for its shape; criteria, while this build can't grade it, is
// refused: never run or graded as if it weren't there.
func TestV2KeysValidatedThenRefused(t *testing.T) {
	for _, tc := range []struct{ name, keys, want string }{
		{"exercise without run", `"exercise": {}`, `exercise needs "run"`},
		{"exercise prompt and run", `"exercise": {"prompt": "try it", "run": {}}`, `an exercise is "run" or "prompt", not both`},
		{"an empty exercise prompt", `"exercise": {"prompt": " "}`, `prompt is empty`},
		{"a judged retry", `"retry": {"judge": "it works"}`, `its condition can't be judged`},
		{"the run's token in a retry", `"retry": {"exists": {"requests": {"with_body": {"ref": {"eq": {"run_token": true}}}}}}`, `not in a drive condition`},
		{"the run's token in a prompt case's verify", `"exercise": {"prompt": "try it"}, "verify": [{"name": "sub", "credential": "acme", "url": "https://api.notes.example/v1/notes/{{run.token}}"}]`, `run.token`},
		{"a drive turn named retry in a prompt case", `"exercise": {"prompt": "try it"}, "drive": {"then": [{"say": "check it", "name": "retry"}]}`, `the turn name "retry"`},
		{"a retry reading the exercise", `"retry": {"exists": {"graded_requests": "exercise"}}`, `graded_requests`},
		{"no start", `"exercise": {"run": {"ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `needs "start"`},
		{"ready off localhost", `"exercise": {"run": {"start": ["x"], "ready": {"get": "https://api.notes.example/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `want an http URL on localhost`},
		{"no port", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `with a port`},
		{"no requests", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}}}`, `needs "requests"`},
		{"two methods", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/", "post": "http://localhost:3000/"}]}}`, `names one method`},
		{"no method", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a"}]}}`, `needs its method and URL`},
		{"bad id", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "Sign Up", "get": "http://localhost:3000/"}]}}`, `id "Sign Up"`},
		{"id twice", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}, {"id": "a", "get": "http://localhost:3000/"}]}}`, `used twice`},
		{"get with a body", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/", "body": {}}]}}`, `a GET request has no body`},
		{"host header", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/", "headers": {"Host": "x"}}]}}`, `Host is set by sax`},
		{"long wait", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/", "within": 6000}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `at most 600`},
		{"idle past within", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}], "settle": {"within": 2, "until_idle": 5}}}`, `longer than within`},
		{"a verify that writes", `"verify": [{"name": "sub", "credential": "acme", "method": "POST", "url": "https://api.notes.example/v1/notes"}]`, `GET or HEAD, not "POST"`},
		{"a verify without a credential", `"verify": [{"name": "sub", "url": "https://api.notes.example/v1/notes/1"}]`, `needs "credential"`},
		{"a verify that saves", `"verify": [{"name": "sub", "credential": "acme", "url": "https://api.notes.example/v1/notes/1", "save": [{"state": "x", "path": "id"}]}]`, `unknown key "save" in verify step`},
		{"verify names twice", `"verify": [{"name": "a", "credential": "acme", "url": "https://x.example/"}, {"name": "a", "credential": "acme", "url": "https://x.example/"}]`, `used twice`},
		{"start as one string", `"exercise": {"run": {"start": "npm start", "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `start is a list`},
		{"port 0", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:0/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `with a port`},
		{"a template other than the token", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/{{.customer}}"}]}}`, `the only template here is {{run.token}}`},
		{"user info", `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000@evil.example/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, `want an http URL on localhost`},
		{"a verify over http", `"verify": [{"name": "sub", "credential": "acme", "url": "http://api.notes.example/v1/notes/1"}]`, `reads the vendor over https`},
		{"a verify with an unknown credential", `"verify": [{"name": "sub", "credential": "nope", "url": "https://api.notes.example/v1/notes/1"}]`, `no credential "nope"`},
		{"a verify with an unknown auth key", `"verify": [{"name": "sub", "credential": "acme", "url": "https://api.notes.example/v1/notes/1", "auth": {"zzz": 1}}]`, `unknown key "zzz" in auth`},
		{"expect an unknown method", `"expect": {"errors": {"FOO /v1/notes": [404]}}`, `want "METHOD /path"`},
		{"expect a query", `"expect": {"errors": {"GET /v1/notes?x=1": [404]}}`, `want "METHOD /path"`},
		{"empty criteria", `"criteria": " "`, `criteria is empty`},
		{"expect a success", `"expect": {"errors": {"GET /v1/notes/{id}": [200]}}`, `200 isn't an error status`},
		{"expect a broken param", `"expect": {"errors": {"GET /v1/notes/{id": [404]}}`, `want "METHOD /path"`},
		{"expect a mid-path star", `"expect": {"errors": {"GET /v1/*/notes": [404]}}`, `want "METHOD /path"`},
		{"expect a bad endpoint", `"expect": {"errors": {"/v1/notes": [404]}}`, `want "METHOD /path"`},
		{"expect nothing", `"expect": {}`, `expect needs "errors"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(v2Config("2", tc.keys)), "/suite/vendor.json", nil)
			if got := problems(err); !strings.Contains(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// A transition's before and after are the same only when they hold the same values: 1 and 1.0
// alike, adjacent integers past float64's exact range apart.
func TestSameJSONNumbers(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{`{"id": 9007199254740993}`, `{"id": 9007199254740992}`, false},
		{`{"n": 1}`, `{"n": 1.0}`, true},
		{`{"n": 1e2}`, `{"n": 100}`, true},
		{`{"n": "1"}`, `{"n": 1}`, false},
		{`{"a": [1, {"b": 2.50}]}`, `{"a": [1, {"b": 2.5}]}`, true},
	} {
		a, _ := parseTree([]byte(tc.a))
		b, _ := parseTree([]byte(tc.b))
		if got := sameJSON(a, b); got != tc.same {
			t.Errorf("sameJSON(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.same)
		}
	}
}

// A number never canonicalizes as a string does.
func TestSameJSONNumbersAndStrings(t *testing.T) {
	a, _ := parseTree([]byte(`{"n": "n:1"}`))
	b, _ := parseTree([]byte(`{"n": 1}`))
	c, _ := parseTree([]byte(`{"n": "\u0000number:1"}`))
	if sameJSON(a, b) || sameJSON(c, b) {
		t.Error("a string matched a number")
	}
}
