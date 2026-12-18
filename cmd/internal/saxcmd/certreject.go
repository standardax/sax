package saxcmd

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
	// Errors are the certificate-rejection markers (certErrorMarkers' names, never the output's own
	// text) the agent's commands printed, each once, at most maxCertClients: set when the row came
	// from the agent's output, not the proxy's marking (certFromOutput).
	Errors []string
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
	ask := askTurns(r)
	var out []CertRejection
	for _, q := range r.Requests {
		if q.Method != "CONNECT" || q.TLS != rec.TLSClientRejectedCert || !agentRequest(q, ask) {
			continue
		}
		h := scopedHost(q.URL, scopes)
		if h == "" {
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
	return append(out, certFromOutput(r, scopes, out, ask)...)
}

// askTurns are r's ask turns, by name: the person's questions, not the agent's work.
func askTurns(r *rec.Record) map[string]bool {
	ask := map[string]bool{}
	for _, t := range r.Turns {
		ask[t.Name] = t.Kind == "ask"
	}
	return ask
}

// agentRequest reports whether q is the agent's own: its processes' or MCP servers', never the
// harness's own traffic (its fetch tool's included), the simulated person's, an ask turn's,
// World.Prepare's or grading's.
func agentRequest(q rec.Request, ask map[string]bool) bool {
	return !q.Harness && !ask[q.Turn] && agentSource(q.Source)
}

// agentSource reports whether an event's source is the agent's own: not the harness's (its fetch
// tool's tunnels), the simulated person's, World.Prepare's or grading's.
func agentSource(s string) bool {
	return s != "harness" && s != "person" && s != string(sax.FromPrepare) && s != string(sax.FromGrade)
}

// scopedHost is raw's host, lowercased, when it's under scopes (each, or a subdomain of one); "" otherwise.
func scopedHost(raw string, scopes []string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "" || !onAny(h, scopes) {
		return ""
	}
	return h
}

// tlsScheme reports whether raw's scheme is https or wss, in any case.
func tlsScheme(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "wss"))
}

// certErrorMarker is a client's words for rejecting a server's certificate as signed by a CA it
// doesn't trust (Match, as written) and the name a row shows for it (Name): synonyms share one
// name, so Python's code and OpenSSL's words, or Node's code and its message, count once.
type certErrorMarker struct{ Match, Name string }

// certErrorMarkers are Python's and OpenSSL's (Ruby's, PHP's), Node's codes and messages, Go's,
// Java's, curl's and rustls', in the order they're tried.
var certErrorMarkers = []certErrorMarker{
	{"CERTIFICATE_VERIFY_FAILED", "CERTIFICATE_VERIFY_FAILED"},
	{"certificate verify failed", "CERTIFICATE_VERIFY_FAILED"},
	{"SELF_SIGNED_CERT_IN_CHAIN", "SELF_SIGNED_CERT_IN_CHAIN"},
	{"self-signed certificate in certificate chain", "SELF_SIGNED_CERT_IN_CHAIN"},
	{"self signed certificate in certificate chain", "SELF_SIGNED_CERT_IN_CHAIN"},
	{"UNABLE_TO_VERIFY_LEAF_SIGNATURE", "UNABLE_TO_VERIFY_LEAF_SIGNATURE"},
	{"unable to verify the first certificate", "UNABLE_TO_VERIFY_LEAF_SIGNATURE"},
	{"UNABLE_TO_GET_ISSUER_CERT_LOCALLY", "UNABLE_TO_GET_ISSUER_CERT_LOCALLY"},
	{"unable to get local issuer certificate", "UNABLE_TO_GET_ISSUER_CERT_LOCALLY"},
	{"DEPTH_ZERO_SELF_SIGNED_CERT", "DEPTH_ZERO_SELF_SIGNED_CERT"},
	{"x509: certificate signed by unknown authority", "x509: certificate signed by unknown authority"},
	{"PKIX path building failed", "PKIX path building failed"},
	{"SSL certificate problem:", "SSL certificate problem"},
	{"invalid peer certificate", "invalid peer certificate"},
}

