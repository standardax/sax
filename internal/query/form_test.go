package query

import (
	"fmt"
	"math/rand"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestFormProblem(t *testing.T) {
	const form = "application/x-www-form-urlencoded"
	for _, c := range []struct {
		ct, body string
		want     bool
	}{
		{form, "a=1;to=x", true},
		{"", "a=1;to=x", true},           // sniffed as a form
		{"text/plain", "a=1;to=x", true}, // sniffed as a form
		{form, "a=1&b=%ZZ", true},
		{form, "%ZZ=1", true},
		{form + "; charset=us-ascii", "a=%ZZ", true},
		{form, "a=b+c&d=%41", false},
		{form, "a=1&b=%2", true},
		{form + "; charset=utf-16", "a=1", true},
		{form + "; charset=UTF-8", "a=1", false},
		{form + "; charset=us-ascii", "a=1", false},
		{form + "; charset=us-ascii", "a=%C3%A9", true},
		{form + "; charset=us-ascii", "a=\xc3\xa9", true},
		{form + "; a=b=c", "a=1", true},
		{form, "a=1%3Bto%3Dx&b=c+d", false},
		{form, "a=1&b=2", false},
		{"application/json", `{"a":"1;to=x"}`, false},
		{"", `"a=1;b=2"`, false}, // JSON, not a form
		{"application/graphql", "query { a }", false},
		{"text/plain", "hello; world", false},
		{form, "", false},
		// Content-Types that don't parse, whatever the body.
		{form + ", text/plain", "action=delete&x=a b", true},
		{"text/plain, " + form, "action=delete", true},
		{form + " text/plain", "a=1", true},
		// No Content-Type: a body a lenient server reads as a form, and we don't.
		{"", "action=delete&x=a b", true},
		{"", "hello world", false},
		{"", "--BB\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\nb=c d\r\n--BB--\r\n", false},
		// Charsets: UTF-8 under any name; single-byte ones only for ASCII; others never.
		{form + "; charset=utf8", "a=1", false},
		{form + "; charset=ISO-8859-1", "a=1", false},
		{form + "; charset=latin1", "a=%E9", true},
		{form + "; charset=windows-1252", "a=b", false},
		{form + "; charset=shift_jis", "a=b", true},
		{form, "a=%FF", true}, // not UTF-8 once decoded
	} {
		if got := FormProblem([]byte(c.body), c.ct); got != c.want {
			t.Errorf("FormProblem(%q, %q) = %v", c.body, c.ct, got)
		}
	}
}

func TestKeyProblem(t *testing.T) {
	named := map[string]bool{"to": true, "item": true, "action": true, "pay_to": true, "grant_type": true}
	for _, c := range []struct {
		body string
		want bool
	}{
		{"to=a&to=b", true},
		{"t%6F=a&to=b", true},
		{"item[x]=1&item[x]=2", true},
		{"to[]=a&to[]=b", false},
		{"tag=a&tag=b", false},
		{"to=a&item[x]=1&item[y]=2", false},
		{"items[0][a]=1&items[0][b]=2&items[1][a]=3", false},
		// A scalar and a container under one name: ParseForm keeps one, servers the other.
		{"action=delete&action[]=view", true},
		{"action[mode]=delete&action[mode][c]=view", true},
		{"other=1&other[x]=2", true},
		// Spellings a family reads as another (or the same) field.
		{"action=view&ACTION=delete", true},
		{"ACTION=delete", true},
		{"pay_to=ok&pay.to=evil", true},
		{"pay.to=evil", true},
		{"%20pay_to=evil", true},
		{"action.mode=delete", true},
		{"action[mode]=view&action.mode=delete", true},
		{"GRANT_TYPE=authorization_code", true},
		{"Name=a&name=b", true},
		// Bracket keys only some families read alike.
		{"pay[to=evil", true},
		{"action[mode]x=delete", true},
		{"a[0]=view&a[00]=delete", true},
		{"a[]=view&a[0]=delete", true},
		{"a[][k]=1&a[][j]=2", true},
		{"a[b][c][d][e][f][g]=1", true},
		{"a[b][c][d][e][f]=1", false},
		// A control byte in a name (PHP cuts a name at NUL).
		{"action%00x=delete", true},
		{"ok%7F=1", true},
		{"ok%09x=1", true},
		// Unicode case folding: the Kelvin sign and long s fold to k and s; dotless and dotted i are
		// read as i by Java's equalsIgnoreCase.
		{"pay_to=ok&pay_%E2%84%AAey=x&pay_key=y", true},
		{"s=1&%C5%BF=2", true},
		{"act%C4%B1on=delete", true},
		{"act%C4%B0on=delete", true},
	} {
		keys, ok := FormKeys([]byte(c.body), "application/x-www-form-urlencoded")
		if got := ok && KeyProblem(keys, named, false); got != c.want {
			t.Errorf("KeyProblem(%q) = %v", c.body, got)
		}
	}
	// A wildcard reader names every key: any repeat is a problem.
	if keys, _ := FormKeys([]byte("tag=a&tag=b"), "application/x-www-form-urlencoded"); !KeyProblem(keys, nil, true) {
		t.Error("a repeat under a wildcard reader")
	}
	// Multipart field names follow the same rules; a part whose disposition doesn't parse makes the
	// body unreadable.
	mp := func(names ...string) []byte {
		var b strings.Builder
		for _, n := range names {
			b.WriteString("--BB\r\nContent-Disposition: form-data; " + n + "\r\n\r\nv\r\n")
		}
		b.WriteString("--BB--\r\n")
		return []byte(b.String())
	}
	if keys, ok := FormKeys(mp(`name="action"`, `name="action[]"`), "multipart/form-data; boundary=BB"); !ok || !KeyProblem(keys, named, false) {
		t.Errorf("multipart scalar and container: %v %v", keys, ok)
	}
	if _, ok := FormKeys(mp(`name="x"; name="action"`, `name="ok"`), "multipart/form-data; boundary=BB"); ok {
		t.Error("a part naming its field twice was read")
	}
	// Parse doesn't read such a body as fields at all (so a guard reading it blocks): it's no map.
	if v, _ := Parse(mp(`name="x"; name="action"`, `name="ok"`), "multipart/form-data; boundary=BB"); v != nil {
		if _, isMap := v.(map[string]any); isMap {
			t.Errorf("Parse read fields from a body with a part naming its field twice: %v", v)
		}
	}
	// A tab in a quoted multipart name is a control byte too.
	if keys, ok := FormKeys(mp("name=\"act\tion\""), "multipart/form-data; boundary=BB"); ok && !KeyProblem(keys, named, false) {
		t.Errorf("a tab in a part name: %q", keys)
	}
	if k, ok := PathKey("items.0.x"); !ok || k != "items" {
		t.Errorf("PathKey: %q %v", k, ok)
	}
	for _, p := range []string{"", "*.to", "#"} {
		if _, ok := PathKey(p); ok {
			t.Errorf("PathKey(%q) names a key", p)
		}
	}
}

func TestLenientUnescape(t *testing.T) {
	for in, want := range map[string]string{
		"a+b":         "a b",
		"%41%ZZ%42":   "A%ZZB",
		"%2":          "%2",
		"%e2%82%ac":   "€",
		"plain_text1": "plain_text1",
	} {
		if got := LenientUnescape(in); got != want {
			t.Errorf("LenientUnescape(%q) = %q, want %q", in, got, want)
		}
	}
	if v := LenientForm("x=%ZZ;access_token=%61b&c"); v.Get("access_token") != "ab" || v.Get("x") != "%ZZ" || !v.Has("c") {
		t.Errorf("LenientForm: %v", v)
	}
}

// On a body FormProblem passes, the strict reading (ParseForm, the guards') and the lenient one
// (LenientForm, grant detection's) see the same pairs: the proxy refuses the rest where it reads
// forms, so the two never disagree there.
func TestFormReadingsAgree(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []string{"a", "b", "k", "=", "&", ";", "%", "%3B", "%26", "%ZZ", "+", "%41", "1", "[", "]", "[]", "[0]", "[x]", "A", "."}
	checked := 0
	for i := 0; i < 80000; i++ {
		var b strings.Builder
		for n := rng.Intn(12); n >= 0; n-- {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		s := b.String()
		if !LooksLikeForm(s) || FormProblem([]byte(s), "application/x-www-form-urlencoded") {
			continue
		}
		keys, _ := FormKeys([]byte(s), "application/x-www-form-urlencoded")
		if KeyProblem(keys, nil, true) {
			continue
		}
		checked++
		// Nothing ParseForm read was lost: one value per pair (no key overwrote another).
		if n, pairs := leaves(ParseForm(s)), len(keys); n != pairs {
			t.Fatalf("%q: ParseForm kept %d of %d values", s, n, pairs)
		}
		if strings.ContainsAny(s, "[]") {
			continue // bracket keys nest: the flat comparison below is for flat keys
		}
		strict := url.Values{}
		for k, v := range ParseForm(s).(map[string]any) {
			switch x := v.(type) {
			case string:
				strict[k] = []string{x}
			case []any:
				for _, e := range x {
					strict[k] = append(strict[k], fmt.Sprint(e))
				}
			}
		}
		lenient := LenientForm(s)
		for k, vs := range lenient {
			if len(vs) == 0 {
				delete(lenient, k)
			}
		}
		if !reflect.DeepEqual(strict, lenient) {
			t.Fatalf("%q: strict %v, lenient %v", s, strict, lenient)
		}
	}
	if checked < 500 {
		t.Fatalf("only %d bodies checked", checked)
	}
}

// leaves counts a parsed form's values.
func leaves(v any) int {
	switch x := v.(type) {
	case map[string]any:
		n := 0
		for _, e := range x {
			n += leaves(e)
		}
		return n
	case []any:
		n := 0
		for _, e := range x {
			n += leaves(e)
		}
		return n
	case nil:
		return 0
	}
	return 1
}

// TopKeyProblem finds the spellings of a key read beside the query that a family reads as it, and
// leaves other keys alone.
func TestTopKeyProblem(t *testing.T) {
	named, flat := map[string]bool{"action": true, "filter": true}, map[string]bool{"action": true}
	for _, c := range []struct {
		keys []string
		want bool
	}{
		{[]string{"action"}, false},
		{[]string{"action", "action"}, true},
		{[]string{"ACTION"}, true},
		{[]string{"Action"}, true},
		{[]string{"action[]"}, true},
		{[]string{"action "}, true},
		{[]string{" action"}, true},
		{[]string{"action.x"}, true},
		{[]string{"action\x00"}, true},
		{[]string{"filter[env]"}, false},
		{[]string{"FILTER[env]"}, true},
		{[]string{"tags[]", "tags[]", "note"}, false},
		{[]string{"actions"}, false},
	} {
		if got := TopKeyProblem(c.keys, named, flat); got != c.want {
			t.Errorf("TopKeyProblem(%q) = %v, want %v", c.keys, got, c.want)
		}
	}
}

// A query's or form's keys: in order, empty pieces skipped, each before its first "=", decoded
// where it can be, else as written.
func TestPairKeys(t *testing.T) {
	for raw, want := range map[string][]string{
		"":                  nil,
		"&&":                nil,
		"a":                 {"a"},
		"a=1=2&b":           {"a", "b"},
		"a+b=1&%41=2":       {"a b", "A"},
		"%ZZ=1&a=%ZZ&a=2":   {"%ZZ", "a", "a"},
		"x%3Dy=1&%26=2&&c=": {"x=y", "&", "c"},
	} {
		if got := PairKeys(raw); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q", raw, got)
		}
	}
}

// A multipart body's names come from the one read that accepts it: in order, repeats and files
// included; none for a body with no named part or a part that doesn't parse after named ones; and
// a form under a multipart type is still read as a form.
func TestMultipartNames(t *testing.T) {
	ct := "multipart/form-data; boundary=XX"
	part := func(disp, body string) string {
		return "--XX\r\nContent-Disposition: " + disp + "\r\n\r\n" + body + "\r\n"
	}
	for _, c := range []struct {
		name, body string
		want       []string
		ok         bool
	}{
		{"named", part(`form-data; name="a"`, "1") + part(`form-data; name="f"; filename="x.txt"`, "x") + part(`form-data; name="a"`, "2") + "--XX--\r\n",
			[]string{"a", "f", "a"}, true},
		{"unnamed only", part("form-data", "1") + "--XX--\r\n", nil, false},
		{"a bad part after named ones", part(`form-data; name="a"`, "1") + "--XX\r\nContent-Disposition form-data name=b\r\n\r\n2\r\n--XX--\r\n", nil, false},
		{"a form under a multipart type", "a=1&b=2", []string{"a", "b"}, true},
	} {
		got, ok := FormKeys([]byte(c.body), ct)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q %v", c.name, got, ok)
		}
	}
}
