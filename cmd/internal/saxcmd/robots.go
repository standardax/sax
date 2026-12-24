package saxcmd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// robotsChecks are the probe's checks agents' own refusals can stand in for when robots.txt kept
// the probe off the API: their answers' status and content type.
var robotsChecks = []string{checkcatalog.AuthErrorClarity, checkcatalog.ErrorFormat}

// addRobotsEvidence adds, for each of robotsChecks robots.txt kept the probe from, a Fact row per
// answer the API's refusals gave agents (checks.AuthAnswers, in runs that carry a key or its placeholder: keyed and keyless): endpoint,
// status, a GraphQL auth code, content type, and the runs that got it.
//
// A 403 that isn't about the credential (countsForAuthClarity) is error_format's evidence alone.
func (b *builder) addRobotsEvidence() {
	for _, id := range robotsChecks {
		if slices.Contains(b.robotsIDs, id) {
			b.addRobotsEvidenceFor(id)
		}
	}
}

func (b *builder) addRobotsEvidenceFor(id string) {
	var t tally
	n := 0
	for _, r := range b.runs {
		if r.pack.Mode == modeAccountless {
			continue
		}
		n++
		for _, a := range r.pack.AuthAnswers {
			if id == checkcatalog.AuthErrorClarity && !countsForAuthClarity(a) {
				continue
			}
			ct, _, _ := strings.Cut(a.ContentType, ";")
			ct = orNone(strings.TrimSpace(ct))
			k := fmt.Sprintf("%s|%d|%s|%s", a.Endpoint, a.Status, a.GraphQLCode, ct)
			gql := "" // a GraphQL auth failure's code, named when its status doesn't say it
			if a.GraphQLCode != "" && a.Status != 401 && a.Status != 403 {
				gql = graphQLAuthText(a.GraphQLCode)
			}
			t.see(k, checkcatalog.StageConnect, checkcatalog.AuthErrorClarity, fmt.Sprintf("agents got %s %d%s (%s)", a.Endpoint, a.Status, gql, ct), r)
		}
	}
	for _, k := range t.order {
		o := t.m[k]
		b.add(Finding{Stage: o.stage, Check: id, Status: stFact, Text: fmt.Sprintf("%s in %d/%d runs (robots.txt kept the probe off)", o.text, len(o.dirs), n),
			Counts: b.counts(o.byH), Evidence: firstN(o.dirs, 3), Source: checkcatalog.SourceAgents})
	}
}

// refusalOf is an answer agents got, as the probe judges its own.
func refusalOf(a checks.AuthAnswer) probe.Refusal {
	return probe.Refusal{Status: a.Status, ContentType: a.ContentType, WWWAuthenticate: a.WWWAuthenticate,
		PaymentRequired: a.PaymentRequired, Body: []byte(a.Body)}
}

// countsForAuthClarity reports whether auth-error-clarity judges a: a GraphQL auth failure, whose
// code says it's one, or an answer about the credential (probe.AboutCredential).
func countsForAuthClarity(a checks.AuthAnswer) bool {
	return a.GraphQLCode != "" || probe.AboutCredential(refusalOf(a))
}

// robotsResults reports, in robotsChecks' results, what agents got where robots.txt kept the probe
// off the API: error_format becomes info (a probe-only hard check never passes or fails on
// agents' answers), and auth-error-clarity passing on agents' answers names them. Then it warns
// of the checks the probe left Not tested, and of those agents' answers stand in for.
func (b *builder) robotsResults(cs []CheckResult) {
	if len(b.robotsIDs) == 0 {
		return
	}
	var still, covered []string
	for i := range cs {
		c := &cs[i]
		if !slices.Contains(b.robotsIDs, c.Check) {
			continue
		}
		var texts []string
		for _, f := range b.rowsOf(c.Check) {
			if f.Status == stFact && f.Source == checkcatalog.SourceAgents {
				texts = append(texts, f.Text)
			}
		}
		switch {
		case len(texts) > 0 && c.Check == checkcatalog.ErrorFormat && c.Result == resNotTested:
			c.Result, c.Reason, c.Detail = resInfo, "", strings.Join(texts, "; ")
		case len(texts) > 0 && c.Check == checkcatalog.AuthErrorClarity && (c.Result == resPass || c.Result == resFail || c.Result == resInconclusive):
			// Agents' own refusals decided it.
			if c.Result == resPass && c.Detail == "" {
				c.Detail = strings.Join(texts, "; ")
			}
		default:
			still = append(still, c.Check)
			continue
		}
		covered = append(covered, c.Check)
	}
	// A report written again (-report) carries the earlier report's wording of this warning.
	b.rep.Warnings = slices.DeleteFunc(b.rep.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "robots.txt on ") && strings.Contains(w, "keeps the probe")
	})
	msg := fmt.Sprintf("robots.txt on %s keeps the probe (%s) off the API's paths", strings.Join(b.robotsOn, ", "), probe.RobotsToken)
	if len(still) > 0 {
		msg += ", so the probe left these checks Not tested: " + strings.Join(still, ", ")
	}
	if len(covered) > 0 {
		sep := "; "
		if len(still) == 0 {
			sep = ": "
		}
		msg += sep + "agents' own answers stand in for " + strings.Join(covered, ", ")
	}
	b.warnOnce(msg, false)
}

// rowsOf are the report's rows for a check.
func (b *builder) rowsOf(id string) []Finding {
	var out []Finding
	for _, s := range b.rep.Stages {
		for _, f := range s.Findings {
			if f.Check == id {
				out = append(out, f)
			}
		}
	}
	return out
}
