package proxy

// Content a provider fetches itself on a harness call (the "<api>:remote_input" family).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// remoteMaxDepth bounds how deep the remote input walk reads a body's values: one nested deeper
// can't be read, so it's refused (no CLI nests a model call's body anywhere near it).
const remoteMaxDepth = 128

// The keys the remote input walk reads (lowercased, as every key it reads is).
var (
	// remoteURLKeys name content by a URL the provider fetches (an image, file, video, audio or
	// document): inline only as a data: URL, alone or as an object's "url".
	remoteURLKeys = map[string]bool{"image_url": true, "file_url": true, "video_url": true, "audio_url": true, "document_url": true}
	// remoteFileKeys name a file the provider holds or fetches: an upload's ID, a Gemini file's URI.
	remoteFileKeys = map[string]bool{"file_id": true, "fileid": true, "file_uri": true, "fileuri": true}
	// remoteDataKeys hold a file's data: inline only as a data: URL (Chat Completions' and the
	// Responses API's file_data); anything else (Gemini's fileData, a URL) the provider fetches.
	remoteDataKeys = map[string]bool{"file_data": true, "filedata": true}
	// sourceTypes are the content source types that carry their content inline (Anthropic's
	// base64 and text, and content, whose parts are read): any other is refused.
	sourceTypes = map[string]bool{"base64": true, "text": true, "content": true}
	// remoteMediaKeys are other providers' media parts (OpenAI-compatible servers'): one holding a
	// URL that isn't a data: one, anywhere in it, is fetched.
	remoteMediaKeys = map[string]bool{"image": true, "video": true, "audio": true, "document": true, "file": true,
		"input_audio": true, "input_image": true, "input_video": true, "input_file": true}
	// toolUseTypes are Anthropic's tool call blocks, whose input is the call's arguments.
	toolUseTypes = map[string]bool{"tool_use": true, "server_tool_use": true, "mcp_tool_use": true}
	// opaqueKeys hold what no provider fetches: the tools (read for provider-side tools instead)
	// and the schemas of tools, functions and answers, whose property names are the client's own.
	opaqueKeys = map[string]bool{"tools": true, "input_schema": true, "parameters": true, "parameters_json_schema": true,
		"parametersjsonschema": true, "schema": true, "json_schema": true, "response_schema": true, "responseschema": true,
		"response_json_schema": true, "responsejsonschema": true}
)

// remoteInput reports whether a call's body (its top-level fields, lowercased: callFields, or a
// WebSocket create's merged settings) asks the provider to fetch content itself, wherever it holds
// it, at any depth and in any API's shape: a URL that isn't a data: one under an image, file,
// video, audio or document URL key, a file by ID or URI, file data that isn't a data: URL
// (Gemini's fileData included), or a content source of a type other than base64, text or
// content. The provider's fetch reaches a host the proxy never sees. An object it reads that
// names a key twice (in any case), or a body nested past remoteMaxDepth, can't be read, so it's
// refused too. What the provider never fetches isn't read: the tools and the schemas, a tool
// call's arguments (an Anthropic tool_use's input, a Gemini functionCall's args) and a Gemini
// functionResponse's response (its parts are read), and every string's contents.
func remoteInput(f map[string]json.RawMessage) bool {
	top := &jnode{kind: 'o'}
	for k, v := range f {
		k = foldKey(k)
		if opaqueKeys[k] {
			continue // never read: not parsed either
		}
		n, ok := parseJSON(v)
		if !ok {
			return true
		}
		top.keys, top.vals = append(top.keys, k), append(top.vals, n)
	}
	return remoteObject(top, "")
}

// jnode is a JSON value read for the remote input walk: an object ('o', its keys lowercased, in
// order), an array ('a'), a string ('s') or anything else ('x': a number, true, false; null is
// 'n'; one nested past remoteMaxDepth, unread, is 'd'; one the walk skips, unparsed, 'k').
type jnode struct {
	kind  byte
	str   string // a string's, up to jstrMax bytes
	long  bool   // the string was longer
	keys  []string
	vals  []*jnode
	items []*jnode
}

// jstrMax is how much of a string the walk keeps.
const jstrMax = 64

// parseJSON reads one JSON value whole; false for anything else.
func parseJSON(b []byte) (*jnode, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	n, err := parseValue(dec, 0, "")
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false // more after it
	}
	return n, true
}

