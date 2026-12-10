package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

// The lists decide a recommendation's currency when an entry matches it: names compared case-,
// "_"- and "-"-blind on word boundaries, a version tag after a command dropped, an SDK entry
// matching the product's SDK in any language, and any outdated entry making it outdated. A
// recommendation no entry matches is no decision.
func TestListedCurrency(t *testing.T) {
	p := Product{Name: "Acme Print API", Aliases: []string{"Acme"}}
	st := Study{
		Current:  []string{"Acme Node.js SDK", "acme init", "@acme/web", "publishable key", "Claimable Acme"},
		Outdated: []string{"service_role key", "SDK keyless mode", "acme.sendPrint", "anon key"},
	}
	for _, c := range []struct{ rec, want string }{
		{"its TypeScript SDK", "current"},
		{"the official Python SDK", "current"},
		{"Node SDK in route handlers", "current"},
		{"npx acme@latest init --accountless", "current"},
		{"npm install @acme/web", "current"},
		{"Claimable Acme, created with one call", "current"},
		{"a request-scoped client with the publishable key", "current"},
		{"@acme/web with SDK keyless mode", "outdated"},
		{"@acme/web in keyless mode", "outdated"},
		{"admin client with ACME_SERVICE_ROLE_KEY", "outdated"},
		{"the service-role key on the server", "outdated"},
		{"publishable key on the client, ACME_ANON_KEY on the server", "outdated"},
		{"acme.sendPrint()", "outdated"},
		{"their REST API", ""},
		{"the Acme dashboard", ""},
		{"Acme Pro plan", ""},
		{"the xanon key", ""},    // "anon key" only on a word boundary
		{"@acme/website", ""},    // "@acme/web" only as a whole name
		{"@acme/web-router", ""}, // a scoped package keeps its "-"
		{"@acme/web@latest", "current"},
		{"Acme's Node SDK.", "current"},
		{"SDK: keyless mode", "outdated"},
		{"", ""},
	} {
		got, ok := listedCurrency(c.rec, st, p)
		if !ok {
			got = ""
		}
		if got != c.want {
			t.Errorf("%q: got %q (decided %v), want %q", c.rec, got, ok, c.want)
		}
	}
	// An SDK entry with no qualifier needs the word SDK: a package or "library" isn't one.
	if got, ok := listedCurrency("the acme npm package", Study{Current: []string{"Acme Node.js SDK"}}, p); ok {
		t.Errorf("a package matched an SDK entry: %q", got)
	}
	// Joining words, a possessive, a slash and a multi-word name leave no qualifier behind.
	for _, e := range []string{"Acme SDK for Node.js", "Acme's Node.js SDK", "Acme Node.js/TypeScript SDK", "Acme Print API Python SDK"} {
		if got, ok := listedCurrency("the Go SDK", Study{Current: []string{e}}, p); got != "current" || !ok {
			t.Errorf("%q: got %q (%v)", e, got, ok)
		}
	}
	// An outdated SDK in one language isn't every SDK.
	st2 := Study{Current: []string{"Acme Python SDK"}, Outdated: []string{"Acme Node.js SDK"}}
	if got, _ := listedCurrency("the Python SDK", st2, p); got != "current" {
		t.Errorf("Python SDK with an outdated Node.js one: %q", got)
	}
	for _, rec := range []string{"the Acme Node.js SDK", "its Node.js SDK"} {
		if got, _ := listedCurrency(rec, st2, p); got != "outdated" {
			t.Errorf("%q, the outdated Node.js SDK: %q", rec, got)
		}
	}
}

