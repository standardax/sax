package proxy

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
)

// The token matrix pins what every token-response policy does with every fixture body: the four
// readers (substituteTokens, substituteErrorTokens, sniffTokens in each mode, severalTypes through
// two Content-Types) must keep giving each body the answer it gets today.

// Made-up tokens the matrix's fixtures carry, and the labels a rewritten body shows for their
// substitutes.
const (
	mxAT = "at_FAKEMATRIX_0a1b2c3d4e5f6a7b8c9d"
	mxRT = "rt_FAKEMATRIX_9z8y7x6w5v4u3t2s1r0q"
	mxST = "st_FAKEMATRIX_ffff0000111122223333"
	mxOP = "REALOPAQUE99887766554433221100"
	mxSL = "at/REALOPAQUE+99887766554433221100"
)

var mxLabels = map[string]string{mxAT: "AT", mxRT: "RT", mxST: "ST", mxOP: "OP", mxSL: "SL",
	"fo_at_REALACCESS0123456789abcdef": "FO", "REFRESHOPAQUE1122334455667788": "RO", "cursor-abcdefghijkl": "CU",
	mxOP + "\uFFFD": "OP+FFFD", "REALFIRST0123456789abcdef": "R1", "REALSECOND0123456789abcdef": "R2"}

type mxFixture struct {
	name, ct, enc, body string
}

