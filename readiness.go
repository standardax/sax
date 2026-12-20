package sax

import (
	"slices"
	"strings"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready"
)

// readinessFacts sets v's ReadyUpToAuth for a keyless use attempt that needs the key: the parts
// ready.Assess decides from the record. A local case's work and a key-optional case's never needs
// the key; a run given no credential has no key to refuse; a case with Ready off opts out. The
// credentials' declared refusals and the case's Ready declaration go to Assess. verdict.Settle limits it by the state.
func readinessFacts(r *Record, c Case, s *Suite, v *verdict.Run) {
	rr := r.r
	if !v.Keyless || c.Local || c.KeyOptional || c.ReadyOff {
		return
	}
	given := givenCredentials(rr, c)
	if len(given) == 0 {
		return
	}
	var scopes []ready.Scope
	for _, cr := range given {
		sc := ready.Scope{Placeholders: placeholdersOf(rr.Placeholders, cr.Name), Refusals: cr.Refusals}
		for _, p := range cr.Scope {
			if p.host != "" {
				sc.Hosts = append(sc.Hosts, p.host)
			}
		}
		if cc, ok := cr.Flow.(ClientCredentials); ok && cc.TokenURL.host != "" {
			sc.TokenURL = "https://" + cc.TokenURL.host + cc.TokenURL.path
		}
		for _, ps := range cr.Placement {
			sc.Placement = append(sc.Placement, ps...)
		}
		slices.Sort(sc.Placement)
		sc.Placement = slices.Compact(sc.Placement)
		scopes = append(scopes, sc)
	}
	var p ready.Product
	if s != nil {
		p = ready.Product{Domains: s.product.Domains, Home: s.product.URL}
		if s.product.Docs != "" {
			p.Docs = []string{s.product.Docs}
		}
	}
	v.ReadyUpToAuth = ready.Assess(ready.Input{Record: rr, Scopes: scopes, Product: p, Expect: c.Ready})
}

// placeholdersOf are the placeholders the record holds for credential name's parts ("name/part").
func placeholdersOf(all map[string]string, name string) []string {
	var out []string
	for k, v := range all {
		if k == name || strings.HasPrefix(k, name+"/") {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}
