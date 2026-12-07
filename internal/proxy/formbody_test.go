package proxy

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/standin"
)

// A form body servers split or decode differently from the guards (a ";", a bad "%" escape,
// another charset, a Content-Type that doesn't parse), or one repeating a key a guard or charge
// reads, is refused where anything reads form bodies, compressed or not, so a guard can't be
// bypassed by a server that reads it another way; elsewhere it passes as it came.
func TestAmbiguousFormBodiesAreRefused(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{
			{Name: "no deletes", Method: "POST", To: []pattern.Spec{spec("api.g.test", "/*")},
				Body: []Cond{{Path: "action", Match: m("eq", "delete")}}},
			{Name: "no wipes", Method: "POST", To: []pattern.Spec{spec("api.p.test", "/wipe")}},
			{Name: "no delete mode", Method: "POST", To: []pattern.Spec{spec("api.n.test", "/*")},
				Body: []Cond{{Path: "action.mode", Match: m("eq", "delete")}}},
		},
		Charges:     []Charge{{Method: "POST", To: spec("api.c.test", "/*"), USD: 0.01, PerBody: "count"}},
		VendorUSD:   100,
		Credentials: []Credential{{Name: "person", Flow: FlowAuthCode, Scope: []pattern.Spec{spec("api.o.test", "/*")}}},
	}), map[string]http.HandlerFunc{"api.g.test": echo, "api.n.test": echo, "api.p.test": echo, "api.c.test": echo, "api.o.test": echo, "free.test": echo})
	const form = "application/x-www-form-urlencoded"
	cases := []struct {
		name, url, ct, body string
		gzip                bool
		blocked             string // "" passes
	}{
		{"a ; that a splitting server reads as action=delete", "https://api.g.test/run", form, "x=1;action=delete", false, rec.RefusedBody},
		{"the same, sniffed with no Content-Type", "https://api.g.test/run", "", "x=1;action=delete", false, rec.RefusedBody},
		{"the same, gzipped", "https://api.g.test/run", form, "x=1;action=delete", true, rec.RefusedBody},
		{"a bad escape Go drops", "https://api.g.test/run", form, "action=delete&action=%ZZ", false, rec.RefusedBody},
		{"a repeated guarded key", "https://api.g.test/run", form, "action=view&action=delete", false, rec.RefusedBody},
		{"a repeated guarded key, escaped", "https://api.g.test/run", form, "action=view&act%69on=delete", false, rec.RefusedBody},
		{"another charset", "https://api.g.test/run", form + "; charset=utf-16", "action=view", false, rec.RefusedBody},
		{"a Content-Type that doesn't parse", "https://api.g.test/run", form + "; a=b=c", "action=view", false, rec.RefusedBody},
		{"the guard itself", "https://api.g.test/run", form, "action=delete", false, "no deletes"},
		{"an encoded ;", "https://api.g.test/run", form, "x=1%3Baction%3Ddelete", false, ""},
		{"a repeated key no guard reads", "https://api.g.test/run", form, "tag=a&tag=b&action=view", false, ""},
		{"an appending key", "https://api.g.test/run", form, "action[]=view&action[]=list", false, ""},
		{"JSON holding a ;", "https://api.g.test/run", "application/json", `{"x":"1;action=delete"}`, false, ""},
		{"a repeated nested guarded key", "https://api.n.test/run", form, "action[mode]=view&action[mode]=delete", false, rec.RefusedBody},
		{"a nested guarded key", "https://api.n.test/run", form, "action[mode]=delete", false, "no delete mode"},
		{"a host whose guard reads no body", "https://api.p.test/ok", form, "a=1;b=2", false, ""},
		{"a charge priced by the body: a ;", "https://api.c.test/send", form, "count=1;count=9", false, rec.RefusedBody},
		{"a charge priced by the body: its key twice", "https://api.c.test/send", form, "count=1&count=9", false, rec.RefusedBody},
		{"a charge priced by the body", "https://api.c.test/send", form, "count=1&tag=a&tag=b", false, ""},
		{"an unguarded host", "https://free.test/x", form, "x=1;action=delete&a=%ZZ", false, ""},
	}
	for _, c := range cases {
		body := []byte(c.body)
		var hdr []string
		if c.gzip {
			body, hdr = gzipped(t, body), []string{"Content-Encoding", "gzip"}
		}
		before := e.upstreamCount()
		resp, b := e.post(c.url, c.ct, body, hdr...)
		reached := e.upstreamCount() != before
		if (c.blocked == "") != (resp.StatusCode == 200) || reached != (c.blocked == "") {
			t.Errorf("%s: %d %s (reached the server: %v)", c.name, resp.StatusCode, b, reached)
		}
		if c.blocked != "" && string(b) != `{"error":{"code":"forbidden","message":"forbidden by network policy"}}` {
			t.Errorf("%s: %s", c.name, b)
		}
	}
	for i, l := range e.lines(len(cases)) {
		if stop(l.Request) != cases[i].blocked {
			t.Errorf("%s: blocked %q, want %q", cases[i].name, stop(l.Request), cases[i].blocked)
		}
	}
	// The offline evaluation (sax's guard tests) refuses the same body.
	r, _ := http.NewRequest("POST", "https://api.g.test/run", strings.NewReader("x=1;action=delete"))
	r.Header.Set("Content-Type", form)
	if blocked, err := Blocks(viaJSON(t, Config{Guards: []Guard{{Name: "no deletes", Method: "POST",
		To: []pattern.Spec{spec("api.g.test", "/*")}, Body: []Cond{{Path: "action", Match: m("eq", "delete")}}}}}).Guards[0], r); err != nil || !blocked {
		t.Errorf("offline: %v %v", blocked, err)
	}
}

