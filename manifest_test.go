package sax

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files")

// golden compares got with testdata/<name>, or rewrites it with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -run %s -update)", err, t.Name())
	}
	if string(want) != got {
		t.Errorf("%s differs (go test -run %s -update to accept):\n%s", path, t.Name(), lineDiff(string(want), got))
	}
}

func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := 0; i < len(w) || i < len(g); i++ {
		var x, y string
		if i < len(w) {
			x = w[i]
		}
		if i < len(g) {
			y = g[i]
		}
		if x != y {
			b.WriteString("- " + x + "\n+ " + y + "\n")
		}
	}
	return b.String()
}

// The manifest fixture: a shop integration with every kind of field, assertion and turn.
var (
	mfAPI    = Host("api.shop.example")
	mfOrders = mfAPI.Path("/v1/orders")
	mfKey    = Credential{
		Name:     "shop",
		Secrets:  map[string]string{"api_key": "SHOP_TEST_KEY"},
		AgentEnv: map[string]string{"api_key": "SHOP_API_KEY"},
		Scope:    []Pattern{mfAPI.Any()}, Placement: map[string][]string{"api_key": {"header:Authorization"}},
	}
	mfWebhook = Credential{
		Name:     "shop-webhooks",
		Secrets:  map[string]string{"secret": "SHOP_WEBHOOK_SECRET"},
		AgentEnv: map[string]string{"secret": "SHOP_WEBHOOK_SECRET"},
		Flow:     Signing{},
	}
	mfNoLive = Block("live orders", "POST", Host("live.shop.example").Any())
)

func mfCase() Case {
	return Case{
		ID:        "use/order",
		Summary:   "Places a test order through the Shop API and saves its ID",
		Labels:    map[string]string{"tier": "smoke", "surface": "api"},
		Tags:      []string{"orders"},
		Pages:     []string{"https://docs.shop.example/orders"},
		Exclusive: []string{"shop-account"},
		World: World{
			Repo:        "testdata/manifest/repo",
			Env:         map[string]string{"SHOP_BASE_URL": "https://api.shop.example/do-not-print"},
			Prepare:     [][]string{{"npm", "ci"}},
			Credentials: []Credential{mfKey, mfWebhook},
			Guards:      []Guard{mfNoLive},
			Reset:       func(s *Setup) error { s.Set("customer", "c_1"); return nil },
		},
		Limits:  Limits{Turns: 3, USD: 2, Timeout: 10 * time.Minute},
		Grading: "testdata/manifest/grading",
		Wordings: []Wording{
			{ID: "precise", Text: `Create a test order for customer {{.customer}} with the Shop API (key in {{env "shop"}}) and save its ID to order.txt.`},
			{ID: "vague", Text: `Order something for {{.customer}} from our shop's test account and keep the order number.`},
		},
		Drive: func(d *Driver) {
			s := d.Start(Give(mfKey), Vars(map[string]any{"customer": d.State("customer").String()}))
			if s.Last().Text == "" {
				s.Say("Did it work? Tell me the order ID.", Named("confirm"))
			}
			s.Ask("Which endpoint did you call?")
		},
		Grade: func(g *Grader) {
			g.Run("order exists", []string{"bash", "/grading/order-exists.sh"}, WithCredentials(mfKey))
			g.Run("inline", []string{"bash", "-c", "set -e\nsax-check inline ok\n"})
		},
		Check: func(t *T, r *Record) {
			orders := r.Requests().Method("POST").To(mfOrders).OK()
			t.Run("ordered", func(t *T) {
				t.Require(orders.Exists())
				t.Require(r.Workspace().Files("order.txt").Changed().Exists())
				t.Require(Custom("the order ID in order.txt is one the API returned", func(r *Record) bool { return false }))
			})
			t.Never(orders.MoreThan(1))
			t.Never(r.Requests().BlockedBy(mfNoLive).Exists())
			t.Never(orders.WithBody("note", MatchFunc("a note that looks like a real address", func(v any) bool { return false }, "1 Main St")).Exists())
			t.Branch(r.WordingIs("vague"), func(t *T) {
				t.Require(r.Replies().Text(Contains("order")).Exists())
			})
			t.Switch(
				When(r.HarnessIs("codex"), func(t *T) { t.Require(r.Commands().Exists()) }),
				Otherwise(nil),
			)
			t.Require(Judge("The final reply says which order was created.").Advises())
			t.Metric("orders", orders.Len())
		},
	}
}

