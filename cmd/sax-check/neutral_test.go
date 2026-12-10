package main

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

	"github.com/standardax/sax/internal/crawl"
)

// The echo check: six words in a row shared with a home, case study, solution, comparison or
// pricing page's title or excerpt, four of them not stop words, is refused with the page's URL;
// five words, or six with three content words, or a docs page, pass.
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
// warning and the record saying why, as the report leaves it out: its pages, echoed or not, never
// refuse a run.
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
	if _, err := echoCheck(c, inv, ""); err == nil {
		t.Fatal("the fixture doesn't echo a prompt")
	}
	inv.ContentHash = "sha256:" + strings.Repeat("0", 64)
	if err := writeJSON(path, inv); err != nil {
		t.Fatal(err)
	}
	rec, ws, err := pickEcho(c, dir)
	if err != nil || slices.Contains(rec.Checks, "echo") || rec.EchoSkipped != echoOtherScope || rec.InventoryContentHash != "" ||
		rec.InventoryStopped != "" || rec.PagesCompared != 0 || len(rec.Prompts) != len(c.Pick.Prompts) || rec.Prompts[0].SHA256 != textSHA(c.Pick.Prompts[0].Text) {
		t.Errorf("another scope: %+v, %v", rec, err)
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
// against the run folder's inventory, suite -mode pick against -inventory. It never reads the
// working folder, nor an inventory under -static-only or -report; no inventory warns; an
// unreadable one is refused.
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
	if code, out := est(echoing); code != 2 || !strings.Contains(out, "invoice-extraction") || !strings.Contains(out, "customers/riverbank") {
		t.Errorf("an echo: exit %d: %s", code, out)
	}
	clean := t.TempDir()
	writeEchoInventory(t, clean, c, "Riverbank closes its books faster with automated matching.")
	if code, out := est(clean); code != 0 || strings.Contains(out, "echo check didn't run") {
		t.Errorf("no echo: exit %d: %s", code, out)
	}
	if code, out := est(t.TempDir()); code != 0 || !strings.Contains(out, "no inventory in") {
		t.Errorf("no inventory: exit %d: %s", code, out)
	}
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, "inventory.json"), []byte("{not json"), 0o600)
	if code, out := est(bad); code != 2 {
		t.Errorf("an unreadable inventory: exit %d: %s", code, out)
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
	if code, out := suite("-mode", "pick", "-inventory", filepath.Join(echoing, "inventory.json"), "--", "pick", "-h"); code != 2 || !strings.Contains(out, "customers/riverbank") {
		t.Errorf("suite echo: exit %d: %s", code, out)
	}
	if code, out := suite("-mode", "keyless", "-inventory", filepath.Join(clean, "inventory.json"), "--", "run", "-h"); code != 2 || !strings.Contains(out, "-inventory goes with -mode pick") {
		t.Errorf("suite -inventory with keyless: exit %d: %s", code, out)
	}
	if code, out := suite("-mode", "pick", "-inventory", filepath.Join(bad, "inventory.json"), "--", "pick", "-h"); code != 2 {
		t.Errorf("suite unreadable inventory: exit %d: %s", code, out)
	}
}

// -report reads the record the pick step left (pick-checks.json) when the folder holds pick runs,
// whatever a later -keyed -no-pick run wrote in report.json; without pick runs there is none.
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
		InventoryContentHash: "sha256:" + strings.Repeat("a", 64)}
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
	if got := report(); got == nil || !slices.Equal(got.Checks, rec.Checks) || got.InventoryContentHash != rec.InventoryContentHash {
		t.Errorf("pick runs: %+v", got)
	}
	// Runs that sent another text than the record names: no record.
	cl("Which invoice API should I use?")
	if got := report(); got != nil {
		t.Errorf("another prompt's runs, yet %+v", got)
	}
}

// A record says echo only when the inventory had a page to compare, and names how many it read;
// one read back must name only known checks. The pick step refuses prompts edited after the
// parent checked them.
func TestPickChecksRecord(t *testing.T) {
	c := &Config{Product: "Acme Extract", Pick: &Pick{Prompts: []PromptID{{ID: "p", Text: "Which invoice API?"}}}}
	rec, err := echoCheck(c, &crawl.Inventory{Pages: []crawl.Entry{{URL: "https://acme.example/docs", Kind: "docs"}}}, "")
	if err != nil || slices.Contains(rec.Checks, "echo") || rec.EchoSkipped != echoNoPages {
		t.Errorf("no comparable page: %+v %v", rec, err)
	}
	rec, _ = echoCheck(c, &crawl.Inventory{Stopped: "spend", Pages: []crawl.Entry{{URL: "https://acme.example/", Kind: "home", Excerpt: "x"}}}, "")
	if !slices.Contains(rec.Checks, "echo") || rec.PagesCompared != 1 || rec.InventoryStopped != "spend" {
		t.Errorf("one page: %+v", rec)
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