// The bypasses an independent review of the form rules found (each reached the server before),
// and the legitimate bodies it found refused: refused and passed as each family reads them, online
// and offline (docs/internals/proxy.md, "Form bodies").
func TestFormFamilyBypassesRefused(t *testing.T) {
	guards := []Guard{
		{Name: "no deletes", Method: "POST", To: []pattern.Spec{spec("api.g.test", "/*")},
			Body: []Cond{{Path: "action", Match: m("eq", "delete")}}},
		{Name: "no delete mode", Method: "POST", To: []pattern.Spec{spec("api.n.test", "/*")},
			Body: []Cond{{Path: "action.mode", Match: m("eq", "delete")}}},
		{Name: "no evil payee", Method: "POST", To: []pattern.Spec{spec("api.u.test", "/*")},
			Body: []Cond{{Path: "pay_to", Match: m("eq", "evil")}}},
	}
	e := newEnv(t, viaJSON(t, Config{Guards: guards}), map[string]http.HandlerFunc{"api.g.test": echo, "api.n.test": echo, "api.u.test": echo})
	const form = "application/x-www-form-urlencoded"
	mp := "--BB\r\nContent-Disposition: form-data; name=\"x\"; name=\"action\"\r\n\r\ndelete\r\n--BB\r\nContent-Disposition: form-data; name=\"ok\"\r\n\r\n1\r\n--BB--\r\n"
	mpMix := "--BB\r\nContent-Disposition: form-data; name=\"action\"\r\n\r\ndelete\r\n--BB\r\nContent-Disposition: form-data; name=\"action[]\"\r\n\r\nview\r\n--BB--\r\n"
	for _, c := range []struct {
		name, host, body string
		cts              []string // the Content-Type headers sent (none: no header)
		refused          bool
	}{
		{"a scalar, then the same key with brackets", "api.g.test", "action=delete&action[]=view", []string{form}, true},
		{"a nested scalar, then a deeper key", "api.n.test", "action[mode]=delete&action[mode][c]=view", []string{form}, true},
		{"no Content-Type, a space in the body (Rack reads a form)", "api.g.test", "action=delete&x=a b", nil, true},
		{"a Content-Type list (Rack splits at ,)", "api.g.test", "action=delete&x=a b", []string{form + ", text/plain"}, true},
		{"a multipart part naming its field twice", "api.g.test", mp, []string{"multipart/form-data; boundary=BB"}, true},
		{"multipart: a scalar and a container", "api.g.test", mpMix, []string{"multipart/form-data; boundary=BB"}, true},
		{"PHP's . to _", "api.u.test", "pay_to=ok&pay.to=evil", []string{form}, true},
		{"PHP's . to _, alone", "api.u.test", "pay.to=evil", []string{form}, true},
		{"PHP's unmatched [ to _", "api.u.test", "pay[to=evil", []string{form}, true},
		{"ASP.NET's case-insensitive keys", "api.g.test", "action=view&ACTION=delete", []string{form}, true},
		{"ASP.NET's case-insensitive keys, alone", "api.g.test", "ACTION=delete", []string{form}, true},
		{"a NUL in a key (PHP cuts the name there)", "api.g.test", "action%00x=delete", []string{form}, true},
		{"a dotted key a binder nests", "api.n.test", "action.mode=delete", []string{form}, true},
		{"[] beside an explicit index", "api.n.test", "action[]=view&action[0]=delete", []string{form}, true},
		{"two Content-Type headers", "api.g.test", "action=delete&x=a b", []string{"text/plain", form}, true},
		{"fetch's URLSearchParams charset", "api.g.test", "action=view", []string{form + ";charset=UTF-8"}, false},
		{"Apache HttpClient's ISO-8859-1", "api.g.test", "action=view", []string{form + "; charset=ISO-8859-1"}, false},
		{"utf8 without a dash", "api.g.test", "action=view", []string{form + "; charset=utf8"}, false},
		{"nested fields", "api.n.test", "action[mode]=view&action[note]=x", []string{form}, false},
	} {
		mk := func() *http.Request {
			req, _ := http.NewRequest("POST", "https://"+c.host+"/r", strings.NewReader(c.body))
			for _, ct := range c.cts {
				req.Header.Add("Content-Type", ct)
			}
			return req
		}
		before := e.upstreamCount()
		resp, b := e.do(mk())
		reached := e.upstreamCount() != before
		if reached == c.refused || (c.refused && resp.StatusCode != 403) {
			t.Errorf("%s: %d %s (reached the server: %v)", c.name, resp.StatusCode, b, reached)
		}
		// Offline, the guard on the host refuses it the same way.
		for _, g := range viaJSON(t, Config{Guards: guards}).Guards {
			if g.To[0].Host != c.host {
				continue
			}
			if blocked, err := Blocks(g, mk()); err != nil || blocked != c.refused {
				t.Errorf("%s offline: %v %v", c.name, blocked, err)
			}
		}
	}
}

