package inbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

const raw = "From: \"Shop\" <app@shop.test>\r\n" +
	"To: customer-r1@example.test, other@example.test\r\n" +
	"Cc: cc@example.test\r\n" +
	"Subject: =?UTF-8?Q?Welcome_=E2=80=94_hi?=\r\n" +
	"X-Mailer: test\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=outer\r\n" +
	"\r\n" +
	"--outer\r\n" +
	"Content-Type: multipart/alternative; boundary=inner\r\n" +
	"\r\n" +
	"--inner\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Hello =E2=80=94 verify at https://shop.test/v?t=3D1\r\n" +
	"--inner\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Hello</p>\r\n" +
	"--inner--\r\n" +
	"--outer\r\n" +
	"Content-Type: application/pdf; name=\"invoice.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"invoice.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0xLjcgdGhlIGludm9pY2U=\r\n" +
	"--outer--\r\n"

func TestParseRaw(t *testing.T) {
	m, err := ParseRaw([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if m.From != "app@shop.test" || m.Subject != "Welcome — hi" || strings.Join(m.To, ",") != "customer-r1@example.test,other@example.test" || strings.Join(m.Cc, ",") != "cc@example.test" {
		t.Errorf("headers: %+v", m)
	}
	if m.Text != "Hello — verify at https://shop.test/v?t=1" || m.HTML != "<p>Hello</p>" {
		t.Errorf("bodies: %q %q", m.Text, m.HTML)
	}
	if m.Header["X-Mailer"][0] != "test" {
		t.Errorf("header %v", m.Header)
	}
	sum := sha256.Sum256([]byte("%PDF-1.7 the invoice"))
	if len(m.Attachments) != 1 || m.Attachments[0] != (Attachment{Name: "invoice.pdf", ContentType: "application/pdf", Size: 20, SHA256: hex.EncodeToString(sum[:])}) {
		t.Errorf("attachments %+v", m.Attachments)
	}
	plain, err := ParseRaw([]byte("From: a@b.test\r\nTo: c@d.test\r\nSubject: s\r\n\r\njust text\r\n"))
	if err != nil || plain.Text != "just text\r\n" || len(plain.Attachments) != 0 {
		t.Errorf("a plain message: %+v %v", plain, err)
	}
}

func TestLookup(t *testing.T) {
	for spec, want := range map[string]string{
		"mailosaur":                "refused",
		"mailslurp":                "refused",
		"testmail.app":             "refused",
		"nope":                     "unknown inbox provider",
		"mailpit?x=1":              "unknown setting",
		"mailpit?domain=gmail.com": "reserved domain",
		"mailpit?domain=Shop.test": "lowercase",
		"mailpit?domain=.test":     "lowercase",
		"mailpit?domain=shop.test&domain=gmail.com": "once",
	} {
		_, _, err := Lookup(spec)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", spec, err)
		}
	}
	var re *RefusedError
	if _, _, err := Lookup("mailslurp"); !errors.As(err, &re) {
		t.Errorf("not a RefusedError: %v", err)
	}
	for _, spec := range []string{"", "mailpit", "mailpit?domain=shop.test"} {
		if _, _, err := Lookup(spec); err != nil {
			t.Errorf("%s: %v", spec, err)
		}
	}
	if d, _, _ := Lookup(""); d.Name() != "mailpit" || d.SMTP(nil) != "mailpit:1025" {
		t.Errorf("the default is %s", d.Name())
	}
	if _, err := Local("r1", "bad name"); err == nil {
		t.Error("a name with a space was accepted")
	}
}

// Mailpit is read through its sidecar only: the listing is filtered by recipient (Bcc
// included), and a message is fetched raw and parsed.
func TestMailpit(t *testing.T) {
	sc := Mailpit{}.Sidecars(nil)
	if len(sc) != 1 || !strings.Contains(sc[0].Image, "@sha256:") || sc[0].Env["MP_UI_BIND_ADDR"] != "127.0.0.1:8025" {
		t.Fatalf("sidecar %+v", sc)
	}
	if sc[0].Memory != MailpitMemory || MailpitMemory <= 0 {
		t.Errorf("Mailpit's sidecar has no memory cap: %d", sc[0].Memory)
	}
	var calls []string
	exec := func(ctx context.Context, name string, argv []string) (sandbox.ExecResult, error) {
		if name != MailpitHost {
			t.Fatalf("exec in %s", name)
		}
		u := argv[len(argv)-1]
		calls = append(calls, strings.TrimPrefix(u, mailpitAPI))
		switch {
		case strings.HasPrefix(u, mailpitAPI+"/messages?"):
			return sandbox.ExecResult{Stdout: []byte(`{"total":3,"messages":[
				{"ID":"c","To":[{"Address":"x@example.test"}],"Bcc":[{"Address":"customer-r1@example.test"}],"Created":"2026-12-04T10:00:03Z"},
				{"ID":"b","To":[{"Address":"other@example.test"}],"Created":"2026-12-04T10:00:02Z"},
				{"ID":"a","From":{"Address":"app@shop.test"},"To":[{"Address":"Customer-R1@example.test"}],"Subject":"Welcome","Created":"2026-12-04T10:00:01Z"}]}`)}, nil
		case u == mailpitAPI+"/message/a":
			return sandbox.ExecResult{Stdout: []byte(`{"ID":"a"}`)}, nil
		case u == mailpitAPI+"/message/a/raw":
			return sandbox.ExecResult{Stdout: []byte(raw)}, nil
		}
		return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("404")}, nil
	}
	p, err := Mailpit{}.Open(context.Background(), Env{Sidecar: exec})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := p.Create(context.Background(), "r1", "customer")
	if in.Address != "customer-r1@example.test" {
		t.Fatalf("address %s", in.Address)
	}
	list, err := p.List(context.Background(), in, time.Time{})
	if err != nil || len(list) != 2 || list[0].ID != "a" || list[1].ID != "c" {
		t.Fatalf("list %+v %v", list, err)
	}
	m, err := p.Fetch(context.Background(), in, "a")
	if err != nil || m.Subject != "Welcome — hi" || len(m.Attachments) != 1 {
		t.Fatalf("fetch %+v %v", m, err)
	}
	if _, err := p.Fetch(context.Background(), in, "../../etc"); err == nil {
		t.Error("a path in a message ID was fetched")
	}
	if _, err := p.Fetch(context.Background(), in, "zz"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a missing message: %v", err)
	}
	for _, c := range calls {
		if strings.Contains(c, "8025") || strings.HasPrefix(c, "http") {
			t.Errorf("a call left the API's path: %s", c)
		}
	}
}

