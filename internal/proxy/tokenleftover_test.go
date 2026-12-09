package proxy

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/query"
)

// TestLeftoverTokenTextFailsClosed: on the careful paths (a token URL's success and error, a likely
// grant's, a secret-bearing request's and an unread POST's success), text sax doesn't read as a
// field it substitutes that still uses a token's name as a key (before "=" or a quoted ":") fails
// closed: a second token there would reach the agent raw. Prose that only mentions a token passes.
func TestLeftoverTokenTextFailsClosed(t *testing.T) {
	const js, form, text = "application/json", "application/x-www-form-urlencoded", "text/plain"
	tok := `{"access_token":"` + mxAT + `","token_type":"Bearer"}`
	refused := []mxFixture{
		// A second token on another line, or inside a form value.
		{"a token on the next line", text, "", "access_token=" + mxAT + "&token_type=bearer\nrefresh_token=" + mxRT},
		{"a token on the next line, no token_type", text, "", "access_token=" + mxAT + "\nrefresh_token=" + mxRT},
		{"JSON in a form value", text, "", "access_token=" + mxAT + `&token_type=bearer&x={"refresh_token":"` + mxRT + `"}`},
		{"JSON in a form value, escaped", form, "", "access_token=" + mxAT + "&x=%7B%22refresh_token%22%3A%22" + mxRT + "%22%7D"},
		{"an escaped name on the next line", text, "", "access_token=" + mxAT + "&token_type=bearer\nrefresh%5Ftoken=" + mxRT},
		{"a space before the =", text, "", "access_token = " + mxAT},
		{"a \\u escape in a token name", text, "", `refresh_t\u006fken=` + mxRT},
		// JSON lines whose first line isn't JSON.
		{"words, then a document", text, "", "401 Unauthorized\n" + tok},
		{"a number and a word, then a document", text, "", "123\nfoo\n" + tok},
		{"a string and a comma, then a document", js, "", `"ok",` + tok},
		{"an anti-hijacking prefix", js, "", ")]}',\n" + tok},
		{"a record separator", text, "", "\x1e" + tok},
		{"an escaped name on a later line", text, "", "401 Unauthorized\n" + `{"refresh_toke\u006e":"` + mxRT + `"}`},
		{"a word, then a document", text, "", "abc\n" + tok},
		{"an open quote, then a document", text, "", `"bad` + "\n" + tok},
		{"nul, then a document", text, "", "nul\n" + tok},
		{"a number and a word on one line, then a document", text, "", "123 abc\n" + tok},
		{"a number, then a NUL and a document", text, "", "123\n\x00" + tok},
		{"a comment, then a document", js, "", "// c\n" + tok},
		{"a spaced key", text, "", "401\n" + `{"refresh_token" : "` + mxRT + `"}`},
		{"a JSON string holding a document", js, "", `"{\"access_token\":\"` + mxAT + `\"}"`},
		// A token name inside a bracketed key, raw or escaped.
		{"a bracketed key in a form", text, "", "access_token=" + mxAT + "&data[refresh_token]=" + mxRT},
		{"a bracketed key alone", text, "", "data[refresh_token]=" + mxRT},
		{"a token name with []", text, "", "access_token=" + mxAT + "&refresh_token[]=" + mxRT},
		{"a token name with an index", text, "", "access_token=" + mxAT + "&session_token[0]=" + mxRT},
		{"an escaped bracketed key", form, "", "access_token=" + mxAT + "&data%5Brefresh_token%5D=" + mxRT},
		{"a document, then a bracketed key", text, "", `{"error":"x"}` + "\ndata[refresh_token]=" + mxRT},
		// Text that starts as JSON but isn't one document names a token anywhere.
		{"a document, then an unquoted key", text, "", `{"error":"x"}` + "\n{refresh_token: \"" + mxRT + `"}`},
		{"an unquoted key, cut short", text, "", `{refresh_token: "` + mxRT + `"`},
		{"an array naming a token, cut short", text, "", `["refresh_token","` + mxRT + `"`},
		{"a document, then an array naming a token", text, "", `{"error":"x"}` + "\n" + `["refresh_token","` + mxRT + `"]`},
		{"a document, then a colon", text, "", `{"error":"x"}` + "\nrefresh_token: " + mxRT},
		// A key ending in a token's name with another token's key before it, or no "=" at all.
		{"a document before a key ending in a token's name", text, "", "access_token=" + mxAT + `&{"refresh_token":"` + mxRT + `"}` + "\nsession_token=1"},
		{"a piece without = ending in a token's name", text, "", "access_token=" + mxAT + `&{"refresh_token":"` + mxRT + `"} token`},
		{"a code, a document and a token's name", text, "", `401 {"refresh_token":"` + mxRT + `"} invalid token`},
		{"a prefix, then a document with a page_token URL", js, "", ")]}',\n" + `{"access_token":"` + mxAT + `","refresh_token":"` + mxRT + `","next":"https://x.test/?page_token=abcdefghijkl"}`},
		{"a quoted key, then a form token on the next line", text, "", `"access_token": "` + mxAT + `"` + "\nrefresh_token=" + mxRT},
		{"a quoted key before a value naming a token", text, "", `401 "refresh_token":"` + mxRT + `","x":"session_token=abc"`},
		{"a quoted key, then prose naming a token", text, "", `"refresh_token":"` + mxRT + `" invalid token`},
		{"a value starting with ;", text, "", "access_token=" + mxAT + "\nrefresh_token=;" + mxRT},
		{"words, then a value starting with &", text, "", "401 error\nrefresh_token=&" + mxRT},
		// A blank value (spaces, "+", "%20" or "%09") before a bare value.
		{"a space before a bare value", text, "", "access_token=" + mxAT + "&x_token= &" + mxRT},
		{"a space before a bare value, form", form, "", "access_token=" + mxAT + "&x_token= &" + mxRT},
		{"a + before a bare value", text, "", "access_token=" + mxAT + "&x_token=+&" + mxRT},
		{"a %20 before a bare value", form, "", "access_token=" + mxAT + "&x_token=%20&" + mxRT},
		{"a tab before a bare value after ;", text, "", "access_token=" + mxAT + "&x_token=\t;" + mxRT},
		{"a %09 before a bare value after ;", form, "", "access_token=" + mxAT + "&x_token=%09;" + mxRT},
		{"words, then a space before a bare value", text, "", "401 error\nrefresh_token= &" + mxRT},
		{"an empty value before an = value", text, "", "access_token=" + mxAT + "&x_token=&=" + mxRT},
		// A vertical tab or form feed before the "=" or ":".
		{"a vertical tab before the =", text, "", "access_token=" + mxAT + "\nrefresh_token\v=" + mxRT},
		{"a form feed before the :", text, "", "401\n" + `{"refresh_token"` + "\f:" + `"` + mxRT + `"}`},
	}
	// Each still reads as today on the careful paths that read it.
	substituted := []mxFixture{
		{"a form token, then a scope with a space", text, "", "access_token=" + mxAT + "&token_type=bearer\nscope=a b"},
		{"a token ending in JWT=", form, "", "access_token=abcdefghijklmnopJWT=&token_type=bearer"},
		{"a JSON token", js, "", tok},
		{"a form-looking string in a document", js, "", `{"access_token":"` + mxAT + `","next":"https://x.test/?page_token=abcdefghijkl"}`},
		// An empty token field before another key, or at the end.
		{"an empty refresh_token at the end", text, "", "access_token=" + mxAT + "&token_type=bearer&refresh_token="},
		{"an empty refresh_token at the end, form", form, "", "access_token=" + mxAT + "&token_type=bearer&refresh_token="},
		{"an empty refresh_token before a key", text, "", "access_token=" + mxAT + "&refresh_token=&token_type=bearer"},
		{"an empty refresh_token before a key, form", form, "", "access_token=" + mxAT + "&refresh_token=&token_type=bearer"},
		{"an empty id_token before a key", text, "", "access_token=" + mxAT + "&id_token=&token_type=bearer"},
		{"an empty id_token before a key, form", form, "", "access_token=" + mxAT + "&id_token=&token_type=bearer"},
	}
	passed := []mxFixture{
		{"a number, then words", text, "", "401 Unauthorized: invalid token"},
		{"an oauth error", js, "", `{"error":"invalid_grant","error_description":"the refresh_token= is bad"}`},
		{"a log line", text, "", "[ERROR] code 7"},
		{"an oauth error with an empty refresh_token", text, "", "error=invalid_grant&refresh_token="},
		{"an oauth error with an empty refresh_token, form", form, "", "error=invalid_grant&refresh_token="},
		{"a date, then a bracket naming a token", text, "", "2026-04-15 [ERROR] invalid token"},
		{"a code, then a bracket naming a token", text, "", "429 [rate limited] token bucket empty"},
		{"a code, then an object, then words naming a token", text, "", `401 {"code":7} token expired`},
		{"words, then an oauth error naming a token", text, "", "401 Unauthorized\n" + `{"error":"invalid_grant","error_description":"invalid token"}`},
		{"an array naming a token", text, "", "401 Unauthorized\n" + `["refresh_token","expired"]`},
	}
	careful := []string{"url", "url-pass", "url-error", "url-error-pass", "sniff-grant", "sniff-unread", "sniff-secret", "sniff-grant-secret", "sniff-unread-secret"}
	noToken := map[string]bool{"url-error": true, "url-error-pass": true, "sniff-unread": true, "sniff-secret": true, "sniff-unread-secret": true}
	for _, pol := range mxPolicies() {
		if !strings.Contains(strings.Join(careful, " ")+" ", pol.name+" ") {
			continue
		}
		for _, fx := range refused {
			if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "err=token response not substituted") || strings.Contains(got, mxRT) {
				t.Errorf("%s | %s: %s", fx.name, pol.name, got)
			}
		}
		for _, fx := range substituted {
			if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "ok ") {
				t.Errorf("%s | %s: %s", fx.name, pol.name, got)
			}
		}
		if noToken[pol.name] {
			for _, fx := range passed {
				if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "ok ") {
					t.Errorf("%s | %s: %s", fx.name, pol.name, got)
				}
			}
		}
	}
}