// Grant detection reads the agent's form as the guards do: a grant whose ";" a splitting server
// reads as grant_type, a repeated grant_type, or a grant_type another family reads under another
// spelling is refused before it reaches the token endpoint (and so is a ";" in a grant host's
// query), while an escaped ";" grants and is substituted as before.
func TestSemicolonGrantBodyRefused(t *testing.T) {
	const realAccess = "fo_at_REALACCESS0123456789abcdef"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			io.WriteString(w, "access_token="+realAccess)
		},
	})
	const form = "application/x-www-form-urlencoded"
	before := e.upstreamCount()
	for _, body := range []string{"client_id=c;grant_type=authorization_code&code=x", "grant_type=authorization_code&code=%ZZ", "grant_type=refresh_token&grant_type=authorization_code", "GRANT_TYPE=authorization_code&code=x"} {
		if resp, b := e.post("https://oauth.test/token", form, []byte(body)); resp.StatusCode != 403 || bytes.Contains(b, []byte(realAccess)) {
			t.Errorf("%q: %d %s", body, resp.StatusCode, b)
		}
	}
	if resp, b := e.do(rawReq("POST", "https", "oauth.test", "/token?a=1;grant_type=authorization_code", nil)); resp.StatusCode != 403 || bytes.Contains(b, []byte(realAccess)) {
		t.Errorf("a ; in a grant host's query: %d %s", resp.StatusCode, b)
	}
	if e.upstreamCount() != before {
		t.Fatal("an ambiguous grant reached the token endpoint")
	}
	ls := e.lines(5)
	for i, want := range []string{rec.RefusedBody, rec.RefusedBody, rec.RefusedBody, rec.RefusedBody, rec.RefusedQuery} {
		if stop(ls[i].Request) != want {
			t.Errorf("line %d: blocked %q, want %q", i, stop(ls[i].Request), want)
		}
	}
	resp, b := e.post("https://oauth.test/token", form, []byte("grant_type=authorization_code&code=x&state=a%3Bb"))
	if resp.StatusCode != 200 || bytes.Contains(b, []byte(realAccess)) || !bytes.Contains(b, []byte("access_token=")) {
		t.Errorf("an escaped ; in a grant: %d %s", resp.StatusCode, b)
	}
	assertNoSecrets(t, e.dir, realAccess)
}

