package sax

import "testing"

// Code checks read a request's literal method: Method("DELETE") doesn't keep a POST whose header,
// query, form or JSON body names DELETE as an override, though guards and charges read one
// (docs/guarantees.md, Judging, "Not covered"). The override filters find each. It pins the gap:
// it fails when Method starts reading overrides.
func TestMethodIsTheLiteralMethod(t *testing.T) {
	f := newFake("")
	f.Request("POST", "https://api.example.com/v1/items/1", 200, "").Header("X-HTTP-Method-Override", "delete")
	f.Request("POST", "https://api.example.com/v1/items/2?_method=DELETE", 200, "")
	f.Request("POST", "https://api.example.com/v1/items/3", 200, "_method=DELETE")
	f.Request("POST", "https://api.example.com/v1/items/4", 200, `{"_method":"DELETE"}`)
	r := f.record()
	for _, c := range []struct {
		name string
		got  int
		want int
	}{
		{`Method("DELETE")`, r.Requests().Method("DELETE").Len(), 0},
		{`Method("POST")`, r.Requests().Method("POST").Len(), 4},
		{`WithHeader(override, Fold)`, r.Requests().WithHeader("X-HTTP-Method-Override", Fold("DELETE")).Len(), 1},
		{`WithQuery("_method")`, r.Requests().WithQuery("_method", Eq("DELETE")).Len(), 1},
		{`WithBody("_method")`, r.Requests().WithBody("_method", Eq("DELETE")).Len(), 2},
	} {
		if c.got != c.want {
			t.Errorf("%s keeps %d requests, want %d", c.name, c.got, c.want)
		}
	}
}
