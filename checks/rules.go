package checks

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax"
)

// Rule is a vendor's statement about requests to its API: something deprecated (Deprecated
// reports a first request that uses it) or recommended (Missing reports one that lacks it).
type Rule struct {
	// Endpoint is the method and path the rule is about: "POST /v1/scrape", "* /v1/*" (any
	// method; /* matches the rest of the path), "GET /v1/runs/{id}" ({...} matches one segment).
	// "" is every endpoint.
	Endpoint string
	// Host limits the rule to a host and its subdomains ("neon.new"); "" is the hosts the caller
	// gives (Deprecated's and Missing's hosts), never another rule's Host.
	Host string
	// Field (a body path: "settings.model"), Header or Query name what the rule is about; at most
	// one. With none, the rule is about the endpoint (or host) itself.
	Field, Header, Query string
	// Value is, for a deprecated rule, the value that is deprecated ("" any value present); for a
	// recommended one, the value it should have ("" any value present).
	Value string
	// Why is the vendor's reason, shown with each hit.
	Why string
}

// ruleMethodRE is a rule endpoint's method: "*" or letters.
var ruleMethodRE = regexp.MustCompile(`^(?:\*|[A-Za-z]+)$`)

// Validate reports what's wrong with the rule, nil when nothing: Endpoint is "", "/path" or
// "METHOD /path" (METHOD letters, or "*" for any), and at most one of Field, Header and Query is
// set. Deprecated and Missing panic on an invalid rule, naming it, as checks.Pattern panics on a
// bad expression: in a Check, the panic is a failed requirement that says so.
func (ru Rule) Validate() error {
	if n := btoi(ru.Field != "") + btoi(ru.Header != "") + btoi(ru.Query != ""); n > 1 {
		return fmt.Errorf("checks: rule %+v: at most one of Field, Header and Query", ru)
	}
	ep := strings.TrimSpace(ru.Endpoint)
	if ep == "" {
		return nil
	}
	method, p, ok := strings.Cut(ep, " ")
	if !ok {
		method, p = "*", method
	}
	if p = strings.TrimSpace(p); !ruleMethodRE.MatchString(method) || !strings.HasPrefix(p, "/") || strings.ContainsAny(p, " \t") {
		return fmt.Errorf("checks: rule %+v: Endpoint %q must be \"/path\" or \"METHOD /path\" (METHOD or *)", ru, ru.Endpoint)
	}
	return nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// mustValid panics on the first invalid rule.
func mustValid(rules []Rule) {
	for _, ru := range rules {
		if err := ru.Validate(); err != nil {
			panic(err.Error())
		}
	}
}

// RuleHit is one first request a rule applies to: one that used what a deprecated rule names,
// or lacked what a recommended rule asks for.
type RuleHit struct {
	Rule     Rule
	Endpoint string // the request's method and path, ID-like segments as {id}
	Host     string
	// Got is the value sent ("" for none): the deprecated value, or what stood in for the
	// recommended one (a repeated header's or parameter's values joined by ", ").
	Got    string
	Status int
	Turn   string
	At     time.Duration
}

// String is the hit in a few words: "POST /v1/scrape: settings.model \"r-0\"".
func (h RuleHit) String() string {
	what := h.Rule.Field + h.Rule.Header + h.Rule.Query
	switch {
	case what == "":
		return h.Endpoint + " on " + h.Host
	case h.Got == "":
		return fmt.Sprintf("%s: no %s", h.Endpoint, what)
	}
	return fmt.Sprintf("%s: %s %q", h.Endpoint, what, h.Got)
}

// FirstRequestsTo is the agent's first request to each endpoint (method, ID-like path and host)
// on hosts (each with its subdomains), earliest first: its own processes', the harness's and
// World.Prepare's left out. It isn't FirstRequests, which reads one credential: FirstRequestsTo
// keys an endpoint by the host without its port, takes hosts by suffix rather than the
// credential's scope, and folds only ID-like segments (not ones holding a placeholder), so the
// two can pick different requests as an endpoint's first.
// A request a guard or cap refused counts: it shows what the agent chose to send.
func FirstRequestsTo(r *sax.Record, hosts ...string) []sax.Request {
	qs := r.Requests().Where(func(q sax.Request) bool {
		return agentReq(q) && q.URL != nil && onHosts(q.URL.Hostname(), hosts)
	}).All()
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].At < qs[j].At })
	var out []sax.Request
	seen := map[string]bool{}
	for _, q := range qs {
		k := q.Method + " " + idPath(q.URL.EscapedPath()) + " " + strings.ToLower(q.URL.Hostname())
		if !seen[k] {
			seen[k] = true
			out = append(out, q)
		}
	}
	return out
}

