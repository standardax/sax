package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"

	"github.com/standardax/sax/internal/crawl"
)

// The echo check: six words in a row shared with a home, case study, solution, comparison or
// pricing page's title or excerpt, four of them not stop words, is found with the page's URL;
// five words, or six with three content words, or a docs page, aren't.
func TestPromptEcho(t *testing.T) {
	inv := &crawl.Inventory{Pages: []crawl.Entry{
		{URL: "https://acme.example/customers/riverbank", Kind: "case_study", Title: "Riverbank",
			Excerpt: "Riverbank cut month-end reconciliation time from five days to one afternoon with automated invoice matching."},
		{URL: "https://acme.example/docs/intro", Kind: "docs", Excerpt: "Extract invoice totals and line items from scanned supplier PDFs quickly."},
		{URL: "https://acme.example/", Kind: "home", Excerpt: "It is one of the best ways to do it for you and them."},
		{URL: "https://acme.example/about", Kind: "other", Excerpt: "We help finance teams close their books faster every single month."},
	}}
	for _, x := range []struct {
		text string
		echo bool
	}{
		{"How do I cut month-end reconciliation time from five days?", true},
		{"We cut reconciliation time from five days, what helps?", false},            // five shared words
		{"so it is one of the best ways, right?", false},                             // six shared, three content words
		{"I want to extract invoice totals and line items from scanned PDFs", false}, // a docs page
		{"help finance teams close their books faster", false},                       // an "other" page
		{"Which API cuts reconciliation time?", false},
		{"How do I cut month-end reconciliation time from five days?", true},
	} {
		run, url := promptEcho(x.text, inv)
		if (run != "") != x.echo || x.echo && url != "https://acme.example/customers/riverbank" {
			t.Errorf("promptEcho(%q) = %q %q, want echo %v", x.text, run, url, x.echo)
		}
	}
}

// writeEchoInventory writes an inventory.json in dir whose case study says text, for c's scope.
func writeEchoInventory(t *testing.T, dir string, c *Config, text string) {
	t.Helper()
	inv := crawl.Inventory{SchemaVersion: 1, CrawledAt: "2026-12-09T18:00:00Z", Crawler: "firecrawl", ContentHash: contentHash(c), Stopped: "done",
		Skipped: map[string]int{}, Pages: []crawl.Entry{{URL: "https://www.acme.example/customers/riverbank", Kind: "case_study", Title: "Riverbank",
			Excerpt: text, Surfaces: []string{}}}}
	if err := writeJSON(filepath.Join(dir, "inventory.json"), inv); err != nil {
		t.Fatal(err)
	}
}

// The run folder's inventory crawled for another scope is skipped by the echo check, with a
// warning and the record saying why, as the report leaves it out: its pages, shared or not, are
// never recorded.
func TestPickEchoOtherScope(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeEchoInventory(t, dir, c, "Riverbank needed to pull totals and line items out of supplier invoices every month.")
	path := filepath.Join(dir, "inventory.json")
	inv, err := crawl.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if rec := echoCheck(c, inv, ""); len(rec.Shared) != 1 {
		t.Fatalf("the fixture shares no wording with a prompt: %+v", rec)
	}
	inv.ContentHash = "sha256:" + strings.Repeat("0", 64)
	if err := writeJSON(path, inv); err != nil {
		t.Fatal(err)
	}
	rec, ws := pickEcho(c, dir)
	if slices.Contains(rec.Checks, "echo") || rec.EchoSkipped != echoOtherScope || rec.InventoryContentHash != "" || rec.Shared != nil ||
		rec.InventoryStopped != "" || rec.PagesCompared != 0 || len(rec.Prompts) != len(c.Pick.Prompts) || rec.Prompts[0].SHA256 != textSHA(c.Pick.Prompts[0].Text) {
		t.Errorf("another scope: %+v", rec)
	}
	if len(ws) != 1 || !strings.Contains(ws[0], "another scope") || !strings.Contains(ws[0], "didn't run") || strings.Contains(ws[0], dir) ||
		strings.HasPrefix(ws[0], inventoryWarning) {
		t.Errorf("warnings %q", ws)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-harness", "claude-code", "-estimate-only", "-run-dir", dir}, &out, &errb); code != 0 || !strings.Contains(out.String()+errb.String(), "another scope") {
		t.Errorf("-estimate-only: exit %d: %s%s", code, out.String(), errb.String())
	}
}

