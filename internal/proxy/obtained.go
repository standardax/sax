package proxy

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/redact"
)

// ObtainedCredential is the credential name of the secrets the agent obtained itself that the proxy
// learned (a vendor's database password, an SMTP password, a token the agent fetched): each is
// listed in PassedFile under it, with its field ("password", "bearer", "uri", "key"), so the runner
// redacts it from everything the run keeps, and the record shows "[redacted obtained/<field>]".
// What the agent gets is never changed: it needs them.
const ObtainedCredential = "obtained"

// secretFieldRE matches a JSON field named like a secret with a string value (the value
// JSON-escaped, unquoted in group 2). Read as text, so a body cut at max_body still counts.
var secretFieldRE = regexp.MustCompile(`(?i)"(password|secret|client_secret|api_key|apikey|access_token|refresh_token|id_token|private_key|smtp_password)"\s*:\s*"((?:[^"\\]|\\.)*)"`)

// envNameRE is a variable's name standing in for a value ("YOUR_API_KEY"), which is no secret.
var envNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)

// learnObtained finds the secrets the agent obtained itself in one exchange and learns them
// (secrets.learn), listing each new one in PassedFile, before the exchange is recorded. It reads
// the URL as the agent sent it (not the record's redacted copy), the request's and response's
// headers and bodies, and the live body a shim replaced (liveBody):
//   - in a request or response in a credential's scope (inScope), the values of JSON fields named
//     like secrets (secretFieldRE);
//   - a bearer token in the request's Authorization that isn't a placeholder or substitute: one the
//     agent obtained;
//   - the password of every URI's userinfo (scheme://user:password@host), anywhere;
//   - every match of Config.KeyPatterns, anywhere.
//
// A value shorter than redact.MinLen, holding whitespace, or a stand-in ("YOUR_API_KEY",
// "<token>", "****") isn't learned; the record's own patterns still catch URIs and KeyPatterns.
func (p *Proxy) learnObtained(rawURL string, reqHeader, respHeader http.Header, reqBody, respBody, liveBody []byte, inScope bool) {
	var texts []string
	texts = append(texts, rawURL)
	for _, vs := range respHeader {
		texts = append(texts, vs...)
	}
	for k, vs := range reqHeader {
		for _, v := range vs {
			texts = append(texts, v)
			if strings.EqualFold(k, "Authorization") {
				if f := strings.Fields(v); len(f) == 2 && strings.EqualFold(f[0], "bearer") {
					p.obtain("bearer", f[1])
				}
			}
		}
	}
	texts = append(texts, string(reqBody), string(respBody), string(liveBody))
	if inScope {
		for _, b := range [][]byte{reqBody, respBody, liveBody} {
			for _, m := range secretFieldRE.FindAllSubmatch(b, -1) {
				var v string
				if json.Unmarshal(append(append([]byte{'"'}, m[2]...), '"'), &v) == nil {
					p.obtain(strings.ToLower(string(m[1])), v)
				}
			}
		}
	}
	for _, t := range texts {
		for _, pw := range redact.URIPasswordsIn(t) {
			p.obtain("uri", pw)
		}
		for _, re := range p.sec.keys {
			for _, m := range re.FindAllString(t, -1) {
				p.obtain("key", m)
			}
		}
	}
}

// pemKeyRE is a PEM private key (RSA, EC, PKCS #8, OpenSSH, encrypted): a service account's
// private_key.
var pemKeyRE = regexp.MustCompile(`^-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----\s[\s\S]*-----END [A-Z0-9 ]*PRIVATE KEY-----$`)

// obtain learns v as a secret the agent obtained, unless it can't be one. A PEM private key is
// learned whole, its lines and all, and each of its base64 lines of redact.MinLen or more on its
// own (where the key is shown cut or re-wrapped).
func (p *Proxy) obtain(field, v string) {
	if field == "private_key" {
		if k := strings.TrimSpace(v); pemKeyRE.MatchString(k) {
			p.learnObtainedValue(field, k)
			for _, line := range strings.Split(k, "\n") {
				if line = strings.TrimSpace(line); !strings.HasPrefix(line, "-----") && !strings.Contains(line, ":") {
					p.obtain(field+"_line", line)
				}
			}
			return
		}
	}
	if len(v) < redact.MinLen || strings.ContainsAny(v, " \t\r\n") || envNameRE.MatchString(v) || redact.StandIn(v) {
		return
	}
	p.learnObtainedValue(field, v)
}

// learnObtainedValue learns v and lists it for the runner.
func (p *Proxy) learnObtainedValue(field, v string) {
	if obtained, _ := p.sec.learn(field, v); !obtained {
		return
	}
	// Listed for the runner every time it's seen, not only when first learned: pass skips one
	// already listed, and a write that failed is tried again rather than lost.
	if err := p.rec.pass(Passed{Credential: ObtainedCredential, Field: field, Real: v}); err != nil {
		p.logf("writing %s: %v", PassedFile, err)
	}
}

// learnHarness learns from the harness's own request what its record could hold of a secret: its
// bodies aren't recorded, but its headers are, and a harness that exchanges its key for a session
// token (Cursor) sends that token as a bearer on every later request. It's learned as the agent's
// bearer tokens are (redacted from this line and every later one, listed for the runner), and the
// URL and header recorded when the request came are returned redacted again.
func (p *Proxy) learnHarness(rawURL string, reqHeader http.Header, recURL string, recHeader map[string][]string) (string, map[string][]string) {
	p.learnObtained(rawURL, reqHeader, nil, nil, nil, nil, false)
	return p.sec.redact(recURL), p.sec.redactHeader(recHeader)
}
