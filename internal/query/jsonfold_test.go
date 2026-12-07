package query

import (
	"strings"
	"testing"
)

func TestJSONKeyProblem(t *testing.T) {
	named := map[string]bool{"action": true, "items": true, "grant_type": true, "query": true, "role": true, "amount": true}
	leaves := map[string]bool{"action": true, "amount": true}
	for _, c := range []struct {
		body string
		want bool
	}{
		// Bypasses: a case-insensitive binder reads these as named keys.
		{`{"ACTION":"delete"}`, true},
		{`{"action":"view","Action":"delete"}`, true},
		{`{"items":[{"ok":1},{"ACTION":"delete"}]}`, true},
		{`{"GRANT_TYPE":"authorization_code"}`, true},
		{`{"QUERY":"mutation{x}"}`, true},
		{`{"actıon":"delete"}`, true},         // dotless i
		{`{"ACTİON":"delete"}`, true},         // dotted I
		{`{"x":{"ſcope":1,"scope":2}}`, true}, // long s folds to s: a collision
		{`{"items":[{"Role":"admin"}]}`, true},
		{`{"a":{"Id":1,"id":2}}`, true},
		// Numbers a decimal reader reads otherwise, at a compared key.
		{`{"amount":9007199254740993}`, true},
		{`{"amount":-9007199254740993}`, true},
		{`{"amount":1e400}`, true},
		{`{"amount":1e-400}`, true},
		{`{"amount":0.000e5}`, false},
		{`{"amount":1.1000000001e-320}`, true},
		{`{"items":[{"action":"x","amount":[1,9007199254740993]}]}`, true},
		// Normal SDK bodies pass.
		{`{"action":"view","customerId":"cus_1","Metadata":{"OrderID":"7"}}`, false},
		{`{"amount":0.1,"price":19.99,"id":123456789012,"ratio":0.30000000000000004,"pi":3.141592653589793}`, false},
		{`{"amount":1e23}`, false},
		{`{"amount":9007199254740992}`, false},
		{`{"other":9007199254740993}`, false}, // not a compared key
		{`{"items":[{"action":"x","Quantity":2},{"action":"y","Quantity":3}]}`, false},
		{`{"model":"gpt","messages":[{"role":"user","content":"Hi"}],"temperature":0.7}`, false},
		{`{"channel":"C1","text":"hi","blocks":[{"type":"section"}]}`, false},
		{`[{"jsonrpc":"2.0","method":"x","id":1}]`, false},
		{`not json`, false},
	} {
		if got := JSONKeyProblem([]byte(c.body), named, leaves); got != c.want {
			t.Errorf("JSONKeyProblem(%s) = %v", c.body, got)
		}
	}
	if k := PathKeys("items.#(role==admin).id"); len(k) != 3 || k[0] != "items" || k[1] != "role" || k[2] != "id" {
		t.Errorf("PathKeys: %v", k)
	}
	for path, want := range map[string]string{
		"items.0.amount":         "amount",
		"items.*":                "items",
		"a.items.*.*":            "items",
		"items.#(n>5)":           "n",
		"items.#(a.price>=1)":    "price",
		"ids.#(>100)":            "ids",
		"orders.#(total>100).id": "total id",
		"ids.0":                  "0 ids",
		"items.#":                "",
		"items.#(n>5).#":         "n",
		"*":                      "",
		"":                       "",
	} {
		if got := strings.Join(PathLeaves(path), " "); got != want {
			t.Errorf("PathLeaves(%q): %q, want %q", path, got, want)
		}
	}
}

func TestNumberLossy(t *testing.T) {
	for lit, want := range map[string]bool{
		"0": false, "-0": false, "0.0": false, "1": false, "1.0": false, "0.1": false, "19.99": false,
		"0.3333333333333333": false, "0.30000000000000004": false, "123456789012": false,
		"9007199254740992": false, "9007199254740993": true, "1e23": false, "1e400": true,
		"1e-400": true, "1.1000000001e-320": true, "0.00000000000000000000000001e-400": true,
		"1.0000000000000001": true,
	} {
		if got := NumberLossy(lit); got != want {
			t.Errorf("NumberLossy(%s) = %v", lit, got)
		}
	}
}

// GraphQL fields carrying JSON in a form, and ?variables=, with a key a binder reads otherwise
// aren't read: a GraphQL guard blocks them.
func TestGraphQLEmbeddedJSONKeys(t *testing.T) {
	const form = "application/x-www-form-urlencoded"
	for _, c := range []struct {
		body string
		read bool
	}{
		{"query=" + "mutation%7Bx%7D", true},
		{"query=q&variables=%7B%22a%22%3A1%7D", true},
		{"query=q&variables=%7B%22a%22%3A1%2C%22A%22%3A2%7D", false},
		{"query=q&extensions=%7B%22PERSISTEDQUERY%22%3A%7B%7D%7D", false},
		{"operations=%7B%22QUERY%22%3A%22mutation%7Bx%7D%22%7D", false},
	} {
		b, gql := GraphQLFormBody([]byte(c.body), form)
		if !gql || (b != nil) != c.read {
			t.Errorf("GraphQLFormBody(%q) = %s, %v", c.body, b, gql)
		}
	}
}