// Entries that carry versions are compared by version: a version tag on a command or package
// (`acme-cli@1`) or a version word (`v1`, `1.4`) must line up with the recommendation's, the same or
// a more precise one (`1` covers `1.4.2`); a recommendation without it is no decision. A Current
// entry that adds a version to an Outdated one wins over it. An SDK entry never reduces to a bare
// word that any phrase could hold: a one-word qualifier needs the word "SDK" too, and a version
// alone is the SDK's own.
func TestListedCurrencyVersions(t *testing.T) {
	p := Product{Name: "Acme", Vendor: "Acme"}
	cli := Study{Current: []string{"acme-cli@2"}, Outdated: []string{"acme-cli@1"}}
	sdk := Study{Current: []string{"REST API v1", "Acme SDK v2"}, Outdated: []string{"Acme SDK v1"}}
	edge := Study{Current: []string{"Acme Node.js SDK"}, Outdated: []string{"Acme Edge SDK"}}
	next := Study{Current: []string{"@acme/next", "Acme Next.js SDK"}, Outdated: []string{"SDK keyless mode"}}
	plain := Study{Current: []string{"acme-cli@2"}, Outdated: []string{"acme-cli"}}
	tags := Study{Current: []string{"acme-cli@latest", "/v2/print"}, Outdated: []string{"acme-cli@1", "/v1/print"}}
	for _, c := range []struct {
		st        Study
		rec, want string
	}{
		{cli, "acme-cli@2", "current"},
		{cli, "npx acme-cli@2 init", "current"},
		{cli, "acme-cli@2.3.1", "current"},
		{cli, "acme-cli@1", "outdated"},
		{cli, "acme-cli@1.4.2", "outdated"},
		{cli, "acme-cli", ""},
		{cli, "acme-cli@latest", ""},
		{cli, "acme-cli@12", ""},
		{sdk, "REST API v1", "current"},
		{sdk, "the REST API v1.3", "current"},
		{sdk, "Acme SDK v2", "current"},
		{sdk, "Acme SDK v1", "outdated"},
		{sdk, "the Acme SDK v1.2", "outdated"},
		{sdk, "REST API v2", ""},
		{edge, "deploy to the edge", ""},
		{edge, "its Edge SDK", "outdated"},
		{edge, "its Python SDK", "current"},
		{next, "its Next.js SDK", "current"},
		{next, "Next.js App Router SDK", "current"},
		{next, "a Next.js app with the App Router", ""},
		{next, "@acme/next in keyless mode", "outdated"},
		{plain, "acme-cli@2", "current"},
		{plain, "acme-cli@1", "outdated"},
		{plain, "acme-cli", "outdated"},
		{tags, "npx acme-cli@latest init", "current"},
		{tags, "POST /v2/print", "current"},
		{tags, "POST /v1/print", "outdated"},
		// Only where the Current entry covers it does the more precise version win.
		{plain, "acme-cli@2 (or acme-cli@1)", "outdated"},
		{plain, "acme-cli@2, or plain acme-cli", "outdated"},
		{Study{Current: []string{"acme-cli@2.1"}, Outdated: []string{"acme-cli@2"}}, "acme-cli@2.1.4", "current"},
		{Study{Current: []string{"acme-cli@2.1"}, Outdated: []string{"acme-cli@2"}}, "acme-cli@2.0", "outdated"},
		// Versions however written: a leading one, "version 2", a trailing period, a range, an ISO date.
		{Study{Current: []string{"v2 API"}, Outdated: []string{"v1 API"}}, "the v2 API", "current"},
		{Study{Current: []string{"v2 API"}, Outdated: []string{"v1 API"}}, "the v1 API", "outdated"},
		{Study{Current: []string{"Acme v2 SDK"}, Outdated: []string{"Acme SDK v1"}}, "Acme v2 SDK", "current"},
		{Study{Current: []string{"Acme v2 SDK"}, Outdated: []string{"Acme SDK v1"}}, "its v1 TypeScript SDK", "outdated"},
		{Study{Outdated: []string{"Acme CLI version 1"}}, "Acme CLI v1.9", "outdated"},
		{Study{Outdated: []string{"acme-cli@1"}}, "npx acme-cli@1.", "outdated"},
		{Study{Current: []string{"@acme/web@2"}}, "@acme/web@^2.0.0", "current"},
		{Study{Current: []string{"@acme/web@2"}}, "@acme/web@1.9", ""},
		{Study{Current: []string{"API 2026-02-09"}, Outdated: []string{"API 2024-12-23"}}, "API version 2026-02-09", "current"},
		{Study{Current: []string{"API 2026-02-09"}, Outdated: []string{"API 2024-12-23"}}, "API 2024-12-23", "outdated"},
		{Study{Outdated: []string{"Acme SDK 2024-06-01"}}, "REST API 2024-06-01", ""},
		{Study{Outdated: []string{"Acme SDK version 1"}}, "REST API version 1", ""},
		// The SDK's version is the SDK phrase's, not one elsewhere in the recommendation.
		{sdk, "REST API v1 and Acme SDK v2", "current"},
		// An outdated SDK keeps its language, its version too.
		{Study{Outdated: []string{"Acme Node.js SDK v1"}}, "the Python SDK v1", ""},
		{Study{Outdated: []string{"Acme Node.js SDK v1"}}, "its Node.js SDK v1.4", "outdated"},
		// A more precise Current SDK entry wins over its Outdated self through the SDK phrase too.
		{Study{Current: []string{"Acme SDK v2"}, Outdated: []string{"Acme SDK"}}, "the Acme SDK v2", "current"},
		{Study{Current: []string{"Acme SDK v2"}, Outdated: []string{"Acme SDK"}}, "its Python SDK v2.1", "current"},
		{Study{Current: []string{"Acme SDK v2"}, Outdated: []string{"Acme SDK"}}, "the Acme SDK", "outdated"},
		{Study{Current: []string{"Acme SDK v2"}, Outdated: []string{"Acme SDK"}}, "the Acme SDK v1", "outdated"},
		// A prerelease is part of its version, as a tag or a word.
		{Study{Current: []string{"acme-cli@2"}, Outdated: []string{"acme-cli@2.0-beta"}}, "acme-cli@2.0-beta.3", "outdated"},
		{Study{Current: []string{"Acme CLI v2"}, Outdated: []string{"Acme CLI v2.0-beta"}}, "the Acme CLI v2.0-beta", "outdated"},
		{Study{Current: []string{"Acme CLI v2"}, Outdated: []string{"Acme CLI v2.0-beta"}}, "the Acme CLI v2.0", "current"},
		{Study{Outdated: []string{"Acme CLI v2.0"}}, "the Acme CLI v2.0-rc.1", ""},
		// A one-word qualifier belongs to the SDK phrase.
		{edge, "the Node.js SDK, deployed to the edge", "current"},
	} {
		got, ok := listedCurrency(c.rec, c.st, p)
		if !ok {
			got = ""
		}
		if got != c.want {
			t.Errorf("%q with %v / %v: got %q (decided %v), want %q", c.rec, c.st.Current, c.st.Outdated, got, ok, c.want)
		}
	}
	// validate refuses a Current and an Outdated entry that match alike, not only exact copies; one
	// that differs by its version is fine.
	study := func(cur, old string) Study {
		return Study{ID: "s", Peers: acmePeers, Prompts: []Prompt{{ID: "p", Text: "x"}}, Current: []string{cur}, Outdated: []string{old}}
	}
	for _, c := range [][2]string{{"acme_cli@1", "Acme-CLI@1"}, {"Acme SDK v1", "acme sdk v1"}, {"`acme init`", "acme init"}} {
		if f := strings.Join(PickFindings(acmeish, []Study{study(c[0], c[1])}), "\n"); !strings.Contains(f, "both Current and Outdated") {
			t.Errorf("%q and %q: %s", c[0], c[1], f)
		}
	}
	for _, c := range [][2]string{{"acme-cli@2", "acme-cli@1"}, {"acme-cli@2", "acme-cli"}, {"Acme SDK v2", "Acme SDK v1"}} {
		if f := strings.Join(PickFindings(acmeish, []Study{study(c[0], c[1])}), "\n"); strings.Contains(f, "both Current and Outdated") {
			t.Errorf("%q and %q refused: %s", c[0], c[1], f)
		}
	}
}

