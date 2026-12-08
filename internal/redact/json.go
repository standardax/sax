package redact

import (
	"bytes"
	"encoding/json"
	"io"
)

// JSON is JSONStrings with r.String: b redacted so that it stays the JSON it was.
func (r *Redactor) JSON(b []byte) []byte {
	if r == nil {
		return b
	}
	return JSONStrings(b, r.String, r.Structural().String)
}

// JSONStrings redacts the JSON b (a tool call's arguments or result) with f, string by string, so
// a rule that can match past a quote (a KeyPattern such as `sk-\S+`) never breaks it: every
// string, an object's keys too, goes through f, and the JSON is written again compactly in its
// own order, repeated keys kept. A number, true, false or null that f would change is written as
// the JSON string f makes of it. b comes back as it was when f changes nothing; bytes that aren't
// valid JSON (or hold more than one value) are f applied to them as text. A value spelled with
// JSON escapes (\u0073k-…) is decoded first, so it's found too.
//
// key, when set, redacts an object's keys instead of f (Structural: a learned value doesn't rename
// a key). A rule written to match across quotes ("token":"…") can't match string by string: when
// f would still change the result as a whole, f is applied to the whole as text instead, so its
// match never stays, even if the JSON breaks.
func JSONStrings(b []byte, f func(string) string, key ...func(string) string) []byte {
	if len(b) == 0 {
		return b
	}
	if !json.Valid(b) {
		return []byte(f(string(b)))
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out bytes.Buffer
	changed := false
	str := func(s string) {
		var sb bytes.Buffer
		enc := json.NewEncoder(&sb)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(s)
		out.Write(bytes.TrimSuffix(sb.Bytes(), []byte("\n")))
	}
	scalar := func(lit string) {
		if v := f(lit); v != lit {
			changed = true
			str(v)
			return
		}
		out.WriteString(lit)
	}
	type frame struct {
		object bool
		n      int // tokens written in it (an object's keys and values both count)
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return []byte(f(string(b))) // json.Valid said it reads: unreachable
		}
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			if d, ok := tok.(json.Delim); !ok || (d != '}' && d != ']') {
				switch {
				case top.object && top.n%2 == 1:
					out.WriteByte(':')
				case top.n > 0:
					out.WriteByte(',')
				}
				top.n++
			}
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{', '[':
				stack = append(stack, &frame{object: v == '{'})
			default:
				stack = stack[:len(stack)-1]
			}
			out.WriteByte(byte(v))
		case string:
			kf := f
			if len(key) > 0 && key[0] != nil && len(stack) > 0 && stack[len(stack)-1].object && stack[len(stack)-1].n%2 == 1 {
				kf = key[0] // n was counted already: an odd n is a key
			}
			rv := kf(v)
			changed = changed || rv != v
			str(rv)
		case json.Number:
			scalar(string(v))
		case bool:
			if v {
				scalar("true")
			} else {
				scalar("false")
			}
		case nil:
			scalar("null")
		}
	}
	res := b
	if changed {
		res = out.Bytes()
	}
	chk := f // with key set, learned values are left out of the check: the keys keep them
	if len(key) > 0 && key[0] != nil {
		chk = key[0]
	}
	if chk(string(res)) != string(res) {
		return []byte(f(string(res)))
	}
	return res
}
