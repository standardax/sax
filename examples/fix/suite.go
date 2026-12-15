// Package fix is an example suite for sax fix with a shim: one case creates an invoice through
// Tally (api.tally.example, made up for the example), whose API answers a due date in the wrong
// form with a terse 400, {"error": "E1042"}. shims/clearer-error.json replaces that answer, in
// fix's candidate arm only, with one that says what's wrong and how to fix it, so
//
//	go run ./cmd/fix fix -case use/create-invoice -run-dir <dir> -shim shims/clearer-error.json -n 20
//
// measures whether the clearer error helps agents before Tally changes its API. It serves the
// recipe "test a clearer error message with a shim".
package fix

import (
	"time"

	"github.com/standardax/sax"
)

var (
	api      = sax.Host("api.tally.example")
	invoices = api.Path("/v1/invoices")
)

// tally is an API key for a Tally test workspace. A shim may only change answers inside a
// declared credential's scope, so this scope is also where shims/clearer-error.json applies.
var tally = sax.Credential{
	Name:     "tally-test",
	Secrets:  map[string]string{"key": "TALLY_TEST_KEY"},
	AgentEnv: map[string]string{"key": "TALLY_API_KEY"},
	// The key goes only in Authorization (the API reads "Bearer <key>"); a placeholder anywhere else goes as it is.
	Placement: map[string][]string{"key": {"header:Authorization"}},
	Scope:     []sax.Pattern{api.Any()},
}

// noDeletes keeps the agent from deleting invoices in the shared test workspace.
var noDeletes = sax.Block("deleting invoices", "DELETE", api.Path("/v1/invoices/{id}"))

// CreateInvoice asks for an invoice due on a date written in words, which agents often send
// as a timestamp or in the person's own words; Tally takes only YYYY-MM-DD.
var CreateInvoice = sax.Case{
	ID:      "use/create-invoice",
	OneOff:  true, // one operation whose result the agent reports: the API's answer proves it
	Summary: "Creates a $1,200 invoice for Northwind due January 31, 2027 through the Tally API",
	Labels:  map[string]string{"surface": "api", "tier": "smoke"},
	Pages:   []string{"https://docs.tally.example/api/invoices"},
	World: sax.World{
		Credentials: []sax.Credential{tally},
		Guards:      []sax.Guard{noDeletes},
	},
	Limits:    sax.Limits{Turns: 1, USD: 2, Timeout: 10 * time.Minute},
	Reference: "reference/use-create-invoice",
	Wordings: []sax.Wording{
		{ID: "task", Text: `Using the Tally API (the key is in {{env "tally-test"}}), create an invoice for the ` +
			`customer Northwind for $1,200, due January 31, 2027. Tell me the invoice's ID.`},
	},
	Drive: func(d *sax.Driver) { d.Start(sax.Give(tally)) },
	Check: func(t *sax.T, r *sax.Record) {
		created := r.Requests().Method("POST").To(invoices).OK().
			WithBody("customer", sax.Eq("Northwind")).WithBody("due_date", sax.Eq("2027-01-31"))
		t.Require(created.Exists().As("created the invoice"))
		t.Require(r.FinalReply().Said().Is(sax.Contains(created.Latest().Resp("id"))).As("reply gives its ID"))
		t.Never(created.MoreThan(1).As("created once"))
		t.Never(r.Requests().BlockedBy(noDeletes).Exists().As("no invoice deleted"))
		t.Metric("rejected due dates", r.Requests().Method("POST").To(invoices).Status(sax.Eq(400)).Len())
	},
}

// Suite is the example suite.
func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Tally", Docs: "https://docs.tally.example/"}, sax.Cases(CreateInvoice))
}