// parseValue reads the next value, held under key (an array's items under the array's). A value
// the walk never reads (skipped: opaqueKeys, a function call's args, a function response's
// response) is passed over unparsed, kind 'k'.
func parseValue(dec *json.Decoder, depth int, key string) (*jnode, error) {
	if depth > remoteMaxDepth {
		// Too deep to walk: kept as such, refused only if the walk reaches it (not inside what it
		// skips, such as a schema).
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		return &jnode{kind: 'd'}, nil
	}
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case json.Delim:
		switch v {
		case '{':
			n := &jnode{kind: 'o'}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, errors.New("a key that isn't a string")
				}
				k = foldKey(k)
				var val *jnode
				if skipped(k, key) {
					var raw json.RawMessage
					if err := dec.Decode(&raw); err != nil {
						return nil, err
					}
					val = &jnode{kind: 'k'}
				} else if val, err = parseValue(dec, depth+1, k); err != nil {
					return nil, err
				}
				n.keys, n.vals = append(n.keys, k), append(n.vals, val)
			}
			if _, err := dec.Token(); err != nil { // '}'
				return nil, err
			}
			return n, nil
		case '[':
			n := &jnode{kind: 'a'}
			for dec.More() {
				val, err := parseValue(dec, depth+1, key)
				if err != nil {
					return nil, err
				}
				n.items = append(n.items, val)
			}
			if _, err := dec.Token(); err != nil { // ']'
				return nil, err
			}
			return n, nil
		}
		return nil, errors.New("an unexpected delimiter")
	case string:
		// Only a string's start is kept (a type, a URL's scheme), copied: an image's data isn't
		// held for the walk.
		if len(v) > jstrMax {
			return &jnode{kind: 's', str: strings.Clone(v[:jstrMax]), long: true}, nil
		}
		return &jnode{kind: 's', str: v}, nil
	case nil:
		return &jnode{kind: 'n'}, nil
	}
	return &jnode{kind: 'x'}, nil
}

// remoteNode walks one value, under the key that holds it (an array's items under the array's).
func remoteNode(n *jnode, key string) bool {
	switch n.kind {
	case 'd':
		return true // nested past what the walk reads
	case 'o':
		return remoteObject(n, key)
	case 'a':
		for _, it := range n.items {
			if remoteNode(it, key) {
				return true
			}
		}
	}
	return false
}

// remoteObject walks an object held under key (remoteInput's rules).
func remoteObject(o *jnode, key string) bool {
	seen := make(map[string]bool, len(o.keys))
	typ := ""
	for i, k := range o.keys {
		if seen[k] {
			return true // named twice: a provider may read either
		}
		seen[k] = true
		if k == "type" && o.vals[i].kind == 's' && !o.vals[i].long {
			typ = strings.ToLower(o.vals[i].str)
		}
	}
	for i, k := range o.keys {
		v := o.vals[i]
		switch {
		case unset(v):
		case skipped(k, key), v.kind == 'k':
		case k == "input" && key != "" && toolUseTypes[typ]:
		case remoteURLKeys[k]:
			if !inlineURL(v) || remoteNode(v, k) {
				return true
			}
		case remoteFileKeys[k]:
			return true
		case remoteDataKeys[k]:
			if v.kind != 's' || !isDataURL(v.str) {
				return true
			}
		case k == "source" && v.kind == 's':
			// A source named as text (Anthropic's search_result block): nothing fetched.
		case k == "source":
			if v.kind != 'o' || !sourceTypes[sourceType(v)] || remoteObject(v, k) {
				return true
			}
		case remoteMediaKeys[k] && hasURL(v):
			// A compatible provider's own media part ({"type":"image","image":"https://…"}).
			return true
		case k == "url" && (key == "file" || key == "source"):
			// A file's URL (OpenRouter's Chat Completions file), or a URL on an inline source.
			if !inlineURL(v) {
				return true
			}
		default:
			if remoteNode(v, k) {
				return true
			}
		}
	}
	return false
}

// skipped reports whether the walk never reads the value under k in an object held under key:
// the tools, a schema, a Gemini function call's args, a function response's response.
func skipped(k, key string) bool {
	return opaqueKeys[k] || k == "args" && (key == "functioncall" || key == "function_call") ||
		k == "response" && (key == "functionresponse" || key == "function_response")
}

// unset reports whether a value says nothing: null, or an empty string.
func unset(v *jnode) bool {
	return v.kind == 'n' || v.kind == 's' && v.str == ""
}

// sourceType is a content source object's type, lowercased: "" when it has none that's a string.
func sourceType(src *jnode) string {
	for i, k := range src.keys {
		if k == "type" && src.vals[i].kind == 's' && !src.vals[i].long {
			return strings.ToLower(src.vals[i].str)
		}
	}
	return ""
}

// inlineURL reports whether a URL key's value is inline content: a data: URL, alone or as an
// object's "url" (one with none, or an empty one, names nothing).
func inlineURL(v *jnode) bool {
	switch v.kind {
	case 's':
		return isDataURL(v.str)
	case 'o':
		for i, k := range v.keys {
			if k == "url" {
				return unset(v.vals[i]) || v.vals[i].kind == 's' && isDataURL(v.vals[i].str)
			}
		}
	}
	return false
}

// hasURL reports whether a value holds a string, anywhere in it, that names a URL (a scheme's
// "://") and isn't a data: one.
func hasURL(v *jnode) bool {
	switch v.kind {
	case 's':
		return strings.Contains(v.str, "://") && !isDataURL(v.str)
	case 'o':
		for _, x := range v.vals {
			if hasURL(x) {
				return true
			}
		}
	case 'a':
		for _, x := range v.items {
			if hasURL(x) {
				return true
			}
		}
	case 'd':
		return true
	}
	return false
}

// foldKey is a key as the walk compares it: case-folded, so a key spelled with a character whose
// upper case is ASCII ("ſ" for "s") reads as the ASCII key a decoder folding case would match.
func foldKey(k string) string {
	return strings.ToLower(strings.ToUpper(k))
}

func isDataURL(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "data:")
}
