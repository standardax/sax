package gcpsm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/secrets"
)

func TestMain(m *testing.M) {
	Register()
	os.Exit(m.Run())
}

// gcpsm:// references: a project id or number, a name, an optional version (a number or latest).
func TestCheck(t *testing.T) {
	for _, r := range []string{"gcpsm://my-project/acme-key", "gcpsm://my-project/k/3", "gcpsm://my-project/k/latest", "gcpsm://123456/k"} {
		if err := secrets.Check(r); err != nil {
			t.Errorf("%s: %v", r, err)
		}
	}
	for _, r := range []string{"gcpsm://p/k", "gcpsm://project/k/v1", "gcpsm://project"} {
		if err := secrets.Check(r); err == nil {
			t.Errorf("%s: want an error", r)
		}
	}
}

// gcpsm://p/n/latest's one spelling is gcpsm://p/n; a pinned version is its own.
func TestCanonical(t *testing.T) {
	if c := secrets.Canonical("gcpsm://my-project/tok/latest"); c != "gcpsm://my-project/tok" {
		t.Error(c)
	}
	if c := secrets.Canonical("gcpsm://my-project/tok/3"); c != "gcpsm://my-project/tok/3" {
		t.Error(c)
	}
}

// A reference pinned to a version can't be written: Write says so and changes nothing; latest
// and an unversioned reference can. A resolver without Secret Manager can't write one.
func TestWritable(t *testing.T) {
	r := secrets.NewResolver(secrets.Env{}, &SecretManager{})
	if err := r.Writable("gcpsm://my-project/k/3"); !errors.Is(err, secrets.ErrReadOnly) {
		t.Errorf("want read-only, got %v", err)
	}
	if err := r.Write(context.Background(), "gcpsm://my-project/k/3", "value-012345678"); !errors.Is(err, secrets.ErrReadOnly) {
		t.Errorf("Write: %v", err)
	}
	for _, ref := range []string{"gcpsm://my-project/k", "gcpsm://my-project/k/latest"} {
		if err := r.Writable(ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if err := secrets.NewResolver(secrets.Env{}).Writable("gcpsm://my-project/k"); err == nil {
		t.Error("a resolver without Secret Manager says gcpsm:// can be written")
	}
}

func TestSecretManagerAgainstAStandIn(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("authorization") != "Bearer ya29.test" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/projects/my-project/secrets/acme-key/versions/latest:access":
			_, _ = w.Write([]byte(`{"payload":{"data":"` + base64.StdEncoding.EncodeToString([]byte("from-secret-manager")) + `"}}`))
		case "/v1/projects/my-project/secrets/acme-key/versions/2:access":
			_, _ = w.Write([]byte(`{"payload":{"data":"` + base64.StdEncoding.EncodeToString([]byte("version-two")) + `"}}`))
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"message":"Secret [x] not found or has no versions."}}`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.test\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ts := &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}
	r := secrets.NewResolver(&SecretManager{Endpoint: srv.URL, Tokens: ts})
	got, err := r.Resolve(context.Background(), []string{"gcpsm://my-project/acme-key", "gcpsm://my-project/acme-key/2"})
	if err != nil {
		t.Fatal(err)
	}
	if got["gcpsm://my-project/acme-key"] != "from-secret-manager" || got["gcpsm://my-project/acme-key/2"] != "version-two" {
		t.Fatalf("got %v", got)
	}
	if _, err := r.Get(context.Background(), "gcpsm://my-project/acme-key"); err != nil || hits.Load() != 2 {
		t.Fatalf("a cached value isn't fetched again: %d hits, %v", hits.Load(), err)
	}
	_, err = r.Get(context.Background(), "gcpsm://my-project/absent")
	if err == nil || !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("got %v", err)
	}
}

func smStandIn(t *testing.T, h http.HandlerFunc) *SecretManager {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.test\n"), 0o755)
	return &SecretManager{Endpoint: srv.URL, Tokens: &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}}
}

// Secret Manager's Preflight passes a 403 on the secret's metadata, which the least-privilege
// roles can't read; the write decides.
func TestSecretManagerPreflightForbiddenPasses(t *testing.T) {
	sm := smStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"error":{"message":"Permission 'secretmanager.secrets.get' denied"}}`))
	})
	if err := secrets.NewResolver(sm).Preflight(context.Background(), "gcpsm://my-project/tok"); err != nil {
		t.Errorf("a 403 on the metadata: %v", err)
	}
}

