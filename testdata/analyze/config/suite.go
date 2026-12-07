// Package config is a fixture: a suite built from config, as an adapter for another eval format
// builds one. The checks are read once, when the suite is built; each becomes a case whose Drive
// and Check are closures over its check. Templates are expanded at build time. It is never
// compiled.
package config

import (
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/standardax/sax"
)

type rubric struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type check struct {
	ID       string   `json:"id"`
	Owner    string   `json:"owner"`
	Suite    string   `json:"suite"`
	Status   string   `json:"status"`
	Folder   string   `json:"folder"`
	Prompt   string   `json:"prompt"`
	Followup string   `json:"followup"`
	Rubrics  []rubric `json:"rubrics"`
	Builds   bool     `json:"builds"`
}

// load reads the checks: at build time, never from Drive or Check.
func load() []check {
	b, err := os.ReadFile("checks.json")
	if err != nil {
		panic(err)
	}
	var cs []check
	if err := json.Unmarshal(b, &cs); err != nil {
		panic(err)
	}
	return cs
}

func expand(s string, chk check) string { return strings.ReplaceAll(s, "{folder}", chk.Folder) }

// progress is not a case: assigning its Drive isn't a case's Drive.
type progress struct{ Drive func() }

var ticker = progress{}

func init() {
	ticker.Drive = func() { _ = time.Now() }
}

func cases() []sax.Case {
	var out []sax.Case
	for _, chk := range load() {
		var rubrics []rubric
		for _, rb := range chk.Rubrics {
			rubrics = append(rubrics, rubric{Name: rb.Name, Text: expand(rb.Text, chk)})
		}
		c := sax.Case{
			ID:       "docs/" + chk.ID,
			Labels:   map[string]string{"owner": chk.Owner, "suite": chk.Suite},
			Wordings: []sax.Wording{{ID: "baseline", Text: expand(chk.Prompt, chk)}},
			Limits:   sax.Limits{Turns: 2, Timeout: 20 * time.Minute},
			Drive:    func(d *sax.Driver) { d.Start() },
			Check: func(t *sax.T, r *sax.Record) {
				for _, rb := range rubrics {
					t.Run(rb.Name, func(t *sax.T) { t.Require(sax.Judge(rb.Text)) })
				}
				if chk.Builds {
					t.Run("builds", func(t *sax.T) { t.Require(r.Graded("build").Passed()) })
				}
			},
		}
		if chk.Builds {
			c.Grade = func(g *sax.Grader) { g.Run("build", []string{"npm", "run", "build"}) }
		}
		if chk.Followup != "" {
			c.Drive = func(d *sax.Driver) {
				s := d.Start()
				s.Say(chk.Followup)
			}
		}
		if chk.Status != "active" {
			c.Skip = "status " + chk.Status
		}
		out = append(out, c)
	}
	return out
}

func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Fixture"}, sax.Cases(cases()...), sax.Verdicts(sax.Decide, sax.Advise))
}
