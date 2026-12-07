package measure

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/textfmt"
)

// A listed peer gets its own Named row from 2 of up to 5 answers, then from 3 or a tenth.
func TestFoldAt(t *testing.T) {
	for n, want := range map[int]int{0: 2, 3: 2, 5: 2, 6: 3, 18: 3, 30: 3, 31: 4, 58: 6, 100: 10} {
		if got := foldAt(n); got != want {
			t.Errorf("foldAt(%d) = %d, want %d", n, got, want)
		}
	}
}

// pickCellOf is a cell of n classified answers of n runs.
func pickCellOf(prompt, harness, mode, web, model string, n int) pickCell {
	return pickCell{Study: "pick/developers", Segment: "developers adding printed books to an app", Prompt: prompt,
		Harness: harness, Mode: mode, WebSearch: web, Models: []string{model}, Runs: n, Classified: n, Product: "Acme Print API"}
}

// Two harnesses with three modes each fit 100 columns under one head per harness, Codex's plain
// with its search on as plain* with the footnote; the Named rows fold by the threshold; the
// product's currency shows "?" only where some was unknown, "–" where nothing was asked.
func TestPickChecklistLayout(t *testing.T) {
	var cells []pickCell
	for _, h := range []struct{ harness, model, web string }{{"claude-code", "claude-sonnet-5-5", "off"}, {"codex", "gpt-6.2-sol", "on"}} {
		for _, mode := range []string{modePlain, modeResearch, modeMemory} {
			web := h.web
			if mode != modePlain {
				web = "on"
			}
			if mode == modeMemory {
				web = ""
			}
			c := pickCellOf("neutral", h.harness, mode, web, h.model, 11)
			c.Picks = []pickShare{{Name: "Acme Print API", Kind: "product", Proportion: rateOf(10, 11)}, {Name: "Acme Direct", Kind: "sibling", Proportion: rateOf(1, 11)}}
			c.Named = []pickShare{
				{Name: "Acme Print API", Kind: "product", Proportion: rateOf(11, 11)},
				{Name: "Acme Direct", Kind: "sibling", Proportion: rateOf(0, 11)},
				{Name: "Inkhaus", Kind: "peer", Proportion: rateOf(2, 11)},
				{Name: "Papermill Fulfillment Center", Kind: "peer", Proportion: rateOf(0, 11)},
				{Name: "Paywise", Kind: "outside", Proportion: rateOf(1, 11)},
			}
			if mode == modeResearch {
				c.Named[3].Proportion = rateOf(1, 11)
			}
			if h.harness == "codex" && mode != modeMemory {
				c.Outdated, c.CurrencyUnknown = rateOf(1, 10), 2
			}
			cells = append(cells, c)
		}
	}
	var b bytes.Buffer
	printPickChecklist(&b, cells, textfmt.For(false), false)
	out := b.String()
	for _, l := range strings.Split(out, "\n") {
		if width(l) > 100 {
			t.Errorf("a line wider than 100 columns (%d): %s", width(l), l)
		}
	}
	for _, want := range []string{
		"pick/developers — developers adding printed books to an app\n66 classified answers · 11 runs per cell\n",
		"Claude Code (Sonnet 5.5)",
		"Codex (GPT-6.2 Sol)",
		"plain   research   memory   plain*   research   memory\n",
		"Picked Acme Print API",
		"Named (product, siblings & top peers)",
		"    Acme Direct (sibling)  ",
		"    Inkhaus  ", // 12 of 66: a row (from 7)
		"Also named (≤6/66):          Papermill Fulfillment Center (2/66)\n",
		"Outside peers (not listed):  Paywise (6/66)\n",
		"Checks (advisory)",
		"    version unclear (currency)   –       –          –        ? 2/10   ? 2/10     –\n",
		"* web search on\n",
		"Cost:   $0.00 total · $0.00 Claude Code (plain $0.00, research $0.00, memory $0.00)\n        · $0.00 Codex",
		"Sample: 66 classified answers (11 per cell) · full named list: -v",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	for _, never := range []string{"%", "[", "    Papermill Fulfillment Center  ", "    Paywise  "} {
		if strings.Contains(out, never) {
			t.Errorf("%q in:\n%s", never, out)
		}
	}
	// report -v: every product named has a row.
	b.Reset()
	printPickChecklist(&b, cells, textfmt.For(false), true)
	for _, want := range []string{"    Papermill Fulfillment Center  ", "    Paywise (not listed)  ", "Cost & tokens"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("-v: no %q in:\n%s", want, b.String())
		}
	}
}

// A harness with fewer modes, and one whose modes used different models: the harness's name
// spans its columns, the models go per column on a line of their own.
func TestPickChecklistHeads(t *testing.T) {
	cells := []pickCell{
		pickCellOf("p", "claude-code", modePlain, "off", "claude-sonnet-5-5", 3),
		pickCellOf("p", "claude-code", modeMemory, "", "claude-opus-5-5", 3),
		pickCellOf("p", "codex", modePlain, "off", "gpt-6.2-sol", 3),
	}
	var b bytes.Buffer
	printPickChecklist(&b, cells, textfmt.For(true), false)
	lines := strings.Split(b.String(), "\n")
	var head []string
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "Claude Code") {
			head = lines[i : i+3]
			break
		}
	}
	if len(head) != 3 || !strings.Contains(head[0], "Codex (GPT-6.2 Sol)") || strings.Contains(head[0], "Sonnet") ||
		!strings.Contains(head[1], "(Sonnet 5.5)") || !strings.Contains(head[1], "(Opus 5.5)") ||
		strings.Join(strings.Fields(head[2]), " ") != "plain memory plain" {
		t.Errorf("heads:\n%s", b.String())
	}
	// The harness's columns start where its name does.
	if strings.Index(head[0], "Codex") != strings.LastIndex(head[2], "plain") {
		t.Errorf("Codex's head isn't over its column:\n%s", strings.Join(head, "\n"))
	}
	if strings.ContainsFunc(b.String(), func(r rune) bool { return r > 127 }) {
		t.Errorf("plain marks printed a character outside ASCII:\n%s", b.String())
	}
	// No product name known: the headline says "product".
	for i := range cells {
		cells[i].Product = ""
	}
	b.Reset()
	printPickChecklist(&b, cells, textfmt.For(true), false)
	if !strings.Contains(b.String(), "\nPicked product ") {
		t.Errorf("no product name:\n%s", b.String())
	}
}

// A pick run from before classification.json recorded when it started and the sax it was made
// with: the header reads them from its record.json.
func TestPickHeaderFromRecord(t *testing.T) {
	src := filepath.Join("testdata", "report", "pick", "pick_document-extraction", "forms-at-scale", "claude-code", "plain", "0", "classification.json")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	var cls map[string]any
	if err := json.Unmarshal(b, &cls); err != nil {
		t.Fatal(err)
	}
	delete(cls, "started")
	delete(cls, "sax_rev")
	dir := filepath.Join(t.TempDir(), "pick_document-extraction", "forms-at-scale", "claude-code", "plain", "0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "classification.json"), cls); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{"schema_version": 2, "started": "2026-11-30T08:00:00Z", "sax_rev": "5e6f7a8b"}
	if err := writeJSON(filepath.Join(dir, "record.json"), rec); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := RunReport(&out, Suite{}, []string{filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(dir))))}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\n1 classified answer · 1 run per cell · 2026-11-30 · sax 5e6f7a8b\n") {
		t.Errorf("header:\n%s", out.String())
	}
}
