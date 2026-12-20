package checkconfig

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func example(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../examples/check/vendor.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A vendor.json from bytes: the example decodes and validates; Decode refuses an unknown field;
// Validate's problems carry the field at fault, the code and the message sax-check prints.
func TestProblemsByField(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("the example: %v", err)
	}
	if _, err := Decode([]byte(`{"product":"x","docz":[]}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("an unknown field: %v", err)
	}
	for _, trail := range []string{` {"product":"y"}`, ` x`, `]`} {
		if _, err := Decode(append(example(t), trail...)); err == nil {
			t.Errorf("%q after the object: decoded", trail)
		}
	}
	if _, err := Decode(append(example(t), " \n\t"...)); err != nil {
		t.Errorf("white space after the object: %v", err)
	}
	c, err = Decode([]byte(`{"product":" ","domains":["a b"],"home":"http://x.example/","docs":[],
		"api":{"base":"https://api.x.example","auth":["header:X-Key"]},
		"pick":{"prompts":[{"id":"p","text":"t"}],"modes":["fast"]},
		"tasks":[{"id":"t","prompt":"p","expect":{"status":[700]}}],
		"recommended":[{"field":"a","expires":"soon"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.API.Auth[0]; got != "header:x-key" {
		t.Errorf("Decode keeps the header name's case: %q", got)
	}
	err = c.Validate()
	var ps Problems
	if !errors.As(err, &ps) {
		t.Fatalf("Validate: %T %v", err, err)
	}
	fields := map[string]string{}
	for _, p := range ps {
		if p.Code != CodeInvalid || p.Warning {
			t.Errorf("%+v: want an invalid, non-warning problem", p)
		}
		if p.Field != "" && !strings.HasPrefix(p.Message, p.Field) {
			t.Errorf("%+v: the message doesn't start with its field", p)
		}
		fields[p.Field] = p.Message
	}
	for _, f := range []string{"product", "domains", "home", "docs", "pick", "pick.modes", "tasks[0]", "tasks[0].expect.status", "recommended[0].expires"} {
		if _, ok := fields[f]; !ok {
			t.Errorf("no problem on %s: %v", f, ps)
		}
	}
	if err.Error() != strings.Join(messages(ps), "\n") {
		t.Errorf("Error() isn't the messages, one a line")
	}
	if (&Config{}).Validate() == nil {
		t.Error("an empty config validates")
	}
}

func messages(ps []Problem) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Message)
	}
	return out
}

// A problem never repeats a credential its field may hold: a URL's user, password or query, or a
// key pasted into credential.env, which a service's logs would keep.
func TestProblemsNeverEchoCredentials(t *testing.T) {
	key := "sk_live_" + strings.Repeat("7f3a9c", 5)
	c, err := Decode([]byte(`{"product":"Quillmark","domains":["quillmark.example"],
		"home":"https://admin:` + key + `@quillmark.example/",
		"docs":["http://docs.quillmark.example/?token=` + key + `"],
		"api":{"base":"https://api.quillmark.example"},
		"credential":{"env":"` + key + `","placement":["header:Authorization"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	err = c.Validate()
	if err == nil {
		t.Fatal("validated")
	}
	if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "admin") {
		t.Errorf("a credential in a message:\n%v", err)
	}
	for _, want := range []string{`home: "https://…@quillmark.example/" must be an https URL`, `docs[0]: "http://docs.quillmark.example/?…" must be`, "credential.env: (a value of 38 characters, not shown) must be"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in:\n%v", want, err)
		}
	}
}

// credential.secret is a variable's name or a secret reference, never the key: a pasted key is
// refused by its length alone; a reference an opt-in package reads passes offline.
func TestCredentialSecretIsAReference(t *testing.T) {
	key := "sk_live_" + strings.Repeat("7f3a9c", 5)
	for secret, ok := range map[string]bool{key: false, "QUILL_KEY": true, "op://Vault/Item/key": true, "gcpsm://my-proj/quill-key": true,
		"QUILL_INTEGRATIONTESTING_KEY": true, "_QUILL_KEY": true, "QUILL__KEY": true, "op://bad": false, "gcpsm://proj/quill-key": false} {
		c, err := Decode([]byte(`{"product":"Quillmark","domains":["quillmark.example"],"home":"https://quillmark.example/","docs":["https://docs.quillmark.example/"],
			"api":{"base":"https://api.quillmark.example"},
			"credential":{"env":"QUILL_KEY","secret":"` + secret + `","placement":["header:Authorization"]}}`))
		if err != nil {
			t.Fatal(err)
		}
		err = c.Validate()
		refused := err != nil && strings.Contains(err.Error(), "credential.secret")
		if refused == ok {
			t.Errorf("%.6s: %v", secret, err)
		}
		if err != nil && strings.Contains(err.Error(), key) {
			t.Errorf("the key in a message: %v", err)
		}
	}
}