// A form token response read leniently (pairs at "&" and ";", each valid escape decoded beside a
// bad one) is rewritten and checked the same way: a token spelled with an escape no textual form
// catches, after a bad escape and a ";", never reaches the agent.
func TestLenientTokenResponseNeverLeaks(t *testing.T) {
	const realAccess = "fo_at_REALACCESS0123456789abcdef"
	spelled := "fo_at_%52EALACCESS0123456789abcdef" // R as %52
	for _, resp := range []string{
		"x=%ZZ;access_token=" + spelled + "&token_type=bearer",
		"x=%ZZ&access_token=" + spelled + ";token_type=bearer",
		"scope=a;b&access_token=" + spelled,
	} {
		e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
			"oauth.test": func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
				io.WriteString(w, resp)
			},
		})
		r, b := e.post("https://oauth.test/token", "application/x-www-form-urlencoded", []byte("grant_type=authorization_code&code=c"))
		read := query.LenientForm(string(b))
		if bytes.Contains(b, []byte(realAccess)) || bytes.Contains(b, []byte(spelled)) || strings.Contains(strings.Join(read["access_token"], ","), realAccess) {
			t.Errorf("%q: the real token reached the agent: %d %s", resp, r.StatusCode, b)
		}
		if r.StatusCode != 200 && r.StatusCode != 502 {
			t.Errorf("%q: %d %s", resp, r.StatusCode, b)
		}
	}
}

// Rewriting a form token response keeps every separator where it was: the token field is replaced
// in place, before and after a ";" alike.
func TestRewriteFormTokensKeepsSeparators(t *testing.T) {
	const real, sub = "fo_at_REALACCESS0123456789abcdef", "fo_at_subtokSUB0123456789abcdefg"
	for in, want := range map[string]string{
		"x=1;access_token=" + real + ";scope=a": "x=1;access_token=" + sub + ";scope=a",
		"access_token=" + real + "&scope=a;b":   "access_token=" + sub + "&scope=a;b",
		"scope=a;access_token=" + real:          "scope=a;access_token=" + sub,
	} {
		out, ok := rewriteTokens([]byte(in), true, [][2]string{{real, sub}})
		if !ok || out != want {
			t.Errorf("rewriteTokens(%q) = %q, %v; want %q", in, out, ok, want)
		}
	}
}

