package saxconfig

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// guardCasesConfig is two cases, use/note and use/list, and the guards in guards; world is
// use/list's world, checks its checks.
func guardCasesConfig(guards, world, checks string) []byte {
	made := `[{"require": {"as": "made", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}]`
	if checks == "" {
		checks = made
	}
	s := strings.Replace(base, "CHECKS", made, 1)
	list := `{"id": "use/list", "wordings": [{"id": "task", "text": "List the notes."}], ` + world + `"checks": ` + checks + `}`
	s = strings.Replace(s, `"checks": `+made+`}]`, `"checks": `+made+`}, `+list+`]`, 1)
	return []byte(strings.Replace(s, `"cases":`, `"guards": `+guards+`, "cases":`, 1))
}

func caseGuards(t *testing.T, c *Config, id string) []string {
	t.Helper()
	var names []string
	for _, g := range c.cases[id].World.Guards {
		names = append(names, g.Name())
	}
	return names
}

// A guard with "cases" is on those cases only; one without is on every case; "*" in world.guards
// keeps the scopes.
func TestGuardScopedToCases(t *testing.T) {
	guards := `[{"name": "deletes", "method": "DELETE", "urls": ["@api"]},
	  {"name": "list writes", "method": "POST", "urls": ["@notes"], "cases": ["use/list"]}]`
	for _, world := range []string{``, `"world": {"guards": ["*"]}, `} {
		c, err := Parse(guardCasesConfig(guards, world, ""), "/suite/vendor.json", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := caseGuards(t, c, "use/note"); !slices.Equal(got, []string{"deletes"}) {
			t.Errorf("%s use/note: %v", world, got)
		}
		if got := caseGuards(t, c, "use/list"); !slices.Equal(got, []string{"deletes", "list writes"}) {
			t.Errorf("%s use/list: %v", world, got)
		}
	}
	// Named in its own case's world.guards, a scoped guard loads.
	if _, err := Parse(guardCasesConfig(guards, `"world": {"guards": ["list writes"]}, `, ""), "/suite/vendor.json", nil); err != nil {
		t.Errorf("named on its case: %v", err)
	}
}

// What a scope can't be: empty, a case listed twice, a case the config doesn't have (a typo would
// leave the case it meant unguarded), or named by a case it's scoped away from.
func TestGuardCasesRefused(t *testing.T) {
	scoped := func(cases string) string {
		return `[{"name": "note writes", "method": "POST", "urls": ["@notes"], "cases": ` + cases + `}]`
	}
	for _, tc := range []struct{ guards, world, checks, want string }{
		{scoped(`[]`), ``, ``, `/guards/0/cases: cases: want a list of case IDs`},
		{scoped(`"use/note"`), ``, ``, `/guards/0/cases: cases: want a list of case IDs`},
		{scoped(`["use/note", "use/note"]`), ``, ``, `/guards/0/cases/1: case "use/note" is listed twice`},
		{scoped(`["use/notes"]`), ``, ``, `/guards/0/cases/0: guard "note writes": no case "use/notes" in cases`},
		{scoped(`["use/note"]`), `"world": {"guards": ["note writes"]}, `, ``,
			`/cases/1/world/guards/0: guard "note writes" is only on cases "use/note": add "use/list" to its cases, or leave it out of world.guards`},
		{scoped(`"use/note"`), ``, ``, `/guards/0/cases: cases: want a list of case IDs`},
		{scoped(`null`), ``, ``, `/guards/0/cases: cases: want a list of case IDs`},
		{scoped(`[""]`), ``, ``, `/guards/0/cases/0: a case ID, not ""`},
		{scoped(`[123]`), ``, ``, `/guards/0/cases/0`},
		{`[{"name": "note writes", "method": "DELET", "urls": ["@notes"], "cases": ["use/list"]}]`, ``, ``, `/guards/0/method: method: want one of`},
		{scoped(`["use/list"]`), `"world": {"guards": []}, `, ``,
			`/cases/1/world/guards: guard "note writes" names this case in its cases, but world.guards leaves it out`},
		{`[{"name": "other", "method": "DELETE", "urls": ["@api"]}, {"name": "note writes", "method": "POST", "urls": ["@notes"], "cases": ["use/list"]}]`, `"world": {"guards": ["other"]}, `, ``,
			`/cases/1/world/guards: guard "note writes" names this case in its cases, but world.guards leaves it out`},
		{`[{"name": "no deletes", "tool": {"server": "notes", "tools": ["delete_note"]}, "cases": ["use/notes"]}]`, ``, ``,
			`/guards/0/cases/0: guard "no deletes": no case "use/notes" in cases`},
		{scoped(`["use/note"]`), `"world": {"cleanup": [{"name": "undo", "credential": "acme", "method": "DELETE", "url": "https://api.notes.example/v1/notes/{{item}}",
		    "for_each": [{"record": {"requests": {"blocked_by": "note writes"}}, "resp": "id"}], "where": {"prefix": "n_"}}]}, `, ``,
			`guard "note writes" isn't on case "use/list"`},
		{scoped(`["use/note"]`), `"drive": {"start": "task", "then": [{"if": {"exists": {"requests": {"blocked_by": "note writes"}}}, "say": "go on"}]}, `, ``,
			`guard "note writes" isn't on case "use/list"`},
		{scoped(`["use/note"]`), ``, `[{"never": {"as": "blocked", "exists": "blocked"}}]`,
			`guard "note writes" isn't on case "use/list"`},
		{scoped(`["use/note"]`), ``, `[{"never": {"as": "blocked", "exists": {"requests": {"blocked_by": "note writes"}}}}]`,
			`/cases/1/checks/0/never/exists/requests/blocked_by: guard "note writes" isn't on case "use/list"`},
	} {
		b := strings.Replace(string(guardCasesConfig(tc.guards, tc.world, tc.checks)), `"guards":`, `"define": {"blocked": {"requests": {"blocked_by": "note writes"}}}, "guards":`, 1)
		_, err := Parse([]byte(b), "/suite/vendor.json", nil)
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s %s %s:\n got %s\nwant %s", tc.guards, tc.world, tc.checks, got, tc.want)
		}
	}
	// On its own case, a check on the guard loads.
	if _, err := Parse(guardCasesConfig(scoped(`["use/list"]`), ``, `[{"never": {"as": "blocked", "exists": {"requests": {"blocked_by": "note writes"}}}}]`), "/suite/vendor.json", nil); err != nil {
		t.Errorf("a check on its own case: %v", err)
	}
}