// The echo check runs where the pick study would: the main command (under -estimate-only too)
// against the run folder's inventory, suite -mode pick against -inventory. Shared wording is a
// note naming the prompt, the run and the page, never a refusal. It never reads the working folder,
// nor an inventory under -static-only or -report; no inventory, or the run folder's that can't be
// read, warns; an -inventory that can't be read is refused.
func TestPickEchoCommands(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	example, err := filepath.Abs(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	est := func(dir string, extra ...string) (int, string) {
		args := append([]string{"-config", example, "-harness", "claude-code", "-estimate-only"}, extra...)
		if dir != "" {
			args = append(args, "-run-dir", dir)
		}
		var out, errb bytes.Buffer
		code := run(context.Background(), args, &out, &errb)
		return code, out.String() + errb.String()
	}
	echoing := t.TempDir()
	writeEchoInventory(t, echoing, c, "Riverbank needed to pull totals and line items out of supplier invoices every month.")
	if code, out := est(echoing); code != 0 || !strings.Contains(out, "note: pick prompt invoice-extraction shares \"") ||
		!strings.Contains(out, "https://www.acme.example/customers/riverbank (a page of the vendor's site)") || strings.Contains(out, "own words") {
		t.Errorf("shared wording: exit %d: %s", code, out)
	}
	clean := t.TempDir()
	writeEchoInventory(t, clean, c, "Riverbank closes its books faster with automated matching.")
	if code, out := est(clean); code != 0 || strings.Contains(out, "echo check didn't run") || strings.Contains(out, "shares") {
		t.Errorf("no echo: exit %d: %s", code, out)
	}
	if code, out := est(t.TempDir()); code != 0 || !strings.Contains(out, "no inventory in") {
		t.Errorf("no inventory: exit %d: %s", code, out)
	}
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, "inventory.json"), []byte("{not json"), 0o600)
	if code, out := est(bad); code != 0 || !strings.Contains(out, "inventory.json can't be read: the pick prompts' echo check didn't run") {
		t.Errorf("an unreadable inventory: exit %d: %s", code, out)
	}
	if code, out := est("", "-inventory", filepath.Join(bad, "inventory.json")); code != 2 {
		t.Errorf("an unreadable -inventory: exit %d: %s", code, out)
	}
	if code, out := est(bad, "-no-pick"); code != 0 {
		t.Errorf("-no-pick read the inventory: exit %d: %s", code, out)
	}
	// No -run-dir: the working folder's inventory.json isn't read.
	t.Chdir(echoing)
	if code, out := est(""); code != 0 || !strings.Contains(out, "no -run-dir") {
		t.Errorf("no -run-dir: exit %d: %s", code, out)
	}
	// suite -mode pick: -inventory, refused with another mode or a file that can't be read.
	suite := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := run(context.Background(), append([]string{"suite", "-config", example}, args...), &out, &errb)
		return code, out.String() + errb.String()
	}
	if code, out := suite("-mode", "pick", "-inventory", filepath.Join(echoing, "inventory.json"), "--", "pick", "-h"); code != 0 ||
		!strings.Contains(out, "note: pick prompt invoice-extraction shares") || !strings.Contains(out, "customers/riverbank") {
		t.Errorf("suite shared wording: exit %d: %s", code, out)
	}
	if code, out := suite("-mode", "keyless", "-inventory", filepath.Join(clean, "inventory.json"), "--", "run", "-h"); code != 2 || !strings.Contains(out, "-inventory goes with -mode pick") {
		t.Errorf("suite -inventory with keyless: exit %d: %s", code, out)
	}
	if code, out := suite("-mode", "pick", "-inventory", filepath.Join(bad, "inventory.json"), "--", "pick", "-h"); code != 2 {
		t.Errorf("suite unreadable inventory: exit %d: %s", code, out)
	}
}

