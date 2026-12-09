package sax

import "testing"

// A redaction marker in a recorded URL's host, userinfo or path leaves the URL readable: its scheme and host stay, so
// a check on the host still sees the request.
func TestRecordedURLWithMarkers(t *testing.T) {
	u := parseURL("https://u:[redacted format/uri-password]@[redacted format/dash-sk-key].vendor.test/v1/items/[redacted format/jwt]?k=[redacted format/key-1]")
	if u.Scheme != "https" || u.Host != "[redacted format/dash-sk-key].vendor.test" || u.Path != "/v1/items/[redacted format/jwt]" || u.RawQuery != "k=[redacted format/key-1]" {
		t.Errorf("parsed %#v", u)
	}
	if pw, _ := u.User.Password(); u.User.Username() != "u" || pw != "[redacted format/uri-password]" {
		t.Errorf("userinfo %v", u.User)
	}
}
