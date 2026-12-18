package saxcmd

// The pick prompts' neutrality checks (docs/check/config.md#the-pick-study-and-peers): a prompt
// must not hide characters or name the product (Validate refuses it), and the wording it shares
// with a crawled page is recorded, never refused: the echo check runs once the inventory is known
// (pickEcho).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// lettersAndDigits is s lower-cased with everything but its letters and digits removed.
func lettersAndDigits(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// echoKinds are the kinds of page whose wording the echo check compares a pick prompt with: where
// the vendor describes its buyers and itself.
var echoKinds = []string{"home", "case_study", "solution", "comparison", "pricing"}

// The echo check's run: echoRun words in a row, at least echoContent of them not stop words.
const (
	echoRun     = 6
	echoContent = 4
)

// promptEcho is the run of words text shares with an inventory page's title or excerpt (each on its
// own), and the page's URL, or "" when it shares none: at least echoRun words in a row, echoContent
// of them not stop words, on a page of one of echoKinds. Both texts are lower-cased and their words
// stripped of everything but letters and digits. The run is the prompt's own words.
func promptEcho(text string, inv *crawl.Inventory) (run, url string) {
	words := echoWords(text)
	if len(words) < echoRun {
		return "", ""
	}
	for _, e := range inv.Pages {
		if !slices.Contains(echoKinds, e.Kind) || e.URL == "" { // crawl.Read clears a URL it can't keep
			continue
		}
		for _, field := range []string{e.Title, e.Excerpt} {
			grams := map[string]bool{}
			fw := echoWords(field)
			for i := 0; i+echoRun <= len(fw); i++ {
				grams[strings.Join(fw[i:i+echoRun], " ")] = true
			}
			for i := 0; i+echoRun <= len(words); i++ {
				g := words[i : i+echoRun]
				if grams[strings.Join(g, " ")] && contentWords(g) >= echoContent {
					return strings.Join(g, " "), e.URL
				}
			}
		}
	}
	return "", ""
}

// echoWords are s's words, lower-cased: its runs of letters, digits and inner apostrophes ("don't"),
// so "days—to" is two words, as "days to" is.
func echoWords(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\'' && r != '’'
	}) {
		if k := lettersAndDigits(w); k != "" {
			out = append(out, k)
		}
	}
	return out
}

func contentWords(ws []string) int {
	n := 0
	for _, w := range ws {
		if !stopWords[w] {
			n++
		}
	}
	return n
}