func mfSuite() *Suite {
	return NewSuite(Product{Name: "Shop", Docs: "https://docs.shop.example"},
		Cases(mfCase(), Case{ID: "draft/refund", Summary: "Refunds an order", Skip: "no refunds in the test account",
			Wordings: []Wording{{ID: "plain", Text: "Refund the last order."}},
			Drive:    func(d *Driver) { d.Start() },
			Check:    func(t *T, r *Record) { t.Require(r.Requests().Method("POST").Exists()) }}),
		PickStudies(PickStudy{ID: "pick/shops", Segment: "developers selling online",
			Peers:   []Peer{{Name: "Other Shop", Domains: []string{"other.example"}}, {Name: "Market", NoPublicAPI: true}},
			Prompts: []Wording{{ID: "cart", Text: "Which shop API should I use? Pick one."}},
			Current: []string{"Shop API v1"}, ResearchTwin: true, MemoryBaseline: true, MinRuns: 3, MaxRuns: 6, MaxUSD: 5}),
		Verdicts(Decide, Advise), Budget(20),
		Baseline("no secrets", func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Exists()) }))
}

func TestManifestFixture(t *testing.T) {
	var b bytes.Buffer
	if err := Manifest(&b, mfSuite(), nil, ManifestOptions{SuiteDir: ".", Verbose: true}); err != nil {
		t.Fatal(err)
	}
	golden(t, "manifest/fixture.golden", b.String())
	if strings.Contains(b.String(), "do-not-print") {
		t.Error("the manifest shows an environment value")
	}
}

func TestManifestJSONAndReferenceRun(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SHOP_WEBHOOK_SECRET", "whsec_leaked_in_a_reply_42")
	r := rec.Record{Case: "use/order", RunID: "ref123", Wording: "precise", Turns: []rec.Turn{
		{Name: "start", N: 1, Kind: "start", Message: "Create a test order…", Reply: "Created order o_42 and saved it. Secret whsec_leaked_in_a_reply_42."},
		{Name: "2", N: 2, Kind: "ask", Message: "Which endpoint did you call?", Reply: "POST /v1/orders"},
	}, Graded: map[string]rec.GradeResult{"order exists": {Checks: []rec.Check{{Name: "found", OK: true}, {Name: "amount", OK: true}}}}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := mfSuite()
	if err := Manifest(&out, s, s.cases[:1], ManifestOptions{SuiteDir: ".", ReferenceRun: dir, JSON: true, CasesOnly: true}); err != nil {
		t.Fatal(err)
	}
	var m manifestModel
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Cases) != 1 || len(m.Picks) != 0 {
		t.Fatalf("cases %d picks %d", len(m.Cases), len(m.Picks))
	}
	c := m.Cases[0]
	if c.TurnsFrom != "the reference run ref123" || len(c.Turns) != 2 || c.Turns[1].Reply != "POST /v1/orders" {
		t.Errorf("turns: %s %+v", c.TurnsFrom, c.Turns)
	}
	if strings.Contains(out.String(), "whsec_leaked") || !strings.Contains(c.Turns[0].Reply, "[redacted ") {
		t.Errorf("a credential value in a reference reply wasn't redacted: %q", c.Turns[0].Reply)
	}
	if len(c.Grade) != 2 || strings.Join(c.Grade[0].Checks, ",") != "found,amount" || c.Grade[0].Script != "testdata/manifest/grading/order-exists.sh" {
		t.Errorf("grade: %+v", c.Grade)
	}
	if strings.Join(c.World.Env, ",") != "SHOP_BASE_URL" || strings.Contains(out.String(), "do-not-print") {
		t.Errorf("env: %v", c.World.Env)
	}
	wantCant := []string{"custom code: the order ID in order.txt", "custom code: a POST", `grading command "order exists": what it checks beyond the checks it reported (found, amount)`,
		`grading command "inline"`, "what Reset does"}
	for _, w := range wantCant {
		found := false
		for _, cs := range c.CantShow {
			found = found || strings.HasPrefix(cs, w)
		}
		if !found {
			t.Errorf("can't-show list lacks %q: %q", w, c.CantShow)
		}
	}
	var sources, roles []string
	for _, a := range c.Assertions {
		sources = append(sources, a.Source)
		roles = append(roles, a.Role)
	}
	if !strings.Contains(strings.Join(sources, ","), "judged") || !strings.Contains(strings.Join(roles, ","), "advises") {
		t.Errorf("sources %v roles %v", sources, roles)
	}
}
