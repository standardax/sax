package mailtrap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/inbox"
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

// mailtrap's settings: a reserved domain, numeric IDs, known keys only.
func TestLookup(t *testing.T) {
	for spec, want := range map[string]string{
		"mailtrap?domain=example.com": "reserved domain",
		"mailtrap?colour=red":         "unknown setting",
		"mailtrap?sandbox=abc":        "numeric",
		"mailtrap?sandbox=%zz&x":      "invalid",
	} {
		_, _, err := inbox.Lookup(spec)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", spec, err)
		}
	}
	for _, spec := range []string{"mailtrap", "mailtrap?sandbox=5&account=7&key=op://v/i/f", "mailtrap?domain=mail.acme.example"} {
		if _, _, err := inbox.Lookup(spec); err != nil {
			t.Errorf("%s: %v", spec, err)
		}
	}
}

func TestMain(m *testing.M) {
	Register()
	os.Exit(m.Run())
}

// Mailtrap: the account and sandbox are found from the token when there's one of each; inboxes
// are addresses in the shared sandbox (plus-addressed when its email address is enabled);
// listing filters by recipient; errors never carry the token.
func TestMailtrap(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	enabled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/api/accounts":
			w.Write([]byte(`[{"id":77}]`))
		case r.URL.Path == "/api/accounts/77/inboxes":
			if enabled {
				w.Write([]byte(`[{"id":5,"email_username":"abc123","email_username_enabled":true,"email_domain":"inbox.mailtrap.io"}]`))
			} else {
				w.Write([]byte(`[{"id":5,"email_username":"abc123","email_username_enabled":false,"email_domain":"inbox.mailtrap.io"}]`))
			}
		case r.URL.Path == "/api/accounts/77/inboxes/5/messages":
			if r.URL.Query().Get("search") == "" {
				t.Error("the listing isn't searched by recipient")
			}
			w.Write([]byte(`[{"id":9,"subject":"Welcome","from_email":"app@shop.test","to_email":"customer-r1@example.test","created_at":"2026-12-04T10:00:02Z"},
				{"id":8,"subject":"Old","to_email":"customer-r1@example.test","created_at":"2026-12-04T09:00:00Z"},
				{"id":6,"subject":"Named","to_email":"Customer <customer-r1@example.test>, x@example.test","created_at":"2026-12-04T10:00:00Z"},
				{"id":7,"subject":"Not ours","to_email":"customer-r10@example.test","created_at":"2026-12-04T10:00:01Z"}]`))
		case r.URL.Path == "/api/accounts/77/inboxes/5/messages/9":
			w.Write([]byte(`{"id":9,"created_at":"2026-12-04T10:00:02Z"}`))
		case r.URL.Path == "/api/accounts/77/inboxes/5/messages/9/body.raw":
			w.Write([]byte(raw))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	secret := func(ctx context.Context, ref string) (string, error) {
		if ref == "MY_TOKEN" {
			return token, nil
		}
		return "", errors.New(ref + " is not set")
	}
	_, cfg, _ := inbox.Lookup("mailtrap?key=MY_TOKEN")
	p, err := Mailtrap{}.Open(context.Background(), inbox.Env{Config: cfg, Secret: secret, Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := p.Create(context.Background(), "r1", "customer")
	if in.Address != "customer-r1@example.test" {
		t.Fatalf("address %s", in.Address)
	}
	list, err := p.List(context.Background(), in, time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC))
	if err != nil || len(list) != 2 || list[0].ID != "6" || list[1].ID != "9" {
		t.Fatalf("list %+v %v", list, err)
	}
	m, err := p.Fetch(context.Background(), in, "9")
	if err != nil || m.Subject != "Welcome — hi" || m.Received.IsZero() || len(m.Attachments) != 1 {
		t.Fatalf("fetch %+v %v", m, err)
	}
	if _, err := p.Fetch(context.Background(), in, "10"); err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "404") {
		t.Errorf("a missing message: %v", err)
	}

	_, dcfg, _ := inbox.Lookup("mailtrap?key=MY_TOKEN&domain=shop.test")
	dp, err := Mailtrap{}.Open(context.Background(), inbox.Env{Config: dcfg, Secret: secret, Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if din, _ := dp.Create(context.Background(), "r1", "customer"); din.Address != "customer-r1@shop.test" {
		t.Errorf("address with domain=shop.test: %s", din.Address)
	}

	enabled = true
	p, err = Mailtrap{}.Open(context.Background(), inbox.Env{Config: cfg, Secret: secret, Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	in, _ = p.Create(context.Background(), "r1", "customer")
	if in.Address != "abc123+customer-r1@inbox.mailtrap.io" {
		t.Fatalf("address with the sandbox's email enabled: %s", in.Address)
	}

	// The default key variable, unset.
	if _, err := (Mailtrap{}).Open(context.Background(), inbox.Env{Secret: secret, Endpoint: srv.URL}); err == nil || !strings.Contains(err.Error(), "MAILTRAP_API_TOKEN") {
		t.Errorf("no key: %v", err)
	}
	// A wrong sandbox.
	_, cfg, _ = inbox.Lookup("mailtrap?key=MY_TOKEN&sandbox=6")
	if _, err := (Mailtrap{}).Open(context.Background(), inbox.Env{Config: cfg, Secret: secret, Endpoint: srv.URL}); err == nil || !strings.Contains(err.Error(), "no sandbox 6") {
		t.Errorf("a wrong sandbox: %v", err)
	}
}

// Mailtrap's listing is read page by page until a page brings nothing new, whatever the page size,
// and a message's recipients are its to_email split into addresses.
func TestMailtrapPages(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	pages := map[string]string{
		"":  `[{"id":9,"to_email":"a@x.test, customer-r1@example.test","created_at":"2026-12-04T10:00:02Z"}]`,
		"9": `[{"id":4,"to_email":"customer-r1@example.test","created_at":"2026-12-04T10:00:01Z"}]`,
		"4": `[]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts":
			w.Write([]byte(`[{"id":77}]`))
		case "/api/accounts/77/inboxes":
			w.Write([]byte(`[{"id":5}]`))
		case "/api/accounts/77/inboxes/5/messages":
			p, ok := pages[r.URL.Query().Get("last_id")]
			if !ok {
				t.Errorf("unexpected page %q", r.URL.RawQuery)
			}
			w.Write([]byte(p))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	secret := func(_ context.Context, ref string) (string, error) {
		if ref == "MY_TOKEN" {
			return token, nil
		}
		return "", errors.New(ref + " is not set")
	}
	_, cfg, _ := inbox.Lookup("mailtrap?key=MY_TOKEN")
	p, err := Mailtrap{}.Open(context.Background(), inbox.Env{Config: cfg, Secret: secret, Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := p.Create(context.Background(), "r1", "customer")
	list, err := p.List(context.Background(), in, time.Time{})
	if err != nil || len(list) != 2 || list[0].ID != "4" || list[1].ID != "9" {
		t.Fatalf("list %+v %v", list, err)
	}
	if to := list[1].To; len(to) != 2 || to[1] != "customer-r1@example.test" {
		t.Errorf("recipients %q", to)
	}

	// A listing that never ends is an error, not a silent cut.
	pages = nil
	next := 1 << 20
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/77/inboxes/5/messages":
			next--
			fmt.Fprintf(w, `[{"id":%d,"to_email":"customer-r1@example.test","created_at":"2026-12-04T10:00:01Z"}]`, next)
		default:
			w.WriteHeader(404)
		}
	})
	if _, err := p.List(context.Background(), in, time.Time{}); err == nil || !strings.Contains(err.Error(), "pages") {
		t.Errorf("an endless listing: %v", err)
	}
}

// Mailtrap's account and sandbox IDs are settings, read through Setting (never redacted), not
// Secret; List stops paging once a page reaches back past since.
func TestMailtrapSettingsAndSince(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	pages := map[string]string{
		"":  `[{"id":9,"to_email":"customer-r1@example.test","created_at":"2026-12-04T10:00:09Z"}]`,
		"9": `[{"id":4,"to_email":"customer-r1@example.test","created_at":"2026-12-04T09:00:00Z"}]`,
		"4": `[{"id":2,"to_email":"customer-r1@example.test","created_at":"2026-12-04T08:00:00Z"}]`,
	}
	var listed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/12345678/inboxes":
			w.Write([]byte(`[{"id":87654321}]`))
		case "/api/accounts/12345678/inboxes/87654321/messages":
			listed.Add(1)
			w.Write([]byte(pages[r.URL.Query().Get("last_id")]))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	var secretsAsked, settingsAsked []string
	secret := func(_ context.Context, ref string) (string, error) {
		secretsAsked = append(secretsAsked, ref)
		if ref == "MAILTRAP_API_TOKEN" {
			return token, nil
		}
		return "", errors.New(ref + " is not set")
	}
	setting := func(_ context.Context, ref string) (string, error) {
		settingsAsked = append(settingsAsked, ref)
		switch ref {
		case "MAILTRAP_ACCOUNT_ID":
			return "12345678", nil
		case "MAILTRAP_SANDBOX_ID":
			return "87654321", nil
		}
		return "", nil
	}
	_, cfg, _ := inbox.Lookup("mailtrap")
	p, err := Mailtrap{}.Open(context.Background(), inbox.Env{Config: cfg, Secret: secret, Setting: setting, Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(secretsAsked, ",") != "MAILTRAP_API_TOKEN" || strings.Join(settingsAsked, ",") != "MAILTRAP_ACCOUNT_ID,MAILTRAP_SANDBOX_ID" {
		t.Fatalf("secrets %v, settings %v", secretsAsked, settingsAsked)
	}
	in, _ := p.Create(context.Background(), "r1", "customer")
	since := time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)
	list, err := p.List(context.Background(), in, since)
	if err != nil || len(list) != 1 || list[0].ID != "9" {
		t.Fatalf("list %+v %v", list, err)
	}
	if n := listed.Load(); n != 2 {
		t.Fatalf("%d pages read, want 2 (the second reaches back past since)", n)
	}
}

// Mailtrap's client never follows a redirect: Go resends the Authorization header across a redirect to
// the same host or a subdomain of it.
func TestMailtrapFollowsNoRedirect(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			got = r.Header.Get("Authorization")
			w.Write([]byte(`[{"id":77}]`))
			return
		}
		// Go keeps Authorization across a redirect to the same host, or a subdomain of it.
		http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	secret := func(_ context.Context, ref string) (string, error) {
		if ref == "MY_TOKEN" {
			return token, nil
		}
		return "", errors.New(ref + " is not set")
	}
	_, cfg, _ := inbox.Lookup("mailtrap?key=MY_TOKEN")
	p, err := Mailtrap{}.Open(context.Background(), inbox.Env{Config: cfg, Secret: secret, Endpoint: srv.URL})
	if err == nil {
		_, err = p.Create(context.Background(), "r1", "customer")
	}
	if err == nil {
		t.Error("a redirected request succeeded")
	}
	if got != "" {
		t.Fatalf("the redirect was followed with the token: %q", got)
	}
}
