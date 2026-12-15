package redact

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

const (
	fakeSecret = "whsec_FAKE+9f8e/7d6c=5b4a<39>&2817"
	fakeID     = "client-FAKE-0011223344"
)

// Every encoded form of a value is caught, each becoming the marker.
func TestEveryFormBecomesTheMarker(t *testing.T) {
	r := New([]Set{{{Value: fakeSecret, To: Marker("hooks", "secret")}}}, Options{})
	j, _ := json.Marshal(fakeSecret)
	b := []byte(fakeSecret)
	forms := map[string]string{
		"raw":          fakeSecret,
		"query":        url.QueryEscape(fakeSecret),
		"path":         url.PathEscape(fakeSecret),
		"json":         strings.Trim(string(j), `"`),
		"json no html": jsonEscape(fakeSecret, false),
		"json \\/":     strings.ReplaceAll(strings.Trim(string(j), `"`), "/", `\/`),
		"lower query":  lowerHex(url.QueryEscape(fakeSecret)),
		"lower path":   lowerHex(url.PathEscape(fakeSecret)),
		"std base64":   base64.StdEncoding.EncodeToString(b),
		"raw base64":   base64.RawStdEncoding.EncodeToString(b),
		"url base64":   base64.URLEncoding.EncodeToString(b),
		"rawurl b64":   base64.RawURLEncoding.EncodeToString(b),
	}
	for name, f := range forms {
		out := r.String("x " + f + " y")
		if out != "x [redacted hooks/secret] y" {
			t.Errorf("%s: %q", name, out)
		}
	}
}

// With Encoded, the stand-in takes the value's encoding (the proxy's placeholders).
func TestEncodedStandIns(t *testing.T) {
	ph := "whsec_PH00+0000/0000=0000<00>&0000"
	r := New([]Set{{{Value: fakeSecret, To: ph}}}, Options{Encoded: true})
	if got := r.String(url.QueryEscape(fakeSecret)); got != url.QueryEscape(ph) {
		t.Errorf("query: %q", got)
	}
	if got := r.String(base64.StdEncoding.EncodeToString([]byte(fakeSecret))); got != base64.StdEncoding.EncodeToString([]byte(ph)) {
		t.Errorf("base64: %q", got)
	}
	if got := r.String(strings.ReplaceAll(fakeSecret, "/", `\/`)); got != strings.ReplaceAll(jsonEscape(ph, false), "/", `\/`) {
		t.Errorf("json \\/: %q", got)
	}
	if got := r.String(lowerHex(url.QueryEscape(fakeSecret))); got != lowerHex(url.QueryEscape(ph)) {
		t.Errorf("lowercase query: %q", got)
	}
	// lowerHex touches only an escape's two hex digits.
	if got := lowerHex("AB%2FCD%3d%E"); got != "AB%2fCD%3d%E" {
		t.Errorf("lowerHex: %q", got)
	}
}

// Two parts of a set are caught as a Basic pair, in any base64, and a known part paired with an
// unknown one is caught inside "Basic ...".
func TestBasicPairs(t *testing.T) {
	r := New([]Set{{{Value: fakeID, To: "[id]"}, {Value: fakeSecret, To: "[secret]"}}}, Options{})
	pair := fakeID + ":" + fakeSecret
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		out := r.String("token=" + enc.EncodeToString([]byte(pair)))
		if strings.Contains(out, enc.EncodeToString([]byte(pair))) || !strings.Contains(out, "[id]:[secret]") {
			t.Errorf("pair: %q", out)
		}
	}
	other := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("someone-else:"+fakeSecret))
	out := r.String(other)
	dec, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(out, "Authorization: Basic "))
	if string(dec) != "someone-else:[secret]" {
		t.Errorf("basic with an unknown user: %q (%q)", out, dec)
	}
}

func TestShortValuesAreLeftAlone(t *testing.T) {
	r := Strings([]string{"short12"}, "", Options{})
	if got := r.String("a short12 b"); got != "a short12 b" {
		t.Fatalf("%q", got)
	}
	if len(r.Forms()) != 0 {
		t.Fatalf("forms %v", r.Forms())
	}
}

