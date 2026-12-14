package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
)

// withCaseVerdicts is base with the case's verdicts set to v and, when suite isn't empty, the
// suite's verdicts.
func withCaseVerdicts(t *testing.T, v, suite string) (*Config, error) {
	t.Helper()
	cfg := strings.Replace(base, `"checks": CHECKS}]`, `"verdicts": `+v+`, "checks": [{"require": {"judge": "The reply names the note's ID."}}]}]`, 1)
	if suite != "" {
		cfg = strings.Replace(cfg, `"cases": [`, `"verdicts": `+suite+`, "cases": [`, 1)
	}
	return Parse([]byte(cfg), "/suite/vendor.json", nil)
}

// A case's verdicts set its JudgedRole, over the suite's verdicts for its judged checks.
func TestCaseVerdicts(t *testing.T) {
	for _, tc := range []struct {
		v, suite string
		want     sax.Role
	}{
		{`{"judged": "decide"}`, `{"code": "decide", "judged": "advise"}`, sax.Decide},
		{`{"judged": "advise"}`, `{"code": "decide", "judged": "decide"}`, sax.Advise},
		{`{"judged": "decide"}`, "", sax.Decide},
	} {
		c, err := withCaseVerdicts(t, tc.v, tc.suite)
		if err != nil {
			t.Fatalf("%s: %v", tc.v, err)
		}
		cs, ok := c.Case("use/note")
		if !ok || cs.JudgedRole != tc.want {
			t.Errorf("%s over %s: JudgedRole %d, want %d", tc.v, tc.suite, cs.JudgedRole, tc.want)
		}
	}
}

func TestCaseVerdictsRefused(t *testing.T) {
	for _, tc := range []struct{ v, want string }{
		{`{}`, `/cases/0/verdicts: a case's verdicts needs "judged": "decide" or "advise"`},
		{`{"judged": "maybe"}`, `/cases/0/verdicts/judged: want "decide" or "advise", not "maybe"`},
		{`{"code": "advise", "judged": "decide"}`, `/cases/0/verdicts/code: a case's verdicts take only "judged"`},
		{`{"judge": "decide"}`, `/cases/0/verdicts/judge: unknown key "judge" in case verdicts; did you mean "judged"?`},
		{`"decide"`, `/cases/0/verdicts: want an object (case verdicts), not`},
	} {
		_, err := withCaseVerdicts(t, tc.v, "")
		got := problems(err)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s:\n got  %s\n want %s", tc.v, got, tc.want)
		}
		if tc.v == `{}` || tc.v == `{"judged": "maybe"}` {
			if n := strings.Count(got, "/cases/0/verdicts"); n != 1 {
				t.Errorf("%s: %d problems, want one: %s", tc.v, n, got)
			}
		}
	}
}
