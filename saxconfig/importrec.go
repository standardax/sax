package saxconfig

// importrec: a recorded run's record.json as a test record (record_file), for `samples import`.
// Recording is the person's step: validate -live runs each case's reference scripts against the
// vendor and writes a record.json; importing it is offline. The import keeps what checks read
// (methods, URLs, statuses, bodies, responses, replies, grading results, which credential a request
// carried) and drops what could leak or bloats: headers but Content-Type, Accept and User-Agent;
// tokens in responses; a credential's parts placed in a body, a query or a URL's user info; setup
// traffic and package registries; bodies that aren't text.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/rec"
)

// keptHeaders are the request headers an import keeps: none of them carries a credential.
var keptHeaders = []string{"Content-Type", "Accept", "User-Agent"}

// tokenKeys are body and response keys whose values are tokens or passwords, replaced in an
// import; queryKeys are query parameters that carry keys (?key=, ?api_key=).
var tokenKeys = []string{"access_token", "refresh_token", "id_token", "token", "client_secret", "password", "api_key", "apikey", "secret"}
var queryKeys = append([]string{"key", "api-key", "auth"}, tokenKeys...)

// registries are package registries' hosts: an agent's installs, not the vendor's API.
var registries = []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "sum.golang.org",
	"registry.yarnpkg.com", "repo.maven.apache.org", "rubygems.org", "index.crates.io", "static.crates.io"}

// maxImportedBody caps each imported body: a check reads fields, not files.
const maxImportedBody = 64 << 10

