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