// Token fields at any depth of a JSON token response are substituted (Slack's oauth.v2.access puts
// the user's token under authed_user, beside or without a bot token at the top), in arrays too; a
// response repeating any key, a parent included, fails closed; and one with several Content-Types
// naming a token field fails closed.
func TestNestedTokensSubstituted(t *testing.T) {
	bot := "xoxb-" + "FAKEBOT0123456789-abcdefghijklmnop"
	user := "xoxp-" + "FAKEUSER0123456789-abcdefghijklmnop"
	user2 := "xoxp-" + "FAKEUSERTWO0123456-abcdefghijklmnop"
	for _, c := range []struct {
		name, path, resp string
		cts              []string
		ok               bool
	}{
		{"bot and user", "/api/oauth.v2.access", `{"ok":true,"access_token":"` + bot + `","token_type":"bot","authed_user":{"id":"U1","access_token":"` + user + `","token_type":"user"}}`, nil, true},
		{"user only", "/api/oauth.v2.access", `{"ok":true,"authed_user":{"id":"U1","access_token":"` + user + `","token_type":"user"}}`, nil, true},
		{"in an array", "/api/oauth.v2.access", `[{"access_token":"` + bot + `"},{"data":{"refresh_token":"` + user + `"}}]`, nil, true},
		{"a parent given twice", "/api/oauth.v2.access", `{"access_token":"` + bot + `","authed_user":{"access_token":"` + user + `"},"authed_user":{"access_token":"` + user2 + `"}}`, nil, false},
		{"a masked top token beside a real nested one", "/api/oauth.v2.access", `{"access_token":"****","token_type":"bearer","authed_user":{"access_token":"` + user + `"}}`, nil, false},
		{"several Content-Types", "/api/oauth.v2.access", `{"authed_user":{"access_token":"` + user + `"}}`, []string{"text/html", "application/json"}, false},
		{"several Content-Types, not a grant, an escaped key", "/api/other", `{"\u0061ccess_token":"` + user + `","token_type":"bearer"}`, []string{"text/html", "application/json"}, false},
		// Not a grant (no grant_type), but shaped as a token response deeper down: substituted.
		{"shaped deeper, not a grant", "/api/other", `{"data":{"access_token":"` + user + `","token_type":"bearer"}}`, nil, true},
	} {
		e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
			"oauth.test": func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if len(c.cts) == 0 {
					w.Header().Set("Content-Type", "application/json")
				}
				for _, ct := range c.cts {
					w.Header().Add("Content-Type", ct)
				}
				io.WriteString(w, c.resp)
			},
		})
		body := "grant_type=authorization_code&code=c"
		if c.path == "/api/other" {
			body = "q=1"
		}
		r, b := e.post("https://oauth.test"+c.path, "application/x-www-form-urlencoded", []byte(body))
		for _, real := range []string{bot, user, user2} {
			if bytes.Contains(b, []byte(real)) {
				t.Errorf("%s: a real token reached the agent: %d", c.name, r.StatusCode)
			}
		}
		if (r.StatusCode == 200) != c.ok {
			t.Errorf("%s: %d %s", c.name, r.StatusCode, b)
		}
		if c.ok && !bytes.Contains(bytes.ToLower(b), []byte(standin.SubMarker)) {
			t.Errorf("%s: no substitute in %s", c.name, b)
		}
		assertNoSecrets(t, e.dir, bot, user, user2)
	}
}

// tokenServer is a grant credential's scope (oauth.test) whose every response is resp, typed ct
// ("" for no Content-Type).
func tokenServer(t *testing.T, pass bool, ct, resp string) *testEnv {
	return newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, pass)}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			} else {
				w.Header()["Content-Type"] = nil
			}
			io.WriteString(w, resp)
		},
	})
}

