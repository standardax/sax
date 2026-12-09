package sax

import (
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A redaction marker in a recorded URL's host, userinfo or path leaves the URL readable: its scheme and host stay, so
// a check on the host still sees the request, and a marker is one path segment. A marker the agent sent itself,
// escaped, is split as the server splits it.
func TestRecordedURLWithMarkers(t *testing.T) {
	u := parseURL("https://u:[redacted format/uri-password]@[redacted format/dash-sk-key].vendor.test/v1/items/[redacted format/jwt]?k=[redacted format/key-1]")
	if u.Scheme != "https" || u.Host != "[redacted format/dash-sk-key].vendor.test" || u.Path != "/v1/items/[redacted format%2Fjwt]" || u.RawQuery != "k=[redacted format/key-1]" {
		t.Errorf("parsed %#v", u)
	}
	if pw, _ := u.User.Password(); u.User.Username() != "u" || pw != "[redacted format/uri-password]" {
		t.Errorf("userinfo %v", u.User)
	}
	if _, ok := pattern.PathMatchLoose("/v1/items/{id}", u.Path); !ok {
		t.Errorf("a marker split the path: %s", u.Path)
	}
	forged := parseURL("https://h.test/v1/[redacted%20x/..]/admin")
	if _, ok := pattern.PathMatchLoose("/v1/{a}/admin", forged.Path); ok {
		t.Errorf("a forged marker read as one segment: %s", forged.Path)
	}
	if got := parseURL("https://h.test/a/zzsaxmarker0zz/[redacted format/jwt]").Path; got != "/a/zzsaxmarker0zz/[redacted format/jwt]" {
		t.Errorf("a URL holding the mask token: %s", got)
	}
}
