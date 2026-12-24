package saxcmd

import (
	"slices"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/probe"
)

// keyAnswers are the answers auth-error-clarity judges: each endpoint's first about the key.
func (p Pack) keyAnswers() []checks.AuthAnswer {
	var out []checks.AuthAnswer
	for _, a := range p.AuthAnswers {
		if countsForAuthClarity(a) {
			out = append(out, a)
		}
	}
	return append(out, p.LaterAuthAnswers...)
}

// laterAuthAnswers are those of key (each endpoint's first answer about the key) that aren't the
// endpoint's answer in all already.
func laterAuthAnswers(all, key []checks.AuthAnswer) []checks.AuthAnswer {
	return slices.DeleteFunc(key, func(k checks.AuthAnswer) bool {
		return slices.ContainsFunc(all, func(a checks.AuthAnswer) bool { return a.Endpoint == k.Endpoint && countsForAuthClarity(a) })
	})
}

// countsForAuthClarity reports whether auth-error-clarity judges a: a GraphQL auth failure, whose
// code says it's one, or an answer about the credential (probe.AboutCredential).
func countsForAuthClarity(a checks.AuthAnswer) bool {
	return a.GraphQLCode != "" || probe.AboutCredential(refusalOf(a))
}

// refusalOf is an answer agents got, as the probe judges its own.
func refusalOf(a checks.AuthAnswer) probe.Refusal {
	return probe.Refusal{Status: a.Status, ContentType: a.ContentType, WWWAuthenticate: a.WWWAuthenticate,
		PaymentRequired: a.PaymentRequired, Body: []byte(a.Body)}
}
