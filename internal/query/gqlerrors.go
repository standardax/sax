package query

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The kinds of a GraphQL response's errors (ClassifyGraphQLResponse).
const (
	// GraphQLAuth: an error says the key is missing, wrong or not allowed, and no data came back.
	GraphQLAuth = "auth"
	// GraphQLFailed: errors, no data came back, and none of them is about auth.
	GraphQLFailed = "error"
	// GraphQLPartial: errors beside data (a root field that isn't null).
	GraphQLPartial = "partial"
)

// gqlAuthCodes are the error codes that mean the request's credential was missing, wrong or not
// allowed, normalized (normCode): Apollo's, Twenty's and Netflix DGS's UNAUTHENTICATED; Spring
// GraphQL's UNAUTHORIZED; Apollo's, Twenty's and GitHub's FORBIDDEN; DGS's PERMISSION_DENIED and
// Saleor's PermissionDenied; Linear's AUTHENTICATION_ERROR; Shopify's ACCESS_DENIED and Hasura's
// access-denied and invalid-jwt; GitHub's INSUFFICIENT_SCOPES; AWS AppSync's
// UnauthorizedException; HotChocolate's AUTH_NOT_AUTHENTICATED and AUTH_NOT_AUTHORIZED; and the
// common spellings of a missing, invalid or expired key or token. Not INVALID_TOKEN or
// INVALID_CREDENTIALS: pagination tokens and a login mutation's wrong password use them.
var gqlAuthCodes = map[string]bool{}

func init() {
	for _, c := range []string{
		"UNAUTHENTICATED", "UNAUTHORIZED", "FORBIDDEN", "PERMISSION_DENIED", "AUTHENTICATION_ERROR",
		"ACCESS_DENIED", "INVALID_JWT", "INSUFFICIENT_SCOPES", "UnauthorizedException",
		"AUTH_NOT_AUTHENTICATED", "AUTH_NOT_AUTHORIZED", "AUTHENTICATION_REQUIRED", "AUTHORIZATION_ERROR",
		"NOT_AUTHENTICATED", "NOT_AUTHORIZED", "INVALID_API_KEY", "MISSING_API_KEY", "API_KEY_INVALID",
		"EXPIRED_TOKEN", "TOKEN_EXPIRED", "JWT_EXPIRED",
	} {
		gqlAuthCodes[normCode(c)] = true
	}
}

// gqlCatchAllCodes are codes frameworks put on every resolver error whatever its cause
// (graphql-java's DataFetchingException, graphene's GraphQLError): they say nothing, so the
// message decides.
var gqlCatchAllCodes = map[string]bool{"DATAFETCHINGEXCEPTION": true, "GRAPHQLERROR": true}

// gqlAuthMessageRE matches an error message, at its start, that says the credential is missing,
// wrong or not allowed. It is read only for an error with no code, or only a catch-all one. A
// login mutation's own answers ("Invalid credentials", "token has expired") aren't in it.
var gqlAuthMessageRE = regexp.MustCompile(`(?i)^(?:` +
	`forbidden[.!]?$` +
	`|(?:authentication|authorization) (?:is )?(?:required|failed|error)\b` +
	`|(?:you are |user is )?(?:not |un)(?:authenticated|authori[sz]ed)\b` +
	`|you must be (?:authenticated|logged in|signed in)\b` +
	`|login required\b` +
	`|access denied\b` +
	`|permission denied\b` +
	`|you do not have permission\b` +
	`|authentication credentials were not provided\b` +
	`|invalid (?:api[ _-]?key|access[ _-]?token|auth(?:entication|orization)?[ _-]?token|bearer[ _-]?token|jwt)\b` +
	`|(?:missing|no) (?:api[ _-]?key|access[ _-]?token|bearer[ _-]?token|authorization header|auth(?:entication)? token)\b` +
	`)`)