// Token paths never collide (a key holding "." or "\", the empty key, numeric keys beside array
// indices), and a token field is found under any case a case-insensitive client (Go's
// encoding/json, x/oauth2) reads: two keys folding to one field fail closed, whatever their values,
// a BOM before the document included.
func TestTokenPathCollisionAndCaseVariants(t *testing.T) {
	t1 := "tokAAAA" + "1111111111abcdefghijklmnopqrstuv"
	t2 := "tokBBBB" + "2222222222abcdefghijklmnopqrstuv"
	for _, c := range []struct {
		name, resp string
		pass, ok   bool
	}{
		{"a.b beside a{b}", `{"a.b":{"access_token":"` + t1 + `","token_type":"bearer"},"a":{"b":{"access_token":"` + t2 + `","token_type":"bearer"}}}`, false, true},
		{"the root beside the empty key", `{"access_token":"` + t1 + `","":{"access_token":"` + t2 + `"}}`, false, true},
		{"the empty key's array beside a numeric key", `{"":[{"access_token":"` + t1 + `"}],"0":{"access_token":"` + t2 + `"}}`, false, true},
		{"backslashes in keys", `{"a\\":{"b":{"access_token":"` + t1 + `"}},"a\\.b":{"access_token":"` + t2 + `"}}`, false, true},
		{"ACCESS_TOKEN alone", `{"ACCESS_TOKEN":"` + t1 + `","token_type":"bearer"}`, false, true},
		{"a case variant beside the field", `{"access_token":"` + t1 + `","token_type":"bearer","ACCESS_TOKEN":"` + t2 + `"}`, false, false},
		{"a case variant with another type", `{"access_token":123,"ACCESS_TOKEN":"` + t2 + `"}`, false, false},
		{"token_type twice under folding", `{"token_type":"bearer","TOKEN_TYPE":"mac","access_token":"` + t1 + `"}`, false, false},
		{"a BOM before a repeated field, pass_tokens", "\xEF\xBB\xBF" + `{"access_token":"` + t1 + `","access_token":"` + t2 + `"}`, true, false},
		{"a BOM before a case variant", "\xEF\xBB\xBF" + `{"access_token":"` + t1 + `","Access_Token":"` + t2 + `"}`, false, false},
	} {
		e := tokenServer(t, c.pass, "application/json", c.resp)
		r, b := e.post("https://oauth.test/token", "application/x-www-form-urlencoded", []byte("grant_type=authorization_code&code=c"))
		if (r.StatusCode == 200) != c.ok {
			t.Errorf("%s: %d %s", c.name, r.StatusCode, b)
		}
		if !c.pass && (bytes.Contains(b, []byte(t1)) || bytes.Contains(b, []byte(t2))) {
			t.Errorf("%s: a real token reached the agent", c.name)
		}
	}
}

// A response in a grant credential's scope that isn't a grant, shaped as a token response, is
// substituted however it's typed or spelled: a BOM first, a form type on a JSON body (and a body
// both readings find tokens in fails closed), a JSON string that's a form to a form reader, a
// Content-Type that doesn't parse, text/plain or none, upper-case field names.
func TestTokenResponseShapesNotMissed(t *testing.T) {
	t1 := "tokAAAA" + "1111111111abcdefghijklmnopqrstuv"
	t2 := "tokBBBB" + "2222222222abcdefghijklmnopqrstuv"
	shaped := `{"access_token":"` + t1 + `","token_type":"bearer"}`
	for _, c := range []struct {
		name, ct, resp string
		ok             bool
	}{
		{"a BOM first", "application/json", "\xEF\xBB\xBF" + shaped, true},
		{"a form type on a JSON body", "application/x-www-form-urlencoded", shaped, true},
		{"a Content-Type that doesn't parse", "application/json; a=1; a=2", shaped, true},
		{"text/plain", "text/plain", shaped, true},
		{"no Content-Type", "", shaped, true},
		{"upper-case names", "application/json", `{"ACCESS_TOKEN":"` + t1 + `","TOKEN_TYPE":"bearer"}`, true},
		{"a JSON string that's a form", "application/x-www-form-urlencoded", `"x=1&access_token=` + t1 + `&token_type=bearer"`, true},
		{"a JSON object a form reader reads tokens in", "application/x-www-form-urlencoded", `{"x":"&access_token=` + t1 + `&token_type=bearer&"}`, true},
		{"tokens in both readings", "text/plain", `{"access_token":"` + t2 + `","token_type":"bearer","x":"&access_token=` + t1 + `&token_type=bearer&"}`, false},
	} {
		e := tokenServer(t, false, c.ct, c.resp)
		r, b := e.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("q=1"))
		if bytes.Contains(b, []byte(t1)) || bytes.Contains(b, []byte(t2)) {
			t.Errorf("%s: a real token reached the agent: %d", c.name, r.StatusCode)
		}
		if (r.StatusCode == 200) != c.ok {
			t.Errorf("%s: %d %s", c.name, r.StatusCode, b)
		}
	}
	// A masked "****" alone passes as it came, whatever its case.
	e := tokenServer(t, false, "application/json", `{"ACCESS_TOKEN":"****","TOKEN_TYPE":"bearer"}`)
	if r, b := e.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("q=1")); r.StatusCode != 200 || !bytes.Contains(b, []byte("****")) {
		t.Errorf("masked: %d %s", r.StatusCode, b)
	}
}

