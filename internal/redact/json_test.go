package redact

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// JSON stays JSON: a format redacts a string's value and stops at its quote; keys, repeated keys, numbers, escapes
// and order are kept; unchanged JSON comes back byte for byte.
func TestJSONStrings(t *testing.T) {
	red := New([]Set{{{Value: "secret_value_99", To: "[redacted x/y]"}}}, Options{
		Registered: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `sk-[a-z0-9]{6,}`}}}.Detector()})
	for _, c := range []struct{ in, want string }{
		{`{"key":"sk-12345678","id":"t1"}`, `{"key":"[redacted format/key-1]","id":"t1"}`},
		{`{ "a" : [1, 2.50, true, null], "a":"dup", "sk-key123":"x" }`, `{"a":[1,2.50,true,null],"a":"dup","[redacted format/key-1]":"x"}`},
		{`{"t":"secret_value_99 & <b>"}`, `{"t":"[redacted x/y] & <b>"}`},
		{`{"plain": "kept as it was"}`, `{"plain": "kept as it was"}`},
		{`not json sk-1234567 "x"`, `not json [redacted format/key-1] "x"`},
		{`{"a":1} {"b":2}`, `{"a":1} {"b":2}`},
		{`[[],{},"",{"n":{"m":["sk-abcdefgh"]}}]`, `[[],{},"",{"n":{"m":["[redacted format/key-1]"]}}]`},
	} {
		got := string(red.JSON([]byte(c.in)))
		if got != c.want {
			t.Errorf("JSON(%s) = %s, want %s", c.in, got, c.want)
		}
		if json.Valid([]byte(c.in)) && !json.Valid([]byte(got)) {
			t.Errorf("JSON(%s) isn't JSON: %s", c.in, got)
		}
	}
	if got := red.JSON(nil); got != nil {
		t.Errorf("nil: %q", got)
	}
	if strings.Contains(string(red.JSON([]byte(`{"x":"secret_value_99"}`))), "secret_value_99") {
		t.Error("value kept")
	}
}

// A configured value whose form spans the JSON's structure (no string holds it whole) makes the whole UnreadJSON,
// never a JSON with a member gone; one inside a string is redacted there.
func TestJSONSpanningValueIsUnread(t *testing.T) {
	red := New([]Set{{{Value: `abc","x":"defgh`, To: "[redacted c/p]"}}}, Options{})
	if got := string(red.JSON([]byte(`{"k":"abc","x":"defgh","id":"cus_1"}`))); got != string(UnreadJSON) {
		t.Errorf("spanning: %s, want UnreadJSON", got)
	}
	if got := string(red.JSON(UnreadJSON)); got != string(UnreadJSON) {
		t.Errorf("UnreadJSON again: %s", got)
	}
	ok := New([]Set{{{Value: "plain_value_1", To: "[redacted c/p]"}}}, Options{})
	if got := string(ok.JSON([]byte(`{"k":"x plain_value_1","id":"cus_1"}`))); got != `{"k":"x [redacted c/p]","id":"cus_1"}` {
		t.Errorf("in a string: %s", got)
	}
}
