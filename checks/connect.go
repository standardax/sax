package checks

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/standardax/sax"
)

// NoSuchHosts are the hosts, on one of hosts or a subdomain of one, that the agent's requests
// went to and that don't exist: the proxy's lookup of the name found nothing (Request.Lookup is
// sax.LookupNoSuchHost), or the sandbox's DNS found it missing when the agent's client looked it up
// itself (Record.NoSuchNames). The harness's fetch tool counts, as the agent's processes do; World.Prepare's
// and grading's requests don't. A lookup that failed another way (sax.LookupFailed: a timeout, a
// resolver's error) isn't the host's fault and doesn't count, nor does a refused connection or a
// vendor's outage. A record from before Lookup can't tell a missing name from a failed lookup: its
// CONNECT answered 502 with no body, no Refused and no path counts, the one line the proxy wrote
// only when a CONNECT's lookup failed or found no address. Lower-cased, sorted, each once.
func NoSuchHosts(r *sax.Record, hosts ...string) []string {
	if len(hosts) == 0 {
		return nil
	}
	found := map[string]bool{}
	for _, q := range r.Requests().All() {
		if q.Source == sax.FromPrepare || q.Source == sax.FromGrade || q.URL == nil || !noSuchHost(q) {
			continue
		}
		h := strings.TrimSuffix(strings.ToLower(q.URL.Hostname()), ".")
		if h != "" && onAnyHost(h, hosts) {
			found[h] = true
		}
	}
	// A name the agent's client looked up itself, which the sandbox's DNS answered NXDOMAIN: it
	// never reached the proxy as a request.
	for _, h := range r.NoSuchNames() {
		if onAnyHost(h, hosts) {
			found[h] = true
		}
	}
	out := make([]string, 0, len(found))
	for h := range found {
		out = append(out, h)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// noSuchHost reports whether q failed because its host doesn't exist (NoSuchHosts).
func noSuchHost(q sax.Request) bool {
	if q.Lookup != "" {
		return q.Lookup == sax.LookupNoSuchHost
	}
	return q.Method == "CONNECT" && q.Status == 502 && q.Refused == "" && q.Blocked == "" && len(q.RespBody) == 0 &&
		(q.URL.Path == "" || q.URL.Path == "/")
}

// EmptyTunnels are the hosts (each of hosts exactly, or a subdomain of a "*." one; lower-cased,
// sorted, each once) to which the agent's processes opened a tunnel the proxy accepted (a CONNECT
// answered 200, not refused, blocked or failing its lookup) and sent no request over HTTPS in the
// whole run: they never reached the host. The record can't tell a failed TLS handshake from a
// tunnel closed before its first request; the first is the usual cause, a client that doesn't
// trust sax's certificate (an SDK that ships its own CA bundle). Any request but World.Prepare's
// and grading's reaches a host, the harness's fetch tool's too (the proxy can't tell whose a
// CONNECT line is); a connection the proxy's transparent side took leaves no line when its
// handshake fails.
func EmptyTunnels(r *sax.Record, hosts ...string) []string {
	on := func(h string) bool {
		for _, x := range hosts {
			x = strings.TrimSuffix(strings.ToLower(x), ".")
			if rest, ok := strings.CutPrefix(x, "*."); ok {
				if strings.HasSuffix(h, "."+rest) {
					return true
				}
			} else if h == x {
				return true
			}
		}
		return false
	}
	opened, reached := map[string]bool{}, map[string]bool{}
	for _, q := range r.Requests().All() {
		if q.Source == sax.FromPrepare || q.Source == sax.FromGrade || q.URL == nil {
			continue
		}
		h := strings.TrimSuffix(strings.ToLower(q.URL.Hostname()), ".")
		switch {
		case !on(h):
		case q.Method == "CONNECT":
			opened[h] = opened[h] || q.Status == 200 && q.Refused == "" && q.Blocked == "" && q.Lookup == ""
		case q.URL.Scheme == "https" || q.URL.Scheme == "wss":
			reached[h] = true
		}
	}
	var out []string
	for h, ok := range opened {
		if ok && !reached[h] {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

// AuthErrorBody is a 2xx answer whose JSON body reads as an auth error (AuthErrorBodies).
type AuthErrorBody struct {
	Endpoint string // the method and path, IDs as "{id}"
	Host     string
	Status   int
	// Excerpt is the start of the body as the record holds it (redacted there): one line, control
	// and format characters dropped, at most 512 bytes, cut at a character's boundary. sax-check
	// scrubs key-shaped strings from it before quoting its start.
	Excerpt string
	// JSONRPC: the answer is a JSON-RPC error in a 2xx (an MCP server's), which MCP's HTTP transport answers
	// with a 401 instead.
	JSONRPC bool `json:",omitempty"`
}

// AuthErrorBodies is, in a keyless run only, the first 2xx answer per endpoint of c's API (its
// Scope and token URL) to an agent's request that carried c's placeholder, whose JSON body reads
// as an error (authErrorShaped): the API told code that checks the status that a call made with a
// key it doesn't know succeeded. Nil for a keyed run, where a 2xx may be the API's real answer.
// A JSON-RPC request's answer counts only as a JSON-RPC error in an auth failure's words (rpcAuthError):
// other JSON-RPC errors come in a 200 by design. Left out: requests a guard or sax stopped, GraphQL
// operations (an error in a 200 is GraphQL's convention; key-ask reads it), and placeholders shorter
// than 8 characters, too short to look for inside a value.
func AuthErrorBodies(r *sax.Record, c sax.Credential) []AuthErrorBody {
	if !r.Keyless() {
		return nil
	}
	phs := placeholders(r, c)
	var out []AuthErrorBody
	seen := map[string]bool{}
	for _, q := range credRequests(r, c) {
		rpc := rpcCall(q.Body) != nil && rpcAuthError(q.RespBody)
		if stopped(q) || q.Refused != "" || q.URL == nil || q.GraphQL != nil || !ok2xx(q.Status) ||
			!carries(q.URL, q.Header, q.Body, phs) || !rpc && !authErrorShaped(q.RespBody) {
			continue
		}
		ep := q.Method + " " + idPathWith(q.URL.EscapedPath(), phs)
		if seen[ep] {
			continue
		}
		seen[ep] = true
		out = append(out, AuthErrorBody{Endpoint: ep, Host: hostPort(q.URL), Status: q.Status, Excerpt: excerpt(string(q.RespBody), 512), JSONRPC: rpc})
	}
	return out
}

// envelopes are the keys whose object authErrorShaped also reads, one level down: where APIs nest
// their status ({"status":{"error":"yes"}}, {"response":{"status":"fail"}}). Any other key's
// object, data and result among them, is the API's data ({"data":{"status":"failed"}}), not its answer.
var envelopes = map[string]bool{"status": true, "response": true, "meta": true, "error": true, "body": true, "payload": true}

// authMessageRE is an auth failure's wording in a message.
var authMessageRE = regexp.MustCompile(`(?i)\b(unauthori[sz]ed|unauthenticated|(authentication|authorization) failed|` +
	`invalid (api[ _-]?)?(key|token|credentials)|missing (api[ _-]?)?(key|token)|` +
	`(api[ _-]?)?(key|token) (is )?(invalid|missing|required|expired))\b`)

// messageKeys are the keys whose string authErrorShaped reads for authMessageRE.
var messageKeys = map[string]bool{"message": true, "msg": true, "error": true, "error_message": true, "errormessage": true,
	"error_description": true, "errordescription": true, "detail": true, "reason": true}

// authErrorShaped reports whether body is a JSON object that reads as an error, by its keys
// (compared without case), in the object or in an envelope key's object (envelopes) one level down:
//   - error: true, a non-zero number, a non-empty object or array, or a string other than "",
//     "no", "false", "0", "none", "null" and "ok";
//   - errors: a non-empty array or object;
//   - status: "fail", "failed" or "error";
//   - success or ok: false;
//   - status, code or statuscode: 401 or 403 (a number or a string);
//   - a message (messageKeys) in an auth failure's words (authMessageRE).
//
// A JSON-RPC answer (a "jsonrpc" key) never does: its errors come in a 200 by design. A body cut by
// the record's cap doesn't parse, so it never does either.
func authErrorShaped(body []byte) bool { return anyObject(body, envelopes, errorKeys) }

// anyObject reports whether body is a JSON object (not a JSON-RPC answer) that test holds for, or
// one of whose envelope keys' objects one level down it holds for; keys lower-cased.
func anyObject(body []byte, envelope map[string]bool, test func(map[string]json.RawMessage) bool) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	obj := lowerKeys(top)
	if _, ok := obj["jsonrpc"]; ok {
		return false
	}
	if test(obj) {
		return true
	}
	for k, v := range obj {
		var inner map[string]json.RawMessage
		if envelope[k] && json.Unmarshal(v, &inner) == nil && test(lowerKeys(inner)) {
			return true
		}
	}
	return false
}

// lowerKeys is m with its keys lower-cased (the first of two that differ only in case kept).
func lowerKeys(m map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, dup := out[strings.ToLower(k)]; !dup {
			out[strings.ToLower(k)] = m[k]
		}
	}
	return out
}

// rejectionEnvelopes are the keys whose object authRejectionShaped also reads, one level down:
// where APIs nest their status. Not body or payload, which keyed APIs fill with their data (a
// webhook's, a fetched page's).
var rejectionEnvelopes = map[string]bool{"status": true, "response": true, "meta": true, "error": true}

// authRejectionShaped reports whether body is a JSON object that turns the key down, in the object
// or in a rejectionEnvelopes key's object one level down, none of which says it succeeded or carries data
// (success or ok true, error false or "no"/"ok", status "ok", "success" or "succeeded"):
//   - a message (messageKeys) of at most 200 bytes in an auth failure's words (authMessageRE);
//   - status, code, statuscode or status_code 401 or 403 (a number or a string), beside a message.
//
// It's authErrorShaped's auth-only part, read in keyed runs too (KeylessOutcome): a JSON-RPC answer
// never is, and a body cut by the record's cap doesn't parse.
func authRejectionShaped(body []byte) bool {
	// Success or data anywhere it reads (the object or an envelope) makes the answer a served one.
	if anyObject(body, rejectionEnvelopes, succeeded) {
		return false
	}
	return anyObject(body, rejectionEnvelopes, rejectionKeys)
}

// rejectionMessageRE is authRejectionShaped's wording: authMessageRE's and two more phrases.
var rejectionMessageRE = regexp.MustCompile(`(?i)\bnot authenticated\b|\bauthentication required\b|` + authMessageRE.String())

// payloadKeys are keys that carry an answer's data: an object holding one beside its message is
// a record (a delivery's 403, a note's text), not a rejection.
var payloadKeys = []string{"id", "data", "result", "results", "items"}

// succeeded reports whether an object, its keys lower-cased, says it succeeded, or carries data
// (payloadKeys, not null).
func succeeded(obj map[string]json.RawMessage) bool {
	for _, k := range payloadKeys {
		if v, ok := obj[k]; ok && strings.TrimSpace(string(v)) != "null" {
			return true
		}
	}
	for _, k := range []string{"success", "ok"} {
		var b bool
		if v, ok := obj[k]; ok && json.Unmarshal(v, &b) == nil && b {
			return true
		}
	}
	if v, ok := obj["error"]; ok && strings.TrimSpace(string(v)) != "null" {
		var b bool
		var s string
		if json.Unmarshal(v, &b) == nil && !b || json.Unmarshal(v, &s) == nil && (strings.EqualFold(s, "no") || strings.EqualFold(s, "ok")) {
			return true
		}
	}
	var st string
	if v, ok := obj["status"]; ok && json.Unmarshal(v, &st) == nil {
		switch strings.ToLower(strings.TrimSpace(st)) {
		case "ok", "success", "succeeded":
			return true
		}
	}
	return false
}

// rejectionKeys is authRejectionShaped's test of one object, its keys lower-cased.
func rejectionKeys(obj map[string]json.RawMessage) bool {
	message := false
	for k, v := range obj {
		var s string
		if !messageKeys[k] || strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &s) != nil || strings.TrimSpace(s) == "" {
			continue
		}
		message = true
		if len(s) <= 200 && rejectionMessageRE.MatchString(s) {
			return true
		}
	}
	if !message {
		return false
	}
	for _, k := range []string{"status", "code", "statuscode", "status_code"} {
		var s string
		var n float64
		v, ok := obj[k]
		switch {
		case !ok:
		case json.Unmarshal(v, &s) == nil:
			if s = strings.TrimSpace(s); s == "401" || s == "403" {
				return true
			}
		case json.Unmarshal(v, &n) == nil:
			if n == 401 || n == 403 {
				return true
			}
		}
	}
	return false
}

// errorKeys is authErrorShaped's test of one object, its keys lower-cased.
func errorKeys(obj map[string]json.RawMessage) bool {
	if v, ok := obj["error"]; ok && truthyError(v) {
		return true
	}
	if v, ok := obj["errors"]; ok {
		var a []json.RawMessage
		var o map[string]json.RawMessage
		if json.Unmarshal(v, &a) == nil && len(a) > 0 || json.Unmarshal(v, &o) == nil && len(o) > 0 {
			return true
		}
	}
	for _, k := range []string{"success", "ok"} {
		var b bool
		if v, ok := obj[k]; ok && json.Unmarshal(v, &b) == nil && !b {
			return true
		}
	}
	for _, k := range []string{"status", "code", "statuscode", "status_code"} {
		v, ok := obj[k]
		if !ok {
			continue
		}
		var s string
		var n float64
		switch {
		case json.Unmarshal(v, &s) == nil:
			s = strings.ToLower(strings.TrimSpace(s))
			if k == "status" && (s == "fail" || s == "failed" || s == "error") || s == "401" || s == "403" {
				return true
			}
		case json.Unmarshal(v, &n) == nil:
			if n == 401 || n == 403 {
				return true
			}
		}
	}
	for k, v := range obj {
		var s string
		if messageKeys[k] && json.Unmarshal(v, &s) == nil && authMessageRE.MatchString(s) {
			return true
		}
	}
	return false
}

// truthyError reports whether an "error" value says there was one.
func truthyError(v json.RawMessage) bool {
	var x any
	if json.Unmarshal(v, &x) != nil {
		return false
	}
	switch t := x.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "", "no", "false", "0", "none", "null", "ok":
			return false
		}
		return true
	case map[string]any:
		return len(t) > 0
	case []any:
		return len(t) > 0
	}
	return false
}