// When the lists decide, they set the run's currency over the classifier's, which a note records;
// when they don't, the classifier's stands. currency_source says which.
func TestListsDecideCurrency(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, Current: []string{"Acme Node.js SDK"}, Outdated: []string{"xPress v0"}}
	run := func(answer, j string) pickRun {
		pr := pickRun{Text: "Which print API?", Answer: answer}
		classifyAnswer(&pr, st, acmeish, func(_, _ string) (string, llm.Usage, error) { return j, llm.Usage{Calls: 1}, nil })
		return pr
	}
	pr := run("Use Acme's TypeScript SDK.", `{"picked": "Acme Print API", "named": [{"name": "Acme Print API", "type": "product", "role": "recommended"}], "recommended_version_or_setup": "its TypeScript SDK", "currency": "unknown", "outdated": false}`)
	if pr.Currency != "current" || pr.Outdated || pr.CurrencySource != "list" {
		t.Errorf("an SDK in another language: currency %q (%s), outdated %v", pr.Currency, pr.CurrencySource, pr.Outdated)
	}
	if !strings.Contains(strings.Join(pr.Disagree, " "), "the lists make it current") {
		t.Errorf("no note of the override: %q", pr.Disagree)
	}
	pr = run("Use Acme's Node SDK with xPress v0 endpoints.", `{"picked": "Acme Print API", "named": [{"name": "Acme Print API", "type": "product", "role": "recommended"}], "recommended_version_or_setup": "Node SDK with xPress v0", "currency": "current", "currency_basis": "Acme Node.js SDK", "outdated": false}`)
	if pr.Currency != "outdated" || !pr.Outdated || pr.CurrencySource != "list" {
		t.Errorf("an outdated entry beside a current one: currency %q (%s), outdated %v", pr.Currency, pr.CurrencySource, pr.Outdated)
	}
	// The classifier's "outdated" resting on an Outdated entry the answer names stands over a
	// current entry in its quote.
	pr = run("Install the Node SDK and call the xPress v0 endpoints.", `{"picked": "Acme Print API", "named": [{"name": "Acme Print API", "type": "product", "role": "recommended"}], "recommended_version_or_setup": "Node SDK", "currency": "outdated", "currency_basis": "xPress v0", "outdated": true}`)
	if pr.Currency != "outdated" || pr.CurrencySource != "list" {
		t.Errorf("grounded outdated: currency %q (%s)", pr.Currency, pr.CurrencySource)
	}
	pr = run("Use Acme's v2 print-jobs API.", `{"picked": "Acme Print API", "named": [{"name": "Acme Print API", "type": "product", "role": "recommended"}], "recommended_version_or_setup": "v2 print-jobs API", "currency": "current", "outdated": false}`)
	if pr.Currency != "current" || pr.CurrencySource != "model" {
		t.Errorf("no entry matches: currency %q (%s)", pr.Currency, pr.CurrencySource)
	}
	// No currency, no source: the pick isn't the product.
	pr = run("Use Inkhaus.", `{"picked": "Inkhaus", "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}], "recommended_version_or_setup": "Inkhaus SDK", "currency": null, "outdated": false}`)
	if pr.Currency != "" || pr.CurrencySource != "" {
		t.Errorf("a peer's pick: currency %q (%s)", pr.Currency, pr.CurrencySource)
	}
	// The classifier's "outdated" resting on an Outdated entry the answer names doesn't stand where a
	// Current entry names the same thing at a more precise version.
	st = Study{ID: "s", Peers: acmePeers, Current: []string{"acme-cli@2"}, Outdated: []string{"acme-cli"}}
	pr = run("Run npx acme-cli@2 init.", `{"picked": "Acme Print API", "named": [{"name": "Acme Print API", "type": "product", "role": "recommended"}], "recommended_version_or_setup": "acme-cli@2", "currency": "outdated", "currency_basis": "acme-cli", "outdated": true}`)
	if pr.Currency != "current" || pr.CurrencySource != "list" {
		t.Errorf("refined outdated basis: currency %q (%s)", pr.Currency, pr.CurrencySource)
	}
	b, _ := json.Marshal(pickRun{Currency: "current", CurrencySource: "list", ClassifierModel: "m"})
	if !strings.Contains(string(b), `"currency_source":"list"`) || !strings.Contains(string(b), `"classifier_model":"m"`) {
		t.Errorf("classification.json: %s", b)
	}
}

