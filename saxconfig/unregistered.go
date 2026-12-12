package saxconfig

// unregistered: the recorded samples read as a run's proxy reads the vendor's API's responses, so a secret-looking
// value no registered format or not_secrets entry covers is a warning before any run, as it is in one.

import (
	"encoding/json"
	"mime"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
)

// unregisteredInSamples are the warnings for the recorded samples (record_file) whose responses from the API (a
// credential's scope or token URL, a remote MCP server's host, or a request that carried a credential) hold, in a secret slot of a header or
// of a JSON or form body, a random-looking value that no built-in or registered format covers and no not_secrets
// entry spares: the run's own detector (detect.Set at Loud positions), with the credentials' placements as slots.
// Each names the sample and the slot, never the value. It keeps no placeholder as a run does, so it can only warn
// more than a run would, never less.
func (c *Config) unregisteredInSamples(dc detect.Config) []Problem {
	var placements []string
	for _, cr := range c.creds {
		for _, ps := range cr.Placement {
			placements = append(placements, ps...)
		}
	}
	set := &detect.Set{Builtin: detect.Builtin(), Registered: dc.Detector(), Slots: dc.Slots(placements),
		NotSecrets: dc.NotSecretPatterns()}
	var out []Problem
	for _, tc := range c.tests {
		if !tc.recorded {
			continue
		}
		var found []rec.UnrecognizedSecret
		add := func(fs []detect.Finding) {
			for _, f := range fs {
				found = rec.AddUnrecognized(found, rec.UnrecognizedSecret{Where: f.Where.String(), Name: f.Name, Host: f.Host,
					Length: f.Length, Classes: f.Classes})
			}
		}
		for _, q := range tc.reqs {
			// A request that carried a credential went to its scope, whatever the sample says of its URL.
			u, err := url.Parse(q.url)
			if err != nil {
				u = &url.URL{}
			}
			if !c.onAPI(u) && len(q.using) == 0 {
				continue
			}
			host := strings.ToLower(u.Hostname())
			names := make([]string, 0, len(q.respHeaders))
			for k := range q.respHeaders {
				names = append(names, k)
			}
			slices.Sort(names)
			for _, k := range names {
				_, fs := set.Spans(q.respHeaders[k], detect.Position{Where: detect.Header, Name: k, Host: host, Loud: true})
				add(fs)
			}
			if q.respText != "" {
				_, fs := set.Spans(q.respText, detect.Position{Where: bodyKind(q.respText, q.respHeaders), Host: host, Loud: true})
				add(fs)
			}
		}
		for _, u := range found {
			out = append(out, Problem{Path: tc.file, Message: u.Warning()})
		}
	}
	return out
}

// bodyKind reads a sample's response as the proxy does: a form when its resp_headers' Content-Type says so, else the
// body as a whole; with no Content-Type, a form when it isn't JSON and parses as one.
func bodyKind(s string, headers map[string]string) detect.Where {
	for k, v := range headers {
		if strings.EqualFold(k, "Content-Type") {
			if mt, _, err := mime.ParseMediaType(v); err == nil && mt == "application/x-www-form-urlencoded" {
				return detect.Form
			}
			return detect.Body
		}
	}
	if !json.Valid([]byte(s)) && strings.Contains(s, "=") && !strings.ContainsAny(s, " \n{}") {
		if _, err := url.ParseQuery(s); err == nil {
			return detect.Form
		}
	}
	return detect.Body
}

// onAPI reports whether u is on the vendor's API as a run's proxy reads it: a credential's scope or client-credentials
// token URL, or a remote MCP server's host.
func (c *Config) onAPI(u *url.URL) bool {
	for _, cr := range c.creds {
		if saxhook.InScope(cr, u) {
			return true
		}
		if f, ok := cr.Flow.(sax.ClientCredentials); ok {
			tok := cr
			tok.Scope = []sax.Pattern{f.TokenURL}
			if saxhook.InScope(tok, u) {
				return true
			}
		}
	}
	for _, cs := range c.cases {
		for _, m := range cs.World.MCP {
			if mu, err := url.Parse(m.URL); err == nil && m.URL != "" && strings.EqualFold(mu.Host, u.Host) {
				return true
			}
		}
	}
	return false
}
