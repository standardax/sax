package main

import (
	"fmt"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/textfmt"
)

// addCallFacts adds api-calls-succeed's rows (unresolved endpoints, recovered answers) and, with
// a configured spec, first-request-validity's spec drift.
func (b *builder) addCallFacts(spec *probe.Spec, specConfigured bool) {
	b.addUnresolved()
	b.addRecovered()
	if spec != nil && specConfigured {
		b.addSpecDrift(spec)
	}
}

// addRecovered reports, as api-calls-succeed's Facts, the answers the task doesn't expect that
// endpoints gave before their last call succeeded, and the endpoints called wrong before another
// succeeded (APICalls.Elsewhere, the first such endpoint named): one row per endpoint, host and failure, with
// the runs that showed it out of the runs measured, and the answers counted. A Fact never fails
// the check.
func (b *builder) addRecovered() {
	var t tally
	answers := map[string]int{}
	n := 0
	for _, r := range b.runs {
		if !applies(checkcatalog.APICallsSucceed, r) {
			continue
		}
		n++
		for _, c := range r.pack.API.Recovered {
			for _, e := range c.Errors {
				k := fmt.Sprintf("%s|%s|%d|%s", c.Endpoint(), strings.ToLower(c.Host), e.Status, e.GraphQLError)
				t.see(k, "Run", checkcatalog.APICallsSucceed, "", r)
				answers[k] += e.N
				o := t.m[k]
				how := "before succeeding"
				if c.Status/100 != 2 {
					how = fmt.Sprintf("before its last call ended %d as expected", c.Status)
				}
				o.text = fmt.Sprintf("%s on %s answered %d%s %s", c.Endpoint(), c.Host, e.Status, graphQLFailText(e.GraphQLError), how)
			}
		}
		for _, c := range r.pack.API.Elsewhere {
			k := fmt.Sprintf("%s|%s|%d|elsewhere", c.Endpoint(), strings.ToLower(c.Host), c.Status)
			t.see(k, "Run", checkcatalog.APICallsSucceed, "", r)
			answers[k] += c.Calls
			if o := t.m[k]; o.text == "" { // the first run's recovering endpoint
				o.text = fmt.Sprintf("%s on %s answered %d, then a call to another endpoint succeeded (%s)", c.Endpoint(), c.Host, c.Status, c.By)
			}
		}
	}
	for _, k := range t.order {
		o := t.m[k]
		o.text += fmt.Sprintf(" in %d/%d runs (%s)", len(o.dirs), n, textfmt.Plural(answers[k], "answer"))
	}
	b.facts(&t)
}

// addSpecDrift reports, as first-request-validity's Facts, the endpoints the API served in keyed
// runs that the configured OpenAPI spec doesn't list (spec drift), with the spec's path when one
// differs only by a leading segment. Accountless endpoints may be another surface than the
// spec's, so their runs are left out. A Fact never fails the check.
func (b *builder) addSpecDrift(spec *probe.Spec) {
	var t tally
	n := 0
	for _, r := range b.runs {
		if !applies(checkcatalog.APICallsSucceed, r) || r.pack.Mode != modeKeyed {
			continue
		}
		n++
		for _, c := range r.pack.API.Served {
			if spec.Has(c.Method, c.Path) {
				continue
			}
			k := c.Method + " " + c.Path + "|" + strings.ToLower(c.Host)
			t.see(k, "Run", checkcatalog.FirstRequestValidity, "", r)
			text := fmt.Sprintf("spec drift: %s %s on %s succeeded but isn't in the OpenAPI spec", c.Method, c.Path, c.Host)
			if near := spec.Near(c.Method, c.Path); near != "" {
				text += ", which lists " + c.Method + " " + near
			}
			t.m[k].text = text
		}
	}
	for _, k := range t.order {
		o := t.m[k]
		o.text += fmt.Sprintf(" (%d/%d runs)", len(o.dirs), n)
	}
	b.facts(&t)
}

// graphQLFailText qualifies a failed answer's status when it was a GraphQL failure.
func graphQLFailText(kind string) string {
	switch kind {
	case sax.GraphQLAuthError:
		return " with a GraphQL auth error"
	case sax.GraphQLError:
		return " with a GraphQL error"
	}
	return ""
}