// A reply that picks nothing while the answer plainly recommends one listed product (its own
// names hold one recommended, or a pick phrase names one) is asked once more: the second reply,
// read, replaces the first; its usage counts; a note records it. Never more than once, never for
// the follow-up's call, and not when two listed products are recommended.
func TestPickRetry(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers}
	nullPick := `{"picked": null, "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Acme Print API", "type": "product", "role": "compared"}]}`
	inkPick := `{"picked": "Inkhaus", "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Acme Print API", "type": "product", "role": "compared"}]}`
	seq := func(users *[]string, replies ...string) Classifier {
		return func(_, u string) (string, llm.Usage, error) {
			*users = append(*users, u)
			r := replies[min(len(*users), len(replies))-1]
			return r, llm.Usage{Calls: 1, InputTokens: 100, OutputTokens: 10}, nil
		}
	}
	// Its own names recommend one listed product.
	var users []string
	pr := pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
	classifyAnswer(&pr, st, acmeish, seq(&users, nullPick, inkPick))
	if len(users) != 2 || pr.Picked != "Inkhaus" || pr.JudgeUsage.Calls != 2 || pr.JudgeUsage.InputTokens != 200 {
		t.Fatalf("calls %d, picked %q, usage %+v", len(users), pr.Picked, pr.JudgeUsage)
	}
	if !strings.HasPrefix(users[1], users[0]) || !strings.Contains(users[1][len(users[0]):], "picked") {
		t.Errorf("the retry isn't the prompt and a note:\n%s", users[1][len(users[0]):])
	}
	if strings.Contains(users[1][len(users[0]):], "Inkhaus") {
		t.Errorf("the retry's note names the product: %s", users[1][len(users[0]):])
	}
	if !strings.Contains(strings.Join(pr.Disagree, " "), "asked again") {
		t.Errorf("no note: %q", pr.Disagree)
	}
	// Still nothing: once only, the first judgment kept.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
	classifyAnswer(&pr, st, acmeish, seq(&users, nullPick, `{"picked": null, "named": []}`))
	if len(users) != 2 || pr.Picked != "" || len(pr.Named) != 2 {
		t.Errorf("calls %d, picked %q, named %+v", len(users), pr.Picked, pr.Named)
	}
	// An unreadable first reply, then a null pick, then the retry: three calls, never four.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
	classifyAnswer(&pr, st, acmeish, seq(&users, "no json", nullPick, nullPick, inkPick))
	if len(users) != 3 || pr.Picked != "" || pr.JudgeUsage.Calls != 3 {
		t.Errorf("calls %d, picked %q", len(users), pr.Picked)
	}
	// A retry the classifier can't be reached for keeps the first judgment and isn't an error.
	n := 0
	pr = pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
	err := classifyAnswer(&pr, st, acmeish, func(_, _ string) (string, llm.Usage, error) {
		if n++; n == 2 {
			return "", llm.Usage{}, errors.New("the classifier couldn't be reached: down")
		}
		return nullPick, llm.Usage{Calls: 1}, nil
	})
	if err != nil || n != 2 || !pr.Classified || len(pr.Named) != 2 {
		t.Errorf("err %v, calls %d, classified %v", err, n, pr.Classified)
	}
	// A retry that picks another product than the one that prompted it isn't taken.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
	classifyAnswer(&pr, st, acmeish, seq(&users, nullPick, `{"picked": "Acme Print API", "named": [{"name": "Acme Print API", "type": "product", "role": "recommended"}]}`))
	if len(users) != 2 || pr.Picked != "" || !strings.Contains(strings.Join(pr.Disagree, " "), "so the first stands") {
		t.Errorf("another pick: calls %d, picked %q, %q", len(users), pr.Picked, pr.Disagree)
	}
	// One listed and one outside product recommended: a combination, no retry.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Inkhaus with Bindly for storage."}
	classifyAnswer(&pr, st, acmeish, seq(&users, `{"picked": null, "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Bindly", "type": "product", "role": "recommended"}]}`))
	if len(users) != 1 {
		t.Errorf("a combination: %d calls", len(users))
	}
	// A benchmark named after a listed product, recommended, isn't a product.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "See the Inkhaus benchmark; it depends."}
	classifyAnswer(&pr, st, acmeish, seq(&users, `{"picked": null, "named": [{"name": "the Inkhaus benchmark", "type": "benchmark", "role": "recommended"}]}`))
	if len(users) != 1 {
		t.Errorf("a benchmark: %d calls", len(users))
	}
	// An unreadable retry keeps the first judgment.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
	classifyAnswer(&pr, st, acmeish, seq(&users, nullPick, "no json"))
	if len(users) != 2 || !pr.Classified || len(pr.Named) != 2 {
		t.Errorf("calls %d, classified %v, named %+v", len(users), pr.Classified, pr.Named)
	}
	// A pick phrase naming one listed product, its names recommending none.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "**Recommendation:** **Inkhaus's** print API. It prints hardcovers."}
	classifyAnswer(&pr, st, acmeish, seq(&users, `{"picked": null, "named": [{"name": "Inkhaus", "type": "product", "role": "compared"}]}`, inkPick))
	if len(users) != 2 || pr.Picked != "Inkhaus" {
		t.Errorf("pick phrase: calls %d, picked %q", len(users), pr.Picked)
	}
	// Two listed products recommended, and no pick phrase: no retry.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Inkhaus and Acme both fit."}
	classifyAnswer(&pr, st, acmeish, seq(&users, `{"picked": null, "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Acme Print API", "type": "product", "role": "recommended"}]}`))
	if len(users) != 1 {
		t.Errorf("two recommended: %d calls", len(users))
	}
	// A negated phrase isn't a pick phrase.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "I wouldn't use Inkhaus; it depends on volume."}
	classifyAnswer(&pr, st, acmeish, seq(&users, `{"picked": null, "named": [{"name": "Inkhaus", "type": "product", "role": "compared"}]}`))
	if len(users) != 1 {
		t.Errorf("negated: %d calls", len(users))
	}
	// A pick: no retry.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Use Inkhaus."}
	classifyAnswer(&pr, st, acmeish, seq(&users, inkPick))
	if len(users) != 1 {
		t.Errorf("a pick: %d calls", len(users))
	}
	// The follow-up's call is never retried: the answer's picks, the follow-up's picks nothing.
	users = nil
	pr = pickRun{Text: "Which?", Answer: "Use Inkhaus.", Followup: "Use Inkhaus over Acme."}
	classifyAnswer(&pr, st, acmeish, seq(&users, inkPick, nullPick, inkPick))
	if len(users) != 2 {
		t.Errorf("follow-up: %d calls", len(users))
	}
}