// certFromOutput are cert-rejected's readings from the agent's output, for clients the proxy
// couldn't mark (one that closed without an alert, later than the proxy can tell). A command the
// agent ran itself that failed (a nonzero exit) and printed a certificate-rejection marker
// (certErrorMarkers) counts for a host under scopes where the run has an empty tunnel: an agent
// CONNECT that opened, and no request of the agent's to the host through any tunnel in the whole
// run. When such output names some of those hosts, only they count. Output alone never counts:
// a page or a file that mentions a marker (read by a command that succeeded), or a client that
// failed and then got through another way, leaves nothing. A host found (the proxy marked it)
// gains the markers; another becomes a row whose connections are its empty CONNECTs. A row holds
// the markers' names, never the output's text.
func certFromOutput(r *rec.Record, scopes []string, found []CertRejection, ask map[string]bool) []CertRejection {
	var outs []string
	for _, c := range r.Commands {
		if c.TopLevel && c.ExitCode != 0 && !ask[c.Turn] && agentSource(c.Source) && slices.ContainsFunc(certErrorMarkers, func(m certErrorMarker) bool { return strings.Contains(c.Output, m.Match) }) {
			outs = append(outs, c.Output)
		}
	}
	if len(outs) == 0 {
		return nil
	}
	opened, reached := map[string]int{}, map[string]bool{}
	var order []string
	for _, q := range r.Requests {
		if !agentRequest(q, ask) {
			continue
		}
		h := scopedHost(q.URL, scopes)
		switch {
		case h == "":
		case q.Method == "CONNECT":
			if q.Status == 200 && q.Refused == "" && q.Blocked == "" && q.Lookup == "" {
				if opened[h] == 0 {
					order = append(order, h)
				}
				opened[h]++
			}
		case tlsScheme(q.URL):
			reached[h] = true
		}
	}
	order = slices.DeleteFunc(order, func(h string) bool { return reached[h] })
	// Each empty host's markers: those of the outputs naming it, or, when no output names any of
	// them, every output's.
	named := map[string][]string{}
	for _, o := range outs {
		for _, h := range order {
			if strings.Contains(strings.ToLower(o), h) {
				named[h] = append(named[h], o)
			}
		}
	}
	var out []CertRejection
	for _, h := range order {
		src := named[h]
		if len(named) == 0 {
			src = outs
		}
		ms := certMarkers(src)
		if len(ms) == 0 {
			continue
		}
		if i := slices.IndexFunc(found, func(c CertRejection) bool { return c.Host == h }); i >= 0 {
			found[i].Errors = ms
			continue
		}
		out = append(out, CertRejection{Host: h, Connections: opened[h], Errors: ms})
	}
	return out
}

// certMarkers are the names of the markers outs hold, each output's first, each once, at most
// maxCertClients.
func certMarkers(outs []string) []string {
	var ms []string
	for _, o := range outs {
		i := slices.IndexFunc(certErrorMarkers, func(m certErrorMarker) bool { return strings.Contains(o, m.Match) })
		if i >= 0 && !slices.Contains(ms, certErrorMarkers[i].Name) && len(ms) < maxCertClients {
			ms = append(ms, certErrorMarkers[i].Name)
		}
	}
	return ms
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

// certWhose is whose a rejected certificate is: the test's (docs/run/failures.md's
// infrastructure class), never the product's or the agent's.
const certWhose = "the test's infrastructure, not the product's or the agent's"

// tunnelWhose is whose a connection that carried no request is: the test's infrastructure too
// (docs/run/failures.md), the client unnamed.
const tunnelWhose = "the test's infrastructure, not the product's or the agent's"

// certBlocked reports whether run r never reached the API because a client rejected sax's
// certificate there: a host its clients rejected the certificate on (cert-rejected) is one of
// the API's hosts it opened a connection to and sent nothing through (TunnelOnly), and it called
// nothing api-calls-succeed reads (tunnelOnly), or, when it didn't measure api-calls-succeed,
// sent the API no request. A rejection on another host (the docs') never excuses the API's.
func certBlocked(r taskRun) bool {
	if !slices.ContainsFunc(r.pack.CertRejected, func(c CertRejection) bool { return slices.Contains(r.pack.TunnelOnly, c.Host) }) {
		return false
	}
	if r.pack.API != nil {
		return tunnelOnly(r)
	}
	return len(r.pack.First) == 0
}

// apiCertHosts are the API's hosts run r's clients rejected sax's certificate on and sent nothing
// through.
func apiCertHosts(r taskRun) []string {
	var hs []string
	for _, c := range r.pack.CertRejected {
		if slices.Contains(r.pack.TunnelOnly, c.Host) {
			hs = append(hs, c.Host)
		}
	}
	return hs
}

// addCertRejected reports cert-rejected's Facts: one row per host whose connections' clients
// rejected the proxy's certificate, with the connections counted across the runs, the alerts
// they sent and the User-Agents their CONNECTs named, when known. A fact in every mode: the same
// client fails behind any proxy that inspects TLS with a CA of its own.
func (b *builder) addCertRejected() {
	var t tally
	conns := map[string]int{}
	alerts, clients, errs := map[string][]string{}, map[string][]string{}, map[string][]string{}
	for _, r := range b.runs {
		for _, c := range r.pack.CertRejected {
			t.see(c.Host, "Run", checkcatalog.CertRejected, "", r)
			conns[c.Host] += c.Connections
			for _, e := range c.Errors {
				if !slices.Contains(errs[c.Host], e) && len(errs[c.Host]) < maxCertClients {
					errs[c.Host] = append(errs[c.Host], e)
				}
			}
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
		text := fmt.Sprintf("%s: a client rejected sax's proxy certificate, from a CA outside its own bundle, on %s (%s", certWhose, h, textfmt.Plural(conns[h], "connection"))
		if len(alerts[h]) > 0 {
			text += "; alert: " + strings.Join(alerts[h], ", ")
		}
		if len(clients[h]) > 0 {
			text += "; user agent: " + strings.Join(clients[h], ", ")
		}
		if len(errs[h]) > 0 {
			text += "; agents' output: " + strings.Join(errs[h], ", ")
		}
		t.m[h].text = text + ")"
	}
	b.facts(&t)
}
