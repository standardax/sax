package proxy

// sax fix's API shims: in the candidate arm, a live response inside a credential's scope that
// matches a rule is replaced before the agent sees it (replay.go has the rest of fix's side).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// Shim replaces a live response that matches it.
type Shim struct {
	Name    string       `json:"name,omitempty"`
	Match   ShimMatch    `json:"match"`
	Respond ShimResponse `json:"respond"`
}

// ShimMatch is what a live exchange must be for a shim to replace its response: the method,
// the pattern (inside a declared credential's scope), the live status and, optionally, text in
// the live response's body (decoded), in the request's body as the agent sent it, and a header
// of the request as the agent sent it.
type ShimMatch struct {
	Method              string       `json:"method"`
	Pattern             pattern.Spec `json:"pattern"`
	Status              int          `json:"status"`
	BodyContains        string       `json:"body_contains,omitempty"`
	RequestBodyContains string       `json:"request_body_contains,omitempty"`
	RequestHeader       *ShimHeader  `json:"request_header,omitempty"`
}

// ShimHeader matches a request header as the agent sent it (placeholders, never real values):
// Name, in any case, is present and, with Contains, one of its values holds that text.
type ShimHeader struct {
	Name     string `json:"name"`
	Contains string `json:"contains,omitempty"`
}