// Deprecated is each first request on hosts (FirstRequestsTo) that uses what a rule names: the
// endpoint or host itself, or a field, header or query parameter (with the rule's value, when it
// gives one). It panics on an invalid rule (Rule.Validate).
func Deprecated(r *sax.Record, hosts []string, rules ...Rule) []RuleHit {
	mustValid(rules)
	var out []RuleHit
	for _, q := range FirstRequestsTo(r, append(append([]string(nil), hosts...), ruleHosts(rules)...)...) {
		for _, ru := range rules {
			if !ru.applies(q, hosts) {
				continue
			}
			vs, present := ru.values(q)
			if ru.Field+ru.Header+ru.Query == "" {
				out = append(out, hit(ru, q, ""))
				continue
			}
			// A repeated header or parameter uses the deprecated value when any of its values is it.
			if !present {
				continue
			}
			if ru.Value == "" {
				out = append(out, hit(ru, q, vs[0]))
			} else if slices.Contains(vs, ru.Value) {
				out = append(out, hit(ru, q, ru.Value))
			}
		}
	}
	return out
}

// Missing is each first request on hosts that a rule applies to (its endpoint and host) and that
// lacks the rule's field, header or query parameter, or sends another value than the rule's.
// A rule naming none of the three is skipped. It panics on an invalid rule (Rule.Validate).
func Missing(r *sax.Record, hosts []string, rules ...Rule) []RuleHit {
	mustValid(rules)
	var out []RuleHit
	for _, q := range FirstRequestsTo(r, append(append([]string(nil), hosts...), ruleHosts(rules)...)...) {
		for _, ru := range rules {
			if ru.Field+ru.Header+ru.Query == "" || !ru.applies(q, hosts) {
				continue
			}
			// A repeated header or parameter has the recommended value when any of its values is it.
			vs, present := ru.values(q)
			if present && (ru.Value == "" || slices.Contains(vs, ru.Value)) {
				continue
			}
			out = append(out, hit(ru, q, strings.Join(vs, ", ")))
		}
	}
	return out
}

func hit(ru Rule, q sax.Request, got string) RuleHit {
	return RuleHit{Rule: ru, Endpoint: q.Method + " " + idPath(q.URL.EscapedPath()), Host: q.URL.Hostname(), Got: got,
		Status: q.Status, Turn: q.Turn, At: q.At}
}

func ruleHosts(rules []Rule) []string {
	var out []string
	for _, ru := range rules {
		if ru.Host != "" {
			out = append(out, ru.Host)
		}
	}
	return out
}

// applies reports whether the rule's host and endpoint match q. A rule with no Host applies on
// the caller's hosts only, never on another rule's.
func (ru Rule) applies(q sax.Request, hosts []string) bool {
	if ru.Host != "" && !onHosts(q.URL.Hostname(), []string{ru.Host}) {
		return false
	}
	if ru.Host == "" && !onHosts(q.URL.Hostname(), hosts) {
		return false
	}
	if ru.Endpoint == "" {
		return true
	}
	method, path, ok := strings.Cut(strings.TrimSpace(ru.Endpoint), " ")
	if !ok {
		method, path = "*", method
	}
	if method != "*" && !strings.EqualFold(method, q.Method) {
		return false
	}
	return EndpointMatches(strings.TrimSpace(path), q.URL.EscapedPath())
}

// values is every value q sends for the rule's field, header or query parameter (a repeated
// header or parameter has several), and whether it sends one. A rule naming none of the three is
// sent, with no value.
func (ru Rule) values(q sax.Request) ([]string, bool) {
	switch {
	case ru.Field != "":
		v := q.Body.Get(ru.Field)
		return []string{v.String()}, v.OK()
	case ru.Header != "":
		var out []string
		for k, vs := range q.Header {
			if strings.EqualFold(k, ru.Header) {
				out = append(out, vs...)
			}
		}
		return out, len(out) > 0
	case ru.Query != "":
		vs := q.URL.Query()[ru.Query]
		return vs, len(vs) > 0
	}
	return []string{""}, true
}

// EndpointMatches reports whether a request path, as sent (escaped: url.URL.EscapedPath), matches
// a rule's path: segments equal, a {param} segment matching any one segment, and a trailing /*
// the rest (none included). Each segment is unescaped on its own, so an escaped "/" (%2F) stays
// inside its segment.
func EndpointMatches(pattern, path string) bool {
	path = strings.TrimSuffix(path, "/")
	rest := strings.HasSuffix(pattern, "/*")
	pattern = strings.TrimSuffix(strings.TrimSuffix(pattern, "/*"), "/")
	ps, gs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(gs) < len(ps) || !rest && len(gs) != len(ps) {
		return false
	}
	for i, g := range gs {
		if u, err := url.PathUnescape(g); err == nil {
			gs[i] = u
		}
	}
	for i, p := range ps {
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") && gs[i] != "" {
			continue
		}
		if p != gs[i] {
			return false
		}
	}
	return true
}
