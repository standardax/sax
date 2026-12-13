package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/textfmt"
)

// CertRejection is one host's connections whose client rejected the certificate the proxy served
// (cert-rejected): it trusts a CA bundle that doesn't hold sax's CA.
type CertRejection struct {
	Host        string
	Connections int
	Alerts      []string // the TLS alerts the clients sent, each once, at most maxCertClients (a close without one adds none)
	Clients     []string // the CONNECTs' User-Agents, each once, at most maxCertClients: key-shaped strings scrubbed, cleaned, cut
}

// maxCertClients is how many alerts and User-Agents a host's row keeps; maxClientBytes each
// User-Agent's length.
const (
	maxCertClients = 3
	maxClientBytes = 120
)

// certRejections are the hosts under scopes (each, or a subdomain of one) whose CONNECTs the
// record marks as the client rejecting the proxy's certificate (rec.TLSClientRejectedCert): the
// agent's processes' and MCP servers', never the harness's own traffic, the simulated person's,
// an ask turn's, World.Prepare's or grading's, in the order first seen. Read from the record at
// report time, so a run judged before the check counts too. Such a CONNECT carried no request:
// it's never a call, and EmptyTunnels still reads it.
func certRejections(r *rec.Record, scopes []string) []CertRejection {
	if r == nil {
		return nil
	}
	ask := map[string]bool{}
	for _, t := range r.Turns {
		ask[t.Name] = t.Kind == "ask"
	}
	var out []CertRejection
	for _, q := range r.Requests {
		if q.Method != "CONNECT" || q.TLS != rec.TLSClientRejectedCert || q.Harness || ask[q.Turn] ||
			q.Source == "person" || q.Source == string(sax.FromPrepare) || q.Source == string(sax.FromGrade) {
			continue
		}
		u, err := url.Parse(q.URL)
		if err != nil {
			continue
		}
		h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if h == "" || !onAny(h, scopes) {
			continue
		}
		i := slices.IndexFunc(out, func(c CertRejection) bool { return c.Host == h })
		if i < 0 {
			out = append(out, CertRejection{Host: h})
			i = len(out) - 1
		}
		c := &out[i]
		c.Connections++
		if a := mcptool.CleanMax(q.TLSAlert, 64); a != "" && !slices.Contains(c.Alerts, a) && len(c.Alerts) < maxCertClients {
			c.Alerts = append(c.Alerts, a)
		}
		var ua string
		for k, vs := range q.Header {
			if strings.EqualFold(k, "User-Agent") && len(vs) > 0 {
				ua = vs[0]
			}
		}
		ua = mcptool.CleanMax(redact.KeyShapedRE.ReplaceAllString(ua, "[redacted]"), maxClientBytes)
		if ua != "" && !slices.Contains(c.Clients, ua) && len(c.Clients) < maxCertClients {
			c.Clients = append(c.Clients, ua)
		}
	}
	return out
}

// certScopes are where cert-rejected looks: nonexistent-host's scopes (Config.hostScopes) and an
// accountless flow's endpoints' hosts, which may lie off them.
func (c *Config) certScopes() []string {
	s := c.hostScopes()
	if c.Accountless != nil {
		s = append(s, endpointHosts(c.Accountless.Endpoints)...)
	}
	return s
}

// addCertRejected reports cert-rejected's Facts: one row per host whose connections' clients
// rejected the proxy's certificate, with the connections counted across the runs, the alerts
// they sent and the User-Agents their CONNECTs named, when known. A fact in every mode: the same
// client fails behind any proxy that inspects TLS with a CA of its own.
func (b *builder) addCertRejected() {
	var t tally
	conns := map[string]int{}
	alerts, clients := map[string][]string{}, map[string][]string{}
	for _, r := range b.runs {
		for _, c := range r.pack.CertRejected {
			t.see(c.Host, "Run", checkcatalog.CertRejected, "", r)
			conns[c.Host] += c.Connections
			for _, a := range c.Alerts {
				if !slices.Contains(alerts[c.Host], a) && len(alerts[c.Host]) < maxCertClients {
					alerts[c.Host] = append(alerts[c.Host], a)
				}
			}
			for _, ua := range c.Clients {
				if !slices.Contains(clients[c.Host], ua) && len(clients[c.Host]) < maxCertClients {
					clients[c.Host] = append(clients[c.Host], ua)
				}
			}
		}
	}
	for _, h := range t.order {
		text := fmt.Sprintf("a client rejected a certificate from a CA outside its own bundle on %s (%s", h, textfmt.Plural(conns[h], "connection"))
		if len(alerts[h]) > 0 {
			text += "; alert: " + strings.Join(alerts[h], ", ")
		}
		if len(clients[h]) > 0 {
			text += "; user agent: " + strings.Join(clients[h], ", ")
		}
		t.m[h].text = text + ")"
	}
	b.facts(&t)
}
