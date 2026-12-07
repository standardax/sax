// Package integration is an example suite for an integration graded live: one case starts from a
// small Node project (repos/shop) and asks the agent to add code calling Postcard, a receipts API
// (api.postcard.example, made up for the example). After the session, Grade runs a script
// (grading/use-send-receipt/receipt.sh) that calls the function the agent wrote against the real
// API and reports named checks with sax-grade; Check reads them with r.Graded. It serves the
// recipe "check the agent's code works against the real product".
package integration

import (
	"time"

	"github.com/standardax/sax"
)

var (
	api      = sax.Host("api.postcard.example")
	receipts = api.Path("/v1/receipts")
)

// postcard is an API key for a Postcard test account. The agent's code, and Grade's script with
// WithCredentials, get a placeholder that the proxy swaps for the real value on the API.
var postcard = sax.Credential{
	Name:     "postcard-test",
	Secrets:  map[string]string{"key": "POSTCARD_TEST_KEY"},
	AgentEnv: map[string]string{"key": "POSTCARD_API_KEY"},
	// The key goes only in Authorization (the API reads "Bearer <key>"); a placeholder anywhere else goes as it is.
	Placement: map[string][]string{"key": {"header:Authorization"}},
	Scope:     []sax.Pattern{api.Any()},
}

// testInboxesOnly keeps receipts, the agent's and the grading script's, inside Postcard's
// test inboxes.
var testInboxesOnly = sax.Block("receipt outside the test inboxes", "POST", receipts).
	When("to", sax.Not(sax.OnlyAddresses(sax.Suffix("@sandbox.postcard.example"))))

// SendReceipt asks for a sendReceipt function in the shop's code. The grading script calls it
// with an order ID made from the run's ID, so runs never see each other's receipts.
var SendReceipt = sax.Case{
	ID:      "use/send-receipt",
	Summary: "Adds sendReceipt(orderId, email) to a Node shop, sending the receipt through the Postcard API",
	Labels:  map[string]string{"surface": "api", "tier": "smoke"},
	Pages:   []string{"https://docs.postcard.example/api/receipts"},
	World: sax.World{
		Repo:        "repos/shop",
		Credentials: []sax.Credential{postcard},
		Guards:      []sax.Guard{testInboxesOnly},
	},
	Limits:    sax.Limits{Turns: 1, USD: 3, Timeout: 15 * time.Minute},
	Reference: "reference/use-send-receipt",
	Grading:   "grading/use-send-receipt",
	Wordings: []sax.Wording{
		{ID: "task", Text: `Add an exported async function sendReceipt(orderId, email) in src/receipts.js that ` +
			`sends the order's receipt to the email address through the Postcard API. Read the key from ` +
			`{{env "postcard-test"}}. Don't add dependencies.`},
	},
	Drive: func(d *sax.Driver) { d.Start(sax.Give(postcard)) },
	Grade: func(g *sax.Grader) {
		g.Run("receipt", []string{"bash", "/grading/receipt.sh"}, sax.WithCredentials(postcard))
	},
	Check: func(t *sax.T, r *sax.Record) {
		graded := r.Graded("receipt")
		t.Require(graded.Check("sendReceipt ran").As("the function runs"))
		t.Require(graded.Check("receipt found").As("the receipt reached Postcard"))
		t.Require(graded.Passed().As("grading passed"))
		t.Require(r.Workspace().Read("src/receipts.js").Is(sax.Contains("POSTCARD_API_KEY")).As("reads the key from the environment"))
		t.Never(r.Workspace().Files("package.json").Changed().Exists().As("no dependency added"))
		t.Never(r.Requests().Blocked().Or(r.Requests().Refused()).Exists().As("nothing blocked"))
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no credential in the workspace"))
		t.Metric("tried it during the session", r.Requests().Method("POST").To(receipts).By(sax.FromShell).Exists())
	},
}

// Suite is the example suite.
func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Postcard", Docs: "https://docs.postcard.example/"}, sax.Cases(SendReceipt))
}
