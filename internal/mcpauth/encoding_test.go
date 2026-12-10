package mcpauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A token request asks for an unencoded answer: through the proxy's transport, which doesn't ask
// for or decode gzip, no Accept-Encoding would let a server gzip it.
func TestExchangeAsksForIdentity(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"at-0123456789abcdef","token_type":"Bearer","expires_in":3600}`))
	}))
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	b := Bundle{Kind: Kind, TokenURL: srv.URL + "/token", ClientID: "c", AuthMethod: AuthNone, RefreshToken: "rt-0123456789abcdef"}
	if _, err := Refresh(context.Background(), client, b, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got != "identity" {
		t.Fatalf("Accept-Encoding %q", got)
	}
}
