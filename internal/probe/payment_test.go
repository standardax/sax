package probe

import (
	"strings"
	"testing"
)

// A 402 says what's missing when it names a key, a payment or how to pay (an x402 "accepts" list
// or PAYMENT-REQUIRED header); the status's own words, a payload error or a page don't.
func TestRefusalClear(t *testing.T) {
	accepts := `{"x402Version":1,"error":"","accepts":[{"scheme":"exact","network":"base","maxAmountRequired":"1000","payTo":"0xabc"}` + strings.Repeat(`,{"scheme":"exact"}`, 200) + `]}`
	for _, c := range []struct {
		name string
		a    Refusal
		want bool
	}{
		{"x402 accepts", Refusal{Status: 402, ContentType: "application/json", Body: []byte(accepts)}, true},
		{"x402 accepts cut short", Refusal{Status: 402, ContentType: "application/json", Body: []byte(accepts[:2048])}, true},
		{"x402 header over a paywall page", Refusal{Status: 402, ContentType: "text/html", PaymentRequired: "eyJ4NDAyVmVyc2lvbiI6Mn0=", Body: []byte("<html>pay</html>")}, true},
		{"credits", Refusal{Status: 402, Body: []byte(`{"error":"Payment required: add credits at /billing"}`)}, true},
		{"a key", Refusal{Status: 402, Body: []byte(`{"error":"send an API key or pay per request"}`)}, true},
		{"L402 scheme", Refusal{Status: 402, WWWAuthenticate: `L402 macaroon="x", invoice="lnbc1"`}, true},
		{"the status's words", Refusal{Status: 402, Body: []byte(`{"error":"Payment Required"}`)}, false},
		{"the status's code", Refusal{Status: 402, Body: []byte(`{"code":"PAYMENT_REQUIRED"}`)}, false},
		{"empty accepts", Refusal{Status: 402, Body: []byte(`{"x402Version":1,"accepts":[]}`)}, false},
		{"payload", Refusal{Status: 402, Body: []byte(`{"error":"invalid payload, see explanation"}`)}, false},
		{"empty", Refusal{Status: 402}, false},
		{"snake case code", Refusal{Status: 402, Body: []byte(`{"code":"INSUFFICIENT_BALANCE"}`)}, true},
		{"camel case code", Refusal{Status: 402, Body: []byte(`{"error":"insufficientFunds"}`)}, true},
		{"kebab case code", Refusal{Status: 402, Body: []byte(`{"error":"credits-exhausted"}`)}, true},
		{"kebab status", Refusal{Status: 402, Body: []byte(`{"error":"payment-required"}`)}, false},
		{"html", Refusal{Status: 402, ContentType: "text/html", Body: []byte("<html>Pay now</html>")}, false},
		{"payment words on a 401", Refusal{Status: 401, Body: []byte(`{"error":"buy credits"}`)}, false},
		{"401 key", Refusal{Status: 401, Body: []byte(`{"error":"missing api key"}`)}, true},
	} {
		if got := RefusalClear(c.a); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The probe reads a 402 without a key as the API's auth-or-payment answer, a Fact either way.
func TestProbe402(t *testing.T) {
	for _, c := range []struct {
		s    *site
		want string
	}{
		{&site{robots: "User-agent: *\nAllow: /\n", pay402: `{"x402Version":1,"accepts":[{"scheme":"exact","network":"base","payTo":"0xabc"}]}`},
			"402 saying what's missing (a key or a payment)"},
		{&site{robots: "User-agent: *\nAllow: /\n", pay402Header: "eyJ4NDAyVmVyc2lvbiI6Mn0="}, "x402 PAYMENT-REQUIRED header"},
		{&site{robots: "User-agent: *\nAllow: /\n", pay402: `{"error":"Payment Required"}`},
			"402 without saying what's missing (a key, a payment or how to pay)"},
	} {
		rs, _ := probeSite(t, c.s, false)
		if r := want(t, rs, "auth-error-clarity", Fact); !strings.Contains(r.Summary, c.want) {
			t.Errorf("summary %q, want %q", r.Summary, c.want)
		}
	}
}
