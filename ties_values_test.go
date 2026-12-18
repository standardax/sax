package sax

import (
	"strings"
	"testing"
)

// A value read from the record (the setup's state, a var) ties an exercise request to its input,
// though validate judges the empty record, where it isn't there yet; a count of values, or a
// Format that drops the value, never does.
func TestRecordValuesTieExerciseRequests(t *testing.T) {
	sessions := func(r *Record) Requests {
		return r.Exercise().Requests().Phase(PhaseRequest("portal")).Method("POST").
			To(Host("api.acme.example").Path("/v1/billing_portal/sessions")).OK().WithResp("url", Present())
	}
	for _, tc := range []struct {
		name  string
		value func(r *Record) any
		tied  bool
	}{
		{"the setup's state", func(r *Record) any { return r.State("customer") }, true},
		{"a var", func(r *Record) any { return r.Var("customer") }, true},
		{"a Format that writes it", func(r *Record) any { return Format("cus_%s", r.State("customer")) }, true},
		{"a Format that drops it", func(r *Record) any { return Format("cus_pat%.0s", r.State("customer")) }, false},
		{"a count", func(r *Record) any { return r.Requests().RespAll("id").Count() }, false},
		{"an empty literal", func(r *Record) any { return " " }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := portalCase(true, func(t *T, r *Record) {
				t.Require(sessions(r).WithBody("customer", Eq(tc.value(r))).Exists())
			})
			why := exerciseTies(c, nil, nil)
			if tied := why == ""; tied != tc.tied {
				t.Errorf("tied %v, want %v: %s", tied, tc.tied, why)
			}
			if !tc.tied && !strings.Contains(why, "V-UNCORRELATED") {
				t.Errorf("refusal %q", why)
			}
		})
	}
}