// Inbox addresses name no tool: by default they're under DefaultDomain (a reserved name, no
// "sax"), and the domain setting chooses another reserved one (a
// wording that handed the agent <name>-<runid>@sax.test told it who was measuring).
func TestAddressDomain(t *testing.T) {
	if strings.Contains(DefaultDomain, "sax") || !strings.HasSuffix(DefaultDomain, ".test") {
		t.Fatalf("DefaultDomain %q", DefaultDomain)
	}
	open := func(spec string) Provider {
		t.Helper()
		d, cfg, err := Lookup(spec)
		if err != nil {
			t.Fatal(err)
		}
		p, err := d.Open(context.Background(), Env{Config: cfg, Sidecar: func(context.Context, string, []string) (sandbox.ExecResult, error) {
			return sandbox.ExecResult{}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for spec, want := range map[string]string{
		"":                         "customer-r1@" + DefaultDomain,
		"mailpit":                  "customer-r1@example.test",
		"mailpit?domain=shop.test": "customer-r1@shop.test",
	} {
		in, err := open(spec).Create(context.Background(), "r1", "customer")
		if err != nil || in.Address != want {
			t.Errorf("%q: %q %v, want %q", spec, in.Address, err, want)
		}
	}
}

// Mailpit adds the inbox to a fetched message's recipients only when the Bcc list holds it.
func TestMailpitBcc(t *testing.T) {
	bcc := `[{"Address":"someone@example.test"}]`
	exec := func(ctx context.Context, name string, argv []string) (sandbox.ExecResult, error) {
		switch u := argv[len(argv)-1]; u {
		case mailpitAPI + "/message/a":
			return sandbox.ExecResult{Stdout: []byte(`{"ID":"a","Bcc":` + bcc + `}`)}, nil
		case mailpitAPI + "/message/a/raw":
			return sandbox.ExecResult{Stdout: []byte(raw)}, nil
		}
		return sandbox.ExecResult{ExitCode: 1}, nil
	}
	p, _ := Mailpit{}.Open(context.Background(), Env{Sidecar: exec})
	in := Inbox{Address: "nobody-r1@example.test"}
	m, err := p.Fetch(context.Background(), in, "a")
	if err != nil || Addressed(in.Address, m.To) {
		t.Fatalf("an inbox not in Bcc was added: %q %v", m.To, err)
	}
	bcc = `[{"Address":"Nobody-R1@example.test"}]`
	if m, err = p.Fetch(context.Background(), in, "a"); err != nil || !Addressed(in.Address, m.To) {
		t.Fatalf("a Bcc'd inbox wasn't added: %q %v", m.To, err)
	}
}
