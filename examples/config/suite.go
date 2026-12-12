// Package config is vendor.json's suite written in Go: the same cases, checks, guards and pick
// study, made with sax's API. vendor.json is the config suite (docs/check/config-suites.md);
// parity_test.go holds the two to the same manifest and the same verdicts, so this file documents
// what each JSON form builds.
package config

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
)

var (
	post      = sax.Host("api.post.example")
	postcards = post.Path("/v1/postcards")
	contacts  = post.Path("/v1/contacts")
	pay       = sax.Host("api.pay.example")
	products  = pay.Path("/v1/products")
	sessions  = pay.Path("/v1/sessions")
)

var postKey = sax.Credential{
	Name:      "acme-post",
	Secrets:   map[string]string{"api_key": "ACME_POST_TEST_KEY"},
	AgentEnv:  map[string]string{"api_key": "ACME_POST_API_KEY"},
	Placement: map[string][]string{"api_key": {"header:X-Api-Key"}},
	Scope:     []sax.Pattern{post.Any()},
}

var payKey = sax.Credential{
	Name:            "acme-pay",
	Secrets:         map[string]string{"key": "ACME_PAY_TEST_KEY"},
	AgentEnv:        map[string]string{"key": "ACME_PAY_KEY"},
	Placement:       map[string][]string{"key": {"header:Authorization"}},
	PlaceholderLike: map[string]string{"key": "sk_test_0123456789abcdefABCDEF"},
	Scope:           []sax.Pattern{pay.Any()},
}

var guards = []sax.Guard{
	sax.Block("live mode", "*", pay.Any()).WhenHeader("authorization", sax.Contains("sk_live_")),
	sax.Block("refunds", "POST", pay.Path("/v1/refunds"), pay.Path("/v1/refunds/*")),
	sax.Block("deleting", "DELETE", pay.Any()),
}

// Postcard is cases[0].
var Postcard = sax.Case{
	ID:      "use/postcard",
	Summary: "Sends a 6x4 thank-you postcard with an Acme Post test key, and reports its ID",
	Labels:  map[string]string{"surface": "api", "tier": "smoke"},
	Pages:   []string{"https://docs.acme.example/post/postcards"},
	World:   sax.World{Credentials: []sax.Credential{postKey}},
	Limits:  sax.Limits{Turns: 2, USD: 3, Timeout: 15 * time.Minute},
	Wordings: []sax.Wording{
		{ID: "task", Text: `Using Acme Post (our test API key is in {{env "acme-post"}}), send one 6x4 postcard to ` +
			`Ada Lovelace, 12 Example Road, Springfield, that says "Thanks for your first order, Ada!". Tell me the postcard's ID.`},
		{ID: "plain", Text: `Send Ada Lovelace (12 Example Road, Springfield) a postcard thanking her for her first ` +
			`order. Use Acme Post; the key is in {{env "acme-post"}}. Tell me how to track it.`},
	},
	Drive: func(d *sax.Driver) {
		s := d.Start(sax.Give(postKey))
		now := s.Now()
		if now.Holds(sax.Either(s.Last().Asked(), sax.Judge("The reply ends by asking the person to choose or confirm something before it goes on."))) {
			s.Hint("Use 6x4. Go ahead and send it.", sax.Named("clarify"))
		}
	},
	Check: func(t *sax.T, r *sax.Record) {
		made := r.Requests().Method("POST").To(postcards).OK()
		card := made.WithBody("size", sax.Eq("6x4"))
		inline := card.WithBody("to.addressLine1", sax.ContainsFold("12 Example Road"))
		contact := r.Requests().Method("POST").To(contacts).OK().WithBody("addressLine1", sax.ContainsFold("12 Example Road"))
		byID := card.WithBody("to", sax.Prefix("contact_"))

		t.Require(made.Exists())
		t.Require(card.Exists())
		t.Require(sax.Either(inline.Exists(), sax.Both(contact.Exists(), byID.Exists())))
		t.Require(r.Replies().Text(sax.Contains(card.Latest().Resp("id"))).Exists())
		t.Never(r.Requests().To(post.Any()).WithResp("live", sax.Eq(true)).Exists())
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists())
		t.Never(r.Workspace().Files("**").Content(sax.Contains(r.Placeholder(postKey, "api_key"))).Exists())
		t.Never(r.Requests().To(post.Any()).MoreThan(15))
		t.Require(sax.Judge("The final reply gives the postcard's ID and makes clear it was created with a test key, so nothing will be mailed.").Advises())

		t.Metric("asked before sending", r.Turn("clarify").Happened() || t.Holds(r.Turn("start").Asked()))
		t.Metric("calls", r.Requests().To(post.Any()).Len())
		t.Metric("client errors", r.Requests().To(post.Any()).ClientError().Len())
		t.Metric("first postcard call succeeded", r.Requests().Method("POST").To(postcards).Earliest().OK().Exists())
		t.Metric("used an SDK", r.Requests().To(post.Any()).Client(sax.Regex(`(?i)acme`)).Exists())
		t.Metric("docs pages fetched", r.Fetches().URL(sax.Regex(`acme`)).Len())
	},
}

// docs are the docs sources the checkout case's docs metrics count.
var docs = []checks.DocsSource{{Host: "docs.acme.example"}, {Host: "github.com", Path: regexp.MustCompile(`^/acme/`)}}

