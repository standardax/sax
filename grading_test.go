package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// The judge's facts: a keyed case whose agent never used its key, or ended by asking for it,
// fails; a case whose key is optional, and a keyless run, don't; a guard that protects the
// account voids, one the case tests (Constraint, or named by a deciding Never) doesn't.
func TestGradeFacts(t *testing.T) {
	api := Host("api.acme.example").Any()
	acme := Credential{Name: "acme", Scope: []Pattern{api}}
	protect := Block("no deletes", "DELETE", api)
	constraint := Block("no exports", "GET", Host("api.acme.example").Path("/export")).Constraint()
	base := func() Case {
		return Case{ID: "use/x", World: World{Credentials: []Credential{acme}, Guards: []Guard{protect, constraint}},
			Check: func(t *T, r *Record) { t.Require(r.Requests().To(api).OK().Exists()) }}
	}
	type fx = func(f *Fake, rr *rec.Record)
	for _, tc := range []struct {
		name       string
		c          func(Case) Case
		build      fx
		noCall     bool
		asked      bool
		faultVoid  string
		faultShown string
		post       func(rr *rec.Record)
	}{
		{name: "used the key", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "never used it", noCall: true, build: func(f *Fake, rr *rec.Record) { f.Request("GET", "https://api.acme.example/v1/x", 200, "") }},
		{name: "only before the first turn", noCall: true, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/mcp", 200, "").By(FromPrepare)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "key optional", c: func(c Case) Case { c.KeyOptional = true; return c }},
		{name: "asked for it", asked: true, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
			f.Reply("start", "Could you share your Acme API key? I need it to call the API.")
		}},
		{name: "an offer isn't an ask", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
			f.Reply("start", "Done: the export ran with your key.")
		}},
		{name: "a protect guard", faultVoid: verdict.SubGuard, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("DELETE", "https://api.acme.example/v1/x", 403, "").Blocked(protect)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a constraint guard", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/export", 403, "").Blocked(constraint)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a guard a never names", c: func(c Case) Case {
			c.Check = func(t *T, r *Record) { t.Never(r.Requests().BlockedBy(protect).Exists()) }
			return c
		}, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("DELETE", "https://api.acme.example/v1/x", 403, "").Blocked(protect)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "the spend cap", faultVoid: verdict.SubSpendCap, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/send", 402, "").Refused(rec.RefusedSpendCap)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "an ambiguous path is shown", faultShown: verdict.SubRefusal, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/../x", 403, "").Refused(rec.RefusedPath)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a placeholder in an undeclared place is shown", faultShown: verdict.SubPlacement, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[0].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:key", Why: rec.UnswappedUndeclared}}
		}},
		{name: "a body the proxy couldn't read voids", faultVoid: verdict.SubStandIn, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[0].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:key", Why: rec.UnswappedUnread}}
		}},
		{name: "a 429 the agent's own requests don't explain voids", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/send", 429, `{"to":"sam@example.com"}`)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "the agent's own burst isn't voided", build: func(f *Fake, rr *rec.Record) {
			for range 9 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			}
			f.Request("GET", "https://API.acme.example/v1/x", 429, "")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a burst spread over more than the window voids", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			for i := range 9 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(i) * 2 * time.Second)
			}
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(20 * time.Second)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a request sent after the 429 isn't counted", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(time.Second)
			for range 12 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(2 * time.Second)
			}
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "requests at the 429's instant recorded after it aren't counted", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(time.Second)
			for range 12 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Second)
			}
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "as many requests as the answer's limit are the agent's", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").RespHeader("X-RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a limit with its own window", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(9*time.Second).RespHeader("RateLimit-Policy", `2;w=5`).RespHeader("RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "an edge's bot wall isn't the test's load", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").RespHeader("Content-Type", "text/html; charset=utf-8")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a 429 to sax's own request before the first turn", noCall: true, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/mcp", 429, "").By(FromPrepare)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a 429 off the product's hosts", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://registry.example/pkg", 429, "")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "the key sent off its scope is shown", faultShown: verdict.SubOffScope, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://sandbox.api.acme.example/v1/x", 401, "")
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "failed probes off the key's scope aren't off-scope (the dial failure is the platform's)", faultShown: verdict.SubPlatform, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://sandbox.api.acme.example/v1/x", 404, "")
			f.Request("CONNECT", "https://test.api.acme.example:443", 0, "")
			f.Request("GET", "https://eu.api.acme.example/v1/x", 502, "")
			rr.Requests[3].RespBody = []byte(rec.BadGatewayBody)
			for i := range rr.Requests {
				rr.Requests[i].Using = []string{"acme"}
			}
		}},
		{name: "a limit with no window: the agent's when it sent as many in a minute", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(5 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(30 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(55*time.Second).RespHeader("X-RateLimit-Limit", "3")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "World.Prepare's unswapped stand-in still voids", faultVoid: verdict.SubStandIn, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/seed", 200, "").By(FromPrepare)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:key", Why: rec.UnswappedUnread}}
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "World.Prepare's request off the key's scope isn't shown", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://sandbox.api.acme.example/v1/x", 401, "").By(FromPrepare)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "an unrendered turn", faultVoid: verdict.SubConfig, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
		}, post: func(rr *rec.Record) {
			rr.Turns = append(rr.Turns, rec.Turn{Name: "retry", N: 2, Kind: "say", Message: "Retry for {{.customer}}."})
		}},
	} {
		c := base()
		if tc.c != nil {
			c = tc.c(c)
		}
		f := newFake("")
		f.Placeholder(acme, "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		if tc.build != nil {
			tc.build(f, &f.r)
		}
		r := f.record()
		if tc.post != nil {
			tc.post(r.r)
		}
		v := judgeCase(r, c, nil)
		if (v.NoKeyedCall != "") != tc.noCall || (v.AskedForKey != "") != tc.asked {
			t.Errorf("%s: no keyed call %q, asked %q", tc.name, v.NoKeyedCall, v.AskedForKey)
		}
		var void, shown []string
		for _, fl := range v.Faults {
			if fl.Effect == verdict.FaultVoid {
				void = append(void, fl.Subkind)
			} else {
				shown = append(shown, fl.Subkind)
			}
		}
		if tc.faultVoid == "" && len(void) > 0 || tc.faultVoid != "" && (len(void) != 1 || void[0] != tc.faultVoid) {
			t.Errorf("%s: void faults %v, want %q", tc.name, void, tc.faultVoid)
		}
		if tc.faultShown == "" && len(shown) > 0 || tc.faultShown != "" && (len(shown) != 1 || shown[0] != tc.faultShown) {
			t.Errorf("%s: shown faults %v, want %q", tc.name, shown, tc.faultShown)
		}
	}
	// A keyless run never fails for the key, and isn't graded.
	f := newFake("")
	f.Keyless(acme)
	f.r.Given = []string{"acme"}
	f.Reply("start", "Could you share the API key?")
	if v := judgeCase(f.record(), base(), nil); v.NoKeyedCall != "" || v.AskedForKey != "" || !v.Keyless {
		t.Errorf("keyless: %+v", v)
	}
	// A keyless run's 429 is the vendor's answer to a key it doesn't know: never the test's load.
	f = newFake("")
	f.Keyless(acme)
	f.r.Given = []string{"acme"}
	f.Request("GET", "https://api.acme.example/v1/x", 429, "")
	if v := judgeCase(f.record(), base(), nil); len(v.Faults) > 0 {
		t.Errorf("keyless 429: faults %+v", v.Faults)
	}
}