func TestKeyShaped(t *testing.T) {
	r := Strings([]string{"sk-ant-FAKEKEY-000000000000"}, "", Options{KeyShaped: true})
	got := r.String("bad key sk-ant-FAKEKEY-000000000000, also sk-proj-FAKE1234567 and sk-ab")
	if got != "bad key [redacted], also [redacted] and sk-ab" {
		t.Fatalf("%q", got)
	}
	if Strings(nil, "", Options{}).String("sk-proj-FAKE1234567") != "sk-proj-FAKE1234567" {
		t.Fatal("key-shaped text is replaced only when asked")
	}
}

// A body cut in the middle of a value loses the tail that starts it.
func TestTrimPartial(t *testing.T) {
	r := Strings([]string{fakeSecret}, "", Options{})
	cut := []byte("prefix " + fakeSecret[:10])
	if got := string(r.TrimPartial(cut)); got != "prefix " {
		t.Fatalf("%q", got)
	}
	if got := string(r.TrimPartial([]byte("prefix wh"))); got != "prefix wh" {
		t.Fatalf("fewer than PartialMin bytes are kept: %q", got)
	}
}

// TrimPartial on a long value (a kilobytes-long token) finds its cut tail, quickly: it doesn't copy
// the value for each length it tries.
func TestTrimPartialLongValue(t *testing.T) {
	long := "tok_" + strings.Repeat("abcdefghij", 800)
	r := Strings([]string{long}, "", Options{})
	cut := []byte("prefix " + long[:5000])
	if got := string(r.TrimPartial(cut)); got != "prefix " {
		t.Fatalf("%d bytes left", len(got))
	}
	if n := testing.AllocsPerRun(5, func() { r.TrimPartial([]byte("no value here at all")) }); n > 2 {
		t.Errorf("%v allocations per call", n)
	}
}

func TestMarkerRE(t *testing.T) {
	if !MarkerRE.MatchString(Marker("acme-sandbox", "client_secret")) {
		t.Fatal("MarkerRE doesn't match a marker")
	}
	if MarkerRE.MatchString("[redacted]") || MarkerRE.MatchString("[redacted the rest]") {
		t.Fatal("MarkerRE matches what isn't a marker")
	}
}

// KeyShapedRE knows the common vendors' key shapes; ordinary words and IDs don't match.
func TestKeyShapedVendors(t *testing.T) {
	for _, k := range []string{"sk-proj-FAKE0000", "sk_live_FAKE00000000", "rk_test_FAKE00000000", "xoxb-0000-FAKE",
		"ghp_FAKE0000000000000000000000000000", "AKIAFAKE000000000000"} {
		if !KeyShapedRE.MatchString("err: " + k + " rejected") {
			t.Errorf("%s isn't key-shaped", k)
		}
	}
	for _, s := range []string{"task-runner", "risk-free", "AKIA", "ghp_short", "desk-lamp sk-"} {
		if KeyShapedRE.MatchString(s) {
			t.Errorf("%q matched", s)
		}
	}
}

// Basic credentials are redacted inside however they're sent: unpadded base64 (a single key
// as "key:" often is), several spaces or a tab after the scheme, any case.
func TestBasicUnpaddedAndSpacing(t *testing.T) {
	const key = "sk_live_UNPADDED0123456789"
	r := New([]Set{{{Value: key, To: "PH_KEY"}}}, Options{})
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		for _, user := range []string{key + ":", key + ":x", "u:" + key} {
			b64 := enc.EncodeToString([]byte(user))
			for _, pfx := range []string{"Basic ", "basic  ", "BASIC\t", "Basic \t "} {
				out := r.String("Authorization: " + pfx + b64 + "\n")
				if strings.Contains(out, b64) {
					t.Errorf("%q %q: not redacted: %q", pfx, user, out)
				}
				fields := strings.Fields(out)
				dec, _, ok := DecodeBasic(fields[len(fields)-1])
				if !ok || strings.Contains(string(dec), key) || !strings.Contains(string(dec), "PH_KEY") {
					t.Errorf("%q %q: re-encoded as %q (%q)", pfx, user, out, dec)
				}
			}
		}
	}
}

