package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// placedCred is a static credential whose key goes only where places say.
func placedCred(places ...string) Credential {
	return Credential{Name: "vendor", Flow: FlowStatic,
		Parts: map[string]Part{"key": {Placeholder: phKey, Real: realKey, Placement: places}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}
}

// sent is everything the upstream got, joined, to look for values in.
func sent(r *http.Request, body []byte) string {
	s := r.URL.String() + fmt.Sprint(r.Header) + string(body)
	if d, err := url.QueryUnescape(s); err == nil {
		s += d
	}
	return s
}

func unswapped(cred, part, where, why string) rec.Unswapped {
	return rec.Unswapped{Credential: cred, Part: part, Where: where, Why: why}
}

// A key placed in Authorization alone is swapped there and nowhere else: the same placeholder in
// another header, the path, a query key and a body field goes upstream as it was sent, and the
// record names each place.
// Whatever scheme Authorization's value carries (sax-check places "bearer" and any other scheme
// it's told, such as "token", as header:Authorization), the placeholder is swapped there alone.
func TestPlacementUndeclaredGoesUnchanged(t *testing.T) {
	for _, scheme := range []string{"Bearer", "Token"} {
		t.Run(scheme, func(t *testing.T) {
			e := newEnv(t, Config{Credentials: []Credential{placedCred("header:Authorization")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
			body := fmt.Sprintf(`{"content":%q,"n":1}`, phKey)
			e.post("https://api.vendor.test/v1/notes/"+phKey+"?q="+phKey, "application/json", []byte(body),
				"Authorization", scheme+" "+phKey, "X-Note", phKey)
			r, got := e.last()
			if r.Header.Get("Authorization") != scheme+" "+realKey {
				t.Errorf("Authorization %q", r.Header.Get("Authorization"))
			}
			if r.Header.Get("X-Note") != phKey || r.URL.Query().Get("q") != phKey || !strings.Contains(r.URL.Path, phKey) || string(got) != body {
				t.Errorf("an undeclared place was swapped: %s %v %s", r.URL, r.Header, got)
			}
			want := []rec.Unswapped{
				unswapped("vendor", "key", "body:content", rec.UnswappedUndeclared),
				unswapped("vendor", "key", "header:X-Note", rec.UnswappedUndeclared),
				unswapped("vendor", "key", "path", rec.UnswappedUndeclared),
				unswapped("vendor", "key", "query:q", rec.UnswappedUndeclared),
			}
			if l := e.lines(1)[0]; !reflect.DeepEqual(l.Request.Unswapped, want) {
				t.Errorf("unswapped %+v", l.Request.Unswapped)
			}
			assertNoSecrets(t, e.dir, realKey)
		})
	}
}

// Each kind of place swaps: a header (inside its value), a query key, a form, JSON and multipart
// field, the Basic user and password; one part may have several places.
func TestPlacementEachKindSwaps(t *testing.T) {
	cred := placedCred("header:X-Api-Key", "query:api_key", "body:api_key", "basic:user")
	cred.Parts["secret"] = Part{Placeholder: phSecret, Real: realSecret, Placement: []string{"basic:password"}}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	check := func(name, want string) {
		t.Helper()
		r, b := e.last()
		all := sent(r, b)
		if !strings.Contains(all, want) || strings.Contains(all, phKey) || strings.Contains(all, phSecret) {
			t.Errorf("%s: upstream got %s", name, all)
		}
		if l := e.lines(1); len(l[len(l)-1].Request.Unswapped) > 0 {
			t.Errorf("%s: unswapped %+v", name, l[len(l)-1].Request.Unswapped)
		}
	}
	e.get("https://api.vendor.test/v1/x", "X-Api-Key", "Token "+phKey)
	check("header", "Token "+realKey)
	e.get("https://api.vendor.test/v1/x?n=1&api_key=" + phKey)
	check("query", "api_key="+url.QueryEscape(realKey))
	e.post("https://api.vendor.test/v1/x", "application/x-www-form-urlencoded", []byte("n=1&api_key="+phKey))
	check("form", "n=1&api_key="+url.QueryEscape(realKey))
	e.post("https://api.vendor.test/v1/x", "application/json", []byte(`{"n": 1, "api_key": "`+phKey+`"}`))
	if _, b := e.last(); string(b) != `{"n": 1, "api_key": "`+realKey+`"}` {
		t.Errorf("json bytes changed beyond the value: %s", b)
	}
	var mb bytes.Buffer
	mw := multipart.NewWriter(&mb)
	mw.WriteField("api_key", phKey)
	mw.Close()
	e.post("https://api.vendor.test/v1/x", mw.FormDataContentType(), mb.Bytes())
	check("multipart", realKey)
	basic := base64.StdEncoding.EncodeToString([]byte(phKey + ":" + phSecret))
	e.get("https://api.vendor.test/v1/x", "Authorization", "Basic "+basic)
	if r, _ := e.last(); func() bool { u, p, _ := r.BasicAuth(); return u != realKey || p != realSecret }() {
		t.Errorf("basic %q", r.Header.Get("Authorization"))
	}
	assertNoSecrets(t, e.dir, realKey, realSecret)
}

// Basic components: the placeholder raw or form-escaped (client_secret_basic) is swapped; a
// component holding more than the placeholder isn't, and is recorded as partial; a component the
// part isn't placed in is recorded as undeclared.
func TestPlacementBasicComponents(t *testing.T) {
	ph := "ph+key/0000000000000="
	cred := Credential{Name: "vendor", Flow: FlowStatic,
		Parts: map[string]Part{"key": {Placeholder: ph, Real: "real+key/1111111111111=", Placement: []string{"basic:password"}}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	send := func(user, pass string) (string, string, []rec.Unswapped) {
		t.Helper()
		e.get("https://api.vendor.test/v1/x", "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
		r, _ := e.last()
		u, p, _ := r.BasicAuth()
		l := e.lines(1)
		return u, p, l[len(l)-1].Request.Unswapped
	}
	if _, p, _ := send("id", ph); p != "real+key/1111111111111=" {
		t.Errorf("raw password %q", p)
	}
	if _, p, _ := send("id", url.QueryEscape(ph)); p != url.QueryEscape("real+key/1111111111111=") {
		t.Errorf("escaped password %q", p)
	}
	if _, p, left := send("id", "x"+ph); p != "x"+ph || !reflect.DeepEqual(left, []rec.Unswapped{unswapped("vendor", "key", "basic:password", rec.UnswappedPartial)}) {
		t.Errorf("partial password %q %+v", p, left)
	}
	if u, _, left := send(ph, "pw"); u != ph || !reflect.DeepEqual(left, []rec.Unswapped{unswapped("vendor", "key", "basic:user", rec.UnswappedUndeclared)}) {
		t.Errorf("undeclared user %q %+v", u, left)
	}
}

// A store-and-read-back attack: the agent stores the key at the vendor in a field the vendor keeps
// (a note), then reads it back in a form the shield doesn't know (gzipped, then base64 twice). With
// the key placed in Authorization alone, the note stores the placeholder: no real key is there to
// read back.
func TestPlacementStoreAndReadBack(t *testing.T) {
	var mu sync.Mutex
	var stored []byte
	notes := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+realKey {
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" {
			stored, _ = io.ReadAll(r.Body)
			w.WriteHeader(201)
			return
		}
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		zw.Write(stored)
		zw.Close()
		once := base64.StdEncoding.EncodeToString(gz.Bytes())
		io.WriteString(w, base64.StdEncoding.EncodeToString([]byte(once)))
	}
	e := newEnv(t, Config{Credentials: []Credential{placedCred("header:Authorization")}}, map[string]http.HandlerFunc{"api.vendor.test": notes})
	resp, _ := e.post("https://api.vendor.test/v1/notes", "application/json", []byte(fmt.Sprintf(`{"content":%q}`, phKey)), "Authorization", "Bearer "+phKey)
	if resp.StatusCode != 201 {
		t.Fatalf("store: %d", resp.StatusCode)
	}
	mu.Lock()
	if bytes.Contains(stored, []byte(realKey)) || !bytes.Contains(stored, []byte(phKey)) {
		t.Errorf("the vendor stored %s", stored)
	}
	mu.Unlock()
	_, got := e.get("https://api.vendor.test/v1/notes", "Authorization", "Bearer "+phKey)
	once, _ := base64.StdEncoding.DecodeString(string(got))
	gz, _ := base64.StdEncoding.DecodeString(string(once))
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("read back %q: %v", got, err)
	}
	plain, _ := io.ReadAll(zr)
	if bytes.Contains(plain, []byte(realKey)) || !bytes.Contains(plain, []byte(phKey)) {
		t.Errorf("read back %s", plain)
	}
	if l := e.lines(2)[0]; !reflect.DeepEqual(l.Request.Unswapped, []rec.Unswapped{unswapped("vendor", "key", "body:content", rec.UnswappedUndeclared)}) {
		t.Errorf("unswapped %+v", l.Request.Unswapped)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A declared place the proxy can't read one way only is never swapped, and the record says
// ambiguous: a JSON key given twice or beside a case-folded twin, a form with ";", a query key
// given twice, two Content-Types, a multipart field given twice. A multipart file part named as
// the field, filename="" included, isn't a text field.
func TestPlacementAmbiguousNeverSwapped(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{placedCred("body:key", "query:key")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	multi := func(build func(*multipart.Writer)) (string, []byte) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		build(mw)
		mw.Close()
		return mw.FormDataContentType(), b.Bytes()
	}
	twiceCT, twice := multi(func(mw *multipart.Writer) { mw.WriteField("key", phKey); mw.WriteField("key", "x") })
	fileCT, file := multi(func(mw *multipart.Writer) {
		h := make(map[string][]string)
		h["Content-Disposition"] = []string{`form-data; name="key"; filename=""`}
		w, _ := mw.CreatePart(h)
		io.WriteString(w, phKey)
	})
	for _, c := range []struct {
		name, ct, where string
		body            []byte
		target          string
		extraCT         bool
	}{
		{"json repeated key", "application/json", "body:key", []byte(`{"key":"` + phKey + `","key":"` + phKey + `"}`), "/v1/x", false},
		{"json folded twin", "application/json", "body:key", []byte(`{"key":"` + phKey + `","Key":"x"}`), "/v1/x", false},
		{"form semicolon", "application/x-www-form-urlencoded", "body:key", []byte("key=" + phKey + ";n=1"), "/v1/x", false},
		{"two content types", "application/json", "body:key", []byte(`{"key":"` + phKey + `"}`), "/v1/x", true},
		{"multipart twice", twiceCT, "body:key", twice, "/v1/x", false},
		{"multipart file", fileCT, "body:key", file, "/v1/x", false},
		{"query twice", "", "query:key", nil, "/v1/x?key=" + phKey + "&key=" + phKey, false},
	} {
		req, _ := http.NewRequest("POST", "https://api.vendor.test"+c.target, bytes.NewReader(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		if c.extraCT {
			req.Header.Add("Content-Type", "text/plain")
		}
		e.do(req)
		r, b := e.last()
		if r == nil {
			t.Errorf("%s: not sent", c.name)
			continue
		}
		if all := sent(r, b); strings.Contains(all, realKey) {
			t.Errorf("%s: swapped: %s", c.name, all)
		}
		l := e.lines(1)
		left := l[len(l)-1].Request.Unswapped
		found := false
		for _, u := range left {
			found = found || (strings.HasPrefix(u.Where, c.where) && u.Why == rec.UnswappedAmbiguous) // a repeated field reads as key.0
		}
		if !found {
			t.Errorf("%s: unswapped %+v", c.name, left)
		}
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A body is swapped only under an explicit Content-Type it reads: a form sniffed from text/plain
// (a note upload) isn't a form.
func TestPlacementNoSniffedBodies(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{placedCred("body:key")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, ct := range []string{"text/plain", "application/octet-stream"} {
		e.post("https://api.vendor.test/v1/x", ct, []byte("key="+phKey))
		if _, b := e.last(); string(b) != "key="+phKey {
			t.Errorf("%s: %s", ct, b)
		}
	}
}

// A declared field in a body the proxy reads but doesn't swap (gzip inside S3's streaming framing,
// which a swap would put out of step with its signature) goes unswapped, recorded as unread; an encoded-separator path withholds a path-scoped credential, recorded as
// withheld.
func TestPlacementUnreadAndWithheld(t *testing.T) {
	cred := placedCred("body:key", "header:Authorization")
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/v1/accounts/1/*")}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	fmt.Fprintf(zw, `{"key":%q}`, phKey)
	zw.Close()
	framed := append([]byte(fmt.Sprintf("%x\r\n", gz.Len())), gz.Bytes()...)
	framed = append(framed, "\r\n0\r\n\r\n"...)
	e.post("https://api.vendor.test/v1/accounts/1/x", "application/json", framed, "Content-Encoding", "aws-chunked, gzip",
		"X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER")
	l := e.lines(1)
	if got := l[len(l)-1].Request.Unswapped; !reflect.DeepEqual(got, []rec.Unswapped{unswapped("vendor", "key", "body:key", rec.UnswappedUnread)}) {
		t.Errorf("framed gzip: %+v", got)
	}
	req := rawReq("GET", "https", "api.vendor.test", "/v1/accounts/2%2F..%2F1/x", nil)
	req.Header.Set("Authorization", "Bearer "+phKey)
	e.do(req)
	if r, _ := e.last(); r.Header.Get("Authorization") != "Bearer "+phKey {
		t.Errorf("withheld credential swapped: %q", r.Header.Get("Authorization"))
	}
	l = e.lines(2)
	if got := l[len(l)-1].Request.Unswapped; !reflect.DeepEqual(got, []rec.Unswapped{unswapped("vendor", "key", "header:Authorization", rec.UnswappedWithheld)}) {
		t.Errorf("withheld: %+v", got)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// An obtained token's substitute goes in Authorization; a refresh token's also in refresh_token,
// only at the endpoint that issued it: the same field to the API stays a substitute.
func TestPlacementSubstitutes(t *testing.T) {
	realAccess, realRefresh := "at_REALACCESS-0123456789abcdef", "rt_REALREFRESH-0123456789abcdef"
	var gotRefresh string
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			if r.Form.Get("grant_type") == "refresh_token" {
				gotRefresh = r.Form.Get("refresh_token")
			}
			fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, realAccess, realRefresh)
		},
		"api.acmeprint.test": echo,
	})
	basic := base64.StdEncoding.EncodeToString([]byte(phClient + ":" + phCSec))
	_, b := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"), "Authorization", "Basic "+basic)
	var tok struct{ AccessToken, RefreshToken string }
	if err := json.Unmarshal(bytes.ReplaceAll(bytes.ReplaceAll(b, []byte("access_token"), []byte("AccessToken")), []byte("refresh_token"), []byte("RefreshToken")), &tok); err != nil || tok.RefreshToken == "" {
		t.Fatalf("token response %s", b)
	}
	e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=refresh_token&refresh_token="+url.QueryEscape(tok.RefreshToken)))
	if gotRefresh != realRefresh {
		t.Errorf("refresh at the issuer: %q", gotRefresh)
	}
	e.post("https://api.acmeprint.test/v1/jobs", "application/json", []byte(fmt.Sprintf(`{"refresh_token":%q}`, tok.RefreshToken)), "Authorization", "Bearer "+tok.AccessToken)
	r, body := e.last()
	if r.Header.Get("Authorization") != "Bearer "+realAccess || !bytes.Contains(body, []byte(tok.RefreshToken)) {
		t.Errorf("api got %q %s", r.Header.Get("Authorization"), body)
	}
	l := e.lines(3)
	if got := l[len(l)-1].Request.Unswapped; !reflect.DeepEqual(got, []rec.Unswapped{unswapped("acme-sandbox", "token", "body:refresh_token", rec.UnswappedUndeclared)}) {
		t.Errorf("unswapped %+v", got)
	}
	assertNoSecrets(t, e.dir, realAccess, realRefresh, realCSec)
}

// Config.Validate requires a placement for every swapped part, refuses a malformed one, and one
// on a part that's never swapped (signing, mcp_oauth, shield_only).
func TestPlacementValidate(t *testing.T) {
	base := func(c Credential) Config { return Config{OutDir: t.TempDir(), Credentials: []Credential{c}} }
	part := func(places ...string) map[string]Part {
		return map[string]Part{"key": {Placeholder: phKey, Real: realKey, Placement: places}}
	}
	scope := []pattern.Spec{spec("api.vendor.test", "/*")}
	for name, c := range map[string]struct {
		cred Credential
		want string
	}{
		"none":          {Credential{Name: "v", Flow: FlowStatic, Parts: part(), Scope: scope}, `credential "v" part "key" has no placement: say where its value goes`},
		"kind":          {Credential{Name: "v", Flow: FlowStatic, Parts: part("cookie:sid"), Scope: scope}, "want"},
		"basic":         {Credential{Name: "v", Flow: FlowStatic, Parts: part("basic:token"), Scope: scope}, "want"},
		"empty":         {Credential{Name: "v", Flow: FlowStatic, Parts: part("query:"), Scope: scope}, "want"},
		"header name":   {Credential{Name: "v", Flow: FlowStatic, Parts: part("header:X Key"), Scope: scope}, "isn't a header name"},
		"proxy auth":    {Credential{Name: "v", Flow: FlowStatic, Parts: part("header:proxy-authorization"), Scope: scope}, "never sends"},
		"signing":       {Credential{Name: "v", Flow: FlowSigning, Parts: map[string]Part{"s": {Real: realSign, Placement: []string{"header:X"}}}, Scope: scope}, "never swapped"},
		"shield placed": {Credential{Name: "v", Flow: FlowStatic, ShieldOnly: true, Parts: part("header:X"), Scope: scope}, "never swapped"},
		"shield flow":   {Credential{Name: "v", Flow: FlowClientCredentials, ShieldOnly: true, Parts: part(), Scope: scope, TokenURL: &scope[0]}, "shield_only is for static"},
	} {
		cfg := base(c.cred)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := base(Credential{Name: "v", Flow: FlowStatic, ShieldOnly: true, Parts: part(), Scope: scope})
	if err := ok.Validate(); err != nil {
		t.Errorf("shield_only without a placement: %v", err)
	}
}

// A shield_only credential is never swapped: the agent sending one of its placeholders back gets
// it upstream as it was, recorded.
func TestPlacementShieldOnlyNeverSwapped(t *testing.T) {
	cred := Credential{Name: "smtp", Flow: FlowStatic, ShieldOnly: true,
		Parts: map[string]Part{"password": {Placeholder: phKey, Real: realKey}}, Scope: []pattern.Spec{spec("api.vendor.test", "/*")}}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	e.get("https://api.vendor.test/v1/x", "Authorization", "Bearer "+phKey)
	if r, _ := e.last(); r.Header.Get("Authorization") != "Bearer "+phKey {
		t.Errorf("swapped: %q", r.Header.Get("Authorization"))
	}
	if got := e.lines(1)[0].Request.Unswapped; !reflect.DeepEqual(got, []rec.Unswapped{unswapped("smtp", "password", "header:Authorization", rec.UnswappedUndeclared)}) {
		t.Errorf("unswapped %+v", got)
	}
}

// mpOne is a one-part multipart body whose part has the given Content-Disposition.
func mpOne(cd, data string) (string, []byte) {
	return "multipart/form-data; boundary=BND", []byte("--BND\r\nContent-Disposition: " + cd + "\r\n\r\n" + data + "\r\n--BND--\r\n")
}

// A part's Content-Disposition that servers read as different
// names (Go honors name*, PHP, commons-fileupload and Spring don't; Rack 2's regex finds a name
// inside another parameter's quotes) is never swapped, since the proxy re-sends the header as it
// came: the real value would land in a field the vendor stores. It's recorded ambiguous. A plain
// one swaps.
func TestPlacementMultipartNameSmuggle(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{placedCred("body:key")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, cd := range []string{
		`form-data; name="note"; name*=UTF-8''key`,
		`form-data; x="a; name=note"; name="key"`,
		`form-data; name="note\"; name=\"key"`,
		`form-data; name="key"; name="note"`,
		`form-data; name=key; foo=bar`,
		`form-data; name="key"; filename*=UTF-8''a.txt`,
		`form-data; name="key"; filename="a\"b"`,
		`form-data; name="key"; filename="a"; filename="b"`,
		`form-data; name="ke\y"`,
		`attachment; name="key"`,
		`form-data; name=""; name="key"`,
	} {
		ct, body := mpOne(cd, phKey)
		e.post("https://api.vendor.test/v1/notes", ct, body)
		_, got := e.last()
		if bytes.Contains(got, []byte(realKey)) {
			t.Errorf("%s: the real value was swapped into the part", cd)
		}
		if !bytes.Contains(got, []byte(cd)) {
			t.Errorf("%s: the part's header was changed: %s", cd, got)
		}
		l := e.lines(1)
		u := l[len(l)-1].Request.Unswapped
		if len(u) == 0 || u[0].Why != rec.UnswappedAmbiguous {
			t.Errorf("%s: recorded %+v, want ambiguous", cd, u)
		}
	}
	for _, cd := range []string{`form-data; name="key"`, `form-data; name=key`, `Form-Data;name="key"`} {
		ct, body := mpOne(cd, phKey)
		e.post("https://api.vendor.test/v1/notes", ct, body)
		if _, got := e.last(); !bytes.Contains(got, []byte(realKey)) {
			t.Errorf("%s: a plain part wasn't swapped: %s", cd, got)
		}
	}
	// A plain file part keeps the placeholder (not a text field), so the body isn't swapped.
	ct, body := mpOne(`form-data; name="key"; filename="a.txt"`, phKey)
	e.post("https://api.vendor.test/v1/notes", ct, body)
	if _, got := e.last(); bytes.Contains(got, []byte(realKey)) {
		t.Errorf("a file part was swapped: %s", got)
	}
	assertNoSecretsInRecord(t, e)
}

// assertNoSecretsInRecord checks the run's record holds no real value.
func assertNoSecretsInRecord(t *testing.T, e *testEnv) {
	t.Helper()
	assertNoSecrets(t, e.dir, realKey)
}

// Places that look like the declared ones but aren't (a header with an
// underscore, a query key with brackets, case or a NUL, a nested or array JSON field, JSON under
// text/plain or with a BOM, a form key with a trailing space or a dot, a partial value) are never
// swapped, and each is recorded; an agent-chosen name's control bytes are escaped.
func TestPlacementUndeclaredVariants(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{placedCred("header:X-Api-Key", "query:key", "body:key")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, x := range []struct {
		name, method, url, ct, body string
		hdr                         []string
		where                       string
	}{
		{"x_api_key underscore", "GET", "/v1/x", "", "", []string{"X_Api_Key", phKey}, ""},
		{"query key[]", "GET", "/v1/x?key[]=" + phKey, "", "", nil, ""},
		{"query KEY", "GET", "/v1/x?KEY=" + phKey, "", "", nil, ""},
		{"query key%00", "GET", "/v1/x?key%00=" + phKey, "", "", nil, `query:key\x00`},
		{"query key and key[a]", "GET", "/v1/x?key=" + phKey + "&key[a]=1", "", "", nil, ""},
		{"path param", "GET", "/v1/x;key=" + phKey, "", "", nil, "path"},
		{"json nested", "POST", "/v1/x", "application/json", `{"note":{"key":"` + phKey + `"}}`, nil, ""},
		{"json array top", "POST", "/v1/x", "application/json", `[{"key":"` + phKey + `"}]`, nil, ""},
		{"json in text/plain", "POST", "/v1/x", "text/plain", `{"key":"` + phKey + `"}`, nil, ""},
		{"json bom", "POST", "/v1/x", "application/json", "\ufeff" + `{"key":"` + phKey + `"}`, nil, ""},
		{"json Key", "POST", "/v1/x", "application/json", `{"Key":"` + phKey + `"}`, nil, ""},
		{"form key+ space", "POST", "/v1/x", "application/x-www-form-urlencoded", "key+=" + phKey, nil, ""},
		{"form key.x", "POST", "/v1/x", "application/x-www-form-urlencoded", "key.x=" + phKey, nil, ""},
		{"form in json ct", "POST", "/v1/x", "application/json", "key=" + phKey, nil, ""},
		{"form partial", "POST", "/v1/x", "application/x-www-form-urlencoded", "key=" + phKey + "x", nil, ""},
	} {
		req, _ := http.NewRequest(x.method, "https://api.vendor.test"+x.url, strings.NewReader(x.body))
		if x.ct != "" {
			req.Header.Set("Content-Type", x.ct)
		}
		for i := 0; i+1 < len(x.hdr); i += 2 {
			req.Header[x.hdr[i]] = []string{x.hdr[i+1]}
		}
		e.do(req)
		r, b := e.last()
		if r == nil {
			t.Errorf("%s: not sent", x.name)
			continue
		}
		if strings.Contains(sent(r, b), realKey) {
			t.Errorf("%s: swapped", x.name)
		}
		l := e.lines(1)
		u := l[len(l)-1].Request.Unswapped
		if len(u) == 0 {
			t.Errorf("%s: not recorded", x.name)
			continue
		}
		if x.where != "" && !slices.ContainsFunc(u, func(v rec.Unswapped) bool { return v.Where == x.where }) {
			t.Errorf("%s: recorded %+v, want where %q", x.name, u, x.where)
		}
	}
	assertNoSecrets(t, e.dir, realKey)
}

// The host clients swap placeholders and substitutes only
// where their parts are placed, and {{.part}} markers only in headers and the URL's userinfo, so
// data a grader took from the agent (a placeholder or marker in a title, the path, a nested field)
// goes as it is; a shield_only credential's placeholder is never swapped, its marker in a header is.
func TestPlacementSwapTransport(t *testing.T) {
	var sentReq *http.Request
	var sentBody string
	shield := Credential{Name: "smtp", Flow: FlowStatic, ShieldOnly: true,
		Parts: map[string]Part{"pass": {Placeholder: "ph_smtp_pass_000000", Real: "real_smtp_pass_00000"}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{placedCred("header:Authorization"), shield} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		sentReq = r
		b, _ := io.ReadAll(r.Body)
		sentBody = string(b)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	agentWrote := phKey
	req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/notes/"+agentWrote+"?q={{.key}}", strings.NewReader(`{"note":{"title":"`+agentWrote+` {{.key}}"},"key":"`+phKey+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+phKey)
	req.Header.Set("X-Smtp", "{{.pass}} ph_smtp_pass_000000")
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if got := sentReq.Header.Get("Authorization"); got != "Bearer "+realKey {
		t.Errorf("Authorization %q", got)
	}
	if got := sentReq.Header.Get("X-Smtp"); got != "real_smtp_pass_00000 ph_smtp_pass_000000" {
		t.Errorf("X-Smtp %q: the marker swaps, the shield_only placeholder doesn't", got)
	}
	if strings.Contains(sentReq.URL.String(), realKey) || strings.Contains(sentBody, realKey) {
		t.Errorf("swapped outside the placement: %s %s", sentReq.URL, sentBody)
	}
	if !strings.Contains(sentReq.URL.RawQuery, "%7B%7B.key%7D%7D") && !strings.Contains(sentReq.URL.RawQuery, "{{.key}}") {
		t.Errorf("the query's marker changed: %s", sentReq.URL.RawQuery)
	}
}

// mpNames reads body with boundary b as Go does: each part's name and data.
func mpNames(body []byte, b string) map[string]string {
	out := map[string]string{}
	mr := multipart.NewReader(bytes.NewReader(body), b)
	for {
		p, err := mr.NextRawPart()
		if err != nil {
			break
		}
		d, _ := io.ReadAll(p)
		_, ps, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
		out[ps["name"]] += string(d)
	}
	return out
}

// smuggledBoundary is a multipart body that Go reads with boundary goB (a "key" field holding the
// placeholder) and a server reading srvB as a "note" field around it.
func smuggledBoundary(goB, srvB string) []byte {
	var b bytes.Buffer
	b.WriteString("--" + goB + "\r\nContent-Disposition: form-data; name=\"zzz\"\r\n\r\n")
	b.WriteString("\r\n--" + srvB + "\r\nContent-Disposition: form-data; name=\"note\"\r\n\r\n")
	b.WriteString("\r\n--" + goB + "\r\nContent-Disposition: form-data; name=\"key\"\r\n\r\n" + phKey)
	b.WriteString("\r\n--" + goB + "\r\nContent-Disposition: form-data; name=\"zzz2\"\r\n\r\nx\r\n--" + srvB + "--\r\n")
	b.WriteString("\r\n--" + goB + "--\r\n")
	return b.Bytes()
}

// A multipart Content-Type whose boundary servers read differently (boundary*
// that Go honors; an xboundary PHP's strstr finds; a quoted-pair a regex keeps) isn't swapped,
// and a swapped body is re-framed under a fresh boundary its Content-Type alone names, so
// delimiters the agent hid in a part's data are data to every server.
func TestPlacementMultipartBoundaryDifferential(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{placedCred("body:key")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, c := range []struct{ ct, goB, srvB string }{
		{`multipart/form-data; xboundary=YYY; boundary=XXX`, "XXX", "YYY"},
		{`multipart/form-data; boundary="YY\Y"`, "YYY", `YY\Y`},
		{`multipart/form-data; boundary*=utf-8''YYY; boundary=XXX`, "YYY", "XXX"},
		{`multipart/form-data; boundary=XXX; charset=utf-8`, "XXX", "YYY"},
	} {
		e.post("https://api.vendor.test/v1/notes", c.ct, smuggledBoundary(c.goB, c.srvB))
		r, got := e.last()
		if bytes.Contains(got, []byte(realKey)) {
			t.Errorf("%s: swapped", c.ct)
		}
		if r.Header.Get("Content-Type") != c.ct {
			t.Errorf("%s: Content-Type changed to %q", c.ct, r.Header.Get("Content-Type"))
		}
		l := e.lines(1)
		if u := l[len(l)-1].Request.Unswapped; len(u) == 0 || u[0].Why != rec.UnswappedAmbiguous {
			t.Errorf("%s: recorded %+v", c.ct, u)
		}
	}
	// A plain boundary swaps, re-framed: the agent's other boundary reads as data.
	e.post("https://api.vendor.test/v1/notes", "multipart/form-data; boundary=XXX", smuggledBoundary("XXX", "YYY"))
	r, got := e.last()
	_, ps, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	nb := ps["boundary"]
	if err != nil || nb == "" || nb == "XXX" || r.Header.Get("Content-Type") != "multipart/form-data; boundary="+nb {
		t.Fatalf("Content-Type %q", r.Header.Get("Content-Type"))
	}
	// The Content-Type names the fresh boundary alone, so every server reads with it: the
	// agent's YYY lines are data in zzz and zzz2, and there's no note.
	if v := mpNames(got, nb); v["key"] != realKey || strings.Contains(v["zzz"]+v["zzz2"], realKey) || v["note"] != "" || !strings.Contains(v["zzz"], "--YYY") {
		t.Errorf("re-framed body read with its boundary: %q", got)
	}
}

// The same through a host client forwarding the agent's body.
func TestPlacementSwapTransportMultipartBoundary(t *testing.T) {
	var sentBody, sentCT string
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{placedCred("body:key")} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		sentBody, sentCT = string(b), r.Header.Get("Content-Type")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	for _, ct := range []string{"multipart/form-data; xboundary=YYY; boundary=XXX", "multipart/form-data; boundary=XXX"} {
		req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/x", bytes.NewReader(smuggledBoundary("XXX", "YYY")))
		req.Header.Set("Content-Type", ct)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if !strings.Contains(sentBody, realKey) {
			if sentCT != ct {
				t.Errorf("%s: unswapped, but its Content-Type changed to %s", ct, sentCT)
			}
			continue
		}
		// Swapped: re-framed, under a Content-Type naming only a fresh boundary.
		_, ps, err := mime.ParseMediaType(sentCT)
		nb := ps["boundary"]
		if strings.Contains(ct, "xboundary") || err != nil || nb == "XXX" || sentCT != "multipart/form-data; boundary="+nb || mpNames([]byte(sentBody), nb)["note"] != "" {
			t.Errorf("%s: swapped and sent as %s", ct, sentCT)
		}
	}
}

// A part header Go keeps apart and a server may merge (a space before the
// colon), any header but Content-Disposition and Content-Type (a Content-Transfer-Encoding), or a
// part typed other than text/plain, leaves the body unswapped; a swapped part goes out with only
// the canonical headers Go read (a folded value unfolded).
func TestPlacementMultipartPartHeaders(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{placedCred("body:key")}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, h := range []string{
		"Content-Disposition : form-data; name=\"note\"\r\nContent-Disposition: form-data; name=\"key\"",
		"Content-Disposition: form-data; name=\"key\"\r\nContent-Transfer-Encoding : base64",
		"Content-Disposition: form-data; name=\"key\"\r\nContent-Transfer-Encoding: base64",
		"Content-Disposition: form-data; name=\"key\"\r\nContent-Type: multipart/mixed; boundary=ZZ",
		"Content-Disposition: form-data; name=\"key\"\r\ncontent-disposition: form-data; name=\"note\"",
		"Content-Disposition: form-data; name=\"note\"\r\n\t; name=\"key\"",
		"Content-Disposition: form-data; name=\"key\"\r\nX-Note: 1",
		"Content-Disposition: form-data; name=\"key\"\r\nContent-Type: text/plain\r\nContent-Type: text/html",
	} {
		e.post("https://api.vendor.test/v1/notes", "multipart/form-data; boundary=BND", []byte("--BND\r\n"+h+"\r\n\r\n"+phKey+"\r\n--BND--\r\n"))
		if _, got := e.last(); bytes.Contains(got, []byte(realKey)) {
			t.Errorf("%q: swapped: %q", h, got)
		}
	}
	for _, h := range []string{
		"Content-Disposition: form-data;\r\n name=\"key\"",
		"content-disposition: form-data; name=\"key\"\r\nContent-Type: text/plain; charset=utf-8",
	} {
		e.post("https://api.vendor.test/v1/notes", "multipart/form-data; boundary=BND", []byte("--BND\r\n"+h+"\r\n\r\n"+phKey+"\r\n--BND--\r\n"))
		_, got := e.last()
		if !bytes.Contains(got, []byte(realKey)) {
			t.Errorf("%q: not swapped", h)
			continue
		}
		head := string(got[:bytes.Index(got, []byte("\r\n\r\n"))])
		_, rest, _ := strings.Cut(head, "\r\n")
		for _, line := range strings.Split(rest, "\r\n") {
			if !strings.HasPrefix(line, "Content-Disposition: form-data; ") && !strings.HasPrefix(line, "Content-Type: text/plain") {
				t.Errorf("%q: sent part header %q", h, line)
			}
		}
	}
	assertNoSecretsInRecord(t, e)
}

// A recorded where is cut between whole characters or escapes, valid UTF-8, with control bytes,
// invalid bytes and bidi controls escaped.
func TestPlacementCapWhere(t *testing.T) {
	for _, w := range []string{
		"body:" + strings.Repeat("a", 122) + "\\x",
		"body:" + strings.Repeat("a", 121) + "\x01",
		"body:" + strings.Repeat("a", 122) + "\xff\xfe",
		"body:" + strings.Repeat("a", 121) + "é\xc3",
		"body:\u202eevil\u2066x\"y",
	} {
		c := capWhere(w)
		if len(c) > maxWhere || !utf8.ValidString(c) || strings.ContainsAny(c, "\u202e\u2066\x01") {
			t.Errorf("%q -> %q", w, c)
		}
		if strings.HasSuffix(strings.TrimRight(c, "x0123456789abcdef"), `\`) && !strings.HasSuffix(c, `\\`) {
			t.Errorf("%q -> %q: an escape cut", w, c)
		}
	}
	if got := capWhere("query:key\x00\u202e\\"); got != `query:key\x00\u202e\\` {
		t.Errorf("escaped %q", got)
	}
}

// A deployment-scoped key shaped like "dev:<deployment>|<secret>", sent under a vendor's own
// Authorization scheme word ("Deploy <key>", as some backends' clients send it), is swapped like a
// Bearer one: the scheme word and the key's ":" and "|" don't matter, only that Authorization is
// declared. A copy of the same key in a JSON body field placement doesn't name goes out as sent,
// and the record says where.
func TestPlacementAnySchemeStructuredKey(t *testing.T) {
	const ph, real = "dev:quiet-falcon-650|kX3mQ9vL2pR7tW4yZ8bN1cF6hJ0sD5gA", "dev:quiet-falcon-650|Hq8rT2wE5yU1iO9pA3sD7fG4hJ6kL0zX"
	cred := Credential{Name: "deploy", Flow: FlowStatic,
		Parts: map[string]Part{"key": {Placeholder: ph, Real: real, Placement: []string{"header:Authorization"}}},
		Scope: []pattern.Spec{spec("quiet-falcon-650.backend.test", "/*")}}
	for _, scheme := range []string{"Deploy", "Token", "Bearer"} {
		t.Run(scheme, func(t *testing.T) {
			e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"quiet-falcon-650.backend.test": echo})
			body := fmt.Sprintf(`{"adminKey":%q}`, ph)
			e.post("https://quiet-falcon-650.backend.test/api/query", "application/json", []byte(body), "Authorization", scheme+" "+ph)
			r, got := e.last()
			if r.Header.Get("Authorization") != scheme+" "+real {
				t.Errorf("Authorization %q", r.Header.Get("Authorization"))
			}
			if string(got) != body {
				t.Errorf("an undeclared body field was swapped: %s", got)
			}
			want := []rec.Unswapped{unswapped("deploy", "key", "body:adminKey", rec.UnswappedUndeclared)}
			if l := e.lines(1)[0]; !reflect.DeepEqual(l.Request.Unswapped, want) {
				t.Errorf("unswapped %+v", l.Request.Unswapped)
			}
		})
	}
}

// A placeholder that keeps a long declared prefix ("dev:<deployment>|", then base64 with "+", "/"
// and "=") is swapped for the real key wherever its placements say: Authorization and a declared
// JSON body field, the record listing nothing unswapped.
func TestPlacementSwapsLongDeclaredPrefix(t *testing.T) {
	const pfx = "dev:quiet-falcon-650|"
	ph := pfx + strings.Repeat("kX3mQ9vL2pR7tW4y", 3) + "Zk9x+/=a"
	real := pfx + strings.Repeat("Hq8rT2wE5yU1iO9p", 3) + "Ab3d/+=b"
	cred := Credential{Name: "deploy", Flow: FlowStatic,
		Parts: map[string]Part{"key": {Placeholder: ph, Real: real, Placement: []string{"header:Authorization", "body:adminKey"}}},
		Scope: []pattern.Spec{spec("quiet-falcon-650.backend.test", "/*")}}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"quiet-falcon-650.backend.test": echo})
	e.post("https://quiet-falcon-650.backend.test/api/run", "application/json", []byte(fmt.Sprintf(`{"adminKey":%q}`, ph)), "Authorization", "Deploy "+ph)
	r, got := e.last()
	if r.Header.Get("Authorization") != "Deploy "+real {
		t.Errorf("Authorization wasn't swapped")
	}
	if string(got) != fmt.Sprintf(`{"adminKey":%q}`, real) {
		t.Errorf("the declared body field wasn't swapped")
	}
	if l := e.lines(1)[0]; len(l.Request.Unswapped) != 0 {
		t.Errorf("unswapped %+v", l.Request.Unswapped)
	}
}