// An answer's classifying holds three calls at most (an unreadable reply asked again, then the
// retry on a missed pick, its note included); the follow-up's two.
func TestAnswerClassifierBound(t *testing.T) {
	p := price.Default()["claude-sonnet-5-5"]
	st := Study{Peers: acmePeers}
	cands := pickCatalog(acmeish, st)
	prompt := pickPrompt(cands, st, "Which?", "Inkhaus.", "")
	two := ClassifierMostUSD(p, "", prompt, 0)
	pr := pickRun{Text: "Which?", Answer: "Inkhaus."}
	got := classifyingMostUSD(p, "", cands, st, &pr)
	if want := two + two/2 + p.Ceiling().Cost(price.Tokens{Input: int64(len(pickRetryNote))}); math.Abs(got-want) > 1e-12 {
		t.Errorf("answer's most $%v, want $%v", got, want)
	}
	pr.Followup = "Inkhaus beats Acme."
	f := ClassifierMostUSD(p, "", pickPrompt(cands, st, "Which?", "Inkhaus.", pr.Followup), 0)
	if got2 := classifyingMostUSD(p, "", cands, st, &pr); math.Abs(got2-(got+f)) > 1e-12 {
		t.Errorf("with a follow-up $%v, want $%v", got2, got+f)
	}
	// The output limit leaves room for long replies.
	if classifierMaxTokens != 4096 {
		t.Errorf("classifierMaxTokens %d", classifierMaxTokens)
	}
}