// A read's error message is scrubbed of key-shaped text and clipped, and a body that can't be
// read is reported.
func TestSecretManagerAccessErrorScrubbed(t *testing.T) {
	sm := smStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"error":{"message":"denied for sk-live0123456789abcdef ` + strings.Repeat("y", 600) + `"}}`))
	})
	_, err := secrets.NewResolver(sm).Resolve(context.Background(), []string{"gcpsm://my-project/tok"})
	if err == nil || strings.Contains(err.Error(), "sk-live0123456789abcdef") || strings.Contains(err.Error(), strings.Repeat("y", 400)) {
		t.Errorf("err %v", err)
	}
}

// Secret Manager's write adds a version with the value as its base64 payload, and the next read
// gets it.
func TestSecretManagerWrite(t *testing.T) {
	stored := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("authorization") != "Bearer ya29.test" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/projects/my-project/secrets/tok:addVersion":
			var body struct {
				Payload struct{ Data string } `json:"payload"`
			}
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &body)
			v, _ := base64.StdEncoding.DecodeString(body.Payload.Data)
			stored = string(v)
			w.Write([]byte(`{"name":"projects/1/secrets/tok/versions/2"}`))
		case r.URL.Path == "/v1/projects/my-project/secrets/tok/versions/latest:access":
			w.Write([]byte(`{"payload":{"data":"` + base64.StdEncoding.EncodeToString([]byte(stored)) + `"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.test\n"), 0o755)
	sm := &SecretManager{Endpoint: srv.URL, Tokens: &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}}
	if err := secrets.NewResolver(sm).Write(context.Background(), "gcpsm://my-project/tok", "new-value-0123456"); err != nil {
		t.Fatal(err)
	}
	if stored != "new-value-0123456" {
		t.Fatalf("stored %q", stored)
	}
	if v, err := secrets.NewResolver(sm).Get(context.Background(), "gcpsm://my-project/tok"); err != nil || v != "new-value-0123456" {
		t.Fatalf("read back %q, %v", v, err)
	}
	err := secrets.NewResolver(sm).Write(context.Background(), "gcpsm://my-project/absent", "new-value-0123456")
	if err == nil || strings.Contains(err.Error(), "new-value") {
		t.Fatalf("a failed write: %v", err)
	}
}

// A store's error never quotes the value it was given: Secret Manager's message is scrubbed of it.
func TestWriteErrorsNeverQuoteTheValue(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": "bad payload " + string(b)}})
	}))
	defer srv.Close()
	gcloud := filepath.Join(dir, "gcloud")
	os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.test\n"), 0o755)
	sm := &SecretManager{Endpoint: srv.URL, Tokens: &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}}
	err := sm.Write(context.Background(), "gcpsm://my-project/tok", "secret-value-0123456789")
	if err == nil || strings.Contains(err.Error(), "secret-value-0123456789") || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte("secret-value-0123456789"))) {
		t.Errorf("Secret Manager's error: %v", err)
	}
	if err := sm.Write(context.Background(), "gcpsm://my-project/tok/3", "secret-value-0123456789"); err == nil || !strings.Contains(err.Error(), "version") {
		t.Errorf("a pinned version written directly: %v", err)
	}
}

// Secret Manager's client never follows a redirect: a 307 to another origin would re-send a
// written secret there.
func TestSecretManagerRefusesRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.test\n"), 0o755)
	sm := &SecretManager{Endpoint: srv.URL, Tokens: &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}}
	if err := secrets.NewResolver(sm).Write(context.Background(), "gcpsm://my-project/tok", "new-value-0123456"); err == nil {
		t.Error("a redirected write succeeded")
	}
	if _, err := secrets.NewResolver(sm).Get(context.Background(), "gcpsm://my-project/tok"); err == nil {
		t.Error("a redirected read succeeded")
	}
	if elsewhere.Load() != 0 {
		t.Errorf("the redirect was followed %d times", elsewhere.Load())
	}
}

// Preflight checks a write would be taken, without writing: the secret exists.
func TestPreflight(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			posts.Add(1)
		}
		if r.URL.Path == "/v1/projects/my-project/secrets/tok" {
			w.Write([]byte(`{"name":"projects/1/secrets/tok"}`))
			return
		}
		w.WriteHeader(404)
		w.Write([]byte(`{"error":{"message":"Secret not found"}}`))
	}))
	defer srv.Close()
	gcloud := filepath.Join(dir, "gcloud")
	os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.test\n"), 0o755)
	sm := secrets.NewResolver(&SecretManager{Endpoint: srv.URL, Tokens: &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}})
	if err := sm.Preflight(ctx, "gcpsm://my-project/tok"); err != nil {
		t.Errorf("an existing secret: %v", err)
	}
	if err := sm.Preflight(ctx, "gcpsm://my-project/absent"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a missing secret: %v", err)
	}
	if posts.Load() != 0 {
		t.Error("Preflight wrote to Secret Manager")
	}
	if err := sm.Preflight(ctx, "gcpsm://my-project/tok/3"); err == nil {
		t.Error("a pinned version passed")
	}
}

// An answer that echoes the request's bearer token doesn't carry it into the error, key-shaped or
// not, on a read, a write and a preflight, and the rest of the message stays.
func TestSecretManagerErrorScrubsTheToken(t *testing.T) {
	sm := smStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"message":"token ya29.test lacks secretmanager.versions.access"}}`))
	})
	ctx := context.Background()
	_, rerr := secrets.NewResolver(sm).Resolve(ctx, []string{"gcpsm://my-project/tok"})
	werr := sm.Write(ctx, "gcpsm://my-project/tok", "new-value-0123")
	perr := sm.Preflight(ctx, "gcpsm://my-project/tok")
	for name, err := range map[string]error{"read": rerr, "write": werr, "preflight": perr} {
		if err == nil || strings.Contains(err.Error(), "ya29.test") || !strings.Contains(err.Error(), "lacks secretmanager.versions.access") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