// -report reads the record the pick step left (pick-checks.json) when the folder holds pick runs,
// whatever a later -keyed -no-pick run wrote in report.json, its shared wording in report.json and
// as facts in report.txt; without pick runs there is none.
func TestPickChecksInTheReport(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	report := func() *pickChecks {
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-json"}, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		var rep Report
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		return rep.PickPromptChecks
	}
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	text := c.Pick.Prompts[0].Text
	rec := pickChecks{Checks: []string{"characters", "names", "echo"}, Prompts: []checkedText{{ID: "invoice-extraction", SHA256: textSHA(text)}},
		InventoryContentHash: "sha256:" + strings.Repeat("a", 64),
		Shared:               []runfiles.SharedWording{{Prompt: "invoice-extraction", Run: "pull totals and line items out", URL: "https://acme.example/customers/riverbank"}}}
	writeJSON(filepath.Join(dir, pickChecksFile), rec)
	if got := report(); got != nil {
		t.Errorf("no pick runs, yet %+v", got)
	}
	runDir := filepath.Join(dir, "pick", "pick_acme", "invoice-extraction", "claude-code", "research", "0")
	os.MkdirAll(runDir, 0o700)
	cl := func(sent string) {
		b, _ := json.Marshal(map[string]any{"schema_version": 4, "study": "pick/acme", "prompt": "invoice-extraction", "harness": "claude-code",
			"model": "m", "mode": "research", "run": 0, "classified": true, "text": sent})
		os.WriteFile(filepath.Join(runDir, "classification.json"), b, 0o600)
	}
	cl(text + "\n\n" + measure.ResearchSuffix)
	if got := report(); got == nil || !slices.Equal(got.Checks, rec.Checks) || got.InventoryContentHash != rec.InventoryContentHash ||
		!slices.Equal(got.Shared, rec.Shared) {
		t.Errorf("pick runs: %+v", got)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "Pick prompts sharing wording with the vendor's site (facts)\n  invoice-extraction: \"pull totals and line items out\"\n    https://acme.example/customers/riverbank\n") {
		t.Errorf("report.txt: exit %d: %s%s", code, out.String(), errb.String())
	}
	// Shared wording the runs' text doesn't hold isn't reported.
	forged := rec
	for _, run := range []string{"words this prompt never sent", "pull totals and line items ou"} {
		forged.Shared = []runfiles.SharedWording{{Prompt: "invoice-extraction", Run: run, URL: "https://acme.example/"}}
		writeJSON(filepath.Join(dir, pickChecksFile), forged)
		if got := report(); got == nil || got.Shared != nil {
			t.Errorf("forged shared wording %q: %+v", run, got)
		}
	}
	// Runs that sent another text than the record names: no record.
	cl("Which invoice API should I use?")
	if got := report(); got != nil {
		t.Errorf("another prompt's runs, yet %+v", got)
	}
}