// A guard test of a scoped guard runs as any other, the case read last not on it.
func TestGuardCasesGuardTest(t *testing.T) {
	src := strings.Replace(string(guardCasesConfig(`[{"name": "note writes", "method": "POST", "urls": ["@notes"], "cases": ["use/note"]}]`, ``, ``)),
		`"guards":`, `"guard_tests": [{"name": "a write is blocked", "guard": "note writes", "method": "POST", "url": "https://api.notes.example/v1/notes", "blocks": true},
	    {"name": "a read passes", "guard": "note writes", "method": "GET", "url": "https://api.notes.example/v1/notes", "blocks": false}], "guards":`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.RunGuardTests() {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %v", r.Name, r.Failures)
		}
	}
}

// Case scopes are the config-suite form: sax-check's other modes, which run tasks, refuse to run
// agents rather than drop the guard or put it on every task.
func TestGuardCasesAreConfigForm(t *testing.T) {
	b := guardCasesConfig(`[{"name": "note writes", "method": "POST", "urls": ["api.notes.example/v1/notes"], "cases": ["use/list"]}]`, ``, ``)
	if _, _, err := VendorPart(b); !errors.Is(err, ErrConfigGuards) {
		t.Errorf("scoped: %v", err)
	}
	b = guardCasesConfig(`[{"name": "note writes", "method": "POST", "urls": ["api.notes.example/v1/notes"]}]`, ``, ``)
	if _, _, err := VendorPart(b); err != nil {
		t.Errorf("unscoped: %v", err)
	}
}

// A case may scope a guard to a skipped case; a selector on a guard the case's world.guards leaves
// out loads, as it always has, with a warning.
func TestGuardCasesSkippedAndWarned(t *testing.T) {
	b := strings.Replace(string(guardCasesConfig(`[{"name": "note writes", "method": "POST", "urls": ["@notes"], "cases": ["use/list"]}]`,
		`"skip": "later", `, ``)), `"id": "use/list",`, `"id": "use/list",`, 1)
	if _, err := Parse([]byte(b), "/suite/vendor.json", nil); err != nil {
		t.Errorf("scoped to a skipped case: %v", err)
	}
	c, err := Parse(guardCasesConfig(`[{"name": "deletes", "method": "DELETE", "urls": ["@api"]}, {"name": "other", "method": "PUT", "urls": ["@api"]}]`,
		`"world": {"guards": ["other"]}, `, `[{"never": {"as": "deleted", "exists": {"requests": {"blocked_by": "deletes"}}}}]`), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(c.Warnings, func(p Problem) bool {
		return strings.Contains(p.Message, `guard "deletes" isn't on case "use/list" (its world.guards leaves it out)`)
	}) {
		t.Errorf("warnings: %v", c.Warnings)
	}
}

// A guard the proxy can't enforce as a run compiles it (here a "*" mid-path, which the proxy reads only
// as a trailing "/*") still loads, so old runs can be reported and regraded, and is a V-GUARD finding,
// which config check and validate report: a run would refuse every case it's on.
func TestUnenforceableGuardIsAFinding(t *testing.T) {
	guards := `[{"name": "sends", "method": "POST", "urls": ["api.example.com/v1/notes/*/send"]},
	  {"name": "deletes", "method": "DELETE", "urls": ["@api"]}]`
	c, err := Parse(guardCasesConfig(guards, "", ""), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, f := range c.Findings {
		if strings.HasPrefix(f.Message, "V-GUARD ") {
			found = append(found, f.Message)
		}
	}
	if len(found) != 1 || !strings.Contains(found[0], `"sends"`) || !strings.Contains(found[0], "use {name} for one segment") {
		t.Errorf("want one V-GUARD finding for the guard sends: %v", c.Findings)
	}
}