// URIs' passwords are redacted after the values (Options.URIPasswords, for messages); placeholders and
// substitutes (Keep), markers and a template's stand-ins stay.
func TestURIPasswords(t *testing.T) {
	r := New([]Set{{{Value: "sk_test_madeUpRealValue0001", To: "[redacted api/key]"}}}, Options{
		URIPasswords: true, Keep: []string{"sk_test_placeholder00001", "npg_placeholder0001"}})
	for in, want := range map[string]string{
		"psql 'postgresql://db_owner:dbA1b2C3d4E5f6@db-1.vendor.test/db?sslmode=require'": "psql 'postgresql://db_owner:[redacted]@db-1.vendor.test/db?sslmode=require'",
		"DATABASE_URL=postgres://app:hunter2hunter2@db.example.com:5432/app":              "DATABASE_URL=postgres://app:[redacted]@db.example.com:5432/app",
		`{"uri":"postgresql:\/\/u:s3cretpass@h\/d","next":"x@y"}`:                         `{"uri":"postgresql:\/\/u:[redacted]@h\/d","next":"x@y"}`,
		`{"a":"redis://:p4ssw0rdp4ss@cache:6379","b":"z@q"}`:                              `{"a":"redis://:[redacted]@cache:6379","b":"z@q"}`,
		"smtp://user:pw@smtp.vendor.test:2525":                                            "smtp://user:[redacted]@smtp.vendor.test:2525",
		// Stand-ins, placeholders and markers stay; so does an address that isn't a URI.
		"postgres://app:${PGPASSWORD}@h/app postgres://app:{{.password}}@h postgres://app:****@h": "postgres://app:${PGPASSWORD}@h/app postgres://app:{{.password}}@h postgres://app:****@h",
		"postgres://app:npg_placeholder0001@h/app":                                                "postgres://app:npg_placeholder0001@h/app",
		"key sk_test_placeholder00001 and sk_test_madeUpRealValue0001":                            "key sk_test_placeholder00001 and [redacted api/key]",
		"mail ada@example.com, git@github.com:org/repo.git":                                       "mail ada@example.com, git@github.com:org/repo.git",
	} {
		if got := r.String(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
	if !r.HasRules() || New(nil, Options{}).HasRules() {
		t.Error("HasRules")
	}
	if got := URIPasswordsIn("a postgresql://u:npg_A1b2C3d4E5f6@h and https://x:${T}@y"); len(got) != 1 || got[0] != "npg_A1b2C3d4E5f6" {
		t.Errorf("URIPasswordsIn: %q", got)
	}
}

// A value that is itself valid base64 (hex or alphanumeric, its length not 4k+1) after "Basic "
// is redacted raw: its decoding holds nothing, but the value itself is a secret.
func TestMapBasicRedactsARawValue(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef" // made up; decodes as base64
	if _, _, ok := DecodeBasic(key); !ok {
		t.Fatal("the key should decode as base64")
	}
	r := New([]Set{{{Value: key, To: "PH_KEY"}}}, Options{})
	for _, v := range []string{"Basic " + key, "basic\t" + key} {
		if got := MapBasic(v, r.String); strings.Contains(got, key) || !strings.Contains(got, "PH_KEY") {
			t.Errorf("%q: %q", v, got)
		}
	}
	// Credentials whose decoding holds the value are still re-encoded.
	enc := "Basic " + base64.StdEncoding.EncodeToString([]byte(key+":"))
	got := MapBasic(enc, r.String)
	dec, _, _ := DecodeBasic(strings.TrimPrefix(got, "Basic "))
	if string(dec) != "PH_KEY:" {
		t.Errorf("encoded: %q (%q)", got, dec)
	}
	// Nothing to redact: unchanged.
	if v := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p")); MapBasic(v, r.String) != v {
		t.Errorf("changed %q", v)
	}
}

// A value inside a longer base64 text (a JSON blob, a token, Basic without its prefix) is
// redacted at each of the three byte alignments, in both alphabets, and before or after other
// bytes; a blob without the value is left as it came.
func TestBase64AtEveryAlignment(t *testing.T) {
	r := New([]Set{{{Value: fakeSecret, To: Marker("hooks", "secret")}}}, Options{})
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		for off := 0; off < 6; off++ {
			for tail := 0; tail < 3; tail++ {
				blob := []byte(strings.Repeat("{", off) + fakeSecret + strings.Repeat("}", tail+1))
				in := enc.EncodeToString(blob)
				out := r.String("x " + in + " y")
				if out == "x "+in+" y" {
					t.Errorf("offset %d, tail %d: not redacted: %s", off, tail, in)
					continue
				}
				// What's left decodes to no copy of the value, at any alignment.
				for cut := 0; cut < 4; cut++ {
					rest := strings.TrimSuffix(strings.TrimPrefix(out, "x "), " y")
					if cut < len(rest) {
						if d, err := enc.DecodeString(rest[cut:]); err == nil && strings.Contains(string(d), fakeSecret) {
							t.Errorf("offset %d: %q still decodes to the value", off, out)
						}
					}
				}
			}
		}
	}
	for _, s := range []string{":" + fakeSecret, fakeSecret + ":", "user:" + fakeSecret} {
		if in := base64.StdEncoding.EncodeToString([]byte(s)); r.String(in) == in {
			t.Errorf("Basic-shaped %q without its prefix: not redacted", s)
		}
	}
	clean := base64.StdEncoding.EncodeToString([]byte(`{"a":"nothing secret here, just a longer blob of json text"}`))
	if r.String(clean) != clean {
		t.Errorf("a blob without the value changed: %q", r.String(clean))
	}
	if forms := Base64Forms(fakeSecret); len(forms) <= 4 {
		t.Errorf("Base64Forms: %q", forms)
	}
}

