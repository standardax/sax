package detect

import "testing"

// A loud finding names the candidate's own slot: a body's member is a field named by its member, not the position.
func TestLoudFindingNamesItsSlot(t *testing.T) {
	random := key("", 32)
	s := &Set{Slots: []Detector{&Slots{}}}
	got, fs := s.Redact(`{"data":{"api_key":"`+random+`"},"id":"k_1"}`, Position{Where: Body, Host: "api.example.test", Loud: true})
	if got != `{"data":{"api_key":"[redacted unrecognized/api_key]"},"id":"k_1"}` {
		t.Errorf("redacted %s", got)
	}
	if len(fs) != 1 || fs[0].Where != Field || fs[0].Name != "api_key" || fs[0].Host != "api.example.test" || fs[0].Length != 32 {
		t.Errorf("findings %+v", fs)
	}
	if _, fs := s.Redact("client_secret="+random, Position{Where: Form, Loud: true}); len(fs) != 1 || fs[0].Where != Field || fs[0].Name != "client_secret" {
		t.Errorf("form findings %+v", fs)
	}
}