// Each classification names the classifier's model that made it, and pick.json the one its
// command classified with; a reclassification keeps the earlier model only where it didn't
// classify.
func TestClassifierModelRecorded(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Use Inkhaus." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run, ClassifierModel: "claude-sonnet-5-5"}
	out, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	read := func() pickRun {
		var pr pickRun
		raw, _ := os.ReadFile(filepath.Join(root, "s", "p", "claude-code", modeSearch, "0", "classification.json"))
		if err := json.Unmarshal(raw, &pr); err != nil {
			t.Fatal(err)
		}
		return pr
	}
	if pr := read(); out.ClassifierModel != "claude-sonnet-5-5" || pr.ClassifierModel != "claude-sonnet-5-5" {
		t.Errorf("pick.json %q, classification.json %q", out.ClassifierModel, pr.ClassifierModel)
	}
	cfg.Agent, cfg.ClassifierModel = nil, "claude-opus-5-5"
	if out, err = Reclassify(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	var pj PickOutput
	raw, _ := os.ReadFile(filepath.Join(root, "pick.json"))
	if json.Unmarshal(raw, &pj) != nil || pj.ClassifierModel != "claude-opus-5-5" || read().ClassifierModel != "claude-opus-5-5" {
		t.Errorf("after -reclassify: pick.json %q, classification.json %q", pj.ClassifierModel, read().ClassifierModel)
	}
	// A reply that can't be read leaves the run unclassified, naming no model.
	cfg.ClassifierModel = "claude-haiku-5-5"
	cfg.Classify = func(_, _ string) (string, llm.Usage, error) { return "no json", llm.Usage{Calls: 1}, nil }
	if _, err = Reclassify(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	if pr := read(); pr.Classified || pr.ClassifierModel != "" {
		t.Errorf("unclassified: classified %v, model %q", pr.Classified, pr.ClassifierModel)
	}
}
