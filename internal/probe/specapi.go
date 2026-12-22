package probe

import (
	"net"
	"net/url"
	"strings"
)

// APIFromServers is the API base a spec's servers name on the vendor's own hosts, for a probe
// whose caller gave none (Target.FindInputs): the first server that is an absolute https URL (or
// relative, resolved against base, the spec's URL), with no {variables} and no userinfo, whose
// host own accepts. Plain http and a port other than 443 only when loopback (a dev server on
// this machine, or a test's), and then only on port when one is set. Its query and fragment are
// dropped. "" when none qualifies: a spec never sends the probe to another company's host.
func APIFromServers(servers []string, base string, loopback bool, port string, own func(host string) bool) string {
	b, _ := url.Parse(base)
	for _, sv := range servers {
		sv = strings.TrimSpace(sv)
		if sv == "" || strings.ContainsAny(sv, "{}") {
			continue
		}
		u, err := url.Parse(sv)
		if err != nil {
			continue
		}
		if !u.IsAbs() && b != nil && b.IsAbs() && b.Host != "" {
			u = b.ResolveReference(u)
		}
		if u.Host == "" || u.User != nil || u.Hostname() == "" {
			continue
		}
		switch {
		case u.Scheme == "https":
		case u.Scheme == "http" && loopback:
		default:
			continue
		}
		p := u.Port()
		if p == "" {
			p = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		if !loopback && p != "443" || loopback && port != "" && p != port {
			continue
		}
		if !own(u.Host) {
			continue
		}
		u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
		return u.String()
	}
	return ""
}

// specAPI is the API base s's servers name on the vendor's hosts (APIFromServers).
func (r *run) specAPI(s *Spec) string {
	loopback := r.c.o.LoopbackOnly || r.c.o.AllowLoopback
	port := ""
	if r.c.o.LoopbackOnly {
		port = r.c.o.LoopbackPort
	}
	return APIFromServers(s.Servers, s.URL, loopback, port, r.domainHost)
}

// domainHost reports whether host is on one of the vendor's Domains (or a subdomain), or is the
// main site's own host: never a docs host merely given (a docs page on a shared host isn't the
// vendor's API).
func (r *run) domainHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if r.main != nil && strings.EqualFold(host, r.main.Hostname()) {
		return true
	}
	for _, d := range r.t.Domains {
		if d = strings.TrimSpace(d); d != "" && onDomain(host, d) {
			return true
		}
	}
	return false
}

// What a check with no input says under FindInputs: nothing was given, and sax looked.
const (
	noDocsFound = "no docs root given or found"
	noAPIFound  = "no API given, and no spec named one on the product's hosts"
)

// noInput is why a check had nothing to read: under FindInputs, that none was given or found
// (found); else the config's words (configured).
func (r *run) noInput(found, configured string) string {
	if r.t.FindInputs {
		return found
	}
	return configured
}
