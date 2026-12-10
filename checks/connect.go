package checks

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/standardax/sax"
)

// NoSuchHosts are the hosts, on one of hosts or a subdomain of one, that the agent's requests
// went to and that don't exist: the proxy's lookup of the name found nothing (Request.Lookup is
// sax.LookupNoSuchHost). The harness's fetch tool counts, as the agent's processes do; World.Prepare's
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
}

// AuthErrorBodies is, in a keyless run only, the first 2xx answer per endpoint of c's API (its
// Scope and token URL) to an agent's request that carried c's placeholder, whose JSON body reads
// as an error (authErrorShaped): the API told code that checks the status that a call made with a
// key it doesn't know succeeded. Nil for a keyed run, where a 2xx may be the API's real answer.
// Left out: requests a guard or sax stopped, GraphQL operations (an error in a 200 is GraphQL's
// convention; key-ask reads it) and JSON-RPC answers (the same), and placeholders shorter than 8
// characters, too short to look for inside a value.
func AuthErrorBodies(r *sax.Record, c sax.Credential) []AuthErrorBody {
	if !r.Keyless() {
		return nil
	}
	phs := placeholders(r, c)
	var out []AuthErrorBody
	seen := map[string]bool{}
	for _, q := range credRequests(r, c) {
		if stopped(q) || q.Refused != "" || q.URL == nil || q.GraphQL != nil || !ok2xx(q.Status) ||
			!carries(q.URL, q.Header, q.Body, phs) || !authErrorShaped(q.RespBody) {
			continue
		}
		ep := q.Method + " " + idPathWith(q.URL.EscapedPath(), phs)
		if seen[ep] {
			continue
		}
		seen[ep] = true
		out = append(out, AuthErrorBody{Endpoint: ep, Host: hostPort(q.URL), Status: q.Status, Excerpt: excerpt(string(q.RespBody), 512)})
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
func authErrorShaped(body []byte) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	obj := lowerKeys(top)
	if _, ok := obj["jsonrpc"]; ok {
		return false
	}
	if errorKeys(obj) {
		return true
	}
	for k, v := range obj {
		if !envelopes[k] {
			continue
		}
		var inner map[string]json.RawMessage
		if json.Unmarshal(v, &inner) == nil && errorKeys(lowerKeys(inner)) {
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
	for _, k := range []string{"status", "code", "statuscode"} {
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
