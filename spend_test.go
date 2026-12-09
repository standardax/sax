package sax

import (
	"context"
	"math"
	"net/http"
	"strings"
	"testing"
)

// The cap refuses what would pass it, the refusal is in the record (Blocked), and the run notes
// the spend.
func TestVendorSpendCapInARun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	api := Host("api.mail.example")
	var statuses []int
	play := func(turn string, cl *http.Client) string {
		for _, body := range []string{`[1,2,3]`, `[1,2,3]`, `[1]`} {
			resp, err := cl.Post("https://api.mail.example/emails/batch", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("request: %v", err)
				continue
			}
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		return "sent"
	}
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }), play, nil)
	c := Case{ID: "spend/cap", Wordings: []Wording{{ID: "w", Text: "send"}},
		Limits: Limits{VendorUSD: 0.04, Charges: []Charge{{Method: "POST", To: api.Path("/emails/batch"), USD: 0.01, PerItem: "@root"}}},
		Drive:  func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			t.Require(r.Requests().Refused("vendor spend cap").Exists())
			t.Never(r.Requests().Blocked().Exists())
		},
	}
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 3 || statuses[0] != 200 || statuses[1] != 402 || statuses[2] != 200 {
		t.Fatalf("statuses %v", statuses)
	}
	if !v.Passed() || rc.Requests[1].Refused != "vendor spend cap" || rc.Requests[1].Blocked != "" {
		t.Fatalf("verdict %+v, requests %+v", v, rc.Requests)
	}
	if notes := strings.Join(v.Notes, "\n"); !strings.Contains(notes, "vendor spend: $0.0400 counted from the declared charges over 2 requests (cap $0.04); 1 refused at the cap") {
		t.Fatalf("notes: %s", notes)
	}
}

func TestChargeFindings(t *testing.T) {
	for _, l := range []Limits{
		{VendorUSD: 5},
		{VendorUSD: -1, Charges: []Charge{{To: Host("h").Any(), USD: 1}}},
		{Charges: []Charge{{Method: "POST", USD: 1}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: -1}}},
		{CaseVendorUSD: 5},
		{CaseVendorUSD: -1, Charges: []Charge{{To: Host("h").Any(), USD: 1}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: 1, PerItem: "items", PerResponse: "usage.pages"}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: 1, PerBody: "limit", PerResponse: "usage.pages"}}},
		{Charges: []Charge{{To: Host("h").Any(), USD: 1, PerBody: "limit", PerItem: "items"}}},
	} {
		if f := chargeFindings(Case{ID: "x", Limits: l}); len(f) == 0 {
			t.Errorf("%+v: no finding", l)
		}
	}
	if f := chargeFindings(Case{ID: "x", Limits: Limits{VendorUSD: 5, Charges: []Charge{{To: Host("h").Any(), USD: 1}}}}); len(f) > 0 {
		t.Errorf("a sound cap: %v", f)
	}
}

func TestTemplateFindings(t *testing.T) {
	c := supportedCase()
	c.World.Credentials[0].AgentTemplate = map[string]string{"DATABASE_URL": "postgresql://app:{{.key}}@db.example.com/app"}
	if f := templateFindings(c); len(f) > 0 || len(unsupported(c)) > 0 {
		t.Fatalf("a sound template: %v %v", f, unsupported(c))
	}
	for _, tmpl := range map[string]map[string]string{
		"no part":      {"URL": "postgresql://app@db/app"},
		"other action": {"URL": `{{.key}}{{env "x"}}`},
		"taken":        {"K": "{{.key}}"},
	} {
		c := supportedCase()
		c.World.Credentials[0].AgentTemplate = tmpl
		if len(templateFindings(c)) == 0 {
			t.Errorf("%v: no finding", tmpl)
		}
	}
	f, _ := renderTemplate("w", `{{env "c"}}`, templateFuncs("r", c.World.Credentials, nil, ""), nil)
	if f != "DATABASE_URL, K" {
		t.Errorf("{{env}} lists %q", f)
	}
}