// A record says echo only when the inventory had a page to compare, and names how many it read,
// and each prompt's shared run and page, bounded and cleaned; one read back must name only known
// checks, and shared wording only of its prompts, as echoCheck writes it. The pick step refuses
// prompts edited after the parent checked them.
func TestPickChecksRecord(t *testing.T) {
	c := &Config{Product: "Acme Extract", Pick: &Pick{Prompts: []PromptID{{ID: "p", Text: "Which invoice API?"}}}}
	rec := echoCheck(c, &crawl.Inventory{Pages: []crawl.Entry{{URL: "https://acme.example/docs", Kind: "docs"}}}, "")
	if slices.Contains(rec.Checks, "echo") || rec.EchoSkipped != echoNoPages {
		t.Errorf("no comparable page: %+v", rec)
	}
	rec = echoCheck(c, &crawl.Inventory{Stopped: "spend", Pages: []crawl.Entry{{URL: "https://acme.example/", Kind: "home", Excerpt: "x"}}}, "")
	if !slices.Contains(rec.Checks, "echo") || rec.PagesCompared != 1 || rec.InventoryStopped != "spend" || rec.Shared != nil {
		t.Errorf("one page: %+v", rec)
	}
	// Shared wording: every prompt's, the URL cleaned of control characters and cut at 200 bytes.
	long := "https://acme.example/\x1b[31m" + strings.Repeat("a", 300)
	shared := &Config{Product: "Acme Extract", Pick: &Pick{Prompts: []PromptID{
		{ID: "a", Text: "How do I cut month-end reconciliation time from five days?"},
		{ID: "b", Text: "Which invoice API?"},
		{ID: "c", Text: "We must cut month-end reconciliation time from five days to one."}}}}
	rec = echoCheck(shared, &crawl.Inventory{Pages: []crawl.Entry{{URL: long, Kind: "case_study",
		Excerpt: "Riverbank cut month-end reconciliation time from five days to one afternoon."}}}, "")
	if !slices.Contains(rec.Checks, "echo") || len(rec.Shared) != 2 || rec.Shared[0].Prompt != "a" || rec.Shared[1].Prompt != "c" ||
		rec.Shared[0].Run != "cut month end reconciliation time from" || len(rec.Shared[0].URL) > sharedURLMax ||
		strings.ContainsRune(rec.Shared[0].URL, 0x1b) || !strings.HasPrefix(rec.Shared[0].URL, "https://acme.example/") {
		t.Errorf("shared wording: %+v", rec)
	}
	// A run over 120 bytes keeps whole words; one word over it is cut inside it.
	w30 := strings.Repeat("w", 30)
	if got := boundRun(strings.Repeat(w30+" ", 5) + w30); got != strings.TrimSpace(strings.Repeat(w30+" ", 3)) {
		t.Errorf("boundRun of six long words = %q", got)
	}
	if got := boundRun(strings.Repeat("é", 100)); len(got) > sharedRunMax || !strings.HasPrefix(strings.Repeat("é", 100), got) {
		t.Errorf("boundRun of one long word = %q", got)
	}
	for _, n := range sharedNotes(rec) {
		if strings.Contains(n, "rewrite") || strings.Contains(n, "own words") || strings.ContainsRune(n, 0x1b) {
			t.Errorf("note %q", n)
		}
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, pickChecksFile), []byte(`{"checks": ["characters", "telepathy"]}`), 0o600)
	if readPickChecks(dir) != nil {
		t.Error("a record naming an unknown check was read")
	}
	os.Remove(filepath.Join(dir, pickChecksFile))
	good := filepath.Join(t.TempDir(), "good.json")
	writeJSON(good, pickChecks{Checks: []string{"characters"}})
	os.Symlink(good, filepath.Join(dir, pickChecksFile))
	if readPickChecks(dir) != nil {
		t.Error("a record through a symlink was read")
	}
	os.Remove(filepath.Join(dir, pickChecksFile))
	os.WriteFile(filepath.Join(dir, pickChecksFile), append([]byte(`{"checks": ["characters"]}`), bytes.Repeat([]byte(" "), 1<<20)...), 0o600)
	if readPickChecks(dir) != nil {
		t.Error("a record over 1 MiB was read")
	}
	os.Remove(filepath.Join(dir, pickChecksFile))
	for _, sw := range []string{`{"prompt": "z", "run": "x", "url": "https://acme.example/"}`, `{"prompt": "p", "run": "x\u001b", "url": "https://acme.example/"}`,
		`{"prompt": "p", "run": "x", "url": "https://acme.example/` + strings.Repeat("a", 300) + `"}`,
		`{"prompt": "p", "run": "", "url": "https://acme.example/"}`,
		`{"prompt": "p", "run": "x", "url": "https://acme.example/"}, {"prompt": "p", "run": "y", "url": "https://acme.example/"}`} {
		os.WriteFile(filepath.Join(dir, pickChecksFile), []byte(`{"checks": ["echo"], "prompts": [{"id": "p", "text_sha256": "x"}], "shared_wording": [`+sw+`]}`), 0o600)
		if readPickChecks(dir) != nil {
			t.Errorf("a record with shared wording %s was read", sw)
		}
	}
	os.WriteFile(filepath.Join(dir, pickChecksFile), []byte(`{"checks": ["echo"], "prompts": [{"id": "p", "text_sha256": "x"}], "shared_wording": [{"prompt": "p", "run": "x y", "url": "https://acme.example/"}]}`), 0o600)
	if got := readPickChecks(dir); got == nil || len(got.Shared) != 1 {
		t.Errorf("a well-formed record with shared wording: %+v", got)
	}
	os.Remove(filepath.Join(dir, pickChecksFile))
	rec = echoCheck(c, nil, echoNoInventory)
	o := options{pickChecks: &rec}
	env := checkedTextsEnv(o, modePick)
	if len(env) != 1 || checkedTextsEnv(o, modeKeyless) != nil {
		t.Fatalf("env %v", env)
	}
	shas := strings.TrimPrefix(env[0], checkedTextsVar+"=")
	if err := checkedTextsHold(c, modePick, shas, true); err != nil {
		t.Errorf("the same prompts: %v", err)
	}
	c.Pick.Prompts[0].Text = "Which invoice API, honestly?"
	if err := checkedTextsHold(c, modePick, shas, true); err == nil {
		t.Error("an edited prompt passed")
	}
	if err := checkedTextsHold(c, modePick, "", true); err == nil {
		t.Error("an empty list the parent passed let a prompt through")
	}
}