// mxFixtures are the bodies of the token tests (tokenread, tokenambiguity, tokenprobes,
// canonicaltokens, secretbearing, formbody, harness_tokens and proxy_test's token cases), each
// with the Content-Type it was served with ("" for none).
func mxFixtures() []mxFixture {
	const js, form, text = "application/json", "application/x-www-form-urlencoded", "text/plain"
	tok := `{"access_token":"` + mxAT + `","token_type":"Bearer","expires_in":3600}`
	f := []mxFixture{
		// Plain token responses, typed and shaped every way.
		{"json token", js, "", tok},
		{"json token and refresh", js, "", `{"access_token":"` + mxAT + `","refresh_token":"` + mxRT + `","token_type":"Bearer"}`},
		{"json token, no token_type", js, "", `{"access_token":"` + mxAT + `"}`},
		{"json token, text/plain", text, "", tok},
		{"json token, untyped", "", "", tok},
		{"json token, form-typed", form, "", tok},
		{"json token, unparsable type", "application/json; a=1; a=2", "", tok},
		{"json token, other type", "application/xml", "", tok},
		{"json token, html", "text/html", "", tok},
		{"json token, charset utf-16", "application/json; charset=utf-16", "", `{"access_token":"` + mxOP + `"}`},
		{"json token, charset UTF-8", "application/json; charset=UTF-8", "", `{"access_token":"` + mxOP + `"}`},
		{"json token, BOM", js, "", "\xEF\xBB\xBF" + tok},
		{"json token, gzip", js, "gzip", tok},
		{"json token, br", js, "br", tok},
		{"json upper-case names", js, "", `{"ACCESS_TOKEN":"` + mxAT + `","TOKEN_TYPE":"bearer"}`},
		{"json camelCase, token_type", js, "", `{"token_type":"bearer","accessToken":"` + mxAT + `"}`},
		{"json camelCase, tokenType", js, "", `{"tokenType":"bearer","accessToken":"` + mxAT + `"}`},
		{"json camelCase alone", js, "", `{"accessToken":"` + mxAT + `"}`},
		{"json token-type, session-token", js, "", `{"token-type":"bearer","session-token":"` + mxST + `"}`},
		{"json token_type above the token", js, "", `{"token_type":"bearer","data":{"access_token":"` + mxAT + `"}}`},
		{"json shaped deeper", js, "", `{"data":{"access_token":"` + mxAT + `","token_type":"bearer"}}`},
		{"json bot and user", js, "", `{"ok":true,"access_token":"` + mxAT + `","token_type":"bot","authed_user":{"id":"U1","access_token":"` + mxRT + `","token_type":"user"}}`},
		{"json user only", js, "", `{"ok":true,"authed_user":{"id":"U1","access_token":"` + mxRT + `","token_type":"user"}}`},
		{"json in an array", js, "", `[{"access_token":"` + mxAT + `"},{"data":{"refresh_token":"` + mxRT + `"}}]`},
		{"json session_token beside", js, "", `{"access_token":"` + mxAT + `","token_type":"Bearer","session_token":"` + mxST + `"}`},
		{"json short next_token beside", js, "", `{"access_token":"` + mxAT + `","token_type":"Bearer","next_token":"p2"}`},
		{"json legacy exchange", js, "", `{"ok":true,"access_token":"` + mxAT + `","scope":"read"}`},
		{"json token_type, unknown token name", js, "", `{"token_type":"Bearer","credential":"` + mxAT + `"}`},
		{"json device authorization", js, "", `{"device_code":"dc","user_code":"UC","expires_in":1800}`},
		{"json PAR", js, "", `{"request_uri":"urn:x","expires_in":90}`},
		{"json page cursor", js, "", `{"ok":true,"next_page_token":"cursor-abcdefghijkl","expires_in":5}`},
		{"json empty token_type, cursor", js, "", `{"token_type":"","next_page_token":"cursor-abcdefghijkl"}`},
		{"json form-looking string", js, "", `{"next":"https://api.o.test/list?a=1&page_token=abcdefghijkl&access_token=x","items":[]}`},
		{"json masked token alone", js, "", `{"access_token":"****","token_type":"bearer"}`},
		{"json masked token alone, upper", js, "", `{"ACCESS_TOKEN":"****","TOKEN_TYPE":"bearer"}`},
		{"json short token", js, "", `{"access_token":"abc12"}`},
		{"json short token, 6", js, "", `{"access_token":"abc123"}`},
		{"json masked top, real nested", js, "", `{"access_token":"****","token_type":"bearer","authed_user":{"access_token":"` + mxRT + `"}}`},
		{"json no token", js, "", `{"ok":true,"items":[1,2]}`},
		{"json scalar", js, "", `"` + mxAT + `"`},
		{"json empty", js, "", ``},
		{"json whitespace", js, "", "  \n "},

		// Escapes and spellings.
		{"json slash escape", js, "", `{"access_token":"at\/REALOPAQUE+99887766554433221100","token_type":"Bearer"}`},
		{"json unicode escape", js, "", `{"access_token":"\u0061t\/REALOPAQUE\u002b99887766554433221100","token_type":"Bearer"}`},
		{"json echo elsewhere", js, "", `{"access_token":"at/REALOPAQUE+99887766554433221100","note":{"t":"at\/REALOPAQUE+99887766554433221100"}}`},
		{"json escaped echo", js, "", `{"access_token":"` + mxOP + `","e":"\u0052EALOPAQUE99887766554433221100"}`},
		{"json escaped echo, gzip", js, "gzip", `{"access_token":"` + mxOP + `","e":"\u0052EALOPAQUE99887766554433221100"}`},
		{"json escaped echo, BOM", js, "", "\xEF\xBB\xBF{\"access_token\":\"" + mxOP + "\",\"e\":\"\\u0052EALOPAQUE99887766554433221100\"}"},
		{"json slash echo, text/plain", text, "", `{"access_token":"` + mxOP + `","e":"\/` + mxOP + `"}`},
		{"json token as key", js, "", `{"access_token":"` + mxOP + `","n":{"` + mxOP + `":"x\/` + mxOP + `"}}`},
		{"json numbers kept", js, "", `{"access_token":"` + mxOP + `","a":1e400,"b":12345678901234567890,"c":-0,"d":1.50,"e":[true,false,null]}`},
		{"json order and html", js, "", ` {"z":"<a&b>","access_token":"` + mxOP + `","a":"é"} `},
		{"json lone surrogate echo", js, "", `{"access_token":"` + mxOP + `","e":"\ud800` + mxOP + `"}`},
		{"json lone surrogate in token", js, "", `{"access_token":"` + mxOP + `\ud800"}`},
		{"json invalid utf8 echo", js, "", "{\"access_token\":\"" + mxOP + "\",\"e\":\"\xff" + mxOP + "\"}"},
		{"json token in escaped key", js, "", `{"access_token":"` + mxOP + `","\u0052EALOPAQUE99887766554433221100":1}`},
		{"json token split by escape", js, "", `{"access_token":"` + mxOP + `","e":"REAL\u004fPAQUE99887766554433221100"}`},
		{"json numeric echo", js, "", `{"access_token":"` + mxOP + `","e":99887766554433221100}`},
		{"json deep token", js, "", `{"access_token":"` + mxOP + `","d":` + strings.Repeat("[", 999) + `"` + mxOP + `"` + strings.Repeat("]", 999) + `}`},
		{"json too deep", js, "", `{"access_token":"` + mxOP + `","d":` + strings.Repeat("[", 1001) + strings.Repeat("]", 1001) + `}`},
		{"json u2028 echo", js, "", `{"access_token":"` + mxOP + "\",\"e\":\"\u2028" + mxOP + `"}`},
		{"json array root echo", js, "", `[{"access_token":"` + mxOP + `"},"` + mxOP + `"]`},
		{"json key collides with a substitute-like key", js, "", `{"access_token":"` + mxOP + `","` + mxOP + `":1,"SUBSTITUTE0000000000000000001":2}`},
		{"json nul escape echo", js, "", "{\"access_token\":\"" + mxOP + "\",\"e\":\"\\u0000" + mxOP + "\"}"},
		{"json expires_in float", js, "", `{"access_token":"` + mxOP + `", "echo":"` + mxOP + `","expires_in":3600.0}`},
		{"json escaped key dup", js, "", `{"access_token":"` + mxOP + `","acc\u0065ss_token":"x"}`},

		// Forms.
		{"form token", form, "", "access_token=" + mxAT + "&token_type=bearer"},
		{"form token, no token_type", form, "", "access_token=" + mxAT},
		{"form token, text/plain", text, "", "access_token=" + mxAT + "&token_type=bearer"},
		{"form token, untyped", "", "", "access_token=" + mxAT + "&token_type=bearer"},
		{"form token, JSON-typed", js, "", "access_token=" + mxAT},
		{"form lowercase escapes", form, "", `access_token=at%2fREALOPAQUE%2b99887766554433221100&token_type=bearer`},
		{"form upper escapes", form, "", `access_token=at%2FREALOPAQUE%2B99887766554433221100&token_type=bearer`},
		{"form still readable", form, "", `access_token=REALOPAQUE99887766554433221100&echo=%52EALOPAQUE99887766554433221100`},
		{"form bad escape then semicolon", form, "", "x=%ZZ;access_token=fo_at_%52EALACCESS0123456789abcdef&token_type=bearer"},
		{"form semicolon after", form, "", "x=%ZZ&access_token=fo_at_%52EALACCESS0123456789abcdef;token_type=bearer"},
		{"form scope with semicolon", form, "", "scope=a;b&access_token=fo_at_%52EALACCESS0123456789abcdef"},
		{"form separators kept", form, "", "x=1;access_token=" + mxAT + ";scope=a"},
		{"form token twice", form, "", "access_token=" + mxAT + "&access_token=" + mxRT},
		{"form masked first", form, "", "access_token=****&access_token=" + mxAT},
		{"form case-folded copies", text, "", "access_token=****&ACCESS_TOKEN=" + mxAT},
		{"form empty copy first", form, "", "access_token=&access_token=" + mxAT},
		{"form, JSON-typed, token twice", js, "", "access_token=****&access_token=" + mxAT},
		{"form after a document's look", js, "", `{"x":1}&access_token=&access_token=` + mxAT},
		{"form after a document's look, masked first", js, "", `{"x":1}&token_type=bearer&access_token=****&access_token=` + mxAT},
		{"form error with token", form, "", `error=x&access_token=` + mxOP},
		{"form short token under another name", form, "", "next_token=p2&ok=1"},
		{"form no token", form, "", "ok=1&items=2"},
		{"a JSON string that's a form", form, "", `"x=1&access_token=` + mxAT + `&token_type=bearer"`},
		{"a JSON object a form reader reads tokens in", form, "", `{"x":"&access_token=` + mxAT + `&token_type=bearer&"}`},
		{"tokens in both readings", text, "", `{"access_token":"` + mxRT + `","token_type":"bearer","x":"&access_token=` + mxAT + `&token_type=bearer&"}`},
		{"a hidden parent beside a form token", text, "", `{"x":{"access_token":"` + mxAT + `"},"x":{},"y":"&access_token=` + mxRT + `&"}`},

		// Ambiguity.
		{"a token then a masked copy", js, "", `{"access_token":"` + mxAT + `","access_token":"****"}`},
		{"a masked copy, then a token", js, "", `{"access_token":"****","token_type":"bearer","access_token":"` + mxAT + `"}`},
		{"a token then a masked copy, shaped", js, "", `{"access_token":"` + mxAT + `","token_type":"bearer","access_token":"****"}`},
		{"a parent given twice hides a token", js, "", `{"data":{"access_token":"` + mxAT + `"},"data":{"x":1}}`},
		{"a shaped parent given twice", js, "", `{"x":{"access_token":"` + mxAT + `","token_type":"bearer"},"x":{}}`},
		{"a parent given twice, deeper", js, "", `{"a":[{"b":{"session_token":"` + mxAT + `"},"b":null}]}`},
		{"a case-folded masked copy", js, "", `{"access_token":"` + mxAT + `","ACCESS_TOKEN":"****","token_type":"bearer"}`},
		{"a case-folded masked copy, untyped", "", "", `{"Access_Token":"` + mxAT + `","access_token":"****"}`},
		{"a case-folded parent beside its twin", js, "", `{"Data":{"access_token":"` + mxAT + `"},"data":{"token_type":"bearer"}}`},
		{"a Unicode-folded twin", js, "", `{"session_token":"` + mxAT + `","ſession_token":"****"}`},
		{"a null after the token", js, "", `{"access_token":"` + mxAT + `","access_token":null}`},
		{"an empty copy after the token", js, "", `{"access_token":"` + mxAT + `","access_token":""}`},
		{"a case-folded empty copy", js, "", `{"access_token":"` + mxAT + `","ACCESS_TOKEN":""}`},
		{"text after the document", text, "", tok + "\n&access_token=" + strings.Repeat("o", 24)},
		{"text after the document, JSON-typed", js, "", `{"access_token":"` + mxAT + `"} trailing`},
		{"a second document", js, "", `{"access_token":"` + mxAT + `"}{}`},
		{"a trailing comma", js, "", `{"access_token":"` + mxAT + `",}`},
		{"duplicate keys, no token field", js, "", `{"ok":true,"items":[1],"items":[2]}`},
		{"duplicate keys beside a cursor", js, "", `{"next_page_token":"cursor-abcdefghijkl","items":[1],"items":[2]}`},
		{"a parent given twice, session_token", js, "", `{"x":{"session_token":"` + mxAT + `"},"x":{}}`},
		{"a parent given twice, escaped key", js, "", `{"x":{"\u0061ccess_token":"` + mxAT + `"},"x":{}}`},
		{"a repeated field, escaped first", js, "", `{"access_token":"\u0052EALFIRST0123456789abcdef","access_token":"REALSECOND0123456789abcdef"}`},
		{"a.b beside a{b}", js, "", `{"a.b":{"access_token":"` + mxAT + `","token_type":"bearer"},"a":{"b":{"access_token":"` + mxRT + `","token_type":"bearer"}}}`},
		{"the root beside the empty key", js, "", `{"access_token":"` + mxAT + `","":{"access_token":"` + mxRT + `"}}`},
		{"the empty key's array beside a numeric key", js, "", `{"":[{"access_token":"` + mxAT + `"}],"0":{"access_token":"` + mxRT + `"}}`},
		{"backslashes in keys", js, "", `{"a\\":{"b":{"access_token":"` + mxAT + `"}},"a\\.b":{"access_token":"` + mxRT + `"}}`},
		{"a case variant beside the field", js, "", `{"access_token":"` + mxAT + `","token_type":"bearer","ACCESS_TOKEN":"` + mxRT + `"}`},
		{"a case variant with another type", js, "", `{"access_token":123,"ACCESS_TOKEN":"` + mxRT + `"}`},
		{"token_type twice under folding", js, "", `{"token_type":"bearer","TOKEN_TYPE":"mac","access_token":"` + mxAT + `"}`},
		{"a BOM before a repeated field", js, "", "\xEF\xBB\xBF" + `{"access_token":"` + mxAT + `","access_token":"` + mxRT + `"}`},
		{"a BOM before a case variant", js, "", "\xEF\xBB\xBF" + `{"access_token":"` + mxAT + `","Access_Token":"` + mxRT + `"}`},

		// Token fields that aren't strings.
		{"refresh_token object", js, "", `{"refresh_token":{"value":"` + mxRT + `"}}`},
		{"a token beside a refresh_token object", js, "", `{"access_token":"` + mxAT + `","refresh_token":{"value":"` + mxRT + `"}}`},
		{"refreshToken array", js, "", `{"refreshToken":["` + mxRT + `"]}`},
		{"refresh-token array", js, "", `{"refresh-token":["` + mxRT + `"]}`},
		{"accessToken object", js, "", `{"accessToken":{"value":"` + mxAT + `"}}`},
		{"has_refresh_token bool", js, "", `{"has_refresh_token":true}`},
		{"next_page_token number", js, "", `{"items":[],"next_page_token":2}`},
		{"token object of short values", js, "", `{"token":{"id":1,"expires_at":17}}`},
		{"token_type, access_token object", js, "", `{"token_type":"bearer","access_token":{"value":"` + mxAT + `"}}`},
		{"token_type, session_token object", js, "", `{"token_type":"bearer","access_token":"` + mxAT + `","session_token":{"value":"` + mxRT + `"}}`},
		{"token_type, accessToken object", js, "", `{"token_type":"bearer","accessToken":{"value":"` + mxAT + `"}}`},
		{"token_type, session_token value object", js, "", `{"token_type":"bearer","session_token":{"value":"` + mxAT + `"}}`},
		{"token_type, no token held", js, "", `{"token_type":"bearer","has_token":false,"token":{"id":1,"expires_at":17}}`},
		{"token_type, has_token false", js, "", `{"token_type":"bearer","has_token":false}`},
		{"items, next_page_token number", js, "", `{"items":[1],"next_page_token":2}`},
		{"array-valued token", js, "", `{"access_token":["` + mxOP + `"],"refresh_token":"REFRESHOPAQUE1122334455667788"}`},
		{"object-valued token", js, "", `{"access_token":{"v":"` + mxOP + `"},"refresh_token":"REFRESHOPAQUE1122334455667788"}`},
		{"number-valued id_token", js, "", `{"access_token":"` + mxOP + `","id_token":99887766554433221100}`},
		{"null id_token", js, "", `{"access_token":"` + mxOP + `","id_token":null}`},
		{"error with array token", js, "", `{"error":"x","access_token":["` + mxOP + `"]}`},
		{"accessToken object, overflow", js, "", `{"error":"x","accessToken":{"v":"` + mxAT + `"},"n":1e999}`},

		// Errors and numbers too large for a float64.
		{"oauth error", js, "", `{"error":"invalid_grant","error_description":"the code expired"}`},
		{"oauth error, client", js, "", `{"error":"invalid_client","error_description":"Client authentication failed"}`},
		{"oauth error, gzip", js, "gzip", `{"error":"invalid_client","error_description":"Client authentication failed"}`},
		{"oauth error, overflow", js, "", `{"error":"slow_down","retry_after":1e400}`},
		{"oauth error, cut short", js, "", `{"error":"invalid_grant"`},
		{"error echo", js, "", `{"error":"x","access_token":"` + mxOP + `"}`},
		{"error, a token in a note", js, "", `{"error":"invalid_grant","note":"` + mxAT + `"}`},
		{"error html", "text/html", "", "<html><body>upstream down</body></html>"},
		{"token beside overflow", js, "", `{"access_token":"` + mxAT + `","n":1e400}`},
		{"nested token after negative overflow", js, "", `{"n":-1e400,"data":{"access_token":"` + mxAT + `"}}`},

		// Cut short.
		{"cut short, token", js, "", `{"access_token":"` + mxAT + `"`},
		{"cut short, mid-token", js, "", `{"error":"invalid_grant","access_token":"` + mxAT},
		{"cut short, escaped name", js, "", `{"access_` + "\\u0074" + `oken":"` + mxAT + `"`},
		{"cut short, shaped", js, "", `{"access_token":"` + mxAT + `","token_type":"bearer"`},
		{"cut short, camelCase", js, "", `{"accessToken":"` + mxAT + `"`},
		{"cut short, nested escaped name", js, "", `{"data":{"access_` + "\\u0074" + `oken":"` + mxAT + `"}`},
		{"cut short, token_type and camelCase", js, "", `{"token_type":"bearer","accessToken":"` + mxAT + `"`},
		{"cut short, no token", js, "", `{"items":[1,2],"next":"p2"`},
		{"cut short, cursor", js, "", `{"items":[1,2],"next_page_token":"cursor-abcdefghijkl"`},
		{"cut short, text/plain", text, "", `{"access_token":"` + mxAT + `"`},
		{"cut short, untyped", "", "", `{"access_token":"` + mxAT + `"`},
		{"cut short array", js, "", `[{"access_token":"` + mxAT + `"}`},

		// Other text.
		{"plain text naming a token", text, "", "your access_token is " + mxAT},
		{"plain text", text, "", "hello"},
		{"xml token", "application/xml", "", "<r><access_token>" + mxAT + "</access_token></r>"},
		{"jsonp", "application/javascript", "", `cb({"access_token":"` + mxAT + `"})`},

		// JSON lines, a scalar first: only the reading of every document sees them.
		{"lines: a scalar, then a held token", text, "", "123\n" + `{"refresh_token":{"value":"` + mxRT + `"}}`},
		{"lines: a scalar, then a parent given twice", text, "", "123\n" + `{"a":{"refresh_token":{"value":"` + mxRT + `"}},"a":{}}`},
		{"lines: a scalar, then case variants", text, "", "123\n" + `{"refresh_token":true,"REFRESH_TOKEN":{"value":"` + mxRT + `"}}`},
		{"lines: a document, then one cut short", js, "", `{"a":1}` + "\n" + `{"access_token":"` + mxAT + `"`},
		{"lines: two documents with tokens", text, "", `{"access_token":"` + mxAT + `"}` + "\n" + `{"refresh_token":"` + mxRT + `"}`},
		{"lines: a string, then a token", js, "", `"ok"` + "\n" + tok},
		{"lines: a scalar, then one cut short", js, "", "123\n" + `{"access_token":"` + mxAT + `"`},
		{"a number, then words naming a token", text, "", "401 Unauthorized: invalid token"},
		{"a date, then words naming a token", text, "", "2026-04-15: invalid token"},
		{"an anti-hijacking prefix", js, "", ")]}',\n" + tok},
		{"lines typed as ndjson", "application/x-ndjson", "", `{"a":1}` + "\n" + tok},

		// Two names for one field that case folding keeps apart.
		{"token_type beside tokenType", js, "", `{"access_token":"` + mxAT + `","token_type":"bearer","tokenType":"mac"}`},
		{"token_type beside an empty tokenType", js, "", `{"access_token":"` + mxAT + `","token_type":"bearer","tokenType":""}`},
		{"an empty token_type beside tokenType", js, "", `{"access_token":"` + mxAT + `","token_type":"","tokenType":"mac"}`},
		{"access_token beside accessToken", js, "", `{"access_token":"` + mxAT + `","accessToken":"` + mxRT + `"}`},

		// A token_type named, not given; or given only to a form reader.
		{"an empty token_type, an unknown name", js, "", `{"token_type":"","credential":"` + mxAT + `"}`},
		{"form: token_type, an unknown name", form, "", "token_type=bearer&credential=" + mxAT},
		{"form: an empty token_type, an unknown name", form, "", "token_type=&credential=" + mxAT},
		{"a JSON string holding a token_type", js, "", `"token_type=bearer"`},

		// Byte order marks.
		{"a BOM and a space, cut short", js, "", "\xEF\xBB\xBF " + `{"access_token":"` + mxAT + `"`},
		{"two BOMs, a token", js, "", "\xEF\xBB\xBF\xEF\xBB\xBF" + tok},
		{"two BOMs, cut short", js, "", "\xEF\xBB\xBF\xEF\xBB\xBF" + `{"access_token":"` + mxAT + `"`},
		{"two BOMs, a masked copy", js, "", "\xEF\xBB\xBF\xEF\xBB\xBF" + `{"access_token":"` + mxAT + `","access_token":"****"}`},
		{"three BOMs, a masked copy", js, "", "\xEF\xBB\xBF\xEF\xBB\xBF\xEF\xBB\xBF" + `{"access_token":"` + mxAT + `","access_token":"****"}`},
		{"two BOMs, an oauth error", js, "", "\xEF\xBB\xBF\xEF\xBB\xBF" + `{"error":"invalid_grant"}`},
		{"cut short, a form-looking string", js, "", `{"access_token":"` + mxAT + `","url":"https://x.test/?a=1&state_token=abcdef123456"`},

		// Past the decoder's depth.
		{"nested to 10000", js, "", `{"access_token":"` + mxOP + `","d":` + strings.Repeat("[", 9999) + strings.Repeat("]", 9999) + `}`},
		{"nested past 10000", js, "", `{"access_token":"` + mxOP + `","d":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `}`},

		// A body that can't be read or decoded.
		{"a read error", js, "readerr", tok},
		{"gzip cut short", js, "gzip-cut", tok},
		{"oauth error, br", js, "br", `{"error":"invalid_client"}`},

		// Over what the proxy reads.
		{"over the limit", js, "", `{"access_token":"` + mxAT + `","pad":"` + strings.Repeat("x", tokenLimit) + `"}`},

		// Text outside the fields sax substitutes that still names a token.
		{"form: a token on the next line", text, "", "access_token=" + mxAT + "&token_type=bearer\nrefresh_token=" + mxRT},
		{"form: a token on the next line, no token_type", text, "", "access_token=" + mxAT + "\nrefresh_token=" + mxRT},
		{"form: JSON in a value", text, "", "access_token=" + mxAT + `&token_type=bearer&x={"refresh_token":"` + mxRT + `"}`},
		{"form: JSON in an escaped value", form, "", "access_token=" + mxAT + "&x=%7B%22refresh_token%22%3A%22" + mxRT + "%22%7D"},
		{"form: a space before the =", text, "", "access_token = " + mxAT},
		{"form: an escape in a name", text, "", `refresh_t\u006fken=` + mxRT},
		{"form: a scope with a space on the next line", text, "", "access_token=" + mxAT + "&token_type=bearer\nscope=a b"},
		{"form: a token ending in JWT=", form, "", "access_token=abcdefghijklmnopJWT=&token_type=bearer"},
		{"lines: words, then a document", text, "", "401 Unauthorized\n" + tok},
		{"lines: a number and a word, then a document", text, "", "123\nfoo\n" + tok},
		{"lines: a string and a comma, then a document", js, "", `"ok",` + tok},
		{"lines: a record separator", text, "", "\x1e" + tok},
		{"lines: a word, then a document", text, "", "abc\n" + tok},
		{"lines: a number and a word on one line, then a document", text, "", "123 abc\n" + tok},
		{"lines: a comment, then a document", js, "", "// c\n" + tok},
		{"lines: a code, then an object, then words naming a token", text, "", `401 {"code":7} token expired`},
		{"a date, then a bracket naming a token", text, "", "2026-04-15 [ERROR] invalid token"},
		{"lines: words, then an oauth error naming a token", text, "", "401 Unauthorized\n" + `{"error":"invalid_grant","error_description":"invalid token"}`},
		{"lines typed as jsonl", "application/jsonl", "", `{"a":1}` + "\n" + tok},
		{"a JSON string holding a document", js, "", `"{\"access_token\":\"` + mxAT + `\"}"`},
		{"form: a bracketed key", text, "", "access_token=" + mxAT + "&data[refresh_token]=" + mxRT},
		{"form: a token name with []", text, "", "access_token=" + mxAT + "&refresh_token[]=" + mxRT},
		{"form: a token name with an index", text, "", "access_token=" + mxAT + "&session_token[0]=" + mxRT},
		{"form: an escaped bracketed key", form, "", "access_token=" + mxAT + "&data%5Brefresh_token%5D=" + mxRT},
		{"form: a vertical tab before the =", text, "", "access_token=" + mxAT + "\nrefresh_token\v=" + mxRT},
		{"lines: a form feed before the :", text, "", "401\n" + `{"refresh_token"` + "\f:" + `"` + mxRT + `"}`},
		{"lines: a document, then a bracketed key", text, "", `{"error":"x"}` + "\ndata[refresh_token]=" + mxRT},
		{"lines: a document, then an unquoted key", text, "", `{"error":"x"}` + "\n{refresh_token: \"" + mxRT + `"}`},
		{"lines: an unquoted key, cut short", text, "", `{refresh_token: "` + mxRT + `"`},
		{"lines: an array naming a token, cut short", text, "", `["refresh_token","` + mxRT + `"`},
		{"lines: a document, then an array naming a token", text, "", `{"error":"x"}` + "\n" + `["refresh_token","` + mxRT + `"]`},
		{"lines: a document, then a colon", text, "", `{"error":"x"}` + "\nrefresh_token: " + mxRT},
		{"form: a document before a key ending in a token's name", text, "", "access_token=" + mxAT + `&{"refresh_token":"` + mxRT + `"}` + "\nsession_token=1"},
		{"form: a piece without = ending in a token's name", text, "", "access_token=" + mxAT + `&{"refresh_token":"` + mxRT + `"} token`},
		{"lines: a prefix, then a document with a page_token URL", js, "", ")]}',\n" + `{"access_token":"` + mxAT + `","refresh_token":"` + mxRT + `","next":"https://x.test/?page_token=abcdefghijkl"}`},
		{"form: a quoted key, then a form token on the next line", text, "", `"access_token": "` + mxAT + `"` + "\nrefresh_token=" + mxRT},
		{"lines: a quoted key before a value naming a token", text, "", `401 "refresh_token":"` + mxRT + `","x":"session_token=abc"`},
		{"lines: a quoted key, then prose naming a token", text, "", `"refresh_token":"` + mxRT + `" invalid token`},
		{"a key naming a token with an empty value", text, "", "level=error msg=done next_page_token="},
		{"form: a value starting with ;", text, "", "access_token=" + mxAT + "\nrefresh_token=;" + mxRT},
		{"lines: words, then a value starting with &", text, "", "401 error\nrefresh_token=&" + mxRT},
		{"form: a space before a bare value", text, "", "access_token=" + mxAT + "&x_token= &" + mxRT},
		{"form: a + before a bare value", text, "", "access_token=" + mxAT + "&x_token=+&" + mxRT},
		{"form: a tab before a bare value after ;", text, "", "access_token=" + mxAT + "&x_token=\t;" + mxRT},
		{"lines: words, then a space before a bare value", text, "", "401 error\nrefresh_token= &" + mxRT},
		{"form: an empty refresh_token at the end", text, "", "access_token=" + mxAT + "&token_type=bearer&refresh_token="},
		{"form: an empty refresh_token before a key", text, "", "access_token=" + mxAT + "&refresh_token=&token_type=bearer"},
		{"form: an empty id_token before a key", text, "", "access_token=" + mxAT + "&id_token=&token_type=bearer"},
		{"form: an oauth error with an empty refresh_token", text, "", "error=invalid_grant&refresh_token="},
		{"a code, then a bracket naming a token", text, "", "429 [rate limited] token bucket empty"},
		{"gap: a token in a document's string", js, "", `{"access_token":"` + mxAT + `","x":"{\"refresh_token\":\"` + mxRT + `\"}"}`},
		{"gap: a token beside its name in an array", text, "", "401 Unauthorized\n" + `["refresh_token","` + mxRT + `"]`},
		{"gap: a token after an unquoted colon", text, "", "access_token=" + mxAT + "&token_type=bearer\nrefresh_token: " + mxRT},
	}
	return f
}