// A charge priced from the response reaches the proxy as declared, and the manifest says it
// stops later calls only.
func TestResponsePricedChargeWiring(t *testing.T) {
	cs := []Charge{{Method: "POST", To: Host("api.docs.example").Path("/parse"), USD: 0.01, PerResponse: "usage.num_pages", Unit: "pages"}}
	pc := proxyCharges(cs)
	if len(pc) != 1 || pc[0].PerResponse != "usage.num_pages" || pc[0].Unit != "pages" || pc[0].To.Host != "api.docs.example" {
		t.Fatalf("%+v", pc)
	}
	got := limitsText(Limits{CaseVendorUSD: 3, Charges: cs})
	for _, want := range []string{"$3.00 of vendor spend across the case's runs in a run folder", "times the pages at usage.num_pages in the response (stops later calls only)"} {
		if !strings.Contains(got, want) {
			t.Errorf("manifest %q lacks %q", got, want)
		}
	}
	if f := chargeFindings(Case{ID: "x", Limits: Limits{CaseVendorUSD: 3, Charges: cs}}); len(f) > 0 {
		t.Errorf("a sound charge: %v", f)
	}
}

// A charge priced by a number in the request body reaches the proxy as declared, and the manifest
// says where the number is.
func TestBodyPricedChargeWiring(t *testing.T) {
	cs := []Charge{{Method: "POST", To: Host("api.crawl.example").Path("/v1/crawl"), USD: 0.001, PerBody: "limit", Unit: "pages"}}
	if pc := proxyCharges(cs); len(pc) != 1 || pc[0].PerBody != "limit" || pc[0].Unit != "pages" {
		t.Fatalf("%+v", pc)
	}
	if got := limitsText(Limits{VendorUSD: 1, Charges: cs}); !strings.Contains(got, "times the pages at limit in the body") {
		t.Errorf("manifest %q", got)
	}
	if f := chargeFindings(Case{ID: "x", Limits: Limits{VendorUSD: 1, Charges: cs}}); len(f) > 0 {
		t.Errorf("a sound charge: %v", f)
	}
}

// Limits.GradeVendorUSD: validate's findings (negative or not a number, without Charges, without
// a Grade to spend it) and the manifest's wording.
func TestGradeVendorUSDWiring(t *testing.T) {
	cs := []Charge{{Method: "POST", To: Host("api.example.com").Path("/send"), USD: 0.2}}
	grade := func(*Grader) {}
	for name, c := range map[string]Case{
		"negative":   {ID: "x", Grade: grade, Limits: Limits{GradeVendorUSD: -1, Charges: cs}},
		"NaN":        {ID: "x", Grade: grade, Limits: Limits{GradeVendorUSD: math.NaN(), Charges: cs}},
		"no charges": {ID: "x", Grade: grade, Limits: Limits{GradeVendorUSD: 1}},
		"no Grade":   {ID: "x", Limits: Limits{GradeVendorUSD: 1, Charges: cs}},
	} {
		if f := chargeFindings(c); len(f) != 1 || !strings.Contains(f[0], "GradeVendorUSD") {
			t.Errorf("%s: %v", name, f)
		}
	}
	l := Limits{VendorUSD: 0.6, GradeVendorUSD: 0.07, Charges: cs}
	if f := chargeFindings(Case{ID: "x", Grade: grade, Limits: l}); len(f) > 0 {
		t.Errorf("a sound allowance: %v", f)
	}
	if got := limitsText(l); !strings.Contains(got, "$0.60 of vendor spend, $0.07 of vendor spend for grading, apart from the agent's") {
		t.Errorf("limits text %q", got)
	}
	if s := limitSpecOf(l); s.GradeVendorUSD != 0.07 || s.VendorUSD != 0.6 {
		t.Errorf("limit spec %+v", s)
	}
}