// A JSON body whose keys a case-insensitive binder (Go's encoding/json, .NET, Jackson) reads as a
// guarded key, or whose guarded number a decimal reader reads otherwise, is refused where
// anything reads bodies, online and offline; normal SDK bodies pass, and an unguarded host takes
// anything.
func TestJSONKeyVariantsRefused(t *testing.T) {
	guards := []Guard{
		{Name: "no deletes", Method: "POST", To: []pattern.Spec{spec("api.g.test", "/*")},
			Body: []Cond{{Path: "action", Match: m("eq", "delete")}}},
		{Name: "no big refunds", Method: "POST", To: []pattern.Spec{spec("api.r.test", "/*")},
			Body: []Cond{{Path: "amount", Match: m("eq", 9007199254740992.0)}}},
		{Name: "no mutations", Method: "POST", To: []pattern.Spec{spec("api.q.test", "/graphql")},
			GraphQL: &GraphQLCond{Kind: "mutation"}},
	}
	e := newEnv(t, viaJSON(t, Config{Guards: guards, Credentials: []Credential{{Name: "person", Flow: FlowAuthCode,
		Scope: []pattern.Spec{spec("api.o.test", "/*")}}}}), map[string]http.HandlerFunc{
		"api.g.test": echo, "api.r.test": echo, "api.q.test": echo, "api.o.test": echo, "free.test": echo})
	const js = "application/json"
	for _, c := range []struct {
		name, host, path, ct, body string
		refused                    bool
	}{
		{"an upper-case guarded key", "api.g.test", "/r", js, `{"ACTION":"delete"}`, true},
		{"a case variant beside the key", "api.g.test", "/r", js, `{"action":"view","Action":"delete"}`, true},
		{"sniffed JSON", "api.g.test", "/r", "text/plain", `{"ACTION":"delete"}`, true},
		{"a +json type", "api.g.test", "/r", "application/vnd.api+json", `{"ACTION":"delete"}`, true},
		{"an escaped key", "api.g.test", "/r", js, `{"\u0041CTION":"delete"}`, true},
		{"the guard itself", "api.g.test", "/r", js, `{"action":"delete"}`, true},
		{"a form-typed JSON body", "api.g.test", "/r", "application/x-www-form-urlencoded", `{"ACTION":"delete"}`, true},
		{"a normal body", "api.g.test", "/r", js, `{"action":"view","customerId":"cus_1","Metadata":{"OrderID":"7"}}`, false},
		{"a number a decimal reader reads otherwise", "api.r.test", "/r", js, `{"amount":9007199254740993}`, true},
		{"normal floats", "api.r.test", "/r", js, `{"amount":19.99,"ratio":0.30000000000000004}`, false},
		{"QUERY a Go GraphQL server reads", "api.q.test", "/graphql", js, `{"QUERY":"mutation{x}"}`, true},
		{"a normal GraphQL query", "api.q.test", "/graphql", js, `{"query":"query{x}","variables":{"First":1}}`, false},
		{"GRANT_TYPE on a grant host", "api.o.test", "/token", js, `{"GRANT_TYPE":"authorization_code","code":"c"}`, true},
		{"an unguarded host", "free.test", "/r", js, `{"ACTION":"delete","Action":"x"}`, false},
	} {
		mk := func() *http.Request {
			req, _ := http.NewRequest("POST", "https://"+c.host+c.path, strings.NewReader(c.body))
			req.Header.Set("Content-Type", c.ct)
			return req
		}
		before := e.upstreamCount()
		resp, b := e.do(mk())
		reached := e.upstreamCount() != before
		if reached == c.refused || (c.refused && resp.StatusCode != 403) {
			t.Errorf("%s: %d %s (reached: %v)", c.name, resp.StatusCode, b, reached)
		}
		for _, g := range viaJSON(t, Config{Guards: guards}).Guards {
			if g.To[0].Host != c.host {
				continue
			}
			if blocked, err := Blocks(g, mk()); err != nil || blocked != c.refused {
				t.Errorf("%s offline: %v %v", c.name, blocked, err)
			}
		}
	}
}
