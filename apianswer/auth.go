package apianswer

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// authMessageRE is an auth failure's wording in a message.
var authMessageRE = regexp.MustCompile(`(?i)\b(unauthori[sz]ed|unauthenticated|(authentication|authorization) failed|` +
	`invalid (api[ _-]?)?(key|token|credentials)|missing (api[ _-]?)?(key|token)|` +
	`(api[ _-]?)?(key|token) (is )?(invalid|missing|required|expired))\b`)

// messageKeys are the keys whose string authErrorShaped reads for authMessageRE.
var messageKeys = map[string]bool{"message": true, "msg": true, "error": true, "error_message": true, "errormessage": true,
	"error_description": true, "errordescription": true, "detail": true, "reason": true}

// AnyObject reports whether body is a JSON object (not a JSON-RPC answer) that test holds for, or
// one of whose envelope keys' objects one level down it holds for; keys lower-cased.
func AnyObject(body []byte, envelope map[string]bool, test func(map[string]json.RawMessage) bool) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	obj := LowerKeys(top)
	if _, ok := obj["jsonrpc"]; ok {
		return false
	}
	if test(obj) {
		return true
	}
	for k, v := range obj {
		var inner map[string]json.RawMessage
		if envelope[k] && json.Unmarshal(v, &inner) == nil && test(LowerKeys(inner)) {
			return true
		}
	}
	return false
}

// LowerKeys is m with its keys lower-cased (the first of two that differ only in case kept).
func LowerKeys(m map[string]json.RawMessage) map[string]json.RawMessage {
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

// rejectionEnvelopes are the keys whose object AuthRejectionShaped also reads, one level down:
// where APIs nest their status. Not body or payload, which keyed APIs fill with their data (a
// webhook's, a fetched page's).
var rejectionEnvelopes = map[string]bool{"status": true, "response": true, "meta": true, "error": true}

// AuthRejectionShaped reports whether body is a JSON object that turns the key down, in the object
// or in a rejectionEnvelopes key's object one level down, none of which says it succeeded or carries data
// (success or ok true, error false or "no"/"ok", status "ok", "success" or "succeeded"):
//   - a message (messageKeys) of at most 200 bytes in an auth failure's words (authMessageRE);
//   - status, code, statuscode or status_code 401 or 403 (a number or a string), beside a message.
//
// It's authErrorShaped's auth-only part, read in keyed runs too (KeylessOutcome): a JSON-RPC answer
// never is, and a body cut by the record's cap doesn't parse.
func AuthRejectionShaped(body []byte) bool {
	// Success or data anywhere it reads (the object or an envelope) makes the answer a served one.
	if AnyObject(body, rejectionEnvelopes, succeeded) {
		return false
	}
	return AnyObject(body, rejectionEnvelopes, rejectionKeys)
}

// rejectionMessageRE is AuthRejectionShaped's wording: authMessageRE's and two more phrases.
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

// rejectionKeys is AuthRejectionShaped's test of one object, its keys lower-cased.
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

// RPCAuthError reports whether b, the answer to a JSON-RPC request, is a JSON-RPC 2.0 error in an auth failure's
// words: every message (one, a batch, or an event stream's events, each event's data lines joined) is a response
// with an id, an error object whose message reads as one (rejectionMessageRE) and no result.
func RPCAuthError(b []byte) bool {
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

// AuthMessage reports whether s, a message, is in an auth failure's words.
func AuthMessage(s string) bool { return authMessageRE.MatchString(s) }

// MessageKey reports whether k, a JSON key in lower case, is one whose string is an answer's message
// ("message", "error", "detail"…).
func MessageKey(k string) bool { return messageKeys[k] }
