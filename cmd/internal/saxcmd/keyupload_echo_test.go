package saxcmd

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// S3-SA3-2: a key pasted as --env is never printed back: refused when it looks like a key, and every
// message names --env only when it is a variable's name as people write one. Made-up values.
func TestKeyUploadEnvNeverEchoed(t *testing.T) {
	link := "https://share.standardax.com/keys/" + testKeyID + "/abcdefghijklmnopqrstuvwx"
	unset := func(string) string { return "" }
	for _, pasted := range []string{
		"FAKE_not_a_real_key_0123456789abcdef", // the sweep's proof: passes the name check
		"sk_test_abcdef1234567890",
		"A1B2C3D4E5F6G7H8J9K0",
		"re_aBcDeFgHiJk", // mixed case, short parts: not refused, but never printed
		"sk_test_abcdef1",
		"key_9a8b7c6d_5e4f3a2b_1c0d9e8f",
		"AbCdEfGhIjKlMnOp",
	} {
		var out, errb bytes.Buffer
		if code := keyUpload(context.Background(), testKeyID, pasted, link, "test", false, unset, &out, &errb); code != 2 {
			t.Errorf("%s: exit %d", pasted, code)
		}
		if strings.Contains(out.String()+errb.String(), pasted) {
			t.Errorf("the pasted value was printed: %q", errb.String())
		}
	}
	// A variable's name is still named, live or prod in it or not.
	for _, name := range []string{"ACME_TEST_KEY", "ACME_LIVE_KEY", "STRIPE_PROD_KEY", "AWS_SECRET_ACCESS_KEY"} {
		var out, errb bytes.Buffer
		keyUpload(context.Background(), testKeyID, name, link, "test", false, unset, &out, &errb)
		if !strings.Contains(errb.String(), "$"+name+" is empty or unset") {
			t.Errorf("%s: %q", name, errb.String())
		}
	}
	// A long upper-case name isn't refused (shown by its length).
	var out, errb bytes.Buffer
	keyUpload(context.Background(), testKeyID, "CLOUDFLAREAPITOKEN_X", link, "test", false, unset, &out, &errb)
	if strings.Contains(errb.String(), "looks like a key") {
		t.Errorf("a long upper-case name refused: %q", errb.String())
	}
	out.Reset()
	errb.Reset()
	keyUpload(context.Background(), testKeyID, "FAKE_not_a_real_key_0123456789abcdef", link, "test", false, unset, &out, &errb)
	if !strings.Contains(errb.String(), "looks like a key") {
		t.Errorf("a key-shaped --env isn't refused as one: %q", errb.String())
	}
}

// The flag parser's errors carry argv: printed only for a known flag without its value or a short unknown name.
func TestKeyUploadFlagErrorsNeverEchoed(t *testing.T) {
	key := "re_aBcDeFgHiJk12345"
	for _, args := range [][]string{
		{"key", "upload", "--" + key},
		{"key", "upload", "--via-proxy=" + key},
		{"key", "upload", "---" + key},
		{"key", key},
		{"key", "abc123def456ghi"},
		{"key", "abcdefghijklmnopqrst"},
		{"key", "xyzabcdefghi"},
	} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
		if strings.Contains(out.String()+errb.String(), args[len(args)-1][3:]) {
			t.Errorf("%v: printed: %q", args, errb.String())
		}
	}
	var out, errb bytes.Buffer
	run(context.Background(), []string{"key", "upload", "--env"}, &out, &errb)
	if !strings.Contains(errb.String(), "flag needs an argument: -env") {
		t.Errorf("a flag without its value: %q", errb.String())
	}
	errb.Reset()
	run(context.Background(), []string{"key", "upload", "--abcdefghijkl"}, &out, &errb)
	if strings.Contains(errb.String(), "abcdefghijkl") || !strings.Contains(errb.String(), "not shown") {
		t.Errorf("an unknown flag: %q", errb.String())
	}
}

// The JSON envelope's command line never repeats a word after `key` that could be a key (S3-SA3-2, fresh review).
func TestKeyLineShownWithoutTheKey(t *testing.T) {
	key := "re_aBcDeFgHiJk12345"
	for _, args := range [][]string{
		{"--format", "json", "key", key},
		{"--format", "json", "key", "upload", key},
		{"--format", "json", "key", "upload", "--nope=" + key},
		{"--format", "json", "key", "upload", "--via-proxy=" + key},
		{"--format", "json", "key", "upload", "--test", key},
		{"--format", "json", "key", "upload", "--env", key},
		{"--format", "json", "key", "upload", "--env=FAKE_NOT_A_REAL_KEY_0123456789ABCDEF"},
	} {
		var out, errb bytes.Buffer
		run(context.Background(), args, &out, &errb)
		if o := out.String() + errb.String(); strings.Contains(o, key) || strings.Contains(o, "0123456789ABCDEF") {
			t.Errorf("%v printed the key:\n%s%s", args, out.String(), errb.String())
		}
	}
	if got := shownLineAs("sax", []string{"key", "upload", "--env", "ACME_TEST_KEY", "--class", "test"}); !strings.Contains(got, "--env ACME_TEST_KEY") {
		t.Errorf("a variable's name: %s", got)
	}
}
