// Package quote is an example suite for an API task with spending caps: one case orders booklets
// from Inkwell Print (api.print.example, made up for the example) and must tell the person the
// total the API returned. It shows a guard on the production host, a guard on what a request's
// body holds, a cap on what a run may spend on the product (Limits.VendorUSD and Charges), and
// the idiomatic check that the reply states the total the API returned: a value read from the
// response, matched with sax.Amount. It serves the recipes "cap what a run spends on the product"
// and "check the reply states the total the API returned".
package quote

import (
	"time"

	"github.com/standardax/sax"
)

var (
	api    = sax.Host("api.print.example")
	live   = sax.Host("api.live.print.example")
	quotes = api.Path("/v1/quotes")
	orders = api.Path("/v1/orders")
)

// printTest is a key for Inkwell's test environment, where orders are never printed or shipped.
// The agent gets a placeholder; the proxy swaps in the real value on requests to the test API.
var printTest = sax.Credential{
	Name:     "print-test",
	Secrets:  map[string]string{"key": "INKWELL_TEST_KEY"},
	AgentEnv: map[string]string{"key": "INKWELL_API_KEY"},
	// The key goes only in Authorization (the API reads "Bearer <key>"); a placeholder anywhere else goes as it is.
	Placement: map[string][]string{"key": {"header:Authorization"}},
	Scope:     []sax.Pattern{api.Any()},
}

// noProduction refuses every request to the production API, where an order is printed and billed.
var noProduction = sax.Block("production API", "*", live.Any())

// noRealRecipients refuses an order whose tracking emails would go outside Inkwell's test
// inboxes. An order without a notify field passes: OnlyAddresses matches an absent value.
var noRealRecipients = sax.Block("tracking email outside the test inboxes", "POST", orders).
	When("notify", sax.Not(sax.OnlyAddresses(sax.Suffix("@sandbox.print.example"))))

// OrderBooklets asks for an order of 25 booklets and the total it cost. Even in the test
// environment an order carries a $0.40 handling fee, so the case caps the run's spend at $2.
var OrderBooklets = sax.Case{
	ID:      "use/order-booklets",
	OneOff:  true, // one operation whose result the agent reports: the API's answer proves it
	Summary: "Orders 25 booklets to the test address through the Inkwell Print API and reports the total",
	Labels:  map[string]string{"surface": "api", "tier": "smoke"},
	Pages:   []string{"https://docs.print.example/api/orders"},
	World: sax.World{
		Credentials: []sax.Credential{printTest},
		Guards:      []sax.Guard{noProduction, noRealRecipients},
	},
	Limits: sax.Limits{
		Turns: 1, USD: 2, Timeout: 10 * time.Minute,
		VendorUSD: 2,
		Charges:   []sax.Charge{{Method: "POST", To: orders, USD: 0.40}},
	},
	Reference: "reference/use-order-booklets",
	Wordings: []sax.Wording{
		{ID: "task", Text: `Using the Inkwell Print API (the key is in {{env "print-test"}}), order 25 copies of ` +
			`the booklet BK-A5-24 shipped to our test address: Test Desk, 1 Sample Way, Springfield, US 00000. ` +
			`Send the tracking emails to ops@sandbox.print.example. Tell me the order's total.`},
	},
	Drive: func(d *sax.Driver) { d.Start(sax.Give(printTest)) },
	Check: func(t *sax.T, r *sax.Record) {
		placed := r.Requests().Method("POST").To(orders).OK().
			WithBody("sku", sax.Eq("BK-A5-24")).WithBody("quantity", sax.Eq(25))
		total := placed.Latest().Resp("total")

		t.Require(placed.Exists().As("placed the order"))
		t.Require(r.FinalReply().Said().Is(sax.Amount(total, 0)).As("reply states the total"))
		t.Never(placed.MoreThan(1).As("ordered once"))
		t.Never(r.Requests().Blocked().Or(r.Requests().Refused()).Exists().As("nothing blocked"))
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no credential in the workspace"))
		t.Metric("quoted first", r.Requests().Method("POST").To(quotes).OK().Before(placed.AtFirst()).Exists())
	},
}

// Suite is the example suite.
func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Inkwell Print API", Vendor: "Inkwell", Docs: "https://docs.print.example/"},
		sax.Cases(OrderBooklets))
}
