package sax

import (
	"encoding/json"
	"errors"

	"github.com/standardax/sax/internal/conffmt"
	"github.com/standardax/sax/internal/query"
)

// JSON decodes a JSON body, or the parsed form of a form, multipart or GraphQL body, into v.
func (b Body) JSON(v any) error {
	if json.Valid(b) {
		return json.Unmarshal(b, v)
	}
	parsed, ok := parseBody(b, "")
	if !ok {
		return errors.New("sax: body is empty or not JSON, form or multipart")
	}
	raw, err := json.Marshal(parsed)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// Get reads a path from the body. A Body alone has no content type, so the form is sniffed:
// JSON, then form encoding, then multipart; other text is a string at the root. A multi-valued
// path gives the list of every value it found, as File.Get does.
func (b Body) Get(path string) Val {
	desc := "the body"
	if path != "" {
		desc = "the " + path + " in the body"
		if _, multi := getPath(nil, path); multi {
			desc = "every " + path + " in the body (a list)"
		}
	}
	root, ok := parseBody(b, "")
	if !ok {
		return absentVal(desc, nil)
	}
	v, ok := valueAt(root, path)
	if !ok {
		return absentVal(desc, nil)
	}
	return newVal(v, desc, nil)
}

// The parsers are internal/query's, shared with the proxy's guards; these name them as the
// evaluation uses them.

// parseBody parses a body by its content type ("" to sniff).
func parseBody(b []byte, contentType string) (any, bool) { return query.Parse(b, contentType) }

// parseForm parses form encoding and query strings into nested values (query.ParseForm).
func parseForm(s string) any { return query.ParseForm(s) }

// formKey splits "a[b][0][]" into ["a", "b", "0", ""].
func formKey(k string) []string { return query.FormKey(k) }

// opOf is a parsed operation as the public type.
func opOf(o *query.Op) *GraphQLOp {
	if o == nil {
		return nil
	}
	return &GraphQLOp{Name: o.Name, Kind: o.Kind, Fields: o.Fields, Variables: o.Variables}
}

func gqlOp(doc, name string, vars any) *GraphQLOp { return opOf(query.OpOf(doc, name, vars)) }

// gqlErrors is a GraphQL response's errors array, or nil.
func gqlErrors(resp []byte) Body {
	if b := query.GraphQLErrors(resp); b != nil {
		return b
	}
	return nil
}

// withResponse sets op's errors and their classification from its response.
func (op *GraphQLOp) withResponse(resp []byte) {
	op.Errors = gqlErrors(resp)
	op.ErrorKind, op.ErrorCode = query.ClassifyGraphQLResponse(resp)
}

// jsonRPCBatch splits a JSON-RPC batch into its requests and their responses (matched by id,
// else by position). nil when the body isn't a batch.
func jsonRPCBatch(body, resp []byte) [][2][]byte { return query.JSONRPCBatch(body, resp) }

// parseFile parses a file by its name (conffmt.ParseFile: JSON with comments, YAML, TOML, .env).
func parseFile(name string, b []byte) (any, bool) { return conffmt.ParseFile(name, b) }

// jsonArray reports whether b is one JSON array (or null, which no caller tells apart).
func jsonArray(b []byte) bool {
	var a []json.RawMessage
	return json.Unmarshal(b, &a) == nil
}

// jsonObjectBody reports whether b is one JSON object (or null, which no caller tells apart).
func jsonObjectBody(b []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil
}
