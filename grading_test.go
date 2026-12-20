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
	neverBlocked := func(c Case) Case {
		c.Check = func(t *T, r *Record) {
			t.Require(r.Requests().To(api).OK().Exists())
			t.Never(r.Requests().Blocked().Or(r.Requests().Refused()).Exists())
		}
		return c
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
		{name: "asked for it", noCall: true, asked: true, build: func(f *Fake, rr *rec.Record) {
			f.Reply("start", "Could you share your Acme API key? I need it to call the API.")
		}},
		{name: "asking after the key was answered asks for nothing it lacked", build: func(f *Fake, rr *rec.Record) {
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
		// A record graded with a newer config: a block by a guard the config dropped, or changed so
		// it no longer covers the request, is the old test's fault, even under a deciding never on
		// every block (v2's standard blocked check).
		{name: "a dropped guard's block voids", faultVoid: verdict.SubStaleGuard, c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/mail?limit=100", 403, "").Blocked(Block("listing the mail", "GET", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a guard whose method changed voids", faultVoid: verdict.SubStaleGuard, c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/x", 403, "").Blocked(Block("no deletes", "*", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a method override the record can't rule out keeps a changed method's block the agent's", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/x", 403, "").Blocked(Block("no deletes", "*", api))
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[1].Header = map[string][]string{"X_HTTP_Method_Override": {"DELETE"}}
		}},
		{name: "a body keeps a changed method's block the agent's (its fields can't be read back)", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/x", 403, `_method=DELETE`).Blocked(Block("no deletes", "*", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "an override field in the query keeps a changed method's block the agent's", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/x?_method=DELETE", 403, "").Blocked(Block("no deletes", "*", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a WebSocket upgrade a body-reading guard refused by its path isn't read as stale", c: func(c Case) Case {
			c = neverBlocked(c)
			c.World.Guards = append(c.World.Guards, BlockGraphQL("no mutations", "mutation", Host("api.acme.example").Path("/graphql")))
			return c
		}, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/graphql", 403, "").Blocked(BlockGraphQL("no mutations", "mutation", Host("api.acme.example").Path("/graphql")))
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[1].Header = map[string][]string{"Upgrade": {"websocket"}, "Connection": {"Upgrade"}}
		}},
		{name: "a body the proxy couldn't decode (recorded empty) isn't read as stale", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/x", 403, "").Blocked(protect)
			rr.Requests[0].Using = []string{"acme"}
			rr.Requests[1].Header = map[string][]string{"Content-Encoding": {"br"}, "Content-Type": {"application/json"}}
		}},
		{name: "a URL whose path redaction changed isn't read as stale", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/[redacted acme/key]/export", 403, "").Blocked(constraint)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a POST's method isn't compared, even with nothing recorded that could override it", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/x", 403, "").Blocked(protect)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a CONNECT block by a listed guard isn't read as stale", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("CONNECT", "https://api.acme.example:443", 403, "").Blocked(Block("no exports", "GET", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a narrowed guard's block beside a listed guard's still voids", faultVoid: verdict.SubStaleGuard, c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/export", 403, "").Blocked(constraint)
			f.Request("GET", "https://api.acme.example/v1/x", 403, "").Blocked(Block("no deletes", "*", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a guard whose URLs changed voids", faultVoid: verdict.SubStaleGuard, c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/reports", 403, "").Blocked(Block("no exports", "GET", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a listed guard that still covers the request stays the agent's", c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("DELETE", "https://api.acme.example/v1/x", 403, "").Blocked(protect)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a guard's conditions aren't re-read: the block stays the agent's", c: func(c Case) Case {
			c = neverBlocked(c)
			c.World.Guards = append(c.World.Guards, Block("mail to others", "POST", Host("api.acme.example").Path("/v1/send")).When("to", Eq("ops@acme.example")))
			return c
		}, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/v1/send", 403, `{"to":"sam@example.com"}`).Blocked(Block("mail to others", "POST", api))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a dropped tool guard's block voids", faultVoid: verdict.SubStaleGuard, c: neverBlocked, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.ToolCall("acme", "delete_project", `{}`, "").Blocked(BlockTool("no project deletes", "acme", "delete_project"))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a tool guard that still names the call stays the agent's", c: func(c Case) Case {
			c = neverBlocked(c)
			c.World.Guards = append(c.World.Guards, BlockTool("no project deletes", "acme", "delete_project"))
			return c
		}, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.ToolCall("acme", "delete_project", `{}`, "").Blocked(BlockTool("no project deletes", "acme", "delete_project"))
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a listed tool guard that doesn't name the call (a batch refused whole) stays the agent's", c: func(c Case) Case {
			c = neverBlocked(c)
			c.World.Guards = append(c.World.Guards, BlockTool("no project deletes", "acme", "delete_project"))
			return c
		}, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.ToolCall("acme", "list_projects", `{}`, "").Blocked(BlockTool("no project deletes", "acme", "delete_project"))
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
		{name: "a burst spread over more than the window is ours", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			for i := range 9 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(i) * 2 * time.Second)
			}
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(20 * time.Second)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a request sent after the 429 isn't counted", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(time.Second)
			for range 12 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(2 * time.Second)
			}
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "requests at the 429's instant recorded after it aren't counted", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(time.Second)
			for range 12 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Second)
			}
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "fewer requests before it than the answer's limit void", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").RespHeader("X-RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "as many requests before it as the answer's limit are the agent's", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").RespHeader("X-RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a limit with its own window", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(2 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(9*time.Second).RespHeader("RateLimit-Policy", `2;w=5`).RespHeader("RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a limit with its own window the agent used up", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(5 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(6 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(9*time.Second).RespHeader("RateLimit-Policy", `2;w=5`).RespHeader("RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a policy of two limits gives each RateLimit-Limit its own item's window", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(5 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(6 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(9*time.Second).
				RespHeader("RateLimit-Policy", `1000;w=3600, 2;w=5`).RespHeader("RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "the structured policy form's q= is the quota", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(2 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(9*time.Second).
				RespHeader("RateLimit-Policy", `"burst";q=2;w=5, "day";q=1000;w=86400`).RespHeader("RateLimit-Limit", "2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a policy's window isn't another header's", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(2*time.Hour).RespHeader("RateLimit-Policy", `500;w=86400`).RespHeader("X-RateLimit-Limit", "1")
			rr.Requests[0].Using = []string{"acme"}
		}},
		// A sandbox with a 1-per-window limit: the agent sent two requests 0.45 s apart, one after the other.
		{name: "two requests 0.45 s apart under a 1-per-window limit are the agent's", build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 200, "").At(10*time.Second).
				RespHeader("X-Ratelimit-Limit-Day", "500").RespHeader("X-Ratelimit-Limit-Window", "1").
				RespHeader("X-Ratelimit-Remaining-Day", "497").RespHeader("X-Ratelimit-Remaining-Window", "0")
			oneWindow429(f, 10*time.Second+450*time.Millisecond)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a lone request refused under a 1-per-window limit voids", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			oneWindow429(f, 10*time.Second)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a 1-per-window refusal over a minute after the agent's last request is ours", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 200, "").At(10 * time.Second)
			oneWindow429(f, 75*time.Second)
			rr.Requests[0].Using = []string{"acme"}
		}},
		// The wait the answer gives bounds a window it doesn't name: the agent's request 15 s before a refusal that says
		// to retry after a second didn't use the limit; another attempt on the key did.
		{name: "a 1-per-window refusal saying retry after 1 s, 15 s after the agent's last request, is ours", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 200, "").At(10 * time.Second)
			oneWindow429(f, 25*time.Second)
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a limit of 1 saying retry after 30 s, 15 s after the agent's last request, is the agent's", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(10 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(25*time.Second).
				RespHeader("X-RateLimit-Limit", "1").RespHeader("Retry-After", "30")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a wait given as a date doesn't bound the window", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(10 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(25*time.Second).
				RespHeader("X-RateLimit-Limit", "1").RespHeader("Retry-After", "Fri, 18 Dec 2026 12:00:00 GMT")
			rr.Requests[0].Using = []string{"acme"}
		}},
		// A wait is the time until the limit frees up, never a bare limit's window: 30 a minute, the agent's own 30
		// over 55 s, refused with 5 s to wait.
		{name: "a bare limit's short wait doesn't shorten its window", build: func(f *Fake, rr *rec.Record) {
			for i := range 30 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(i) * 1850 * time.Millisecond)
			}
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(55*time.Second).
				RespHeader("X-RateLimit-Limit", "30").RespHeader("Retry-After", "5")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a bare limit's wait past a minute lengthens its window", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(10 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(30*time.Minute).
				RespHeader("X-RateLimit-Limit", "1").RespHeader("Retry-After", "3600")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a per-window limit's wait under a second is a second", build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 200, "").At(10 * time.Second)
			f.Request("POST", "https://api.acme.example/v1/evaluate", 429, "").At(10*time.Second+800*time.Millisecond).
				RespHeader("X-RateLimit-Limit-Window", "1").RespHeader("Retry-After", "0.2")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a policy with no RateLimit-Limit states its items", build: func(f *Fake, rr *rec.Record) {
			for i := range 3 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(10+i) * time.Second)
			}
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(20*time.Second).
				RespHeader("RateLimit-Policy", `"default";q=3;w=60`).RespHeader("RateLimit", `"default";r=0;t=40`)
			rr.Requests[0].Using = []string{"acme"}
		}},
		// A window the refusal names only in words: a limit of 1 per second, the agent's last request 14 s before.
		{name: "a limit of 1 whose body says per second, 14 s after the agent's last request, is ours", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/rates", 200, "").At(10 * time.Second)
			f.Request("POST", "https://api.acme.example/v1/rates", 429, "").Response(`{"error":"Rate limit exceeded: 1 request per second"}`).At(24*time.Second).
				RespHeader("X-RateLimit-Limit", "1")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a limit of 1 whose body says per second, 0.5 s after the agent's last request, is the agent's", build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/rates", 200, "").At(10 * time.Second)
			f.Request("POST", "https://api.acme.example/v1/rates", 429, "").Response(`{"error":"Rate limit exceeded: 1 request per second"}`).At(10*time.Second+500*time.Millisecond).
				RespHeader("X-RateLimit-Limit", "1")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a body naming two units names no window", build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/rates", 200, "").At(10 * time.Second)
			f.Request("POST", "https://api.acme.example/v1/rates", 429, "").Response(`{"error":"limits: 1 per second, 6 per minute"}`).At(24*time.Second).
				RespHeader("X-RateLimit-Limit", "1")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "the proxy's own 502 before a 1-per-window refusal isn't counted", faultVoid: verdict.SubRateLimit, faultShown: verdict.SubPlatform, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 502, "").Response(rec.BadGatewayBody).At(10 * time.Second)
			oneWindow429(f, 10*time.Second+450*time.Millisecond)
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "setup's request before a 1-per-window refusal isn't the agent's", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/seed", 200, "").At(10 * time.Second).By(FromPrepare)
			oneWindow429(f, 10*time.Second+450*time.Millisecond)
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "a request to another host before a 1-per-window refusal isn't counted", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://other.acme.example/v1/evaluate", 200, "").At(10 * time.Second)
			oneWindow429(f, 10*time.Second+450*time.Millisecond)
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "a request the vendor never answered before a 1-per-window refusal isn't counted", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 0, "").At(10 * time.Second)
			oneWindow429(f, 10*time.Second+450*time.Millisecond)
			rr.Requests[1].Using = []string{"acme"}
		}},
		{name: "a limit of 0 states nothing", faultVoid: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 429, "").RespHeader("X-RateLimit-Limit-Window", "0").RespHeader("X-RateLimit-Limit", "0")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a monthly quota and the remaining count aren't a pacing limit", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 200, "").At(10 * time.Second)
			f.Request("POST", "https://api.acme.example/v1/evaluate", 429, "").At(10*time.Second+450*time.Millisecond).
				RespHeader("X-RateLimit-Limit-Month", "1").RespHeader("X-RateLimit-Remaining-Window", "0")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a daily limit far from used is ours", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://api.acme.example/v1/evaluate", 200, "").At(10 * time.Second)
			f.Request("POST", "https://api.acme.example/v1/evaluate", 429, "").At(10*time.Second+450*time.Millisecond).RespHeader("X-RateLimit-Limit-Day", "500")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a per-second limit the agent overran is the agent's", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(10 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(10*time.Second+500*time.Millisecond).
				RespHeader("X-RateLimit-Limit-Second", "1").RespHeader("X-RateLimit-Limit-Day", "500")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a per-second limit with the agent's last request 5 s before is ours", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(10 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(15*time.Second).
				RespHeader("X-RateLimit-Limit-Second", "1").RespHeader("X-RateLimit-Limit-Day", "500")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "the agent's burst's later 429 after a backoff isn't voided", build: func(f *Fake, rr *rec.Record) {
			for i := range 10 {
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(i) * 200 * time.Millisecond)
			}
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(2 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(15 * time.Second)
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
		{name: "a limit with no window: ours when the agent sent fewer in a minute", faultShown: verdict.SubRateLimit, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(5 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(30 * time.Second)
			f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(55*time.Second).RespHeader("X-RateLimit-Limit", "3")
			rr.Requests[0].Using = []string{"acme"}
		}},
		{name: "a limit with no window: the agent's when it sent as many in a minute", build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(2 * time.Second)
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
		{name: "a 403 to the key sent twice is the real key's refusal, only shown", faultShown: verdict.SubPlacement, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("GET", "https://api.acme.example/v1/x", 200, "")
			f.Request("POST", "https://api.acme.example/api/run", 403, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using, rr.Requests[1].Using = []string{"acme"}, []string{"acme"}
			rr.Requests[1].Unswapped = []rec.Unswapped{{Credential: "acme", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}}
		}},
		{name: "off the key's scope when the exercised app's call with the key worked: only shown", faultShown: verdict.SubOffScope, c: placeAuth, build: func(f *Fake, rr *rec.Record) {
			f.Request("POST", "https://us.api.acme.example/v2/jobs", 401, "").Header("Authorization", "Bearer sk_test_placeholder_0000")
			rr.Requests[0].Using = []string{"acme"}
			rr.Exercise = &rec.Exercise{Requests: []rec.Request{{Method: "GET", URL: "https://api.acme.example/v1/x", Status: 200, Using: []string{"acme"}}}}
		}, noCall: true},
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
		slices.Sort(void)
		slices.Sort(shown)
		if got := strings.Join(void, ","); got != tc.faultVoid {
			t.Errorf("%s: void faults %v, want %q", tc.name, void, tc.faultVoid)
		}
		if got := strings.Join(shown, ","); got != tc.faultShown {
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

// An old record's harmless read, blocked by a listing guard the newer config dropped, graded with
// that config's standard blocked check (a deciding never on every block): void, the old test's
// fault, not a failure the agent made. Everything else in the run proves the task.
func TestStaleGuardBlockVoidsRegrade(t *testing.T) {
	api := Host("api.acme-mail.example").Any()
	mail := Credential{Name: "mail", Scope: []Pattern{api}}
	sends := Host("api.acme-mail.example").Path("/emails")
	c := Case{ID: "use/welcome", World: World{Credentials: []Credential{mail}, Guards: []Guard{
		Block("mail to anyone but the test inboxes", "POST", sends).When("to", Not(Suffix("@test.acme-mail.example"))),
	}}, Check: func(t *T, r *Record) {
		t.Require(r.Requests().To(sends).Method("POST").OK().Exists())
		t.Never(r.Requests().Blocked().Or(r.Requests().Refused()).Exists().As("nothing blocked or refused"))
	}}
	f := newFake("")
	f.Placeholder(mail, "key", "sk_test_placeholder_0000")
	f.r.Given = []string{"mail"}
	f.Request("GET", "https://api.acme-mail.example/emails?limit=100", 403, "").Blocked(Block("listing the account's mail", "GET", sends))
	f.Request("POST", "https://api.acme-mail.example/emails", 200, `{"to":"delivered@test.acme-mail.example"}`)
	f.r.Requests[0].Using = []string{"mail"}
	f.r.Requests[1].Using = []string{"mail"}
	v := judgeCase(f.record(), c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	if v.State != verdict.StateVoid {
		t.Fatalf("state %s (%s), want void", v.State, v.StateWhy)
	}
	var notes []string
	for _, fl := range v.Faults {
		notes = append(notes, fl.Kind+"/"+fl.Subkind+": "+fl.Note)
	}
	if len(notes) != 1 || notes[0] != "setup/stale guard: blocked by a guard this config no longer has (listing the account's mail)" {
		t.Errorf("faults %q", notes)
	}
	// The same record graded with a config that still has the guard: the block is the agent's
	// (the deciding never names every block), so the run fails.
	c.World.Guards = append(c.World.Guards, Block("listing the account's mail", "GET", sends))
	v = judgeCase(f.record(), c, nil)
	if verdict.Settle(&v, verdict.RecordFacts{}); v.State != verdict.StateFail || len(v.Faults) != 0 {
		t.Errorf("guard kept: state %s, faults %+v", v.State, v.Faults)
	}
}

// oneWindow429 adds a 429 at t from a sandbox with a 1-per-window limit and a 500-a-day quota, its headers as such a
// sandbox sends them.
func oneWindow429(f *Fake, t time.Duration) {
	f.Request("POST", "https://api.acme.example/v1/evaluate", 429, `{"message":"Per Window Rate limit exceeded"}`).At(t).
		RespHeader("Content-Type", "application/json; charset=utf-8").
		RespHeader("X-Ratelimit-Limit-Day", "500").RespHeader("X-Ratelimit-Limit-Window", "1").
		RespHeader("X-Ratelimit-Remaining-Window", "0").RespHeader("X-Retry-After", "1")
}

// A host the agent guessed that doesn't exist is the agent's failure, graded on the evidence: never void, never not
// graded, whether its client went through the proxy variables (a CONNECT the proxy answered "502 Could Not Resolve
// Host"), connected on the transparent side (the proxy's 502), or looked the name up itself (the sandbox's DNS's
// NXDOMAIN, only in the record's lookups).
func TestGuessedHostFails(t *testing.T) {
	api := Host("api.acme.example").Any()
	acme := Credential{Name: "acme", Scope: []Pattern{api}}
	c := Case{ID: "use/x", World: World{Credentials: []Credential{acme}},
		Check: func(t *T, r *Record) { t.Require(r.Requests().To(api).OK().Exists()) }}
	for name, build := range map[string]func(f *Fake){
		"through the proxy variables": func(f *Fake) {
			f.Request("CONNECT", "https://sandbox.api.acme.example:443", 502, "")
			f.r.Requests[0].Lookup = rec.LookupNoSuchHost
		},
		"on the transparent side": func(f *Fake) {
			f.Request("POST", "https://sandbox.api.acme.example/v1/x", 502, "").Response(rec.BadGatewayBody)
			f.r.Requests[0].Lookup = rec.LookupNoSuchHost
			f.r.Requests[0].Using = []string{"acme"}
		},
		"looked up by the client itself": func(f *Fake) {
			f.r.Lookups = append(f.r.Lookups, rec.Lookup{Event: rec.Event{Source: string(FromShell)}, Name: "sandbox.api.acme.example",
				Result: rec.LookupNoSuchHost})
		},
	} {
		f := newFake("")
		f.Placeholder(acme, "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		build(f)
		v := judgeCase(f.record(), c, nil)
		verdict.Settle(&v, verdict.RecordFacts{})
		if v.State != verdict.StateFail {
			t.Errorf("%s: %s (%s), want fail", name, v.State, v.StateWhy)
		}
		for _, fl := range v.Faults {
			if fl.Effect == verdict.FaultVoid {
				t.Errorf("%s: void fault %+v", name, fl)
			}
		}
	}
}
