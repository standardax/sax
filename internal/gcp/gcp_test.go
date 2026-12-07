package gcp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/gcp/gcptest"
)

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizedUserRefreshes(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "rt-123" || r.Form.Get("client_id") != "cid" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ya29.user","expires_in":3600}`))
	}))
	defer srv.Close()
	f := filepath.Join(t.TempDir(), "adc.json")
	writeJSON(t, f, map[string]string{"type": "authorized_user", "client_id": "cid", "client_secret": "cs", "refresh_token": "rt-123"})
	ts := &Tokens{CredFile: f, TokenURL: srv.URL, MetadataHost: "-", Gcloud: "-"}
	for i := 0; i < 2; i++ {
		tok, err := ts.Token(context.Background())
		if err != nil || tok != "ya29.user" {
			t.Fatalf("token %q, %v", tok, err)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("the token should be reused: %d calls", calls.Load())
	}
	if ts.Via() != "authorized_user" {
		t.Errorf("via %q", ts.Via())
	}
}

func TestServiceAccountSignsAJWT(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		parts := strings.Split(r.Form.Get("assertion"), ".")
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(parts) != 3 {
			w.WriteHeader(400)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
			w.WriteHeader(401)
			return
		}
		cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims map[string]any
		_ = json.Unmarshal(cb, &claims)
		if claims["iss"] != "sa@p.iam.gserviceaccount.com" || claims["scope"] != Scope {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ya29.sa","expires_in":3600}`))
	}))
	defer srv.Close()
	f := filepath.Join(t.TempDir(), "sa.json")
	writeJSON(t, f, map[string]string{"type": "service_account", "client_email": "sa@p.iam.gserviceaccount.com",
		"private_key": pemKey, "private_key_id": "kid", "token_uri": srv.URL})
	ts := &Tokens{CredFile: f, MetadataHost: "-", Gcloud: "-"}
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "ya29.sa" {
		t.Fatalf("token %q, %v", tok, err)
	}
}

func TestMetadataThenGcloud(t *testing.T) {
	md := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ya29.md","expires_in":100}`))
	}))
	defer md.Close()
	missing := filepath.Join(t.TempDir(), "none.json")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	ts := &Tokens{MetadataHost: strings.TrimPrefix(md.URL, "http://"), Gcloud: "-"}
	if tok, err := ts.Token(context.Background()); err != nil || tok != "ya29.md" || ts.Via() != "metadata" {
		t.Fatalf("metadata: %q %v %s", tok, err, ts.Via())
	}

	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.gcloud\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ts = &Tokens{CredFile: "", MetadataHost: "-", Gcloud: gcloud}
	if tok, err := ts.Token(context.Background()); err != nil || tok != "ya29.gcloud" || ts.Via() != "gcloud" {
		t.Fatalf("gcloud: %q %v", tok, err)
	}

	ts = &Tokens{CredFile: missing, MetadataHost: "-", Gcloud: "-"}
	if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "no Google Cloud credentials") {
		t.Fatalf("want a clear error, got %v", err)
	}
}

// staticTokens is a token source for the stand-in.
func staticTokens(t *testing.T, tok string) *Tokens {
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\necho "+tok+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}
}

func TestBucketAgainstTheStandIn(t *testing.T) {
	g := gcptest.NewGCS("tok-1")
	defer g.Close()
	b := &Bucket{Name: "bkt", Endpoint: g.URL, Tokens: staticTokens(t, "tok-1")}
	ctx := context.Background()
	zero := int64(0)
	gen, err := b.Put(ctx, "p/a b.txt", []byte("hello"), &zero)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Put(ctx, "p/a b.txt", []byte("again"), &zero); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("a second create should fail its precondition: %v", err)
	}
	data, g2, err := b.Get(ctx, "p/a b.txt")
	if err != nil || string(data) != "hello" || g2 != gen {
		t.Fatalf("get: %q %d %v", data, g2, err)
	}
	for _, n := range []string{"p/b", "p/c", "q/d"} {
		if _, err := b.Put(ctx, n, []byte(n), nil); err != nil {
			t.Fatal(err)
		}
	}
	objs, err := b.List(ctx, "p/")
	if err != nil || len(objs) != 3 {
		t.Fatalf("list (paged): %v %v", objs, err)
	}
	wrong := gen + 100
	if err := b.Delete(ctx, "p/a b.txt", &wrong); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("delete with a wrong generation: %v", err)
	}
	if err := b.Delete(ctx, "p/a b.txt", &gen); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Get(ctx, "p/a b.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted object: %v", err)
	}
	bad := &Bucket{Name: "bkt", Endpoint: g.URL, Tokens: staticTokens(t, "tok-wrong")}
	if _, _, err := bad.Get(ctx, "p/b"); err == nil || strings.Contains(err.Error(), "tok-wrong") {
		t.Fatalf("a wrong token fails without echoing it: %v", err)
	}
}

func TestParseURL(t *testing.T) {
	for in, want := range map[string][2]string{
		"gs://example-bucket/sax-dev-tests/": {"example-bucket", "sax-dev-tests"},
		"gs://bkt":                           {"bkt", ""},
		"gs://bkt/a/b/c":                     {"bkt", "a/b/c"},
	} {
		b, p, err := ParseURL(in)
		if err != nil || b != want[0] || p != want[1] {
			t.Errorf("%s: %q %q %v", in, b, p, err)
		}
	}
	for _, in := range []string{"s3://x/y", "gs://", "gs://UPPER/x", "gs://a/b"} {
		if _, _, err := ParseURL(in); err == nil {
			t.Errorf("%s: want an error", in)
		}
	}
}

// A service account's assertion is posted only to an HTTPS token_uri, never a plain-HTTP one the
// credentials file names.
func TestServiceAccountTokenURIMustBeHTTPS(t *testing.T) {
	f := filepath.Join(t.TempDir(), "sa.json")
	writeJSON(t, f, map[string]string{"type": "service_account", "client_email": "sa@p.iam.gserviceaccount.com", "private_key": "x", "token_uri": "http://evil.example/token"})
	ts := &Tokens{CredFile: f, MetadataHost: "-", Gcloud: "-"}
	if _, err := ts.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("got %v", err)
	}
}

// A caller waiting while another fetches a token gives up when its own context ends.
func TestTokenWaiterHonorsItsContext(t *testing.T) {
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\nsleep 3\necho ya29.slow\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ts := &Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}
	go ts.Token(context.Background())
	time.Sleep(200 * time.Millisecond) // the first fetch is under way
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ts.Token(ctx); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("the waiter waited %v past its context", d)
	}
}

// An object over the read limit is an error, never a truncated body.
func TestGetRefusesAnObjectOverTheLimit(t *testing.T) {
	g := gcptest.NewGCS("tok-1")
	defer g.Close()
	b := &Bucket{Name: "bkt", Endpoint: g.URL, Tokens: staticTokens(t, "tok-1")}
	if _, err := b.Put(context.Background(), "big", []byte("hello"), nil); err != nil {
		t.Fatal(err)
	}
	old := maxObject
	maxObject = 4
	defer func() { maxObject = old }()
	if data, _, err := b.Get(context.Background(), "big"); err == nil {
		t.Fatalf("read %q", data)
	}
}