// raceEnabled is true under the race detector (race_test.go).
var raceEnabled bool

// TestLeftoverTokenTextIsQuick pins the key test's cost on the largest body the proxy reads: on text
// made of nothing but keys (`a=`, `a=&`, `"a":`, escaped "=" and "\u"), with or without a word
// naming a token in front, it takes no longer than reading the body (inspectTokenBody), which every
// token path does, with room for a busy machine: within about twice what the readers took before
// it. The race detector slows the key test more than the reading, so it's skipped there; the
// regression it guards against (12 s) shows in every other run.
func TestLeftoverTokenTextIsQuick(t *testing.T) {
	if raceEnabled {
		t.Skip("timing bound; not meaningful under the race detector")
	}
	for _, unit := range []string{"a=", "a=&", `"a":`, "%3D", "%5Cu=", "k=", "k=a&", "kkk=", "%5Cx=", "+k=", "book_token_x="} {
		for _, lead := range []string{"", "token "} {
			body := []byte(lead + strings.Repeat(unit, (tokenLimit-len(lead))/len(unit)))
			start := time.Now()
			tb := inspectTokenBody(body)
			tb.form()
			read := time.Since(start)
			start = time.Now()
			tb.unreadableNamingToken(namesTokenKey)
			tb.leftoverNamesToken(map[string]string{}, true)
			keys := time.Since(start)
			t.Logf("%q%s: read %v, key test %v", lead, unit, read, keys)
			if keys > 5*read+250*time.Millisecond { // before it, up to 12 s
				t.Errorf("%q then %q: the key test took %v, reading the body %v", lead, unit, keys, read)
			}
		}
	}
}

// TestMayNameTokenIsSound: the cheap first test never misses a key the costly one could read as a
// token's name. Every rune folding to a "K" or a "W" (TOKEN's, JWT's) is one it looks for, and
// whenever it finds nothing, the text decoded has none of them either.
func TestMayNameTokenIsSound(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if f := query.FoldKey(string(r)); strings.ContainsAny(f, "KW") && !strings.ContainsRune("kKwW\u212A", r) ||
			strings.ContainsAny(f, "ENT") && !strings.ContainsRune("eEnNtT", r) {
			t.Errorf("%U folds to %q", r, f)
		}
	}
	has := func(s string) bool { return strings.ContainsAny(s, `kKwW\`) || strings.Contains(s, "K") }
	parts := []string{"%", "2", "5", "3", "6", "4", "B", "b", "C", "7", "a", "=", "&", "+", "E2", "e2", "84", "AA", "\xE2", "\x84", "\xAA", "k", "K", "w", "W", "\\"}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200000 {
		var b strings.Builder
		for range 1 + rng.IntN(9) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		s := b.String()
		if !mayNameToken(s) && (has(s) || has(query.LenientUnescape(s))) {
			t.Fatalf("mayNameToken(%q) = false", s)
		}
	}
}
