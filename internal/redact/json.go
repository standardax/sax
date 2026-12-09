package redact

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/standardax/sax/internal/detect"
)

// JSON is JSONStrings with r.String: b redacted so that it stays the JSON it was.
func (r *Redactor) JSON(b []byte) []byte { return r.JSONAt(b, "") }

// JSONAt is JSON for an exchange with host: with slots (Options.Slots), each string value is redacted at
// detect.Position{Field, its member's name, host} (an array's elements take their member's), and the keys and the
// whole-document check run without slots, which a member read apart from its name can't see.
func (r *Redactor) JSONAt(b []byte, host string) []byte {
	if r == nil {
		return b
	}
	if r.set == nil || len(r.set.Slots) == 0 {
		return JSONStrings(b, r.String)
	}
	f := func(v, member string) string {
		if member == "" {
			return r.At(v, detect.Position{Host: host})
		}
		return r.At(v, detect.Position{Where: detect.Field, Name: member, Host: host})
	}
	return jsonStrings(b, f, r.NoSlots().String)
}

// JSONStrings redacts the JSON b (a tool call's arguments or result) with f, string by string: every
// string, an object's keys too, goes through f, and the JSON is written again compactly in its
// own order, repeated keys kept. A number, true, false or null that f would change is written as
// the JSON string f makes of it. b comes back as it was when f changes nothing; bytes that aren't
// valid JSON (or hold more than one value) are f applied to them as text. A value spelled with
// JSON escapes (\u0073k-…) is decoded first, so it's found too.
//
// When f would still change the result as a whole (a configured value whose form spans the JSON's
// structure: no format or slot value holds a quote), the whole is UnreadJSON, never a JSON with a
// member gone. UnreadJSON comes back as it is.
func JSONStrings(b []byte, f func(string) string) []byte {
	return jsonStrings(b, func(v, _ string) string { return f(v) }, nil)
}

// jsonStrings is JSONStrings with f given each string's member name ("" for a key, or outside an object), and key,
// when set, redacting the keys and checking the whole in its place (JSONAt: f without slots).
func jsonStrings(b []byte, fm func(v, member string) string, key func(string) string) []byte {
	f := func(v string) string { return fm(v, "") }
	if len(b) == 0 || bytes.Equal(b, UnreadJSON) {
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
	var member string // the member the next value belongs to
	scalar := func(lit string) {
		if v := fm(lit, member); v != lit {
			changed = true
			str(v)
			return
		}
		out.WriteString(lit)
	}
	type frame struct {
		object bool
		n      int    // tokens written in it (an object's keys and values both count)
		name   string // an object's last key; an array's member's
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
		member = ""
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			member = top.name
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
				fr := &frame{object: v == '{'}
				if !fr.object {
					fr.name = member // an array's elements belong to its member
				}
				stack = append(stack, fr)
			default:
				stack = stack[:len(stack)-1]
			}
			out.WriteByte(byte(v))
		case string:
			isKey := len(stack) > 0 && stack[len(stack)-1].object && stack[len(stack)-1].n%2 == 1 // n was counted already: an odd n is a key
			kf := func(s string) string { return fm(s, member) }
			switch {
			case isKey:
				stack[len(stack)-1].name = v
				kf = f
				if key != nil {
					kf = key
				}
			case len(stack) > 0 && stack[len(stack)-1].object:
			default:
				if len(stack) == 0 || stack[len(stack)-1].name == "" {
					kf = f
				}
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
	chk := f
	if key != nil {
		chk = key
	}
	if chk(string(res)) != string(res) {
		return UnreadJSON
	}
	return res
}

// UnreadJSON is what JSONStrings makes of JSON a value matches across its members: the JSON
// couldn't be kept without that match or without taking other members with it. A tool call
// holding it can't be judged (the runner makes the run incomplete). It holds nothing a value of
// MinLen could match.
var UnreadJSON = []byte(`{"[redacted]":true}`)

// SameShape reports whether the JSON a and b have the same shape: the same objects and arrays,
// in order, with the same keys, and a value (any scalar) at each of the same places. A key
// renamed, added or missing, or bytes that aren't one JSON value, make them differ.
func SameShape(a, b []byte) bool {
	if !json.Valid(a) || !json.Valid(b) {
		return false
	}
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	type frame struct {
		object bool
		n      int // tokens in it so far: in an object, an even n is a key's place
	}
	var stack []*frame
	for {
		ta, ea := da.Token()
		tb, eb := db.Token()
		if ea == io.EOF || eb == io.EOF {
			return ea == eb
		}
		if ea != nil || eb != nil {
			return false
		}
		dla, isDa := ta.(json.Delim)
		dlb, isDb := tb.(json.Delim)
		if isDa != isDb || (isDa && dla != dlb) {
			return false
		}
		if isDa && (dla == '}' || dla == ']') {
			stack = stack[:len(stack)-1]
			continue
		}
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			if top.object && top.n%2 == 0 { // a key
				sa, _ := ta.(string)
				sb, ok := tb.(string)
				if !ok || sa != sb {
					return false
				}
			}
			top.n++
		}
		if isDa {
			stack = append(stack, &frame{object: dla == '{'})
		}
	}
}
