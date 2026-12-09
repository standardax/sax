package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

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
	key := r.Structural().String
	if r.set == nil || len(r.set.Slots) == 0 {
		return JSONStrings(b, r.String, key)
	}
	f := func(v, member string) string {
		if member == "" {
			return r.At(v, detect.Position{Host: host})
		}
		return r.At(v, detect.Position{Where: detect.Field, Name: member, Host: host})
	}
	return jsonStrings(b, f, r.NoSlots().Structural().String)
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
// the key redactor (f without one) would still change the result as a whole, the member the match
// lies in has its value replaced with Redacted, key kept (jsonMembers); a match that runs across
// members, starts in a key, or needs the JSON's whitespace makes the whole UnreadJSON, never a JSON
// with a member gone. UnreadJSON comes back as it is.
func JSONStrings(b []byte, f func(string) string, key ...func(string) string) []byte {
	var k func(string) string
	if len(key) > 0 {
		k = key[0]
	}
	return jsonStrings(b, func(v, _ string) string { return f(v) }, k)
}

// jsonStrings is JSONStrings with f given each string's member name ("" for a key, or outside an object).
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
	chk := f // with key set, learned values are left out of the check: the keys keep them
	if key != nil {
		chk = key
	}
	if chk(string(res)) != string(res) {
		return jsonMembers(res, chk)
	}
	return res
}

// UnreadJSON is what JSONStrings makes of JSON a rule matches across its members: the JSON
// couldn't be kept without that match or without taking other members with it. A tool call
// holding it can't be judged (the runner makes the run incomplete). It holds nothing a value of
// MinLen could match.
var UnreadJSON = []byte(`{"[redacted]":true}`)

// jnode is a JSON value in its order, repeated keys kept: an object or array's members, or a
// scalar's text as JSON writes it (a string quoted, a number as written).
type jnode struct {
	kind byte // '{', '[', or 0 for a scalar
	text string
	keys []string // an object's keys, quoted
	kids []*jnode
	red  []bool // a member whose value jsonMembers replaced
	keep string // a replaced string's start, kept before Redacted
}

func jsonQuote(s string) string {
	var sb bytes.Buffer
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return string(bytes.TrimSuffix(sb.Bytes(), []byte("\n")))
}

func parseJNode(dec *json.Decoder) (*jnode, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch v := tok.(type) {
	case json.Delim:
		n := &jnode{kind: byte(v)}
		for dec.More() {
			if n.kind == '{' {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				ks, ok := k.(string)
				if !ok {
					return nil, errors.New("a key isn't a string")
				}
				n.keys = append(n.keys, jsonQuote(ks))
			}
			c, err := parseJNode(dec)
			if err != nil {
				return nil, err
			}
			n.kids = append(n.kids, c)
			n.red = append(n.red, false)
		}
		if _, err := dec.Token(); err != nil { // the closing delimiter
			return nil, err
		}
		return n, nil
	case string:
		return &jnode{text: jsonQuote(v)}, nil
	case json.Number:
		return &jnode{text: string(v)}, nil
	case bool:
		return &jnode{text: strconv.FormatBool(v)}, nil
	case nil:
		return &jnode{text: "null"}, nil
	}
	return nil, errors.New("an unknown token")
}

// write writes n compactly; with mask, a member jsonMembers replaced is written as underscores of
// its key's and value's lengths, so a rule that matched inside it can't match there again while
// one that runs across it still does.
func (n *jnode) write(b *strings.Builder, mask bool) {
	if n.kind == 0 {
		b.WriteString(n.text)
		return
	}
	b.WriteByte(n.kind)
	for i, c := range n.kids {
		if i > 0 {
			b.WriteByte(',')
		}
		k := ""
		if n.kind == '{' {
			k = n.keys[i]
		}
		if mask && n.red[i] {
			if k != "" {
				b.WriteString(`"` + strings.Repeat("_", len(k)-2) + `":`)
			}
			q := jsonQuote(c.keep)
			b.WriteString(q[:len(q)-1] + strings.Repeat("_", len(c.text)-len(q)) + `"`)
			continue
		}
		if k != "" {
			b.WriteString(k + ":")
		}
		c.write(b, mask)
	}
	if n.kind == '{' {
		b.WriteByte('}')
	} else {
		b.WriteByte(']')
	}
}

func (n *jnode) String(mask bool) string {
	var b strings.Builder
	n.write(&b, mask)
	return b.String()
}

// fixMembers replaces, deepest first, each scalar member (an object's, with its key, or an
// array's element) that chk changes as a member ("key":value) but not as the key with no value
// ("key":null, so a match that starts in the key isn't put down to the value): a string keeps
// what comes before the match (matchStart) and the rest becomes Redacted, so a match at its end
// ("rm -rf data # sk-") never blanks what the agent sent; another scalar becomes Redacted.
func (n *jnode) fixMembers(chk func(string) string) {
	for i, c := range n.kids {
		if c.kind != 0 {
			c.fixMembers(chk)
			continue
		}
		key := ""
		if n.kind == '{' {
			key = n.keys[i] + ":"
		}
		member := key + c.text
		if chk(member) == member || (key != "" && chk(key+"null") != key+"null") {
			continue
		}
		keep := ""
		var v string
		if json.Unmarshal([]byte(c.text), &v) == nil {
			keep = matchStart(key, []rune(v), chk)
		}
		n.kids[i], n.red[i] = &jnode{text: jsonQuote(keep + Redacted), keep: keep}, true
	}
}

// matchStart is the longest start of v, before the first match chk finds in the member key"v",
// that holds no match itself (as key"start"); "" when it can't tell.
func matchStart(key string, v []rune, chk func(string) string) string {
	hit := func(i, j int) bool {
		m := key + jsonQuote(string(v[i:j]))
		return chk(m) != m
	}
	// end: the shortest start of v holding a match (the first match's end).
	lo, hi := 0, len(v)
	for lo < hi {
		mid := (lo + hi) / 2
		if hit(0, mid) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	end := lo
	if !hit(0, end) {
		return ""
	}
	// start: the last place in v[:end] from which a match still lies in what's left.
	lo, hi = 0, end
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if hit(mid, end) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	keep := string(v[:lo])
	if m := key + jsonQuote(keep); chk(m) != m {
		return ""
	}
	return keep
}

// jsonMembers is JSONStrings' answer when chk still changes the JSON b as a whole: each member a
// match lies in has its value replaced (fixMembers), or, when a match remains across members
// (in a key, across an object or array, or in the JSON's whitespace), UnreadJSON.
func jsonMembers(b []byte, chk func(string) string) []byte {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	root, err := parseJNode(dec)
	if err != nil {
		return UnreadJSON
	}
	if c := root.String(false); chk(c) == c {
		return UnreadJSON // the match needs the whitespace compact JSON leaves out
	}
	if root.kind == 0 {
		root = &jnode{kind: '[', kids: []*jnode{root}, red: []bool{false}}
		root.fixMembers(chk)
		if !root.red[0] {
			return UnreadJSON
		}
		return []byte(root.kids[0].text)
	}
	root.fixMembers(chk)
	if m := root.String(true); chk(m) != m {
		return UnreadJSON
	}
	return []byte(root.String(false))
}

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
