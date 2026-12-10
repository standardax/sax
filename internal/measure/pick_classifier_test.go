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
