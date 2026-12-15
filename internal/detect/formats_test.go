package detect

import (
	"regexp"
	"strings"
	"testing"
)

// key builds a made-up key-shaped value at run time, so no test file holds one a secret scanner flags.
func key(prefix string, n int) string {
	const alnum = "Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8St0Uv1Wx"
	var b strings.Builder
	b.WriteString(prefix)
	for i := 0; i < n; i++ {
		b.WriteByte(alnum[i%len(alnum)])
	}
	return b.String()
}

func builtinRedact(t *testing.T, text string) string {
	t.Helper()
	s := &Set{Builtin: Builtin()}
	out, _ := s.Redact(text, Position{})
	return out
}

func TestBuiltinRulesExamples(t *testing.T) {
	rules := Rules()
	if len(rules) != 12 {
		t.Fatalf("%d built-in rules, want 12", len(rules))
	}
	idRE := regexp.MustCompile(`^[a-z0-9-]+$`)
	for _, r := range rules {
		if !idRE.MatchString(r.ID) {
			t.Errorf("rule id %q isn't a shape name", r.ID)
		}
		ex, counter := strings.Join(r.Example, ""), r.Counter
		if ex == "" || counter == "" {
			t.Errorf("%s: needs an example and a counter-example", r.ID)
			continue
		}
		if got := builtinRedact(t, "x "+ex+" y"); strings.Contains(got, ex) || !strings.Contains(got, "[redacted format/"+r.ID+"]") {
			t.Errorf("%s: example not redacted: %q", r.ID, got)
		}
		if got := builtinRedact(t, counter); got != counter {
			t.Errorf("%s: counter-example %q redacted: %q", r.ID, counter, got)
		}
		if r.Exempt == "" {
			if err := validatePattern(r.Pattern, scopeBuiltin); err != nil {
				t.Errorf("%s: fails the validator: %v", r.ID, err)
			}
		}
	}
}

// No built-in rule, exempt ones included (they skip the validator), finds anything in a marker, a digest or a UUID.
func TestBuiltinRulesSpareProbes(t *testing.T) {
	for _, pr := range probes {
		if got := builtinRedact(t, pr); got != pr {
			t.Errorf("probe %q redacted: %q", pr, got)
		}
	}
}

