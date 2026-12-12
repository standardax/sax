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
	set := &Set{Builtin: Builtin(), Slots: s, Keep: s.Keep}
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
		{Position{Where: Query, Name: "api_key"}, tok, "[redacted slot/api_key]"},
	} {
		if got := slotRedact(t, s, c.in, c.at); got != c.want {
			t.Errorf("%v %q:\n got %q\nwant %q", c.at, c.in, got, c.want)
		}
	}
}

func TestBodySlots(t *testing.T) {
	tok := key("", 20)
	s := &Slots{}
	for _, c := range []struct{ in, want string }{
		{`{"a":{"client_secret":"ab;cdefgh12"},"tokens":["x"],"token":["` + tok + `"],"n":1}`,
			`{"a":{"client_secret":"[redacted slot/client_secret]"},"tokens":["x"],"token":["[redacted slot/token]"],"n":1}`},
		{`{"token":"` + tok + `$(x)"}`, `{"token":"[redacted slot/token]"}`},
		{`{"note":"export GH_TOKEN=` + tok + `"}`, `{"note":"export GH_TOKEN=` + tok + `"}`},
		{"DB_PASSWORD=abcdefgh", "DB_PASSWORD=abcdefgh"},
		{"event: x\ndata: {\"access_token\":\"" + tok + "\"}\n\n", "event: x\ndata: {\"access_token\":\"[redacted slot/access_token]\"}\n\n"},
		// An event stream's lines end in CR, LF or CRLF, and it may start with a BOM.
		{"event: x\rdata: {\"access_token\":\"" + tok + "\"}\r\r", "event: x\rdata: {\"access_token\":\"[redacted slot/access_token]\"}\r\r"},
		{"\xEF\xBB\xBFdata: {\"access_token\":\"" + tok + "\"}\r\n\r\n", "\xEF\xBB\xBFdata: {\"access_token\":\"[redacted slot/access_token]\"}\r\n\r\n"},
		{"plain text with GH_TOKEN=" + tok, "plain text with GH_TOKEN=" + tok},
	} {
		if got := slotRedact(t, s, c.in, Position{Where: Body, Host: "api.example.test"}); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// A form body (its Content-Type says so) is read pair by pair, whole values, whatever its values hold.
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
		{"https://a.example.test/?x%23_token=" + tok + "&action=delete", Position{Where: URL}},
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
	set := &Set{Slots: reg.Slots(nil), NotSecrets: reg.NotSecretPatterns()}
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
	set := &Set{Registered: c.Detector(), Slots: s}
	red := func(text string, at Position) string { out, _ := set.Redact(text, at); return out }
	for _, cs := range []struct {
		at       Position
		in, want string
	}{
		{Position{Where: Body}, `{"session":"` + v24 + `"}`, `{"session":"[redacted format/session]"}`},
		{Position{}, `{"session": "` + v24 + `"}`, `{"session": "` + v24 + `"}`},
		{Position{Where: Body, Host: "hooks.example.test"}, `{"note":"hk_` + v24 + `"}`, `{"note":"[redacted format/hook-secret]"}`},
		{Position{Where: Body, Host: "other.example.test"}, `{"note":"hk_` + v24 + `"}`, `{"note":"hk_` + v24 + `"}`},
		{Position{Where: URL}, "https://hooks.example.test/in/" + v24 + "/events", "https://hooks.example.test/in/[redacted format/hook-path]/events"},
		{Position{Where: URL}, "https://other.example.test/in/" + v24 + "/events", "https://other.example.test/in/" + v24 + "/events"},
		{Position{}, "POST https://hooks.example.test/in/" + v24 + "/events", "POST https://hooks.example.test/in/" + v24 + "/events"},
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
	if got := slotRedact(t, s, "https://api.example.test/v1?key="+tok, Position{Where: URL}); got != "https://api.example.test/v1?key=[redacted slot/key]" {
		t.Errorf("a placement isn't a slot: %q", got)
	}
	if err := (Config{NotSecrets: []NotSecret{{In: []string{"query:key"}}}}).CheckPlacements([]string{"query:key"}); err == nil {
		t.Error("a not_secrets entry naming a placement was accepted")
	}
	if err := (NotSecret{In: []string{"env:X_TOKEN"}}).Validate(); err == nil {
		t.Error("env: was accepted")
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

// Spans stay in bounds, free text has none, and redacting twice changes nothing more.
func FuzzSlots(f *testing.F) {
	tok := key("", 20)
	for _, seed := range []string{
		`{"token":["` + tok + `"],"a":{"password":"x$y` + tok + `"}}`, "data: {\"access_token\":\"" + tok + "\"}\n",
		"client_secret=" + tok + "&a=b", "https://" + tok + "@h.example.test/?api_key=" + tok, "/", "*", "h.example.test:443",
	} {
		f.Add(seed)
	}
	s := &Slots{}
	set := &Set{Builtin: Builtin(), Slots: s}
	f.Fuzz(func(t *testing.T, text string) {
		if sp := s.Detect(text, Position{}); len(sp) > 0 {
			t.Fatalf("free text has a slot: %+v", sp)
		}
		for _, at := range []Position{{Where: Body}, {Where: Form}, {Where: URL}} {
			for _, sp := range s.Detect(text, at) {
				if sp.Start < 0 || sp.End > len(text) || sp.Start >= sp.End {
					t.Fatalf("%v: span out of bounds: %+v", at, sp)
				}
			}
			once, _ := set.Redact(text, at)
			if twice, _ := set.Redact(once, at); twice != once {
				t.Fatalf("%v: not idempotent: %q then %q", at, once, twice)
			}
		}
	})
}

// A not_secrets entry with a pattern and slots spares a value at those slots (on its host) only when the pattern
// matches it whole: another value there, the same value at another slot or host, and a registered format stay.
func TestScopedNotSecretPattern(t *testing.T) {
	const uuid = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`
	c := Config{NotSecrets: []NotSecret{{Pattern: uuid, In: []string{"field:card_token", "query:card_token"}, Host: "api.example.test"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := c.NotSecretPatterns(); len(got) != 0 {
		t.Errorf("a scoped pattern is in the global list: %v", got)
	}
	id := "3f2b8c1e-9a4d-4e7f-b2c6-0000000a9b3c"
	set := &Set{Builtin: Builtin(), Slots: c.Slots(nil), NotSecrets: c.NotSecretPatterns()}
	at := Position{Where: Body, Host: "api.example.test", Loud: true}
	red := func(body string, at Position) (string, int) { out, fs := set.Redact(body, at); return out, len(fs) }
	if got, n := red(`{"card_token":"`+id+`"}`, at); got != `{"card_token":"`+id+`"}` || n != 0 {
		t.Errorf("a UUID in its spared slot: %q, %d findings", got, n)
	}
	if got, _ := red("card_token="+id, Position{Where: Form, Host: "api.example.test"}); got != "card_token="+id {
		t.Errorf("a UUID in its spared form pair: %q", got)
	}
	for _, near := range []string{
		strings.ToUpper(id),                              // the pattern says lower case
		id[:len(id)-1],                                   // 35 characters
		id + "0",                                         // 37
		"urn:uuid:" + id,                                 // a prefix
		strings.ReplaceAll(id, "-", ""),                  // no dashes
		id[:8] + "x" + id[9:],                            // a dash moved
		"3f2b8c1e-9a4d-4e7f-b2c6-0000000a9b3cZZ",         // a suffix
		"sk9f2b8c1e9a4d4e7fb2c60d1e5f7a9b3c4d5e6f7a8b9c", // a key
	} {
		body := `{"card_token":"` + near + `"}`
		if got, _ := red(body, at); got == body {
			t.Errorf("a near-UUID %q was spared", near)
		}
	}
	if got, _ := red(`{"card_token":"`+id+`"}`, Position{Where: Body, Host: "other.example.test"}); !strings.Contains(got, "[redacted") {
		t.Errorf("a UUID spared on another host: %q", got)
	}
	if got, _ := red(`{"access_token":"`+id+`"}`, at); !strings.Contains(got, "[redacted") {
		t.Errorf("a UUID spared in another slot: %q", got)
	}
	reg := Config{Formats: []Format{{Name: "card", Pattern: `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`, In: []string{"field:card_token"}}},
		NotSecrets: c.NotSecrets}
	if err := reg.Validate(); err != nil {
		t.Fatal(err)
	}
	rs := &Set{Registered: reg.Detector(), Slots: reg.Slots(nil)}
	if got, _ := rs.Redact(`{"card_token":"`+id+`"}`, at); got != `{"card_token":"[redacted format/card]"}` {
		t.Errorf("a registered format was spared: %q", got)
	}
	// A credential's placement always holds a secret: a pattern doesn't change that.
	placed := Config{NotSecrets: []NotSecret{{Pattern: uuid, In: []string{"header:X-Api-Key"}}}}
	if err := placed.CheckPlacements([]string{"header:X-Api-Key"}); err == nil {
		t.Error("a pattern on a credential's placement was taken")
	}
	// A header slot, its name and host in another case.
	hs := Config{NotSecrets: []NotSecret{{Pattern: uuid, In: []string{"header:X-Card-Token"}, Host: "api.example.test"}}}
	hset := &Set{Builtin: Builtin(), Slots: hs.Slots(nil)}
	if got, _ := hset.Redact(id, Position{Where: Header, Name: "x-card-token", Host: "API.example.test"}); got != id {
		t.Errorf("a UUID in its spared header (another case) was redacted: %q", got)
	}
	for _, bad := range []NotSecret{
		{Pattern: uuid, In: []string{"header:Authorization"}},
		{Pattern: "(", In: []string{"field:x"}},
		{Pattern: uuid, Host: "api.example.test"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("Validate accepted %+v", bad)
		}
	}
}