// A URI's real password is redacted whatever character it starts with; a stand-in is known by
// its whole shape.
func TestURIPasswordsBySyntax(t *testing.T) {
	for _, pw := range []string{"%21SecretPass99", "$uperSecret123", "[notAMarker", "{halfBrace99", "%41bc123456"} {
		in := "postgresql://user:" + pw + "@db.example/x"
		if out := URIPasswords(in, nil); strings.Contains(out, pw) {
			t.Errorf("%q kept: %q", pw, out)
		}
		if got := URIPasswordsIn(in); len(got) != 1 || got[0] != pw {
			t.Errorf("%q listed as %q", pw, got)
		}
	}
	for _, pw := range []string{"$PASSWORD", "${DB_PASSWORD}", "{password}", "{{password}}", "<password>", "%s", "%(pw)s", "[redacted]", "****", "xxxxxx"} {
		in := "postgresql://user:" + pw + "@db.example/x"
		if out := URIPasswords(in, nil); out != in {
			t.Errorf("stand-in %q changed: %q", pw, out)
		}
		if !detect.StandIn(pw) {
			t.Errorf("detect.StandIn(%q) false", pw)
		}
	}
}

// A pattern or URI match that holds a Keep value and more besides is a real value, redacted; one
// within a Keep value stays.
func TestKeptOnlyWithinKeep(t *testing.T) {
	r := New(nil, Options{URIPasswords: true, Keep: []string{"phpass12"}})
	if got := r.String("pg://u:REALphpass12XYZ@h/"); got != "pg://u:[redacted]@h/" {
		t.Errorf("a password holding a placeholder: %q", got)
	}
	if got := r.String("pg://u:phpass12@h/"); got != "pg://u:phpass12@h/" {
		t.Errorf("the placeholder itself: %q", got)
	}
}

