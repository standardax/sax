package detect

import "testing"

// Slots apply only in structured places: free text (a command, a transcript, a file, a text body) finds none, so an
// unformatted secret typed there stays (Not covered); a URL's query and fragment values and its random userinfo user
// are read whole, as structured places.
func TestSlotsOnlyInStructuredPlaces(t *testing.T) {
	tok := key("", 20)
	s := &Slots{}
	for _, in := range []string{
		`curl -H "Authorization: Bearer ` + tok + `" https://api.example.test/x`,
		"X-Api-Key: " + tok,
		"export GH_TOKEN=" + tok,
		`{"api_key": "` + tok + `"}`,
		"tool --api-key=" + tok,
		"curl -u admin:s3cretPassw0rd https://api.example.test",
		"GET https://api.example.test/v1?api_key=" + tok,
	} {
		if got := slotRedact(t, s, in, Position{}); got != in {
			t.Errorf("free text %q became %q", in, got)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"https://api.example.test/v1?api_key=abcdefgh;12345678&page=2", "https://api.example.test/v1?api_key=[redacted slot/api_key]&page=2"},
		{"https://app.example.test/cb#access_token=" + tok + "&state=x", "https://app.example.test/cb#access_token=[redacted slot/access_token]&state=x"},
		{"https://" + tok + "@api.example.test/", "https://[redacted slot/userinfo]@api.example.test/"},
		{"https://admin@api.example.test/?key=" + tok, "https://admin@api.example.test/?key=" + tok},
	} {
		if got := slotRedact(t, s, c.in, Position{Where: URL}); got != c.want {
			t.Errorf("URL %q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// A host-scoped format applies to a URL's query values at that host. In free text, which has no host, a host-only
// format (it has a fixed prefix) applies wherever it matches; a path-scoped one (no prefix) never does.
func TestScopedFormatsInURLsAndFreeText(t *testing.T) {
	v24 := key("", 24)
	c := Config{Formats: []Format{
		{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.example.test"},
		{Name: "hook-path", Pattern: `[A-Za-z0-9]{24}`, In: []string{"path"}, Host: "hooks.example.test"},
	}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	set := &Set{Registered: []Detector{c.Detector()}, Slots: []Detector{c.Slots(nil)}}
	for _, cs := range []struct {
		at       Position
		in, want string
	}{
		{Position{Where: URL}, "https://hooks.example.test/x?s=hk_" + v24, "https://hooks.example.test/x?s=[redacted format/hook-secret]"},
		{Position{Where: URL}, "https://other.example.test/x?s=hk_" + v24, "https://other.example.test/x?s=hk_" + v24},
		{Position{}, "curl -d s=hk_" + v24 + " https://hooks.example.test/in/" + v24, "curl -d s=[redacted format/hook-secret] https://hooks.example.test/in/" + v24},
	} {
		if got, _ := set.Redact(cs.in, cs.at); got != cs.want {
			t.Errorf("%v %q:\n got %q\nwant %q", cs.at, cs.in, got, cs.want)
		}
	}
}

// A host-scoped format applies to all of its host's text: a body that isn't one JSON document (text, XML, JSON Lines,
// one cut short), a form, a path segment; never another host's.
func TestHostScopedFormatInItsBodies(t *testing.T) {
	hk := "hk_" + key("", 24)
	c := Config{Formats: []Format{{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.example.test"}}}
	set := &Set{Registered: []Detector{c.Detector()}, Slots: []Detector{c.Slots(nil)}}
	const marker = "[redacted format/hook-secret]"
	for _, cs := range []struct {
		at       Position
		in, want string
	}{
		{Position{Where: Body, Host: "hooks.example.test"}, "secret: " + hk, "secret: " + marker},
		{Position{Where: Body, Host: "hooks.example.test"}, "<s>" + hk + "</s>", "<s>" + marker + "</s>"},
		{Position{Where: Body, Host: "hooks.example.test"}, `{"a":1}` + "\n" + `{"s":"` + hk + `"}`, `{"a":1}` + "\n" + `{"s":"` + marker + `"}`},
		{Position{Where: Body, Host: "hooks.example.test"}, `{"s":"` + hk, `{"s":"` + marker},
		{Position{Where: Form, Host: "hooks.example.test"}, "note=x+" + hk, "note=x+" + marker},
		{Position{Where: URL}, "https://hooks.example.test/in/" + hk + "/x", "https://hooks.example.test/in/" + marker + "/x"},
		{Position{Where: URL}, "http://hooks.example.test.:9999/in/" + hk, "http://hooks.example.test.:9999/in/" + marker},
		{Position{Where: URL}, "https://" + hk + "@hooks.example.test/x?" + hk + "#" + hk, "https://" + marker + "@hooks.example.test/x?" + marker + "#" + marker},
		{Position{Where: Body, Host: "other.example.test"}, "secret: " + hk, "secret: " + hk},
		{Position{Where: Form, Host: "other.example.test"}, "note=x+" + hk, "note=x+" + hk},
		{Position{Where: URL}, "https://other.example.test/in/" + hk + "/x", "https://other.example.test/in/" + hk + "/x"},
	} {
		if got, _ := set.Redact(cs.in, cs.at); got != cs.want {
			t.Errorf("%v %q:\n got %q\nwant %q", cs.at, cs.in, got, cs.want)
		}
	}
}
