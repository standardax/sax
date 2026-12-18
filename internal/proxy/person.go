package proxy

import (
	"bytes"
	"encoding/json"
	"net/url"

	"github.com/standardax/sax/internal/query"
)

// World.Person and the flows it completes (authorization code, device code). The person's browser
// sidecar sends its traffic with its own proxy user, which the proxy strips and records as the
// source "person": its cookies and request bodies (sign-in forms carry the account's password) stay
// out of the record, and sax's Requests() leaves it out, since it isn't the agent's.
//
// An auth_code or device_code credential has no token URL: the agent's client finds the
// authorization server itself (OAuth discovery, a CLI's built-in endpoints). Its token requests
// are any POST in the credential's Scope whose query or body (a form or JSON, decoded) asks for a
// grant (authorization_code, refresh_token or the device code grant): their successful responses
// are substituted as client_credentials' are, and the substitutes are swapped back on Scope, the
// refresh included. So Scope must cover the token endpoint. Other likely grants (a POST to a
// token endpoint a discovery document in the Scope named, or carrying any grant_type) have their
// successful responses' tokens substituted too, failing closed when they can't be read, and are
// refused when their own body can't be read whole. Any other successful JSON or form response in
// the Scope shaped as a token response (token_type beside access_token, in some object at any depth) is substituted, so a real
// token never reaches the agent in a grant the proxy didn't recognize; the rest of the Scope's
// traffic (the vendor's API) passes as it came.

// Flows the simulated person completes.
const (
	FlowAuthCode   = "auth_code"
	FlowDeviceCode = "device_code"
)

// PersonSource is the source of the simulated person's requests.
const PersonSource = "person"

// ExerciseSource is the source of the exercised app's requests (HostSpend.Exercise).
const ExerciseSource = "exercise"

// tokenGrants are the grant types whose responses carry the tokens an auth_code or device_code
// credential substitutes.
var tokenGrants = map[string]bool{
	"authorization_code": true,
	"refresh_token":      true,
	"urn:ietf:params:oauth:grant-type:device_code": true,
}

// grantRequest reports whether a request is a token grant: a POST whose query, or body (decoded:
// a form, typed or sniffed as one by query.FormText, or a JSON object), has a grant_type among
// tokenGrants (any of its values, when it's given twice: a server may take any of them).
func grantRequest(method string, q url.Values, contentType string, body []byte) bool {
	if method != "POST" {
		return false
	}
	anyGrant := func(vs []string) bool {
		for _, v := range vs {
			if tokenGrants[v] {
				return true
			}
		}
		return false
	}
	if anyGrant(q["grant_type"]) {
		return true
	}
	if text, ok := query.FormText(body, contentType); ok { // form-typed, or untyped or text/plain read as one
		return anyGrant(query.LenientForm(text)["grant_type"])
	}
	if jsonType(contentType) {
		var m struct {
			GrantType string `json:"grant_type"`
		}
		return json.Unmarshal(body, &m) == nil && tokenGrants[m.GrantType]
	}
	return false
}

// carriesGrantType reports whether a request names a grant_type at all (any value): in its query,
// or in its body (decoded) as a form field or a JSON object's key, or anywhere in a body of another
// type or one too big to read whole (body is then its start; nil when it couldn't be decoded).
// Such a POST in an auth_code or device_code credential's scope is a likely grant.
func carriesGrantType(q url.Values, contentType string, body []byte, bodyOK bool) bool {
	if q.Has("grant_type") {
		return true
	}
	if len(body) == 0 {
		return false
	}
	if bodyOK {
		if text, ok := query.FormText(body, contentType); ok && query.LenientForm(text).Has("grant_type") {
			return true // a form (typed or sniffed), its keys decoded: grant%5ftype
		}
		if jsonType(contentType) {
			var m map[string]json.RawMessage
			if json.Unmarshal(body, &m) == nil {
				_, ok := m["grant_type"]
				return ok
			}
		}
	}
	return bytes.Contains(body, []byte("grant_type"))
}

// personFlow reports whether a flow is one the person completes.
func personFlow(flow string) bool { return flow == FlowAuthCode || flow == FlowDeviceCode }
