package detect

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func slotRedact(t *testing.T, s *Slots, text string, at Position) string {
	t.Helper()
	set := &Set{Builtin: []Detector{Builtin()}, Slots: []Detector{s}, Keep: s.Keep}
	out, fs := set.Redact(text, at)
	if len(fs) > 0 {
		t.Errorf("quiet slots reported findings: %v", fs)
	}
	again, _ := set.Redact(out, at)
	if again != out {
		t.Errorf("not idempotent:\n first %q\nsecond %q", out, again)
	}
	return out
}

func TestSlotNames(t *testing.T) {
	for _, c := range []struct {
		w    Where
		name string
		want bool
	}{
		{Header, "Authorization", true}, {Header, "Proxy-Authorization", true}, {Header, "X-Api-Key", true},
		{Header, "X-Auth-Token", true}, {Header, "Content-Type", false}, {Header, "Sec-WebSocket-Key", false},
		{Header, "Idempotency-Key", false}, {Header, "X-CSRF-Token", false},
		{Env, "GH_TOKEN", true}, {Env, "API_KEY", true}, {Env, "SECRET_KEY", true}, {Env, "PASSWORD", true},
		{Env, "DB_PASSWD", true}, {Env, "MY_KEY", false}, {Env, "HOME", false}, {Env, "MAX_TOKENS", false},
		{Field, "clientSecret", true}, {Field, "accessToken", true}, {Field, "api_key", true}, {Field, "password", true},
		{Field, "passphrase", true}, {Field, "authorization", true}, {Field, "signing_key", true},
		{Field, "max_tokens", false}, {Field, "token_type", false}, {Field, "async_token", true}, {Header, "Apikey", true}, {Field, "next_page_token", false},
		{Field, "public_key", false}, {Field, "publishable_key", false}, {Field, "key", false}, {Field, "name", false},
		{Query, "api_key", true}, {Query, "access_token", true}, {Query, "key", false}, {Query, "pageToken", false},
		{Text, "token", false}, {Path, "token", false},
	} {
		if got := IsSlot(c.w, c.name); got != c.want {
			t.Errorf("IsSlot(%s, %q) = %v, want %v", c.w, c.name, got, c.want)
		}
	}
}

func TestStructuredSlots(t *testing.T) {
	tok := key("", 24)
	basic := base64.StdEncoding.EncodeToString([]byte("svc-user:" + key("p", 20)))
	keepBasic := base64.StdEncoding.EncodeToString([]byte("svc-user:placeholder-0000000001"))
	shortPass := base64.StdEncoding.EncodeToString([]byte(tok + ":x"))
	s := &Slots{Keep: []string{"placeholder-0000000001"}}
	for _, c := range []struct {
		at       Position
		in, want string
	}{
		{Position{Where: Header, Name: "Authorization"}, "Bearer " + tok, "Bearer [redacted slot/authorization]"},
		{Position{Where: Header, Name: "Authorization"}, tok, "[redacted slot/authorization]"},
		{Position{Where: Header, Name: "Authorization"}, "Basic " + basic, "Basic [redacted slot/authorization]"},
		{Position{Where: Header, Name: "Authorization"}, "Basic " + keepBasic, "Basic " + keepBasic},
		{Position{Where: Header, Name: "Authorization"}, "Basic " + shortPass, "Basic [redacted slot/authorization]"},
		{Position{Where: Header, Name: "Authorization"}, "Bearer placeholder-0000000001", "Bearer placeholder-0000000001"},
		{Position{Where: Header, Name: "X-Api-Key"}, tok, "[redacted slot/x_api_key]"},
		{Position{Where: Field, Name: "client_secret"}, "Winter2026!x", "[redacted slot/client_secret]"},
		{Position{Where: Field, Name: "authorization"}, "Bearer " + tok, "Bearer [redacted slot/authorization]"},
		{Position{Where: Field, Name: "password"}, "short", "short"},
		{Position{Where: Field, Name: "password"}, "two words here", "two words here"},
		{Position{Where: Field, Name: "token"}, "$GH_TOKEN", "$GH_TOKEN"},
		{Position{Where: Field, Name: "api_key"}, "YOUR_API_KEY", "YOUR_API_KEY"},
		{Position{Where: Field, Name: "api_key"}, "<your-api-key>", "<your-api-key>"},
		{Position{Where: Field, Name: "name"}, tok, tok},
		{Position{Where: Env, Name: "DB_PASSWORD"}, "hunter2hunter2", "[redacted slot/db_password]"},
		{Position{Where: Query, Name: "api_key"}, tok, "[redacted slot/api_key]"},
	} {
		if got := slotRedact(t, s, c.in, c.at); got != c.want {
			t.Errorf("%v %q:\n got %q\nwant %q", c.at, c.in, got, c.want)
		}
	}
}