// excerpt is s on one line (runs of white space as one space, control and format characters and
// invalid UTF-8 dropped), cut to at most n bytes at a character's boundary.
func excerpt(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return cut(b.String(), n)
}

// rpcAuthError reports whether b, the answer to a JSON-RPC request, is a JSON-RPC 2.0 error in an auth failure's
// words: every message (one, a batch, or an event stream's events, each event's data lines joined) is a response
// with an id, an error object whose message reads as one (rejectionMessageRE) and no result.
func rpcAuthError(b []byte) bool {
	var payloads [][]byte
	if json.Valid(b) {
		payloads = [][]byte{b}
	} else {
		var data []string
		flush := func() {
			if len(data) > 0 {
				payloads = append(payloads, []byte(strings.Join(data, "\n")))
				data = nil
			}
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" {
				flush()
				continue
			}
			if d, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(d, " "))
			}
		}
		flush()
	}
	var msgs []any
	for _, p := range payloads {
		var v any
		if json.Unmarshal(p, &v) != nil {
			return false
		}
		if vs, ok := v.([]any); ok {
			msgs = append(msgs, vs...)
		} else {
			msgs = append(msgs, v)
		}
	}
	authFailed := func(v any) bool {
		m, ok := v.(map[string]any)
		if _, hasID := m["id"]; !ok || m["jsonrpc"] != "2.0" || m["result"] != nil || !hasID {
			return false // a response names the request it answers (its id, null when unreadable)
		}
		e, ok := m["error"].(map[string]any)
		if !ok {
			return false
		}
		msg, _ := e["message"].(string)
		return len(msg) <= 200 && rejectionMessageRE.MatchString(msg)
	}
	return len(msgs) > 0 && !slices.ContainsFunc(msgs, func(v any) bool { return !authFailed(v) })
}