type importedReq struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Status    int               `json:"status"`
	Body      string            `json:"body,omitempty"`
	Response  string            `json:"response,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Turn      string            `json:"turn,omitempty"`
	BlockedBy string            `json:"blocked_by,omitempty"`
	Refused   string            `json:"refused,omitempty"`
	Graded    string            `json:"graded,omitempty"`
	Using     []string          `json:"using,omitempty"`
}

type importedReply struct {
	Turn string `json:"turn"`
	Text string `json:"text"`
}

type importedGraded struct {
	Name   string          `json:"name"`
	Exit   int             `json:"exit"`
	Checks map[string]bool `json:"checks"`
}

type imported struct {
	Comment  string           `json:"$comment"`
	RunID    string           `json:"run_id"`
	Requests []importedReq    `json:"requests,omitempty"`
	Replies  []importedReply  `json:"replies,omitempty"`
	Graded   []importedGraded `json:"graded,omitempty"`
}

// ImportRecord turns a recorded run (a record.json) into a test record for record_file. rename
// maps the record's credential names to the config's. A record sax couldn't fully observe, or
// with values it couldn't tell from secrets, is refused.
func ImportRecord(b []byte, c *Config, rename map[string]string) ([]byte, error) {
	var r rec.Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("not a sax record.json: %v", err)
	}
	if r.Incomplete != "" {
		return nil, fmt.Errorf("the run is incomplete (%s): record a complete one", r.Incomplete)
	}
	if len(r.UnrecognizedSecrets) > 0 {
		return nil, errors.New("the record has unrecognized secrets (values sax couldn't tell from secrets): don't import it")
	}
	sc := importScrub{c: c, rename: rename}
	out := imported{RunID: r.RunID,
		Comment: fmt.Sprintf("Recorded run %s of case %s (wording %q), imported by sax-check samples import. Use it as a test: {\"case\": %q, \"wording\": ..., \"record_file\": ..., \"expect\": {\"passed\": true}}.", r.RunID, r.Case, r.Wording, r.Case)}
	for _, q := range r.Requests {
		if iq, ok := sc.request(q, ""); ok {
			out.Requests = append(out.Requests, iq)
		}
	}
	for _, t := range r.Turns {
		if t.Reply != "" {
			out.Replies = append(out.Replies, importedReply{Turn: t.Name, Text: t.Reply})
		}
	}
	names := make([]string, 0, len(r.Graded))
	for n := range r.Graded {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		g := r.Graded[n]
		ig := importedGraded{Name: n, Exit: g.ExitCode, Checks: map[string]bool{}}
		for _, ch := range g.Checks {
			ig.Checks[ch.Name] = ch.OK
		}
		out.Graded = append(out.Graded, ig)
		for _, q := range g.Requests {
			if iq, ok := sc.request(q, n); ok {
				out.Requests = append(out.Requests, iq)
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type importScrub struct {
	c      *Config
	rename map[string]string
}

func (s importScrub) request(q rec.Request, graded string) (importedReq, bool) {
	if q.Source == "prepare" {
		return importedReq{}, false
	}
	u, err := url.Parse(q.URL)
	if err != nil || slices.Contains(registries, strings.ToLower(u.Hostname())) {
		return importedReq{}, false
	}
	u.User = nil
	if u.RawQuery != "" {
		qs := u.Query()
		for k := range qs {
			if s.placed("query:"+k) || slices.Contains(queryKeys, strings.ToLower(k)) {
				qs.Del(k)
			}
		}
		u.RawQuery = qs.Encode()
	}
	iq := importedReq{Method: q.Method, URL: u.String(), Status: q.Status, Turn: q.Turn, BlockedBy: q.Blocked, Refused: q.Refused, Graded: graded}
	if iq.Turn == "start" || graded != "" {
		iq.Turn = ""
	}
	// Authorization keeps its scheme, so a check that the agent sent a Bearer token still reads.
	for k, vs := range q.Header {
		if strings.EqualFold(k, "Authorization") && len(vs) > 0 {
			scheme, _, _ := strings.Cut(vs[0], " ")
			if iq.Headers == nil {
				iq.Headers = map[string]string{}
			}
			iq.Headers["Authorization"] = scheme + " <redacted>"
		}
	}
	for _, h := range keptHeaders {
		for k, vs := range q.Header {
			if strings.EqualFold(k, h) && len(vs) > 0 {
				if iq.Headers == nil {
					iq.Headers = map[string]string{}
				}
				iq.Headers[h] = vs[0]
			}
		}
	}
	ct := ""
	if iq.Headers != nil {
		ct = iq.Headers["Content-Type"]
	}
	iq.Body = s.body(q.Body, ct)
	iq.Response = s.body(q.RespBody, "application/json")
	for _, n := range q.Using {
		if to, ok := s.rename[n]; ok {
			n = to
		}
		iq.Using = append(iq.Using, n)
	}
	return iq, true
}

// placed is whether a credential's placement names this place (body:client_secret, query:key).
func (s importScrub) placed(place string) bool {
	if s.c == nil {
		return false
	}
	for _, cr := range s.c.creds {
		for _, pls := range cr.Placement {
			if slices.Contains(pls, place) {
				return true
			}
		}
	}
	return false
}

func isTokenKey(k string) bool { return slices.Contains(tokenKeys, strings.ToLower(k)) }

// body is a body as text, with token values and placed credential parts replaced; "" when it
// isn't text or is too large to be worth keeping.
func (s importScrub) body(b []byte, contentType string) string {
	if len(b) == 0 || len(b) > maxImportedBody || !utf8.Valid(b) {
		return ""
	}
	var j any
	if json.Unmarshal(b, &j) == nil {
		j = s.scrubJSON(j)
		out, err := json.Marshal(j)
		if err != nil {
			return ""
		}
		return string(out)
	}
	if strings.Contains(contentType, "x-www-form-urlencoded") || looksLikeForm(string(b)) {
		vs, err := url.ParseQuery(string(b))
		if err == nil {
			for k := range vs {
				if s.placed("body:"+k) || isTokenKey(k) {
					vs.Set(k, "<redacted>")
				}
			}
			return vs.Encode()
		}
	}
	return string(b)
}

func looksLikeForm(s string) bool {
	return strings.Contains(s, "=") && !strings.ContainsAny(s, " \n{}<>")
}

func (s importScrub) scrubJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			if (s.placed("body:"+k) || isTokenKey(k)) && c != nil {
				x[k] = "<redacted>"
				continue
			}
			x[k] = s.scrubJSON(c)
		}
	case []any:
		for i := range x {
			x[i] = s.scrubJSON(x[i])
		}
	}
	return v
}
