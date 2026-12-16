package checkconfig

import (
	"fmt"
	"sort"
	"strings"

	"github.com/standardax/sax/checks"
)

// validate reports what's wrong with e, every problem at once; where names it ("tasks[0].expect").
func (e *Expect) validate(where string, bad badFunc) {
	if e.Status == nil && e.Endpoints == nil && e.Repeats == nil {
		bad(where, "%s: needs status, endpoints or repeats", where)
	}
	if e.Repeats != nil && len(e.Repeats) == 0 {
		bad(where+".repeats", "%s.repeats: at least one endpoint, or leave it out", where)
	}
	for i, k := range e.Repeats {
		field := fmt.Sprintf("%s.repeats[%d]", where, i)
		m, p, ok := strings.Cut(k, " ")
		if k != strings.TrimSpace(k) || !ok || (m != "*" && m != "POST" && m != "PUT" && m != "PATCH") || !strings.HasPrefix(p, "/") ||
			(checks.Rule{Endpoint: k}).Validate() != nil {
			bad(field, "%s: must be \"METHOD /path\", the method POST, PUT, PATCH or * (a write sent again), {id} for one segment, a trailing /* for the rest", field)
		}
	}
	if e.Status != nil && len(e.Status) == 0 {
		bad(where+".status", "%s.status: at least one status, or leave it out", where)
	}
	if e.Endpoints != nil && len(e.Endpoints) == 0 {
		bad(where+".endpoints", "%s.endpoints: at least one entry, or leave it out", where)
	}
	codes := func(field string, ss []int) {
		for _, s := range ss {
			if s < 100 || s > 599 {
				bad(field, "%s: %d isn't an HTTP status (100 to 599)", field, s)
			}
		}
	}
	codes(where+".status", e.Status)
	keys := make([]string, 0, len(e.Endpoints))
	for k := range e.Endpoints {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		field := fmt.Sprintf("%s.endpoints[%q]", where, k)
		m, p, ok := strings.Cut(k, " ")
		if k != strings.TrimSpace(k) || !ok || !methodRE.MatchString(m) || !strings.HasPrefix(p, "/") ||
			(checks.Rule{Endpoint: k}).Validate() != nil {
			bad(field, "%s: must be \"METHOD /path\" (METHOD or *; {id} for one segment, a trailing /* for the rest)", field)
		}
		if len(e.Endpoints[k]) == 0 {
			bad(field, "%s: at least one status", field)
		}
		codes(field, e.Endpoints[k])
	}
}
