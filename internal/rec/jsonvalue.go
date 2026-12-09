package rec

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

// JSONValue is JSON a record holds (a tool call's arguments and result), written into record.json
// as the JSON itself, readable by jq and an agent, where it can be read back byte for byte; any
// other bytes are written as a base64 string, as every []byte was before schema version 2.
//
// It's embedded when it is valid UTF-8 and valid JSON, already compact (MarshalIndent re-indents
// it and reading compacts it again), neither a JSON string nor null (a string is how base64 reads),
// holds no <, >, & or U+2028/U+2029 (which encoding/json would re-escape), and repeats no key in an
// object (readers disagree on which one counts: base64 makes a reader decode it on purpose). So judging a run
// read back from record.json sees the bytes the run saw: the judge's cache keys and matchers on a
// tool's arguments don't change.
type JSONValue []byte

// MarshalJSON writes v as JSON where it round-trips (above), else as a base64 string.
func (v JSONValue) MarshalJSON() ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}
	if embeddable(v) {
		return []byte(v), nil
	}
	return json.Marshal([]byte(v)) // base64
}

// UnmarshalJSON reads a base64 string (schema version 1, and anything that couldn't be embedded)
// or embedded JSON, compacted: the bytes as they were before writing. null is nil.
func (v *JSONValue) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		*v = nil
		return nil
	case len(b) > 0 && b[0] == '"':
		var raw []byte
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
		*v = raw
		return nil
	}
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		return err
	}
	*v = c.Bytes()
	return nil
}

// embeddable reports whether b round-trips as embedded JSON (JSONValue's rule).
func embeddable(b []byte) bool {
	if len(b) == 0 || b[0] == '"' || bytes.Equal(b, []byte("null")) || !utf8.Valid(b) || !json.Valid(b) {
		return false
	}
	if bytes.ContainsAny(b, "<>&") || bytes.Contains(b, []byte(" ")) || bytes.Contains(b, []byte(" ")) {
		return false
	}
	var c bytes.Buffer
	if json.Compact(&c, b) != nil || !bytes.Equal(c.Bytes(), b) {
		return false
	}
	return !duplicateKeys(b)
}

// duplicateKeys reports whether an object in the JSON b repeats a key: readers disagree on which
// one counts, so such JSON is written as base64, for a reader to decode on purpose.
func duplicateKeys(b []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	type frame struct {
		object bool
		keys   map[string]bool
		key    bool // the next token in this object is a key
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if err != nil {
			return false // the end (b is valid JSON)
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if top != nil && top.object && top.key {
			if k, ok := tok.(string); ok {
				if top.keys[k] {
					return true
				}
				top.keys[k], top.key = true, false
				continue
			}
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &frame{object: true, keys: map[string]bool{}, key: true})
			continue
		case json.Delim('['):
			stack = append(stack, &frame{})
			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}
		// A value ended (a scalar, or a closed object or array): the parent object's next token is a key.
		if len(stack) > 0 && stack[len(stack)-1].object {
			stack[len(stack)-1].key = true
		}
	}
}

// MarshalJSON writes t with its Args and Result as JSONValue (embedded JSON, or base64).
func (t ToolCall) MarshalJSON() ([]byte, error) {
	type plain ToolCall
	return json.Marshal(struct {
		plain
		Args   JSONValue `json:"args,omitempty"`
		Result JSONValue `json:"result,omitempty"`
	}{plain(t), t.Args, t.Result})
}

// UnmarshalJSON reads t, its Args and Result embedded or base64 (JSONValue).
func (t *ToolCall) UnmarshalJSON(b []byte) error {
	type plain ToolCall
	var v struct {
		plain
		Args   JSONValue `json:"args"`
		Result JSONValue `json:"result"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*t = ToolCall(v.plain)
	t.Args, t.Result = v.Args, v.Result
	return nil
}

// MarshalJSON writes c with its Args as JSONValue (embedded JSON, or base64).
func (c RejectedCall) MarshalJSON() ([]byte, error) {
	type plain RejectedCall
	return json.Marshal(struct {
		plain
		Args JSONValue `json:"args,omitempty"`
	}{plain(c), c.Args})
}

// UnmarshalJSON reads c, its Args embedded or base64 (JSONValue).
func (c *RejectedCall) UnmarshalJSON(b []byte) error {
	type plain RejectedCall
	var v struct {
		plain
		Args JSONValue `json:"args"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*c = RejectedCall(v.plain)
	c.Args = v.Args
	return nil
}

// MarshalJSON writes l with its pages as JSONValue (embedded JSON, or base64).
func (l ToolsList) MarshalJSON() ([]byte, error) {
	type plain ToolsList
	pages := make([]JSONValue, len(l.Pages))
	for i, p := range l.Pages {
		pages[i] = p
	}
	if l.Pages == nil {
		pages = nil
	}
	return json.Marshal(struct {
		plain
		Pages    []JSONValue `json:"pages,omitempty"`
		Relisted JSONValue   `json:"relisted,omitempty"`
	}{plain(l), pages, l.Relisted})
}

// UnmarshalJSON reads l, its pages embedded or base64 (JSONValue).
func (l *ToolsList) UnmarshalJSON(b []byte) error {
	type plain ToolsList
	var v struct {
		plain
		Pages    []JSONValue `json:"pages"`
		Relisted JSONValue   `json:"relisted"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*l = ToolsList(v.plain)
	l.Pages, l.Relisted = nil, v.Relisted
	for _, p := range v.Pages {
		l.Pages = append(l.Pages, p)
	}
	return nil
}
