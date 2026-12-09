package proxy

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/detect"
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
// A value shorter than redact.MinLen, holding whitespace, a stand-in ("YOUR_API_KEY",
// "<token>", "****"), a trivial value (trivial: "password", "12345678") or a bearer token outside
// bearerRE isn't learned; the record's own patterns still catch URIs and KeyPatterns. What is
// learned is redacted.Secret.Learned: it never rewrites a URL's scheme, host or path, nor a name,
// in anything the run keeps, so an agent can't hide a request by sending its path as a bearer.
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
				if f := strings.Fields(v); len(f) == 2 && strings.EqualFold(f[0], "bearer") && bearerRE.MatchString(f[1]) {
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
		if p.sec.reg != nil {
			// The registered formats' matches are learned (until learning goes); the built-in
			// formats' aren't: the record redacts them wherever they are.
			for _, sp := range p.sec.reg.Detect(t, detect.Position{}) {
				p.obtain("key", t[sp.Start:sp.End])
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
	if len(v) < redact.MinLen || strings.ContainsAny(v, " \t\r\n") || envNameRE.MatchString(v) || redact.StandIn(v) || trivial(field, v) {
		return
	}
	p.learnObtainedValue(field, v)
}

// bearerRE is what a bearer token the agent sent must be to be learned: RFC 6750's b64token, with
// the ':' and '|' and inner '=' tokens in use carry, never a quote, a backslash, a brace, a bracket,
// a comma or an angle bracket, so a learned one can't stand for a piece of JSON's structure.
var bearerRE = regexp.MustCompile(`^[A-Za-z0-9\-._~+/=:|]+$`)

// trivialValues are passwords documentation and examples use, never learned: a docs page showing
// {"password":"password"} would otherwise have the word redacted from every later line.
var trivialValues = map[string]bool{
	"password": true, "password1": true, "password12": true, "password123": true, "passw0rd": true, "p@ssw0rd": true,
	"changeme": true, "changeit": true, "letmein1": true, "qwertyui": true, "qwerty123": true, "admin123": true,
	"welcome1": true, "secret12": true, "secret123": true, "example1": true, "testtest": true, "test1234": true,
	"iloveyou": true, "sunshine": true, "trustno1": true, "superman": true, "football": true, "baseball": true,
	"abc12345": true, "pass1234": true, "default1": true, "mypassword": true, "yourpassword": true,
}

// secretFieldNames are the names a learned value is refused as (trivial): a field's own name
// ("secret": "secret"), any other secret field's, or the kind of thing it is.
var secretFieldNames = []string{"password", "secret", "client_secret", "api_key", "apikey", "access_token", "refresh_token",
	"id_token", "private_key", "smtp_password", "bearer", "token", "apitoken", "api_token"}

// trivial reports whether v, learned as field, is a value no one keeps secret: a field's name, one
// character repeated, an ascending or descending run of characters, a well-known example password
// (trivialValues), one holding JSON's punctuation (a quote, a backslash, a brace, a bracket, a
// comma, an angle bracket), or, at 64 bytes or fewer, one that says it's an example ("example",
// "placeholder", "your_", "your-", five x's). A PEM key's lines and KeyPatterns' matches are the
// author's shapes, never refused.
func trivial(field, v string) bool {
	if field == "key" || field == "private_key_line" {
		return false
	}
	// JSON's punctuation: a learned value holding it could stand for a piece of a body's
	// structure ("\",\"amount\":") and, redacted, break every later body it's in.
	if strings.ContainsAny(v, `"\{}[],<>`) {
		return true
	}
	lv := strings.ToLower(v)
	if trivialValues[lv] || slices.Contains(secretFieldNames, lv) || strings.EqualFold(field, v) {
		return true
	}
	up, down, same := true, true, true
	for i := 1; i < len(v); i++ {
		up = up && v[i] == v[i-1]+1
		down = down && v[i] == v[i-1]-1
		same = same && v[i] == v[0]
	}
	if up || down || same {
		return true
	}
	if len(v) <= 64 {
		for _, w := range []string{"example", "placeholder", "your_", "your-"} {
			if strings.Contains(lv, w) {
				return true
			}
		}
		if strings.Contains(v, "xxxxx") || strings.Contains(v, "XXXXX") {
			return true
		}
	}
	return false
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
// URL (from the request as it came) and the header recorded then are returned redacted again.
func (p *Proxy) learnHarness(rawURL string, reqHeader http.Header, recHeader map[string][]string, host string) (string, map[string][]string) {
	p.learnObtained(rawURL, reqHeader, nil, nil, nil, nil, false)
	return p.sec.redactURL(rawURL), p.sec.redactHeader(recHeader, host)
}