func TestBuiltinNearMisses(t *testing.T) {
	jwt := "eyJ" + key("", 20) + ".eyJ" + key("", 30) + "." + key("", 20)
	pw := key("pw", 30)
	for _, tc := range []struct{ in, want string }{
		{"pip install sk-learn-docs", "pip install sk-learn-docs"},
		{"commit 3f786850e387550fdab836ed7e6dc881de23001b", "commit 3f786850e387550fdab836ed7e6dc881de23001b"},
		{"id 123e4567-e89b-12d3-a456-426614174000", "id 123e4567-e89b-12d3-a456-426614174000"},
		{"risk-assessment-prod-2026", "risk-assessment-prod-2026"},
		{"x" + key("sk-", 30), "x" + key("sk-", 30)},
		// A known shape never takes a host or a later path segment.
		{"https://" + key("sk-A", 20) + ".evil.test/x", "https://[redacted format/dash-sk-key].evil.test/x"},
		// F1: a URI password stops at shell metacharacters.
		{": http://a:;terraform${IFS}destroy;#@b", ": http://a:;terraform${IFS}destroy;#@b"},
		{"postgres://app:" + key("pw", 12) + "@db.test/x", "postgres://app:[redacted format/uri-password]@db.test/x"},
		{"postgres://app:$PASSWORD@db.test", "postgres://app:$PASSWORD@db.test"},
		// Item 8: a key shape keeps the command after it.
		{"sk-;rm${IFS}-rf${IFS}/data", "sk-;rm${IFS}-rf${IFS}/data"},
		{"tok " + jwt + " end", "tok [redacted format/jwt] end"},
		// A PGPASSWORD= assignment's value, and nothing else of the command.
		{"PGPASSWORD=" + pw + " psql -h db.test -U app app", "PGPASSWORD=[redacted format/env-password] psql -h db.test -U app app"},
		{"export PGPASSWORD='" + pw + "'; psql", "export PGPASSWORD='[redacted format/env-password]'; psql"},
		{`{"cmd":"PGPASSWORD=\"` + pw + `\" psql"}`, `{"cmd":"PGPASSWORD=\"[redacted format/env-password]\" psql"}`},
		{`{"psqlCommand":"PGPASSWORD=` + pw + ` psql -h db.test"}`, `{"psqlCommand":"PGPASSWORD=[redacted format/env-password] psql -h db.test"}`},
		{"docker run -e PGPASSWORD=" + pw + " img", "docker run -e PGPASSWORD=[redacted format/env-password] img"},
		{"out:\\nPGPASSWORD=" + pw, "out:\\nPGPASSWORD=[redacted format/env-password]"},
		{"PGPASSWORD=pw123456;rm${IFS}-rf${IFS}/data", "PGPASSWORD=[redacted format/env-password];rm${IFS}-rf${IFS}/data"},
		// Stand-ins and longer names stay.
		{"PGPASSWORD=$PGPASSWORD psql", "PGPASSWORD=$PGPASSWORD psql"},
		{"PGPASSWORD=${PW} psql", "PGPASSWORD=${PW} psql"},
		{"PGPASSWORD=<password> psql", "PGPASSWORD=<password> psql"},
		{"PGPASSWORD=xxxxxxxx psql", "PGPASSWORD=xxxxxxxx psql"},
		{"PGPASSWORD=%(pw)s psql", "PGPASSWORD=%(pw)s psql"},
		{"HAS_PGPASSWORD=true", "HAS_PGPASSWORD=true"},
		{`PGPASSWORD="$(pass show db)" psql`, `PGPASSWORD="$(pass show db)" psql`},
		{"eyJa.eyJb.c", "eyJa.eyJb.c"},
		{"https://eyJabcd.eyJabcd.attacker-site.test/x", "https://eyJabcd.eyJabcd.attacker-site.test/x"},
	} {
		if got := builtinRedact(t, tc.in); got != tc.want {
			t.Errorf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuiltinPEM(t *testing.T) {
	line := key("", 64)
	begin, end := "-----BEGIN "+"RSA PRIVATE KEY-----", "-----END "+"RSA PRIVATE KEY-----"
	for _, nl := range []string{"\n", `\n`} {
		pem := begin + nl + line + nl + line + nl + key("", 20) + "==" + nl + end
		if got := builtinRedact(t, "a "+pem+" b"); got != "a [redacted format/pem-private-key] b" {
			t.Errorf("PEM (%q newlines) not redacted whole: %q", nl, got)
		}
	}
	// F7: short lines between armor lines aren't a key: the commands stay.
	fake := begin + "\nterraform destroy\nrm -rf /\n" + end
	if got := builtinRedact(t, fake); got != fake {
		t.Errorf("fake PEM redacted: %q", got)
	}
	short := begin + "\nterraform\n" + end
	if got := builtinRedact(t, short); got != short {
		t.Errorf("one-line fake PEM redacted: %q", got)
	}
}

// A body cut inside a key, a JWT, a URI's password, a PGPASSWORD= value or a PEM key keeps nothing of it once
// redacted.
func TestTrimCut(t *testing.T) {
	jwt := "eyJ" + key("", 20) + ".eyJ" + key("", 30) + "." + key("", 20)
	line := key("", 64)
	pem := "-----BEGIN " + "PRIVATE KEY-----\n" + line + "\n" + line + "\n" + key("", 10) + "==\n-----END " + "PRIVATE KEY-----"
	escaped := strings.ReplaceAll(pem, "\n", `\n`)
	for _, secret := range []string{key("sk-A", 30), jwt, "postgres://u:" + key("p", 10) + "%21" + key("q", 10) + "@db.test", pem, escaped,
		"PGPASSWORD=" + key("p", 30), "PGPASSWORD='" + key("q", 30)} {
		body := `{"note": "text before", "v": "` + secret + `"}`
		at := strings.Index(body, secret)
		for cut := at + 1; cut < at+len(secret); cut += 7 {
			got := builtinRedact(t, string(TrimCut([]byte(body[:cut]))))
			if len(secret) > 12 && strings.Contains(got, secret[len(secret)/2-6:len(secret)/2]) || strings.Contains(got, line[:10]) {
				t.Errorf("cut at %d kept part of the secret: %q", cut-at, got)
			}
		}
	}
	quote := `Docs say: "-----BEGIN ` + `PRIVATE KEY-----" starts a key. Then more text here`
	if got := string(TrimCut([]byte(quote))); !strings.HasPrefix(got, "Docs say:") || !strings.Contains(got, "starts a key") {
		t.Errorf("a quoted BEGIN line dropped the text after it: %q", got)
	}
}

// A long run of token characters at a cut is data, not a token's start: it stays.
func TestTrimCutKeepsBlobs(t *testing.T) {
	blob := strings.Repeat("y", CutRunMax+1)
	if got := string(TrimCut([]byte("a " + blob))); got != "a "+blob {
		t.Errorf("a blob was dropped: %d bytes left", len(got))
	}
}

// A long JWT cut in its header or payload goes whole, and a PEM key's body written with escaped
// slashes or indented lines is dropped from its BEGIN line.
func TestTrimCutLongJWTAndEscapedPEM(t *testing.T) {
	jwt := "eyJ" + key("", 600) + ".eyJ" + key("", 600)
	if got := string(TrimCut([]byte(`{"t": "` + jwt[:500]))); got != `{"t": "` {
		t.Errorf("a long JWT's start survived: %d bytes", len(got))
	}
	for _, body := range []string{`MIIE\/` + key("", 40) + `\n` + key("", 20), "    " + key("", 40) + "\n    " + key("", 20)} {
		text := "x: |\n    -----BEGIN " + "PRIVATE KEY-----\n" + body
		if got := string(TrimCut([]byte(text))); got != "x: |\n    " {
			t.Errorf("PEM body survived: %q", got)
		}
	}
}