// ShimResponse is what replaces the live response: a status (default the live one), a body
// (text in Body, JSON in BodyJSON, or a template in BodyTemplate; none keeps the live body) and
// headers set over the live ones (the live Content-Type stays unless one is given).
//
// BodyTemplate is a text/template rendered for each response it replaces, given {{.LiveBody}}
// (the live body, decoded), {{.Request "path"}} (a value in the request's body as the agent sent
// it, by sax's path language: text as it is, other values as JSON), {{.RequestJSON "path"}} (the
// value as JSON) and the function json (its argument as JSON: {{json .LiveBody}}). A path the
// request's body doesn't have fails the render; a render that fails serves the live response
// untouched, and the record notes why (rec.Request.ShimError).
type ShimResponse struct {
	Status       int               `json:"status,omitempty"`
	Body         *string           `json:"body,omitempty"`
	BodyJSON     json.RawMessage   `json:"body_json,omitempty"`
	BodyTemplate *string           `json:"body_template,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
}

// shimFuncs are the functions a body template may call besides text/template's own.
var shimFuncs = template.FuncMap{"json": func(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}}

// parseShimTemplate parses a body template.
func parseShimTemplate(name, text string) (*template.Template, error) {
	return template.New(name).Funcs(shimFuncs).Option("missingkey=error").Parse(text)
}

// shimData is what a body template reads: the live body and the request's.
type shimData struct {
	LiveBody string
	req      any
	reqOK    bool
}

// Request is the value at path in the request's body: a string as it is, anything else as JSON.
func (d shimData) Request(path string) (string, error) {
	v, err := d.value(path)
	if err != nil {
		return "", err
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// RequestJSON is the value at path in the request's body, as JSON.
func (d shimData) RequestJSON(path string) (string, error) {
	v, err := d.value(path)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func (d shimData) value(path string) (any, error) {
	if !d.reqOK {
		return nil, errors.New("the request's body couldn't be read")
	}
	v, ok := query.Value(d.req, path)
	if !ok {
		return nil, fmt.Errorf("the request's body has no %s", path)
	}
	return v, nil
}

// shimRenderMax bounds a rendered body: past it, the render fails.
const shimRenderMax = 1 << 20

type cappedBuffer struct {
	bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.Len()+len(p) > c.max {
		return 0, fmt.Errorf("the rendered body is over %d bytes", c.max)
	}
	return c.Buffer.Write(p)
}

// renderShim renders a shim's body template over the live body and the request's body.
func renderShim(s *Shim, live, reqBody []byte, reqType string) ([]byte, error) {
	t, err := parseShimTemplate(s.Name, *s.Respond.BodyTemplate)
	if err != nil {
		return nil, err
	}
	d := shimData{LiveBody: string(live)}
	d.req, d.reqOK = query.Parse(reqBody, reqType)
	out := &cappedBuffer{max: shimRenderMax}
	if err := t.Execute(out, d); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// matches reports whether h has the shim's header (and text in one of its values).
func (m ShimHeader) matches(h http.Header) bool {
	vals := h.Values(m.Name)
	if len(vals) == 0 {
		return false
	}
	if m.Contains == "" {
		return true
	}
	for _, v := range vals {
		if strings.Contains(v, m.Contains) {
			return true
		}
	}
	return false
}

// LoadShims reads a shim file: a JSON array of shims.
func LoadShims(file string) ([]Shim, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var out []Shim
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	for i := range out {
		if out[i].Name == "" {
			out[i].Name = fmt.Sprintf("%s#%d", filepath.Base(file), i+1)
		}
	}
	return out, nil
}

// shimHeadersRefused are headers a shim can't set: the proxy computes them.
var shimHeadersRefused = []string{"Content-Length", "Content-Encoding", "Transfer-Encoding", "Connection", "Set-Cookie"}

// CheckShims refuses shims that could mislead: one outside every scope given, one that would
// change a 2xx response or turn a live failure into a 2xx, a WebSocket upgrade, headers the proxy
// computes, and a body given twice.
func CheckShims(shims []Shim, scopes []pattern.Spec) error {
	for i, s := range shims {
		name := s.Name
		if name == "" {
			name = fmt.Sprintf("shim %d", i+1)
		}
		m := s.Match
		if m.Method == "" || strings.ContainsAny(m.Method, " */") || strings.EqualFold(m.Method, http.MethodConnect) {
			return fmt.Errorf("%s: match.method must be one method", name)
		}
		if m.Pattern.Host == "" || strings.Contains(m.Pattern.Host, "*") {
			return fmt.Errorf("%s: match.pattern needs a literal host", name)
		}
		in := false
		for _, sc := range scopes {
			if _, ok := sc.Match(m.Pattern.Host, samplePath(m.Pattern.Path), nil); ok {
				in = true
			}
		}
		if !in {
			return fmt.Errorf("%s: %s%s isn't inside a declared credential's scope: shims only change an API's answers", name, m.Pattern.Host, m.Pattern.Path)
		}
		if m.Status < 100 || m.Status > 599 {
			return fmt.Errorf("%s: match.status %d isn't an HTTP status", name, m.Status)
		}
		if m.Status/100 == 2 {
			return fmt.Errorf("%s: refused: it would change a 2xx response (match.status %d)", name, m.Status)
		}
		if m.Status == http.StatusSwitchingProtocols {
			return fmt.Errorf("%s: refused: a 101 carries a WebSocket, not a response", name)
		}
		r := s.Respond
		if r.Status != 0 && (r.Status < 100 || r.Status > 599 || r.Status == http.StatusSwitchingProtocols) {
			return fmt.Errorf("%s: respond.status %d isn't a status a shim can give", name, r.Status)
		}
		if r.Status/100 == 2 {
			return fmt.Errorf("%s: refused: it would turn a live %d into a %d", name, m.Status, r.Status)
		}
		bodies := 0
		for _, set := range []bool{r.Body != nil, r.BodyJSON != nil, r.BodyTemplate != nil} {
			if set {
				bodies++
			}
		}
		if bodies > 1 {
			return fmt.Errorf("%s: give one of respond.body, respond.body_json and respond.body_template, not both", name)
		}
		if r.BodyTemplate != nil {
			if _, err := parseShimTemplate(name, *r.BodyTemplate); err != nil {
				return fmt.Errorf("%s: respond.body_template: %v", name, err)
			}
		}
		if h := m.RequestHeader; h != nil && (h.Name == "" || strings.ContainsAny(h.Name, " :\t\r\n")) {
			return fmt.Errorf("%s: match.request_header needs a header name", name)
		}
		if r.BodyJSON != nil && !json.Valid(r.BodyJSON) {
			return fmt.Errorf("%s: respond.body_json isn't JSON", name)
		}
		for k := range r.Headers {
			for _, no := range shimHeadersRefused {
				if strings.EqualFold(k, no) {
					return fmt.Errorf("%s: respond.headers can't set %s: the proxy computes it", name, no)
				}
			}
		}
	}
	return nil
}

// samplePath is a path a pattern matches, for checking it against a scope.
func samplePath(p string) string {
	p = strings.TrimSuffix(p, "/*")
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			segs[i] = "x"
		}
	}
	if p = strings.Join(segs, "/"); p == "" {
		p = "/"
	}
	return p
}

// shim replaces resp with the first shim that matches the exchange: method, pattern and live
// status first, without reading the body; then, for a candidate, the request's body and the live
// body decoded up to MaxBody. A body that matches no candidate is restored untouched. A hit keeps
// the live response, redacted, in the record's Live fields. The caller skips token URLs, harness
// traffic and requests outside every scope; shims never see a 2xx or a 101.
func (p *Proxy) shim(resp *http.Response, e *entry, method, host, upath string, q url.Values) {
	if resp.StatusCode/100 == 2 || resp.StatusCode == http.StatusSwitchingProtocols {
		return
	}
	var cands []*Shim
	var reqDec []byte // the agent's body decoded (Content-Encoding), read once for the first shim that asks
	reqRead := false
	for i := range p.fix.cfg.Shims {
		s := &p.fix.cfg.Shims[i]
		m := s.Match
		if m.Status != resp.StatusCode || !strings.EqualFold(m.Method, method) || !matches(m.Pattern, e.scheme, host, upath, q) {
			continue
		}
		if m.RequestBodyContains != "" {
			if !reqRead {
				// Up to the 32 MiB the proxy reads of any request (swapLimit), not max_body: a shim
				// asking for text in the request must not miss it because the record caps bodies.
				reqDec, _ = decodeHeader(e.reqHeader, e.reqBody, swapLimit)
				reqRead = true
			}
			if !bytes.Contains(reqDec, []byte(m.RequestBodyContains)) {
				continue
			}
		}
		if m.RequestHeader != nil && !m.RequestHeader.matches(e.reqHeader) {
			continue
		}
		if s.Respond.Status/100 == 2 { // refused by CheckShims; never applied
			continue
		}
		cands = append(cands, s)
	}
	if len(cands) == 0 {
		return
	}
	max := p.cfg.MaxBody
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil || int64(len(raw)) > max {
		resp.Body = restoredBody(raw, resp.Body)
		return
	}
	dec, ok := decodeHeader(resp.Header, raw, max)
	if !ok {
		resp.Body = restoredBody(raw, resp.Body)
		return
	}
	var hit *Shim
	for _, s := range cands {
		if s.Match.BodyContains == "" || bytes.Contains(dec, []byte(s.Match.BodyContains)) {
			hit = s
			break
		}
	}
	if hit == nil {
		resp.Body = restoredBody(raw, resp.Body)
		return
	}
	var rendered []byte
	if hit.Respond.BodyTemplate != nil {
		reqBody, ok := decodeHeader(e.reqHeader, e.reqBody, swapLimit) // the whole head, not max_body
		if !ok {
			reqBody = nil
		}
		if rendered, err = renderShim(hit, dec, reqBody, e.reqHeader.Get("Content-Type")); err != nil {
			// The live response goes to the agent untouched, and the record says why.
			e.line.Request.ShimError = p.sec.redact(fmt.Sprintf("%s: the body template failed, so the live response was served: %v", hit.Name, err))
			p.logf("shim %s: %v", hit.Name, err)
			resp.Body = restoredBody(raw, resp.Body)
			return
		}
	}
	resp.Body.Close()
	rq := &e.line.Request
	rq.Replay = ReplayShimmed
	rq.LiveStatus = resp.StatusCode
	rq.LiveRespHeader = p.sec.redactHeader(resp.Header, e.hostname())
	rq.LiveRespBody, _ = p.recordBody(dec, false, e.hostname(), resp.Header)
	// Kept as they came, to be redacted again once finish has learned what they obtained.
	e.liveBody, e.liveHeader = dec, resp.Header.Clone()

	body := dec
	switch {
	case hit.Respond.Body != nil:
		body = []byte(*hit.Respond.Body)
	case hit.Respond.BodyJSON != nil:
		body = append([]byte(nil), hit.Respond.BodyJSON...)
	case hit.Respond.BodyTemplate != nil:
		body = rendered
	}
	status := resp.StatusCode
	if hit.Respond.Status != 0 {
		status = hit.Respond.Status
	}
	h := resp.Header.Clone()
	for _, k := range []string{"Content-Encoding", "Transfer-Encoding", "Content-Length", "Content-Md5"} {
		h.Del(k)
	}
	for k, v := range hit.Respond.Headers {
		h.Set(k, v)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	resp.StatusCode, resp.Status = status, fmt.Sprintf("%d %s", status, http.StatusText(status))
	resp.Header = h
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.TransferEncoding = nil
	resp.Uncompressed = false
}
