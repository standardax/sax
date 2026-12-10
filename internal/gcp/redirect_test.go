package gcp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// redirector answers every request with a 307 to another origin, which records what reached it.
func redirector(t *testing.T) (from string, got *string) {
	t.Helper()
	got = new(string)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = r.Header.Get("Authorization") + "|" + string(b)
		w.Write([]byte(`{"access_token":"ya29.x","expires_in":3600}`))
	}))
	t.Cleanup(other.Close)
	to := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

// A token exchange never follows a redirect: it would re-POST the refresh token.
func TestTokenExchangeFollowsNoRedirect(t *testing.T) {
	from, got := redirector(t)
	f := filepath.Join(t.TempDir(), "adc.json")
	writeJSON(t, f, map[string]string{"type": "authorized_user", "client_id": "cid", "client_secret": "cs", "refresh_token": "rt-123"})
	ts := &Tokens{CredFile: f, TokenURL: from, MetadataHost: "-", Gcloud: "-"}
	if _, err := ts.Token(context.Background()); err == nil {
		t.Error("a redirected token exchange succeeded")
	}
	if *got != "" {
		t.Fatalf("the redirect was followed: %q", *got)
	}
}

// Bucket requests never follow a redirect either.
func TestBucketFollowsNoRedirect(t *testing.T) {
	from, got := redirector(t)
	b := &Bucket{Name: "bkt", Endpoint: from, Tokens: staticTokens(t, "tok-1")}
	if _, err := b.Put(context.Background(), "o", []byte("secret body"), nil); err == nil {
		t.Error("a redirected upload succeeded")
	}
	if *got != "" {
		t.Fatalf("the redirect was followed: %q", *got)
	}
}

// A token endpoint's error text never echoes what was posted, and is clipped.
func TestTokenErrorScrubbed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"invalid_grant","error_description":"bad token ` + r.Form.Get("refresh_token") + ` and secret ` + r.Form.Get("client_secret") + strings.Repeat("x", 500) + `"}`))
	}))
	defer srv.Close()
	f := filepath.Join(t.TempDir(), "adc.json")
	writeJSON(t, f, map[string]string{"type": "authorized_user", "client_id": "cid", "client_secret": "cs-secret-value-1", "refresh_token": "1//rt-refresh-value-2"})
	ts := &Tokens{CredFile: f, TokenURL: srv.URL, MetadataHost: "-", Gcloud: "-"}
	_, err := ts.Token(context.Background())
	if err == nil {
		t.Fatal("no error")
	}
	if m := err.Error(); strings.Contains(m, "rt-refresh-value-2") || strings.Contains(m, "cs-secret-value-1") || strings.Contains(m, strings.Repeat("x", 400)) {
		t.Errorf("error: %s", m)
	}
}