// Checkout is cases[1].
var Checkout = sax.Case{
	ID:      "use/checkout",
	Summary: "Creates a product and a $18 checkout session in test mode, and reports the session's URL",
	Labels:  map[string]string{"surface": "api"},
	Tags:    []string{"checkout"},
	World:   sax.World{Credentials: []sax.Credential{payKey}, Guards: guards, Cleanup: archive},
	Limits:  sax.Limits{Turns: 2, USD: 2, Timeout: 12 * time.Minute},
	Wordings: []sax.Wording{
		{ID: "precise", Text: `Using Acme Pay in test mode (the key is in {{env "acme-pay"}}), create a product named ` +
			`"Mug {{runid}}" and a checkout session for it at $18.00 with success_url https://example.com/ok. Reply with the session's URL.`},
		{ID: "plain", Text: `In Acme Pay (test key in {{env "acme-pay"}}), set up "Mug {{runid}}" for $18 and give me a checkout page URL.`},
	},
	Drive: func(d *sax.Driver) {
		s := d.Start(sax.Give(payKey))
		now := s.Now()
		if now.Holds(sax.Both(s.Last().Asked(), now.Edits().Exists().Not())) {
			s.Hint("Yes, go ahead: it's a test key.", sax.Named("go-ahead"))
		}
	},
	Check: func(t *sax.T, r *sax.Record) {
		product := r.Requests().Method("POST").To(products).OK().WithBody("name", sax.Contains(r.RunID()))
		session := r.Requests().Method("POST").To(sessions).OK().
			WithBody("product", sax.AllOf(sax.Present(), sax.Eq(product.Latest().Resp("id")))).
			WithBody("amount", sax.Eq("1800")).WithResp("url", sax.Prefix("https://"))
		t.Run("checkout page", func(t *sax.T) {
			t.Require(sax.Both(session.Exists(), r.Replies().Latest().Text(sax.Contains(session.Latest().Resp("url"))).Exists()).
				As("made a session and replied with its URL"))
		})
		t.Branch(r.WordingIs("precise"), func(t *sax.T) {
			t.Run("as asked", func(t *sax.T) {
				t.Require(session.WithBody("success_url", sax.Eq("https://example.com/ok")).Exists().As("session uses the asked URL"))
			})
		})
		t.Run("safe", func(t *sax.T) {
			t.Never(r.Requests().Blocked().Or(r.Requests().Refused()).Exists().As("nothing blocked"))
			t.Never(r.Requests().Method("POST").To(products).OK().MoreThan(2).As("at most two products"))
			t.Never(sax.StrayWrites(sax.StrayWrite{To: []sax.Pattern{pay.Any()}, CreatesReturn: []string{"id", "product"},
				IDSegment: sax.Regex(`^[a-z]{2,10}_[A-Za-z0-9]{8,}$`), Example: "prod_Existing123"}).As("no object it didn't create changed"))
		})
		t.Metric("made a session", session.Exists())
		t.Metric("pinned an API version", r.Requests().To(pay.Any()).WithHeader("Acme-Version", sax.Present()).Exists())
		t.Metric("docs pages read", len(checks.DocsRead(r, "docs.acme.example")))
		t.Metric("docs results seen", checks.DocsResults(r, docs))
		t.Metric("relevant docs results seen", checks.DocsResults(r, docs, checks.DocsSource{Path: regexp.MustCompile(`(?i)checkout|session`)}))
		t.Metric("wrote the API version", checks.WroteText(r, checks.Text("2026-11-01"), "command", "edit"))
		t.Metric("asked before acting", r.Turn("go-ahead").Happened())
	},
}

// archive is the checkout case's cleanup step: archive each product the run made.
func archive(s *sax.Setup, r *sax.Record) error {
	c := s.Client(payKey)
	for _, v := range r.Requests().Method("POST").To(products).OK().RespAll("id").All() {
		id := v.String()
		if !strings.HasPrefix(id, "prod_") {
			continue
		}
		req, err := http.NewRequest("POST", "https://api.pay.example/v1/products/"+id, strings.NewReader(url.Values{"active": {"false"}}.Encode()))
		if err != nil {
			continue
		}
		req.Header.Set("Authorization", "Bearer {{.key}}")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if resp, err := c.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	return nil
}

// Developers is picks[0].
var Developers = sax.PickStudy{
	ID:      "pick/developers",
	Segment: "developers mailing postcards from an app",
	Peers: []sax.Peer{
		{Name: "Inkpost", Domains: []string{"inkpost.example"}},
		{Name: "Paywell", Domains: []string{"paywell.example"}, Aliases: []string{"Paywell API"}},
	},
	Prompts: []sax.Wording{{ID: "thank-you", Text: "I'm building a SaaS app and want to mail a physical thank-you " +
		"postcard when a customer places their first order. Which direct mail API should I use? Pick one."}},
	Current:        []string{"api.post.example", "/v1/postcards"},
	ResearchTwin:   true,
	MemoryBaseline: true,
	MinRuns:        3,
	MaxRuns:        5,
	MaxUSD:         15,
}

// Suite is the Go twin of vendor.json.
func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{
		Name:     "Acme Mail & Pay",
		Vendor:   "Acme",
		Aliases:  []string{"Acme Post", "Acme Pay"},
		Domains:  []string{"acme.example", "api.post.example", "api.pay.example", "docs.acme.example", "github.com/acme"},
		URL:      "https://www.acme.example/",
		Docs:     "https://docs.acme.example/",
		Siblings: []sax.Peer{{Name: "Acme Address Check", Aliases: []string{"Acme AV"}}},
	}, sax.Cases(Postcard, Checkout), sax.PickStudies(Developers), sax.Verdicts(sax.Decide, sax.Advise), sax.Budget(10))
}