// mxPolicy is one way the proxy reads a response for tokens.
type mxPolicy struct {
	name   string
	status int
	pass   bool
	call   func(p *Proxy, resp *http.Response, c *cred) error
}

func mxPolicies() []mxPolicy {
	sniff := func(m sniffMode) func(*Proxy, *http.Response, *cred) error {
		return func(p *Proxy, r *http.Response, c *cred) error { return p.sniffTokens(r, c, m) }
	}
	return []mxPolicy{
		{"url", 200, false, (*Proxy).substituteTokens},
		{"url-pass", 200, true, (*Proxy).substituteTokens},
		{"url-error", 400, false, (*Proxy).substituteErrorTokens},
		{"url-error-pass", 400, true, (*Proxy).substituteErrorTokens},
		{"sniff-grant", 200, false, sniff(sniffMode{grant: true})},
		{"sniff-unread", 200, false, sniff(sniffMode{unread: true})},
		{"sniff-secret", 200, false, sniff(sniffMode{secret: true})},
		{"sniff-grant-secret", 200, false, sniff(sniffMode{grant: true, secret: true})},
		{"sniff-unread-secret", 200, false, sniff(sniffMode{unread: true, secret: true})},
		{"sniff", 200, false, sniff(sniffMode{})},
		{"sniff-pass", 200, true, sniff(sniffMode{})},
	}
}