// Words shaped like sk-<lowercase words> aren't keys; keys and masked keys are.
func TestKeyShapedNeedsAKeyCharacter(t *testing.T) {
	for s, want := range map[string]bool{
		"sk-learn-docs": false, "rk-dev-notes": false, "pk-abc": false,
		"sk-ant-api03-AbCdEf123456": true, "sk-proj-a1b2c3d4": true, "sk-***...wxyz": true,
		"sk-1abcde": true, "sk-abcde1": true, "sk-abcdefg9h": true, "sk-a1": false, "sk-proj-secretsecretsecret": true, "sk-learn-documentation": false,
	} {
		if got := KeyShapedRE.MatchString(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}

// MapBasic keeps what follows the credential.
func TestMapBasicKeepsTrailingSpace(t *testing.T) {
	const real = "user:madeUpBasicPw01"
	enc := base64.StdEncoding.EncodeToString([]byte(real))
	got := MapBasic("Basic "+enc+"  ", func(s string) string { return strings.ReplaceAll(s, "madeUpBasicPw01", "placeholder0001") })
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:placeholder0001")) + "  "
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A URI's password is kept only when it is a Keep value exactly, never because a
// placeholder happens to contain it.
func TestURIPasswordKeptOnlyExactly(t *testing.T) {
	r := New(nil, Options{URIPasswords: true, Keep: []string{"ph_db_password_00001"}})
	if got := r.String("postgres://u:00001@db/x"); strings.Contains(got, "00001@") {
		t.Errorf("a password inside a placeholder was kept: %s", got)
	}
	if got := r.String("postgres://u:ph_db_password_00001@db/x"); !strings.Contains(got, "ph_db_password_00001") {
		t.Errorf("the placeholder itself was redacted: %s", got)
	}
}

// With OwnBase64 a value's base64 is only its own four encodings: inside a longer base64 text at
// an offset they don't line up with, it's left alone (the proxy's echo shield); its own base64 and
// Basic with its prefix are still replaced. Without it, every alignment is.
func TestOwnBase64(t *testing.T) {
	const v, to = "REALVALUE-0123456789x", "placeholder-00000000x"
	own := New([]Set{{{Value: v, To: to}}}, Options{Encoded: true, OwnBase64: true})
	all := New([]Set{{{Value: v, To: to}}}, Options{Encoded: true})
	for off := 1; off < 3; off++ {
		blob := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("{", off) + `"k":"` + v + `"}`))
		if (len(`"k":"`)+off)%3 == 0 {
			continue
		}
		if got := own.String(blob); got != blob {
			t.Errorf("offset %d: OwnBase64 rewrote the blob", off)
		}
		if got := all.String(blob); got == blob {
			t.Errorf("offset %d: every alignment should rewrite the blob", off)
		}
	}
	for _, s := range []string{base64.StdEncoding.EncodeToString([]byte(v)), "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+v))} {
		if got := own.String(s); strings.Contains(got, s) || got == s {
			t.Errorf("OwnBase64 should still replace %q", s)
		}
	}
}

// Spans finds every form String replaces, leftmost and longest first, and only those.
func TestSpans(t *testing.T) {
	const v = "made-up-secret-42"
	r := New([]Set{{{Value: v, To: "[x]"}}}, Options{})
	enc := base64.StdEncoding.EncodeToString([]byte(v))
	s := "a " + v + " b " + enc + " c"
	sp := r.Spans(s)
	if len(sp) != 2 || s[sp[0][0]:sp[0][1]] != v || s[sp[1][0]:sp[1][1]] != enc {
		t.Fatalf("spans %v of %q", sp, s)
	}
	if got := r.String(s); got != "a [x] b [x] c" {
		t.Fatalf("String: %q", got)
	}
	if sp := r.Spans("nothing here"); len(sp) != 0 {
		t.Fatalf("spans in clean text: %v", sp)
	}
	var nilR *Redactor
	if nilR.Spans(s) != nil {
		t.Fatal("a nil Redactor found spans")
	}
}

// At each offset the longest form is the span: a value that's the start of another doesn't split it.
func TestSpansLongestFirst(t *testing.T) {
	r := New([]Set{{{Value: "made-up-key"}}, {{Value: "made-up-key-longer"}}}, Options{})
	s := "x made-up-key-longer y made-up-key z"
	sp := r.Spans(s)
	if len(sp) != 2 || s[sp[0][0]:sp[0][1]] != "made-up-key-longer" || s[sp[1][0]:sp[1][1]] != "made-up-key" {
		t.Fatalf("spans %v", sp)
	}
}
