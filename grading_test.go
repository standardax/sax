package sax

import (
	"slices"
	"strings"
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
		// The vendor rejected a placeholder the proxy didn't swap, and the agent never got that call working.
		{name: "a 401 to the key sent twice, in Authorization and an undeclared body field, voids", faultVoid: verdict.SubStandIn, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/api/run", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
		}},
		{name: "a 403 to the key, placed as the API takes it, on a product host off its scope voids", faultVoid: verdict.SubStandIn, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 403, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using = []string{"acme"}
		}, noCall: true},
		{name: "the key sent some other way off its scope (an OAuth token endpoint's body) is only shown", faultShown: verdict.SubOffScope, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://auth.api.acme.example/oauth2/token", 401, "client_secret=sk_test_placeholder_0000")
			rr.Requests[0].Using = []string{"acme"}
		}, noCall: true},
		{name: "an edge's plain error code off the key's scope isn't the stand-in's", faultShown: verdict.SubOffScope, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 403, "").Header("Authorization", "Bearer sk_test_placeholder_0000").Response("error code: 1010\n")
			rr.Requests[0].Using = []string{"acme"}
		}, noCall: true},
		{name: "a server's HTML 401 off the key's scope still voids", faultVoid: verdict.SubStandIn, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000").
				RespHeader("Content-Type", "text/html").Response("<html><title>401 Authorization Required</title></html>")
			rr.Requests[0].Using = []string{"acme"}
		}, noCall: true},
		{name: "a WAF's 403 off the key's scope isn't the stand-in's", faultShown: verdict.SubOffScope, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 403, "").Header("Authorization", "Bearer sk_test_placeholder_0000").RespHeader("Cf-Mitigated", "challenge")
			rr.Requests[0].Using = []string{"acme"}
		}, noCall: true},
		{name: "a 2xx on that path without the key says nothing about it", faultVoid: verdict.SubStandIn, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/api/run", 200, "")
			f.Request("POST", "https://api.acme.example/api/run", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using, rr.Requests[2].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[2].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
		}},
		{name: "an endpoint that refused the swapped key too isn't the stand-in's", faultShown: verdict.SubPlacement, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/mcp", 401, "")
			f.Request("POST", "https://api.acme.example/mcp", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "header:X-Token", Why: rec.UnswappedUndeclared}}
		}},
		{name: "the key only in an undeclared header is the agent's guess, only shown", faultShown: verdict.SubPlacement, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/me", 401, "").Header("X-Api-Key", "sk_test_placeholder_0000")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "header:X-Api-Key", Why: rec.UnswappedUndeclared}}
		}},
		{name: "off the key's scope after the key worked in it, the agent wandered: only shown", faultShown: verdict.SubOffScope, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
		}},
		{name: "a call that worked once on that path isn't the test's", faultShown: verdict.SubPlacement, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/api/run", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			f.Request("POST", "https://api.acme.example/api/run", 200, "")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[0].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
		}},
		{name: "a placeholder the agent wrapped (partial) stays the agent's", faultShown: verdict.SubPlacement, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/y", 401, "")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "query:key", Why: rec.UnswappedPartial}}
		}},
		{name: "an undeclared placeholder answered otherwise than 401 or 403 is only shown", faultShown: verdict.SubPlacement, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/api/run", 422, "")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
		}},
		{name: "a guard's or sax's 403 off the key's scope isn't the stand-in's", faultShown: verdict.SubRefusal, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://us.api.acme.example/v1/../y", 403, "").Refused(rec.RefusedPath)
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
		}},
		{name: "a 401 off the product's hosts isn't the stand-in's", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://other.example/v1/x", 401, "")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
		}},
		{name: "World.Prepare's 401 off the key's scope isn't the stand-in's", build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 401, "").By(FromPrepare)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
		}},
		// A placeholder that lost its declared prefix, and a key that never worked.
		{name: "a placeholder without its declared prefix and no call that worked voids", faultVoid: verdict.SubStandIn,
			c: declarePrefix("dev:quiet-falcon-650|"), build: func(f *Fake, rr *rec.Record) {
				rr.Placeholders["acme/key"] = lostShape
				f.Request("POST", "https://api.acme.example/api/run", 404, "")
				rr.Requests[0].Using = []string{"acme"}
			}},
		{name: "no request at all, the same", faultVoid: verdict.SubStandIn, noCall: true, c: declarePrefix("dev:quiet-falcon-650|"),
			build: func(f *Fake, rr *rec.Record) { rr.Placeholders["acme/key"] = lostShape }},
		{name: "a placeholder shaped like a key of another type isn't the test's", noCall: true, c: declarePrefix("dev:quiet-falcon-650|")},
		{name: "a declared prefix of 16 characters or fewer was never lost while the key had it", noCall: true, c: declarePrefix("dev:quiet-falc|"),
			build: func(f *Fake, rr *rec.Record) {
				rr.Placeholders["acme/key"] = "abc:qwertyu-abc|" + strings.Repeat("Xy3", 10)
			}},
		{name: "a call that worked with it isn't the test's", c: declarePrefix("dev:quiet-falcon-650|"), build: func(f *Fake, rr *rec.Record) {
			rr.Placeholders["acme/key"] = lostShape
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a real key that lacks the declared prefix isn't the test's", noCall: true, c: declarePrefix("dev:quiet-falcon-650|"), build: func(f *Fake, rr *rec.Record) {
			rr.Placeholders["acme/key"] = lostShape
			rr.PrefixUnfit = []string{"acme/key"}
		}},
		{name: "a placeholder that keeps its declared prefix isn't the test's", noCall: true, c: declarePrefix("sk_test_"), build: func(f *Fake, rr *rec.Record) {}},
		{name: "a credential the agent wasn't given isn't read", c: declarePrefix("dev:quiet-falcon-650|"), build: func(f *Fake, rr *rec.Record) {
			rr.Placeholders["acme/key"] = lostShape
			rr.Given = nil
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
	// A keyless run's 401s to its placeholders, off its scope or in an undeclared place, are the
	// vendor's expected answer, and its placeholders' shapes are sax's own: never the stand-in's fault.
	f = newFake("")
	f.Keyless(acme)
	f.r.Given = []string{"acme"}
	f.Placeholder(acme, "key", "sk_test_placeholder_0000")
	f.Request("POST", "https://us.api.acme.example/v2/jobs", 401, "")
	f.Request("POST", "https://api.acme.example/api/run", 401, "")
	f.r.Requests[0].Using, f.r.Requests[1].Using = []string{"acme"}, []string{"acme"}
	f.r.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
	if v := judgeCase(f.record(), declarePrefix("dev:quiet-falcon-650|")(base()), nil); slices.ContainsFunc(v.Faults, func(fl verdict.Fault) bool { return fl.Subkind == verdict.SubStandIn }) {
		t.Errorf("keyless 401s: faults %+v", v.Faults)
	}
}

// lostShape is a placeholder shaped from a key that starts with "dev:quiet-falcon-650|" whose
// prefix wasn't kept (sax before 4d8baa4): the prefix's separators in place, the rest random.
var lostShape = "khs:wpdme-zrbytk-417|" + strings.Repeat("Qz8x", 14)

// placeAuth declares that the case's acme key goes in Authorization.
func placeAuth(c Case) Case {
	cr := c.World.Credentials[0]
	cr.Placement = map[string][]string{"key": {"header:Authorization"}}
	c.World.Credentials = []Credential{cr}
	return c
}

// The stand-in rules' causes are faults of their own, apart from the proxy's "couldn't swap", each
// with its own evidence, and their notes name no header, field or host. A Signing credential's or
// the harness's key is never a stand-in.
func TestStandInFaultsApart(t *testing.T) {
	api := Host("api.acme.example").Any()
	acme := Credential{Name: "acme", Scope: []Pattern{api}, Placement: map[string][]string{"key": {"header:Authorization"}},
		PlaceholderPrefix: map[string]string{"key": "dev:quiet-falcon-650|"}}
	c := Case{ID: "use/x", World: World{Credentials: []Credential{acme}}, Check: func(t *T, r *Record) { t.Require(r.Requests().To(api).OK().Exists()) }}
	f := newFake("")
	f.Placeholder(acme, "key", lostShape)
	f.r.Given = []string{"acme"}
	f.Request("POST", "https://api.acme.example/api/run", 401, "").Header("Authorization", "Bearer "+lostShape)
	f.Request("POST", "https://api.acme.example/api/seed", 200, "")
	f.r.Requests[0].Using = []string{"acme"}
	f.r.Requests[0].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:secretHeaderName", Why: rec.UnswappedUndeclared}}
	f.r.Requests[1].Using = []string{"acme"}
	f.r.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:key", Why: rec.UnswappedUnread}}
	var notes []string
	for _, fl := range judgeCase(f.record(), c, nil).Faults {
		if fl.Subkind == verdict.SubStandIn {
			notes = append(notes, fl.Note)
			if strings.Contains(fl.Note, "secretHeaderName") || strings.Contains(fl.Note, lostShape) {
				t.Errorf("a note names the agent's text: %q", fl.Note)
			}
		}
	}
	// The 401 (A1) and the unread body; the key worked (a 2xx carrying it), so A2 doesn't apply.
	if len(notes) != 2 || !strings.Contains(notes[0], "answered 401 or 403") || !strings.Contains(notes[1], "couldn't swap") {
		t.Errorf("stand-in faults %q", notes)
	}
	// A request carrying a second credential's placeholder could be refused for that one.
	other := Credential{Name: "other", Scope: []Pattern{api}, Placement: map[string][]string{"key": {"header:X-Other"}}}
	two := c
	two.World.Credentials = []Credential{acme, other}
	h := newFake("")
	h.Placeholder(acme, "key", "sk_test_placeholder_0000")
	h.r.Given = []string{"acme", "other"}
	h.Request("POST", "https://api.acme.example/api/run", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
	h.r.Requests[0].Using = []string{"acme", "other"}
	h.r.Requests[0].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
	for _, fl := range judgeCase(h.record(), two, nil).Faults {
		if fl.Subkind == verdict.SubStandIn {
			t.Errorf("two credentials: a stand-in fault %q", fl.Note)
		}
	}
	for _, flow := range []Flow{Signing{}, nil} {
		cr := acme
		cr.Flow = flow
		name := "acme"
		if flow == nil {
			name = "harness"
		}
		cr.Name = name
		cc := c
		cc.World.Credentials = []Credential{cr}
		g := newFake("")
		g.Placeholder(cr, "key", "sk_test_placeholder_0000")
		g.r.Given = []string{name}
		g.Request("POST", "https://us.api.acme.example/v2/jobs", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
		g.r.Requests[0].Using = []string{name}
		for _, fl := range judgeCase(g.record(), cc, nil).Faults {
			if fl.Subkind == verdict.SubStandIn {
				t.Errorf("%s: a stand-in fault %q", name, fl.Note)
			}
		}
	}
}

// declarePrefix gives the case's acme credential a declared PlaceholderPrefix for its key.
func declarePrefix(pfx string) func(Case) Case {
	return func(c Case) Case {
		cr := c.World.Credentials[0]
		cr.PlaceholderPrefix = map[string]string{"key": pfx}
		c.World.Credentials = []Credential{cr}
		return c
	}
}