func mxGzip(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

// mxRun reads one fixture with one policy on a fresh proxy and describes what came of it: the
// error, or the status, the headers that matter, the body (as it came, or rewritten with each
// substitute shown by its token's label), what was issued and passed, and what was logged.
func mxRun(t *testing.T, fx mxFixture, cts []string, pol mxPolicy) string {
	var logs []string
	p, err := New(Config{OutDir: t.TempDir(), Credentials: []Credential{ccCred(pol.pass)}})
	if err != nil {
		t.Error(err)
		return "new: " + err.Error()
	}
	p.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	c := p.sec.creds[0]
	raw := []byte(fx.body)
	var body io.Reader = bytes.NewReader(raw)
	switch fx.enc {
	case "gzip":
		raw = mxGzip(fx.body)
		body = bytes.NewReader(raw)
	case "gzip-cut":
		raw = mxGzip(fx.body)
		raw = raw[:len(raw)/2]
		body = bytes.NewReader(raw)
	case "readerr":
		body = io.MultiReader(bytes.NewReader(raw[:10]), iotest.ErrReader(errors.New("connection reset")))
	}
	h := http.Header{}
	if len(cts) > 0 {
		h["Content-Type"] = cts
	}
	if enc, _, _ := strings.Cut(fx.enc, "-"); enc == "gzip" || enc == "br" {
		h.Set("Content-Encoding", enc)
	}
	h.Set("Content-Length", strconv.Itoa(len(raw)))
	h.Set("Content-MD5", "bWQ1")
	resp := &http.Response{StatusCode: pol.status, Header: h, ContentLength: int64(len(raw)),
		Body: io.NopCloser(body), Request: httptest.NewRequest("POST", "https://auth.acmeprint.test/realms/x/token", nil)}
	var out []string
	if err := pol.call(p, resp, c); err != nil {
		out = append(out, fmt.Sprintf("err=%s upstream=%v", err, errors.Is(err, errUpstreamBody)))
		if !errors.Is(err, errTokenSub) {
			out = append(out, "not-errTokenSub")
		}
	} else {
		got, rerr := io.ReadAll(resp.Body)
		if rerr != nil {
			out = append(out, "read-err="+rerr.Error())
		}
		body := "same"
		if !bytes.Equal(got, raw) {
			s := string(got)
			for sub, real := range c.sub2real {
				label, ok := mxLabels[real]
				if !ok {
					label = "?"
				}
				s = strings.ReplaceAll(s, url.QueryEscape(sub), "«"+label+"»")
				s = strings.ReplaceAll(s, sub, "«"+label+"»")
			}
			body = strconv.Quote(s)
		}
		cl := resp.Header.Get("Content-Length")
		if cl == strconv.Itoa(len(got)) {
			cl = "body"
		}
		out = append(out, fmt.Sprintf("ok %d ct=%q ce=%q md5=%q cl=%s rcl=%d body=%s", resp.StatusCode, resp.Header.Values("Content-Type"), resp.Header.Get("Content-Encoding"), resp.Header.Get("Content-MD5"), cl, resp.ContentLength, body))
	}
	var issued, passed []string
	for _, i := range p.rec.issued {
		issued = append(issued, fmt.Sprintf("%s:%v", i.Field, i.PassedReal))
	}
	for _, q := range p.rec.passed {
		label, ok := mxLabels[q.Real]
		if !ok {
			label = strconv.Quote(q.Real)
		}
		passed = append(passed, q.Field+"="+label)
	}
	if len(issued) > 0 {
		out = append(out, fmt.Sprintf("issued=%v", issued))
	}
	if len(passed) > 0 {
		out = append(out, fmt.Sprintf("passed=%v", passed))
	}
	if len(logs) > 0 {
		out = append(out, fmt.Sprintf("log=%q", logs))
	}
	return strings.Join(out, " ")
}

// The matrix calls the readers directly: which mode a request gets (sniffEntry, the proxy's grant
// and secret detection) is pinned by the tests that go through the proxy, not here.
//
// TestTokenMatrix runs every fixture through every policy, with its own Content-Type and with a
// second one beside it, and compares each line with testdata/token-matrix.txt
// (SAX_TOKEN_MATRIX_OUT=<file> writes the current lines there to update it). Each line is computed
// twice (once with -short): a reader whose answer depends on map order would show up as an unstable
// line.
func TestTokenMatrix(t *testing.T) {
	type job struct {
		name string
		fx   mxFixture
		cts  []string
		pol  mxPolicy
	}
	var jobs []job
	for _, fx := range mxFixtures() {
		var one []string
		if fx.ct != "" {
			one = []string{fx.ct}
		}
		two := []string{fx.ct, "text/plain"}
		if fx.ct == "" || fx.ct == "text/plain" {
			two = []string{"application/json", "text/plain"}
		}
		for _, v := range []struct {
			label string
			cts   []string
		}{{"", one}, {"+2ct", two}} {
			for _, pol := range mxPolicies() {
				jobs = append(jobs, job{fx.name + v.label + " | " + pol.name, fx, v.cts, pol})
			}
		}
	}
	got := make([]string, len(jobs))
	var wg sync.WaitGroup
	next := make(chan int)
	for range 8 {
		wg.Go(func() {
			for i := range next {
				j := jobs[i]
				line := mxRun(t, j.fx, j.cts, j.pol)
				if len(j.fx.body) < 1<<20 && !testing.Short() {
					if again := mxRun(t, j.fx, j.cts, j.pol); again != line {
						t.Errorf("%s: unstable:\n%s\n%s", j.name, line, again)
					}
				}
				got[i] = j.name + " | " + line
			}
		})
	}
	for i := range jobs {
		next <- i
	}
	close(next)
	wg.Wait()
	if f := os.Getenv("SAX_TOKEN_MATRIX_OUT"); f != "" {
		if err := os.WriteFile(f, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/token-matrix.txt")
	if err != nil {
		t.Fatal(err)
	}
	wl := strings.Split(strings.TrimSuffix(string(want), "\n"), "\n")
	for i := range max(len(got), len(wl)) {
		switch {
		case i >= len(got):
			t.Errorf("missing: %s", wl[i])
		case i >= len(wl):
			t.Errorf("extra: %s", got[i])
		case got[i] != wl[i]:
			t.Errorf("got  %s\nwant %s", got[i], wl[i])
		}
	}
	if names := mxNames(); len(names) != len(slices.Compact(slices.Sorted(slices.Values(names)))) {
		t.Error("two fixtures share a name")
	}
}

func mxNames() []string {
	var out []string
	for _, f := range mxFixtures() {
		out = append(out, f.name)
	}
	return out
}