// stopWords are English function words: a run of them shared with a page is not shared wording.
var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a about above after again against all am an and any are as at be because been before
		being below between both but by can could did do does doing down during each few for from further had has have
		having he her here hers herself him himself his how i if in into is it its itself just me more most my myself no
		nor not now of off on once one only or other our ours ourselves out over own same she should so some such than
		that the their theirs them themselves then there these they this those through to too under until up us very was
		we were what when where which while who whom why will with would you your yours yourself yourselves s t don
		doesn isn aren wasn weren won get got use using need want like also may might must shall let lets im ive id
		youre were dont cant`) {
		m[w] = true
	}
	return m
}()

// pickChecks is report.json's pick_prompt_checks (runfiles.PickPromptChecks); checkedText one of
// its prompts.
type (
	pickChecks  = runfiles.PickPromptChecks
	checkedText = runfiles.CheckedPrompt
)

func textSHA(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(text, "\n\t\r ")))
	return hex.EncodeToString(sum[:])
}

// covers reports whether rec's prompts include every run's (its ID and the text it sent, a
// research run's suffix aside): a record written for other prompts never describes these runs.
func covers(rec *pickChecks, runs []*results.Classification) bool {
	for _, c := range runs {
		text := strings.TrimSuffix(strings.TrimRight(c.Text, "\n\t\r "), "\n\n"+measure.ResearchSuffix)
		if !slices.Contains(rec.Prompts, checkedText{ID: c.Prompt, SHA256: textSHA(text)}) {
			return false
		}
	}
	return true
}

// sentShared is the shared wording of shared that a run in runs sent: its prompt's text, in the
// echo check's words, holds the run as whole words (boundRun keeps whole words; only a run of one
// word longer than sharedRunMax is cut inside it). A record's wording no run sent describes none of
// them.
func sentShared(shared []runfiles.SharedWording, runs []*results.Classification) []runfiles.SharedWording {
	var out []runfiles.SharedWording
	for _, s := range shared {
		run := " " + s.Run
		if strings.Contains(s.Run, " ") || len(s.Run) <= sharedRunMax-utf8.UTFMax {
			run += " " // not one word cut at sharedRunMax: its last word is whole
		}
		if slices.ContainsFunc(runs, func(c *results.Classification) bool {
			return c.Prompt == s.Prompt && strings.Contains(" "+strings.Join(echoWords(c.Text), " ")+" ", run)
		}) {
			out = append(out, s)
		}
	}
	return out
}

// Why the echo check didn't run, as the record says it.
const (
	echoNoRunDir    = "no run folder"
	echoNoInventory = "no inventory"
	echoUnreadable  = "the inventory can't be read"
	echoOtherScope  = "the inventory was crawled for another scope"
	echoNoPages     = "the inventory has no home, case study, solution, comparison or pricing page"
)

// checkNames are the checks a record may name.
var checkNames = []string{"characters", "names", "echo"}

// pickChecksFile is where the main command keeps the record when its pick step runs: in the run
// folder, outside pick/, so -report reads it whatever later runs wrote report.json.
const pickChecksFile = "pick-checks.json"

// The bounds of a shared run and its page's URL in the record (the URL's is the inventory block's).
const (
	sharedRunMax = 120
	sharedURLMax = 200
)

// boundRun is run (the echo check's words, joined by spaces) cut to at most sharedRunMax bytes at a
// word's end; a first word longer than that is cut inside it, on a character's boundary.
func boundRun(run string) string {
	run = mcptool.CleanMax(run, -1) // cleaned, not cut
	if len(run) <= sharedRunMax {
		return run
	}
	if i := strings.LastIndexByte(run[:sharedRunMax+1], ' '); i > 0 {
		return run[:i]
	}
	return mcptool.CleanMax(run, sharedRunMax)
}

// echoCheck runs the echo check of c's pick prompts against inv (nil: none, with why), and returns
// the record: each prompt's run of words shared with a page, and the page, as facts. It refuses
// nothing.
func echoCheck(c *Config, inv *crawl.Inventory, why string) pickChecks {
	rec := pickChecks{Checks: []string{"characters", "names"}}
	for _, pr := range pickTexts(c) {
		rec.Prompts = append(rec.Prompts, checkedText{ID: pr.ID, SHA256: textSHA(pr.Text)})
	}
	if inv == nil {
		rec.EchoSkipped = why
		return rec
	}
	for _, e := range inv.Pages {
		if slices.Contains(echoKinds, e.Kind) && e.URL != "" {
			rec.PagesCompared++
		}
	}
	if rec.PagesCompared == 0 {
		rec.EchoSkipped = echoNoPages
		return rec
	}
	echoed := slices.Clone(c.Pick.Prompts)
	for _, h := range c.Pick.HeadToHead {
		echoed = append(echoed, PromptID{ID: h.ID, Text: h.UseCase}) // its words, not the candidates sax names
	}
	for _, pr := range echoed {
		if run, url := promptEcho(pr.Text, inv); run != "" {
			rec.Shared = append(rec.Shared, runfiles.SharedWording{Prompt: pr.ID,
				Run: boundRun(run), URL: mcptool.CleanMax(url, sharedURLMax)})
		}
	}
	rec.Checks = append(rec.Checks, "echo")
	rec.InventoryContentHash, rec.InventoryStopped = inv.ContentHash, inv.Stopped
	return rec
}

// sharedNotes are the lines that tell the operator, as facts, which prompts share wording with a
// page (rec.Shared).
func sharedNotes(rec pickChecks) []string {
	var out []string
	for _, s := range rec.Shared {
		out = append(out, fmt.Sprintf("pick prompt %s shares %q with %s (a page of the vendor's site)", oneLine(s.Prompt), s.Run, oneLine(s.URL)))
	}
	return out
}

// pickEcho reads runDir's inventory.json (runFolderInventory) and runs the echo check on c's pick
// prompts: the record and the warnings to give (no inventory; one that can't be read or was
// crawled for another scope, skipped as the report leaves it out). No run folder is no inventory:
// the working folder is never read.
func pickEcho(c *Config, runDir string) (pickChecks, []string) {
	if runDir == "" {
		return echoCheck(c, nil, echoNoRunDir), []string{"no -run-dir: the pick prompts' echo check didn't run (pass the -run-dir sax-check crawl wrote its inventory to)"}
	}
	inv, _, state, _ := runFolderInventory(c, runDir)
	switch state {
	case inventoryNone:
		return echoCheck(c, nil, echoNoInventory), []string{"no inventory in " + runDir + ": the pick prompts' echo check didn't run (sax-check crawl writes one)"}
	case inventoryUnreadable:
		return echoCheck(c, nil, echoUnreadable), []string{"the run folder's inventory.json can't be read: the pick prompts' echo check didn't run"}
	case inventoryOtherScope:
		return echoCheck(c, nil, echoOtherScope), []string{"the run folder's inventory.json was crawled for another scope than vendor.json's now (its content_hash differs): the pick prompts' echo check didn't run; run sax-check crawl again"}
	}
	return echoCheck(c, inv, ""), nil
}

// readPickChecks is runDir's pick-checks.json, nil when there's none or it can't be read.
func readPickChecks(runDir string) *pickChecks {
	// A regular file of at most 1 MiB: never through a symlink, nor blocking on a FIFO.
	b, err := runfiles.ReadRegularMax(runDir, pickChecksFile, 1<<20)
	if err != nil {
		return nil
	}
	var rec pickChecks
	if json.Unmarshal(b, &rec) != nil {
		return nil
	}
	for _, ch := range rec.Checks {
		if !slices.Contains(checkNames, ch) {
			return nil
		}
	}
	// Shared wording comes only from an echo check that ran, once a prompt the record checked, cleaned
	// and bounded as echoCheck writes it.
	if len(rec.Shared) > 0 && (!slices.Contains(rec.Checks, "echo") || rec.EchoSkipped != "") {
		return nil
	}
	seen := map[string]bool{}
	for _, sw := range rec.Shared {
		if seen[sw.Prompt] || !slices.ContainsFunc(rec.Prompts, func(p checkedText) bool { return p.ID == sw.Prompt }) ||
			sw.Run == "" || sw.Run != boundRun(sw.Run) || sw.URL == "" || sw.URL != mcptool.CleanMax(sw.URL, sharedURLMax) {
			return nil
		}
		seen[sw.Prompt] = true
	}
	return &rec
}

// checkPickPrompts reads -inventory (readInventoryFlag), then runs the echo check when the pick
// study may run (pick set, no -no-pick, not -static-only or -report), keeping its record in o, its
// warnings in warns (printed now, but under -estimate-only, which prints every warning itself), and
// printing a note for each prompt that shares wording with a page. Only -inventory's refusal is
// exit 2: the echo check refuses nothing.
func checkPickPrompts(c *Config, o *options, now time.Time, warns *[]string, stderr io.Writer) int {
	if code := readInventoryFlag(c, o, now, warns, stderr); code != 0 {
		return code
	}
	if c.Pick == nil || o.noPick || o.staticOnly || o.reportOnly {
		return 0
	}
	var rec pickChecks
	var ws []string
	if o.inv != nil {
		rec = echoCheck(c, o.inv, "") // -inventory: read, and its scope checked, already
	} else {
		rec, ws = pickEcho(c, o.runDir)
	}
	o.pickChecks = &rec
	for _, w := range ws {
		*warns = append(*warns, w)
		if !o.estimateOnly {
			fmt.Fprintln(stderr, "warning:", w)
		}
	}
	for _, n := range sharedNotes(rec) {
		fmt.Fprintln(stderr, "note:", n)
	}
	return 0
}

// writePickChecks keeps, before the pick step runs, which neutrality checks its prompts passed
// (pick-checks.json), for the report and -report.
func writePickChecks(o options, stopped bool, warn func(string)) {
	if o.pickChecks == nil || stopped {
		return
	}
	if err := writeJSONAtomic(filepath.Join(o.runDir, pickChecksFile), o.pickChecks); err != nil {
		warn(fmt.Sprintf("can't write %s: %v", pickChecksFile, err))
	}
}

// checkedTextsVar carries, to the main command's pick step, the SHA-256 of each prompt text the
// parent checked: the step reads vendor.json again, and a prompt edited since is refused, never
// sent unchecked.
const checkedTextsVar = "SAX_CHECK_PICK_TEXTS"

// checkedTextsEnv is the pick step's checkedTextsVar, none for another step.
func checkedTextsEnv(o options, mode string) []string {
	if mode != modePick || o.pickChecks == nil {
		return nil
	}
	var shas []string
	for _, p := range o.pickChecks.Prompts {
		shas = append(shas, p.SHA256)
	}
	return []string{checkedTextsVar + "=" + strings.Join(shas, ",")}
}

// checkedTextsHold refuses a pick step whose prompts aren't the texts its parent checked (shas,
// from checkedTextsVar; set: the parent passed it, even empty).
func checkedTextsHold(c *Config, mode, shas string, set bool) error {
	if mode != modePick || !set || c.Pick == nil {
		return nil
	}
	ok := strings.Split(shas, ",")
	for _, pr := range pickTexts(c) {
		if !slices.Contains(ok, textSHA(pr.Text)) {
			return fmt.Errorf("pick prompt %s changed after sax-check checked it: run sax-check again", pr.ID)
		}
	}
	return nil
}

// pickTexts are every text the pick study sends, by the prompt ID its runs record: the open
// prompts, and each head-to-head as asked in each order.
func pickTexts(c *Config) []PromptID {
	out := slices.Clone(c.Pick.Prompts)
	for _, h := range c.Pick.HeadToHead {
		orders, _ := h.Orders()
		for _, o := range orders {
			out = append(out, PromptID{ID: h.ID, Text: h.Rendered(o.Order)})
		}
	}
	return out
}