// normCode is a code's letters and digits, uppercased: "access-denied", "ACCESS_DENIED" and
// "AccessDenied" are one code.
func normCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ClassifyGraphQLResponse classifies a GraphQL response by its top-level errors array, for a
// request already read as GraphQL (never call it for any other: a REST body may hold "errors"
// too). errs is the response's errors array, its own bytes. It returns nil and "" when resp isn't a
// JSON object or has no non-empty errors array (a body cut short by the record's cap isn't JSON),
// else the array and:
//
//   - GraphQLAuth when an error is an auth error and no data came back ("data" absent, null, or
//     an object whose every value is null: a nullable root field's error leaves it null);
//   - GraphQLFailed when no data came back and no error is about auth;
//   - GraphQLPartial when data came back beside the errors, whatever they say.
//
// An error is an auth error when one of its codes is in gqlAuthCodes (codes read from
// extensions.code, extensions.exception.code, extensions.classification as a string or its
// "type", extensions.errorType, and the error's own errorType and type); or when
// extensions.http.status or extensions.statusCode is 401 or 403; or, when it carries no code but
// a catch-all one, when its message matches gqlAuthMessageRE. code is the auth code as the server
// wrote it, "status 401" or "status 403", or "message", when an error is an auth error (a partial
// answer's too, so one carrying an auth error can be told from another); otherwise the first
// error's first code, or "". Control characters are dropped and it is cut to 64 bytes. Every
// part is read without decoding a number, so one past float64 (1e999) anywhere in the body
// changes nothing.
func ClassifyGraphQLResponse(resp []byte) (errs []byte, kind, code string) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(resp, &obj) != nil {
		return nil, "", ""
	}
	var items []json.RawMessage
	if json.Unmarshal(obj["errors"], &items) != nil || len(items) == 0 {
		return nil, "", ""
	}
	errs = obj["errors"]
	authCode, firstCode := "", ""
	for i, raw := range items {
		a, codes := gqlAuthError(raw)
		if i == 0 && len(codes) > 0 {
			firstCode = codes[0]
		}
		if a != "" && authCode == "" {
			authCode = a
		}
	}
	code = firstCode
	if authCode != "" {
		code = authCode
	}
	code = cleanCode(code)
	switch {
	case gqlDataCameBack(obj["data"]):
		return errs, GraphQLPartial, code
	case authCode != "":
		return errs, GraphQLAuth, code
	}
	return errs, GraphQLFailed, code
}

// cleanCode is a server's code as a report may print it: control characters dropped, cut to 64
// bytes at a character's boundary.
func cleanCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > 64 {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// gqlDataCameBack reports whether a response's data holds anything: not absent, null, or an
// object of nulls.
func gqlDataCameBack(raw json.RawMessage) bool {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return json.Valid(raw) // a list or a scalar is data; a body that isn't JSON isn't
	}
	for _, x := range m {
		if string(bytes.TrimSpace(x)) != "null" {
			return true
		}
	}
	return false
}

// gqlAuthError reads one error object: the auth code that makes it an auth error ("" when it
// isn't one) and every code it carries, in the order read.
func gqlAuthError(raw json.RawMessage) (auth string, codes []string) {
	var e map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // a number past float64 elsewhere in the error doesn't hide its code
	if dec.Decode(&e) != nil {
		return "", nil
	}
	ext, _ := e["extensions"].(map[string]any)
	add := func(v any) {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			codes = append(codes, s)
		}
	}
	if ext != nil {
		add(ext["code"])
		if ex, ok := ext["exception"].(map[string]any); ok {
			add(ex["code"])
		}
		switch c := ext["classification"].(type) {
		case string:
			add(c)
		case map[string]any:
			add(c["type"])
		}
		add(ext["errorType"])
	}
	add(e["errorType"])
	add(e["type"])
	specific := false
	for _, c := range codes {
		n := normCode(c)
		if gqlAuthCodes[n] {
			return c, codes
		}
		if !gqlCatchAllCodes[n] {
			specific = true
		}
	}
	if ext != nil {
		statuses := []any{ext["statusCode"]}
		if h, ok := ext["http"].(map[string]any); ok {
			statuses = append(statuses, h["status"])
		}
		for _, s := range statuses {
			if n, ok := s.(json.Number); ok {
				if f, err := n.Float64(); err == nil && (f == 401 || f == 403) {
					return "status " + strconv.Itoa(int(f)), codes
				}
			}
		}
	}
	if msg, ok := e["message"].(string); ok && !specific && gqlAuthMessageRE.MatchString(strings.TrimSpace(msg)) {
		return "message", codes
	}
	return "", codes
}
