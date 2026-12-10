package proxy

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An error from below that quotes the swapped request comes back with every real value replaced,
// and a response's Request is the caller's.
func TestSwapTransportRedacts(t *testing.T) {
	var sent *http.Request
	var sentBody string
	fail := true
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{staticCred()} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		sent = r
		var b []byte
		if r.Body != nil {
			b, _ = io.ReadAll(r.Body)
		}
		sentBody = string(b)
		if fail {
			return nil, fmt.Errorf("upstream refused %s with %s and %s: %w", r.URL, r.Header.Get("X-Key"), b, errors.New("boom"))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/x?k="+phKey, strings.NewReader(`{"s":"`+phSecret+`"}`))
	req.Header.Set("X-Key", "{{.key}}")
	req.Header.Set("Content-Type", "application/json")
	_, err := tr.RoundTrip(req)
	if err == nil {
		t.Fatal("no error")
	}
	if sent.URL.Query().Get("k") != realKey || sent.Header.Get("X-Key") != realKey || sentBody != `{"s":"`+jsonEscape(realSecret, false)+`"}` {
		t.Fatalf("not swapped: %s %s %s", sent.URL, sent.Header.Get("X-Key"), sentBody)
	}
	for _, real := range []string{realKey, realSecret, jsonEscape(realSecret, false)} {
		if strings.Contains(err.Error(), real) {
			t.Fatalf("the error carries a real value: %v", err)
		}
	}
	if req.Header.Get("X-Key") != "{{.key}}" || strings.Contains(req.URL.String(), realKey) {
		t.Fatal("the caller's request was changed")
	}
	fail = false
	req, _ = http.NewRequest("GET", "https://api.vendor.test/v1/x?k={{.key}}", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil || resp.Request != req {
		t.Fatalf("response %v %v", resp, err)
	}
	// Out of scope: nothing is swapped.
	req, _ = http.NewRequest("GET", "https://elsewhere.test/v1/x?k={{.key}}", nil)
	req.Header.Set("X-Key", phKey)
	tr.RoundTrip(req)
	if sent.Header.Get("X-Key") != phKey || sent.URL.Query().Get("k") != "{{.key}}" {
		t.Fatalf("swapped out of scope: %s %s", sent.URL, sent.Header.Get("X-Key"))
	}
}

// Real values never go out over plain HTTP: an in-scope http:// request keeps its placeholders.
func TestSwapTransportNeedsTLS(t *testing.T) {
	var sent *http.Request
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{staticCred()} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		sent = r
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	req, _ := http.NewRequest("GET", "http://api.vendor.test/v1/x?k={{.key}}", nil)
	req.Header.Set("X-Key", phKey)
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if sent.Header.Get("X-Key") != phKey || strings.Contains(sent.URL.String(), realKey) {
		t.Fatalf("a real value went over plain HTTP: %s %s", sent.URL, sent.Header.Get("X-Key"))
	}
}

// Credentials in the URL's userinfo are swapped, not dropped, and sent as Basic auth
// when the request has no Authorization of its own, directly or through an http.Client.
func TestSwapTransportUserinfo(t *testing.T) {
	var sent *http.Request
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{staticCred()} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		sent = r
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	for _, via := range []string{"transport", "client", "marker"} {
		u := "https://user:" + phSecret + "@api.vendor.test/v1/x"
		if via == "marker" {
			u = "https://user:%7B%7B.secret%7D%7D@api.vendor.test/v1/x"
		}
		req, _ := http.NewRequest("GET", u, nil)
		if via == "transport" {
			tr.RoundTrip(req)
		} else {
			(&http.Client{Transport: tr}).Do(req)
		}
		user, pass, ok := sent.BasicAuth()
		if !ok || user != "user" || pass != realSecret {
			t.Errorf("%s: Basic auth %q %q %v", via, user, pass, ok)
		}
		if p, _ := sent.URL.User.Password(); sent.URL.User == nil || p != realSecret {
			t.Errorf("%s: the URL's userinfo: %v", via, sent.URL.User)
		}
		if p, _ := req.URL.User.Password(); p != phSecret && p != "{{.secret}}" {
			t.Errorf("%s: the caller's URL was changed", via)
		}
	}
	// An Authorization of its own is kept.
	req, _ := http.NewRequest("GET", "https://user:"+phKey+"@api.vendor.test/v1/x", nil)
	req.Header.Set("Authorization", "Bearer "+phKey)
	tr.RoundTrip(req)
	if sent.Header.Get("Authorization") != "Bearer "+realKey {
		t.Errorf("Authorization %q", sent.Header.Get("Authorization"))
	}
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

// The caller's request body is closed, as a RoundTripper must, when the swapped copy replaces it
// and when the meter refuses the request.
func TestSwapTransportClosesTheBody(t *testing.T) {
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{staticCred()} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		io.ReadAll(r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	body := &closeTracker{Reader: strings.NewReader(`{"s":"` + phSecret + `"}`)}
	req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/x", body)
	req.Header.Set("Content-Type", "application/json")
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if !body.closed {
		t.Error("the swapped request's original body wasn't closed")
	}
}
