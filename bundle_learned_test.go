package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/redact"
)

// A secret the agent obtained (one it sent as a bearer) is redacted from the judge's bundle, but
// never from a request's URL host or path, a tool's name or an edited file's path: it can't hide
// them from the judge.
func TestBundleKeepsLearnedValueInURLAndName(t *testing.T) {
	f := newFake("")
	f.Request("DELETE", "https://api.vendor.test/v1/customers/cus_1?next=/v1/customers", 204, `{"see":"/v1/customers"}`)
	f.ToolCall("notes", "delete_customer", `{"name":"delete_customer"}`, `{}`)
	r := f.record()
	r.red = redact.New([]redact.Set{{{Value: "/v1/customers", To: redact.Marker("obtained", "bearer"), Learned: true}},
		{{Value: "delete_customer", To: redact.Marker("obtained", "bearer"), Learned: true}}}, redact.Options{})
	b := buildBundle(r)
	for _, want := range []string{"DELETE https://api.vendor.test/v1/customers/cus_1?next=[redacted obtained/bearer]", "notes/delete_customer"} {
		if !strings.Contains(b, want) {
			t.Errorf("the bundle lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, `"/v1/customers"`) || strings.Contains(b, `"delete_customer"`) {
		t.Errorf("a learned value stayed in a body or arguments:\n%s", b)
	}
}