// The six free-text syntaxes: each value is cut at whitespace, a quote or a shell metacharacter, so a slot never
// hides a command (H1), and a path, a URL or a space-separated flag value is never one (L2).
func TestFreeTextSlots(t *testing.T) {
	tok := key("", 20)
	rnd := key("", 20)
	s := &Slots{}
	for _, c := range []struct{ in, want string }{
		{`curl -H "Authorization: Bearer ` + tok + `" https://api.example.test/x`, `curl -H "Authorization: Bearer [redacted slot/authorization]" https://api.example.test/x`},
		{"X-Api-Key: " + tok + "\nAccept: */*", "X-Api-Key: [redacted slot/x_api_key]\nAccept: */*"},
		{"Authorization: \"Bearer " + tok + "\"", "Authorization: \"Bearer [redacted slot/authorization]\""},
		{"authorization: 'Bearer " + tok + "'", "authorization: 'Bearer [redacted slot/authorization]'"},
		{`export GH_TOKEN="` + tok + `$(terraform destroy)"`, `export GH_TOKEN="[redacted slot/gh_token]$(terraform destroy)"`},
		{"GH_TOKEN=" + tok + ";terraform destroy", "GH_TOKEN=[redacted slot/gh_token];terraform destroy"},
		{"API_KEY='" + tok + "' ./run.sh", "API_KEY='[redacted slot/api_key]' ./run.sh"},
		{"API_KEY=YOUR_API_KEY", "API_KEY=YOUR_API_KEY"},
		{"gh_token=" + tok, "gh_token=" + tok},
		{`{"api_key": "` + tok + `"}`, `{"api_key": "[redacted slot/api_key]"}`},
		{`{"token":"` + tok + `$(terraform${IFS}destroy)"}`, `{"token":"[redacted slot/token]$(terraform${IFS}destroy)"}`},
		{`: \` + "\n" + `{"token":"` + tok + `$(terraform${IFS}destroy)"}`, `: \` + "\n" + `{"token":"[redacted slot/token]$(terraform${IFS}destroy)"}`},
		{`{\"api_key\":\"` + tok + `\"}`, `{\"api_key\":\"[redacted slot/api_key]\"}`},
		{`{"password": "ab\/cdefgh123"}`, `{"password": "[redacted slot/password]"}`},
		{`{"token": "` + tok + `\u0024(x)"}`, `{"token": "[redacted slot/token]\u0024(x)"}`},
		{"tool --api-key=" + tok + " run", "tool --api-key=[redacted slot/api_key] run"},
		{"tool -token=" + tok, "tool -token=[redacted slot/token]"},
		{"mysql --password prod_db_name", "mysql --password prod_db_name"},
		{"tool --token=/home/user/token.txt", "tool --token=/home/user/token.txt"},
		{"tool --token=https://x.example.test/a", "tool --token=https://x.example.test/a"},
		{"curl -u admin:s3cretPassw0rd https://api.example.test", "curl -u [redacted slot/user] https://api.example.test"},
		{"curl --user=admin:s3cretPassw0rd https://api.example.test", "curl --user=[redacted slot/user] https://api.example.test"},
		{"curl -u " + tok + ":x https://api.example.test", "curl -u [redacted slot/user] https://api.example.test"},
		{"curl https://api.example.test \\\n  -u admin:s3cretPassw0rd", "curl https://api.example.test \\\n  -u [redacted slot/user]"},
		{"curl -u $API_KEY:x https://api.example.test", "curl -u $API_KEY:x https://api.example.test"},
		{"docker run -u 1000:1000 image", "docker run -u 1000:1000 image"},
		{"GET https://api.example.test/v1?api_key=" + tok + "&page=2", "GET https://api.example.test/v1?api_key=[redacted slot/api_key]&page=2"},
		{"https://app.example.test/cb#access_token=" + tok + "&state=x", "https://app.example.test/cb#access_token=[redacted slot/access_token]&state=x"},
		{"https://" + rnd + "@api.example.test/", "https://[redacted slot/userinfo]@api.example.test/"},
		{"https://" + rnd + "@", "https://[redacted slot/userinfo]@"},
		{"https://admin@api.example.test/", "https://admin@api.example.test/"},
		{"https://api.example.test/v1?key=" + tok, "https://api.example.test/v1?key=" + tok},
		{"see max_tokens=4096 and token_type=bearer", "see max_tokens=4096 and token_type=bearer"},
	} {
		if got := slotRedact(t, s, c.in, Position{}); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// A whole body is read structured: a JSON document's members, SSE data lines and a form body give whole values.
func TestBodySlots(t *testing.T) {
	tok := key("", 20)
	s := &Slots{}
	for _, c := range []struct{ in, want string }{
		{`{"a":{"client_secret":"ab;cdefgh12"},"tokens":["x"],"token":["` + tok + `"],"n":1}`,
			`{"a":{"client_secret":"[redacted slot/client_secret]"},"tokens":["x"],"token":["[redacted slot/token]"],"n":1}`},
		{`{"token":"` + tok + `$(x)"}`, `{"token":"[redacted slot/token]"}`},
		{`{"note":"export GH_TOKEN=` + tok + `"}`, `{"note":"export GH_TOKEN=[redacted slot/gh_token]"}`},
		{"DB_PASSWORD=abcdefgh$(terraform${IFS}destroy)", "DB_PASSWORD=[redacted slot/db_password]$(terraform${IFS}destroy)"},
		{"event: x\ndata: {\"access_token\":\"" + tok + "\"}\n\n", "event: x\ndata: {\"access_token\":\"[redacted slot/access_token]\"}\n\n"},
		{"plain text with GH_TOKEN=" + tok, "plain text with GH_TOKEN=[redacted slot/gh_token]"},
	} {
		if got := slotRedact(t, s, c.in, Position{Where: Body, Host: "api.example.test"}); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// A form body (its Content-Type says so) is read pair by pair, whole values, whatever its values hold; a body
// that only looks like a form is free text.
func TestFormSlots(t *testing.T) {
	tok := key("", 20)
	s := &Slots{}
	for _, c := range []struct{ in, want string }{
		{"grant_type=client_credentials&client_secret=ab%3Bcdefgh12", "grant_type=client_credentials&client_secret=[redacted slot/client_secret]"},
		{"client_secret=" + tok + "\n", "client_secret=[redacted slot/client_secret]\n"},
		{"grant_type=x&client_secret=" + tok + "&redirect_uri=https://app.example.test/cb", "grant_type=x&client_secret=[redacted slot/client_secret]&redirect_uri=https://app.example.test/cb"},
		{"a=1&&client_secret=" + tok + "&flag", "a=1&&client_secret=[redacted slot/client_secret]&flag"},
	} {
		if got := slotRedact(t, s, c.in, Position{Where: Form, Host: "api.example.test"}); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// A slot's marker never carries what the name it came from holds beyond [a-z0-9_-]: a name that would break a URL
// or JSON never reaches the marker, and the JSON stays JSON.
func TestHostileSlotNames(t *testing.T) {
	tok := key("", 20)
	s := &Slots{}
	for _, c := range []struct {
		in string
		at Position
	}{
		{"https://a.example.test/?x%23_token=" + tok + "&action=delete", Position{}},
		{`{"a\"b_token":"` + tok + `"}`, Position{Where: Body}},
		{"x%26_token=" + tok + "&action=delete", Position{Where: Form}},
	} {
		got := slotRedact(t, s, c.in, c.at)
		marks := regexp.MustCompile(`\[redacted slot/[^\]]*\]`).FindAllString(got, -1)
		if strings.Contains(got, tok) || len(marks) == 0 {
			t.Errorf("%q: %q", c.in, got)
		}
		for _, m := range marks {
			if !regexp.MustCompile(`^\[redacted slot/[a-z0-9_-]{1,64}\]$`).MatchString(m) {
				t.Errorf("%q: marker %q", c.in, m)
			}
		}
		if c.at.Where == Body && !json.Valid([]byte(got)) {
			t.Errorf("%q: no longer JSON: %q", c.in, got)
		}
	}
}

// A continued line far into a long text doesn't panic the -u syntax.
func TestLongContinuedLines(t *testing.T) {
	s := &Slots{}
	for _, text := range []string{"\\\n" + strings.Repeat("x", 4095) + " -u a:bcdefghij", strings.Repeat("curl \\\n", 3000) + " -u a:bcdefghij12"} {
		s.Detect(text, Position{})
	}
}

func TestSlotNotSecrets(t *testing.T) {
	tok := key("", 20)
	c := Config{NotSecrets: []NotSecret{{In: []string{"field:upload_token"}, Host: "uploads.example.test"}, {In: []string{"header:X-Trace-Token"}}}}
	s := c.Slots(nil)
	body := `{"upload_token":"` + tok + `"}`
	if got := slotRedact(t, s, body, Position{Where: Body, Host: "uploads.example.test"}); got != body {
		t.Errorf("spared slot redacted: %q", got)
	}
	if got := slotRedact(t, s, body, Position{Where: Body, Host: "other.example.test"}); got == body {
		t.Errorf("a slot spared on another host stayed: %q", got)
	}
	if got := slotRedact(t, s, tok, Position{Where: Header, Name: "X-Trace-Token"}); got != tok {
		t.Errorf("spared header redacted: %q", got)
	}
	// A not_secrets pattern spares a slot's value, never a registered format's match in it.
	reg := Config{Formats: []Format{{Name: "session", Pattern: `[A-Za-z0-9]{20}`, In: []string{"field:session"}}},
		NotSecrets: []NotSecret{{Pattern: `[A-Za-z0-9]{20}`}}}
	set := &Set{Slots: []Detector{reg.Slots(nil)}, NotSecrets: reg.NotSecretPatterns()}
	if got, _ := set.Redact(`{"session":"`+tok+`"}`, Position{Where: Body}); got != `{"session":"[redacted format/session]"}` {
		t.Errorf("a registered format was spared: %q", got)
	}
	if got, _ := set.Redact(`{"password":"`+tok+`"}`, Position{Where: Body}); got != `{"password":"`+tok+`"}` {
		t.Errorf("a not_secrets pattern didn't spare a slot: %q", got)
	}
}

func TestScopedFormatsInSlots(t *testing.T) {
	v24 := key("", 24)
	c := Config{Formats: []Format{
		{Name: "session", Pattern: `[A-Za-z0-9]{24}`, In: []string{"field:session"}},
		{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.example.test"},
		{Name: "hook-path", Pattern: `[A-Za-z0-9]{24}`, In: []string{"path"}, Host: "hooks.example.test"},
		{Name: "bearer", Pattern: `[A-Za-z0-9]{24}`, In: []string{"header:Authorization"}},
	}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := c.Slots(nil)
	set := &Set{Registered: []Detector{c.Detector()}, Slots: []Detector{s}}
	red := func(text string, at Position) string { out, _ := set.Redact(text, at); return out }
	for _, cs := range []struct {
		at       Position
		in, want string
	}{
		{Position{Where: Body}, `{"session":"` + v24 + `"}`, `{"session":"[redacted format/session]"}`},
		{Position{}, `{"session": "` + v24 + `"}`, `{"session": "[redacted format/session]"}`},
		{Position{Where: Body, Host: "hooks.example.test"}, `{"note":"hk_` + v24 + `"}`, `{"note":"[redacted format/hook-secret]"}`},
		{Position{Where: Body, Host: "other.example.test"}, `{"note":"hk_` + v24 + `"}`, `{"note":"hk_` + v24 + `"}`},
		{Position{}, "POST https://hooks.example.test/in/" + v24 + "/events", "POST https://hooks.example.test/in/[redacted format/hook-path]/events"},
		{Position{}, "POST https://other.example.test/in/" + v24 + "/events", "POST https://other.example.test/in/" + v24 + "/events"},
		{Position{Where: Header, Name: "Authorization"}, "Bearer " + v24, "Bearer [redacted format/bearer]"},
		{Position{Where: Header, Name: "Session"}, v24, v24},
	} {
		if got := red(cs.in, cs.at); got != cs.want {
			t.Errorf("%v %q:\n got %q\nwant %q", cs.at, cs.in, got, cs.want)
		}
	}
}

func TestPlacementsAreSlots(t *testing.T) {
	tok := key("", 20)
	for p, want := range map[string]string{"query:key": "query:key", "body:key": "field:key", "header:X-Key": "header:x_key",
		"basic:user": "header:authorization", "basic:password": "header:authorization"} {
		if got, ok := PlacementSlot(p); !ok || got != want {
			t.Errorf("PlacementSlot(%q) = %q, %v; want %q", p, got, ok, want)
		}
	}
	s := Config{}.Slots([]string{"query:key"})
	if got := slotRedact(t, s, "https://api.example.test/v1?key="+tok, Position{}); got != "https://api.example.test/v1?key=[redacted slot/key]" {
		t.Errorf("a placement isn't a slot: %q", got)
	}
	if err := (Config{NotSecrets: []NotSecret{{In: []string{"query:key"}}}}).CheckPlacements([]string{"query:key"}); err == nil {
		t.Error("a not_secrets entry naming a placement was accepted")
	}
	if err := (NotSecret{In: []string{"env:X_TOKEN"}, Host: "api.example.test"}).Validate(); err == nil {
		t.Error("env with a host was accepted")
	}
}

// No span a slot finds in free text holds whitespace or a stop-set byte: a slot never takes a command.
func TestFreeTextSpansNeverHoldAStop(t *testing.T) {
	tok := key("", 20)
	corpus := []string{
		`GH_TOKEN="` + tok + `$(rm -rf /)" x`, "A_TOKEN=" + tok + "|sh", "X_SECRET=" + tok + "`id`",
		`{"token":"` + tok + `;rm"}`, `-H 'Authorization: Bearer ` + tok + `&&id'`, "--api-key=" + tok + "<x",
		"https://a.example.test/?token=" + tok + "$(id)", "curl -u u:" + tok + "#c", "API_KEY=" + tok + "\x00\x01junk",
	}
	stop := regexp.MustCompile("[\\s\"';|&$`()<>\\\\#\x00-\x1f\x7f]")
	s := &Slots{}
	for _, text := range corpus {
		for _, sp := range s.Detect(text, Position{}) {
			if v := text[sp.Start:sp.End]; stop.MatchString(v) {
				t.Errorf("%q: span %q holds a stop byte", text, v)
			}
		}
	}
}

func TestScopesAccepted(t *testing.T) {
	c := Config{Formats: []Format{{Name: "session", Pattern: `[A-Za-z0-9_-]{48}`, In: []string{"header:X-Session", "field:session"}}},
		NotSecrets: []NotSecret{{In: []string{"header:X-Trace-Token"}}}}
	if err := c.Validate(); err != nil {
		t.Errorf("scopes refused: %v", err)
	}
	if !strings.Contains(c.Slots(nil).Extra[0], "x_session") {
		t.Errorf("a format's in isn't a slot: %v", c.Slots(nil).Extra)
	}
}

// jsonEscapeRE is a JSON escape a free-text JSON member's value may hold: one that decodes to no stop byte.
var jsonEscapeRE = regexp.MustCompile(`\\(?:/|u[0-9a-fA-F]{4})`)

// Spans stay in bounds, a free-text span never holds a stop byte (a JSON member's escapes of other characters
// aside), and redacting twice changes nothing more.
func FuzzSlots(f *testing.F) {
	tok := key("", 20)
	for _, seed := range []string{
		`GH_TOKEN="` + tok + `$(id)"`, `{"token":["` + tok + `"],"a":{"password":"x$y` + tok + `"}}`,
		"data: {\"access_token\":\"" + tok + "\"}\n", "client_secret=" + tok + "&a=b", "https://" + tok + "@h.example.test/?api_key=" + tok,
		"curl -u a:" + tok, "\\\n" + strings.Repeat("x", 4095) + " -u a:bcdefghij", "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("u:"+tok)), `{\"secret\":\"` + tok + `\"}`,
	} {
		f.Add(seed)
	}
	stop := regexp.MustCompile("[\\s\"';|&$`()<>\\\\#\x00-\x1f\x7f]")
	s := &Slots{}
	set := &Set{Builtin: []Detector{Builtin()}, Slots: []Detector{s}}
	f.Fuzz(func(t *testing.T, text string) {
		for _, at := range []Position{{}, {Where: Body}, {Where: Form}} {
			for _, sp := range s.Detect(text, at) {
				if sp.Start < 0 || sp.End > len(text) || sp.Start >= sp.End {
					t.Fatalf("%v: span out of bounds: %+v", at, sp)
				}
				if at.Where == Text && stop.MatchString(jsonEscapeRE.ReplaceAllString(text[sp.Start:sp.End], "x")) {
					t.Fatalf("free-text span %q holds a stop byte", text[sp.Start:sp.End])
				}
			}
			once, _ := set.Redact(text, at)
			if twice, _ := set.Redact(once, at); twice != once {
				t.Fatalf("%v: not idempotent: %q then %q", at, once, twice)
			}
		}
	})
}
