package main

// The pick prompts' neutrality check (docs/check/config.md#the-pick-study-and-peers): a prompt
// must not hide characters, name the product, or lift a crawled page's wording. The character and
// name checks run in Validate; the echo check runs once the inventory is known (pickEcho).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/results"
)

// promptCharacters is why text holds a character a prompt may not, "" when it holds none: a
// control or format character (zero-width, bidi; tab, newline and carriage return aside), a
// fullwidth or halfwidth form, or a word mixing Latin letters with Cyrillic or Greek ones. sax
// has no NFKC without a dependency, so it refuses these rather than normalizing them.
func promptCharacters(text string) string {
	for _, r := range text {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
		case unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || invisible(r):
			return fmt.Sprintf("a control, format or invisible character (U+%04X)", r)
		case lookalike(r):
			return fmt.Sprintf("a styled look-alike of a letter or digit (U+%04X)", r)
		}
	}
	for _, w := range letterRuns(text) {
		latin, other := false, false
		for _, r := range w {
			latin = latin || unicode.Is(unicode.Latin, r)
			other = other || unicode.Is(unicode.Cyrillic, r) || unicode.Is(unicode.Greek, r)
		}
		if latin && other {
			return fmt.Sprintf("a word that mixes Latin with Cyrillic or Greek letters (%q)", mcptool.CleanMax(w, 80))
		}
	}
	return ""
}

// invisible reports whether r draws nothing though it isn't a format character: variation
// selectors, the combining grapheme joiner, Hangul fillers, the braille blank, line and paragraph
// separators.
func invisible(r rune) bool {
	return r >= 0xFE00 && r <= 0xFE0F || r >= 0xE0100 && r <= 0xE01EF || r == 0x034F || r == 0x115F || r == 0x1160 ||
		r == 0x3164 || r == 0xFFA0 || r == 0x2800 || r == 0x2028 || r == 0x2029
}

// lookalike reports whether r is a styled form of a Latin letter or digit, which spells a name a
// word match misses: fullwidth letters and digits, mathematical alphanumerics, enclosed and
// parenthesized letters and digits, letterlike symbols and Latin presentation forms (ligatures).
// Fullwidth punctuation, which CJK text uses, passes.
func lookalike(r rune) bool {
	return r >= 0xFF10 && r <= 0xFF19 || r >= 0xFF21 && r <= 0xFF3A || r >= 0xFF41 && r <= 0xFF5A ||
		r >= 0x1D400 && r <= 0x1D7FF || r >= 0x2460 && r <= 0x24FF || r >= 0x1F100 && r <= 0x1F1FF ||
		r >= 0x2100 && r <= 0x214F || r >= 0xFB00 && r <= 0xFB06
}

// letterRuns are text's runs of letters and combining marks ("API-сервис" is two).
func letterRuns(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.Is(unicode.Mn, r) })
}

// promptNames is what in text names the product, "" when nothing does: its name, vendor, an alias
// or a domain host (internal/srcscan's matcher: whole words, folded, except an ambiguous name and
// vendor), a two-label domain's first label ("acme" of acme.example; none under ambiguous), and,
// unless ambiguous, a word that is one of those one-word names with its inner punctuation removed
// ("Ac-me"), for names of at least 3 letters and digits. Words are never joined across spaces.
func promptNames(text string, c *Config) string {
	// White space of any kind and length reads as one space, so "Atlas  Pay" is "Atlas Pay".
	text = strings.Join(strings.Fields(text), " ")
	p := srcscan.Product{Name: c.Product, Vendor: c.Vendor, Aliases: c.Aliases, Domains: c.Domains, Ambiguous: c.Ambiguous}
	if hit := srcscan.Mention(p, text); hit != "" {
		return hit
	}
	names := append([]string{c.Product, c.Vendor}, c.Aliases...)
	if !c.Ambiguous {
		labels := domainLabels(c.Domains)
		if hit := srcscan.Mention(srcscan.Product{Aliases: labels}, text); hit != "" {
			return hit
		}
		names = append(names, labels...)
	}
	// A name of at least 3 letters and digits, spelled with punctuation or without its spaces
	// ("Ac-me", "Atlas-Pay", "AtlasPay"): folded, but as written under ambiguous.
	key := lettersAndDigits
	if c.Ambiguous {
		key = keepCase
	}
	var bare []string
	for _, n := range names {
		if k := key(n); len([]rune(k)) >= 3 {
			bare = append(bare, k)
		}
	}
	for _, w := range strings.Fields(text) {
		if slices.Contains(bare, key(w)) {
			return w
		}
	}
	return ""
}

// keepCase is s with everything but its letters and digits removed, its case kept.
func keepCase(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// domainLabels are the first labels of the two-label domains (after a leading www.): acme of
// acme.example. A domain of three or more labels gives none, so acme.github.io never bans github.
func domainLabels(domains []string) []string {
	var out []string
	for _, d := range domains {
		host, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(d)), "/")
		labels := strings.Split(strings.TrimPrefix(host, "www."), ".")
		if len(labels) == 2 && labels[0] != "" && !slices.Contains(out, labels[0]) {
			out = append(out, labels[0])
		}
	}
	return out
}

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

// echoKinds are the kinds of page whose wording a pick prompt may not lift: where the vendor
// describes its buyers and itself.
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
		if !slices.Contains(echoKinds, e.Kind) {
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

// stopWords are English function words: a run of them shared with a page is no lifted wording.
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

// pickChecks is report.json's pick_prompt_checks: which neutrality checks the pick prompts passed
// before the pick study ran, and the inventory the echo check read (its content_hash).
type pickChecks struct {
	Checks               []string      `json:"checks"`
	Prompts              []checkedText `json:"prompts"`
	InventoryContentHash string        `json:"inventory_content_hash,omitempty"`
	// PagesCompared is how many of the inventory's pages the echo check read (home, case study,
	// solution, comparison and pricing pages); InventoryStopped why its crawl ended.
	PagesCompared    int    `json:"pages_compared,omitempty"`
	InventoryStopped string `json:"inventory_stopped,omitempty"`
	// EchoSkipped says why the echo check didn't run, when it didn't.
	EchoSkipped string `json:"echo_skipped,omitempty"`
}

// checkedText is a prompt the checks passed: its ID and its text's SHA-256 (trailing white space
// trimmed), so the report attaches the record only to runs that sent that text.
type checkedText struct {
	ID     string `json:"id"`
	SHA256 string `json:"text_sha256"`
}

func textSHA(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(text, "\n\t\r ")))
	return hex.EncodeToString(sum[:])
}

// covers reports whether rec's prompts include every run's (its ID and the text it sent, a
// research run's suffix aside): a record written for other prompts never describes these runs.
func (rec *pickChecks) covers(runs []*results.Classification) bool {
	for _, c := range runs {
		text := strings.TrimSuffix(strings.TrimRight(c.Text, "\n\t\r "), "\n\n"+measure.ResearchSuffix)
		if !slices.Contains(rec.Prompts, checkedText{ID: c.Prompt, SHA256: textSHA(text)}) {
			return false
		}
	}
	return true
}

// Why the echo check didn't run, as the record says it.
const (
	echoNoRunDir    = "no run folder"
	echoNoInventory = "no inventory"
	echoNoPages     = "the inventory has no home, case study, solution, comparison or pricing page"
)

// checkNames are the checks a record may name.
var checkNames = []string{"characters", "names", "echo"}

// pickChecksFile is where the main command keeps the record when its pick step runs: in the run
// folder, outside pick/, so -report reads it whatever later runs wrote report.json.
const pickChecksFile = "pick-checks.json"

// echoCheck runs the echo check of c's pick prompts against inv (nil: none, with why), and returns
// the record or the refusal (exit 2).
func echoCheck(c *Config, inv *crawl.Inventory, why string) (pickChecks, error) {
	rec := pickChecks{Checks: []string{"characters", "names"}}
	for _, pr := range c.Pick.Prompts {
		rec.Prompts = append(rec.Prompts, checkedText{ID: pr.ID, SHA256: textSHA(pr.Text)})
	}
	if inv == nil {
		rec.EchoSkipped = why
		return rec, nil
	}
	for _, e := range inv.Pages {
		if slices.Contains(echoKinds, e.Kind) {
			rec.PagesCompared++
		}
	}
	if rec.PagesCompared == 0 {
		rec.EchoSkipped = echoNoPages
		return rec, nil
	}
	for _, pr := range c.Pick.Prompts {
		if run, url := promptEcho(pr.Text, inv); run != "" {
			return rec, fmt.Errorf("pick.prompts %s shares %q with a page of the vendor's site (%s, untrusted): write the buyer's situation in your own words",
				pr.ID, mcptool.CleanMax(run, 120), mcptool.CleanMax(url, 80))
		}
	}
	rec.Checks = append(rec.Checks, "echo")
	rec.InventoryContentHash, rec.InventoryStopped = inv.ContentHash, inv.Stopped
	return rec, nil
}

// pickEcho reads runDir's inventory.json and runs the echo check on c's pick prompts: the record,
// the warnings to give (no inventory; one crawled for another scope), or the refusal (exit 2),
// which an inventory that can't be read is too. No run folder is no inventory: the working folder
// is never read.
func pickEcho(c *Config, runDir string) (pickChecks, []string, error) {
	if runDir == "" {
		rec, _ := echoCheck(c, nil, echoNoRunDir)
		return rec, []string{"no -run-dir: the pick prompts' echo check didn't run (pass the -run-dir sax-check crawl wrote its inventory to)"}, nil
	}
	path := filepath.Join(runDir, "inventory.json")
	inv, err := crawl.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		rec, _ := echoCheck(c, nil, echoNoInventory)
		return rec, []string{"no inventory in " + runDir + ": the pick prompts' echo check didn't run (sax-check crawl writes one)"}, nil
	}
	if err != nil {
		return pickChecks{}, nil, fmt.Errorf("the pick prompts' echo check: %v", err)
	}
	rec, err := echoCheck(c, inv, "")
	if err != nil {
		return rec, nil, err
	}
	var ws []string
	if inv.ContentHash != contentHash(c) {
		ws = append(ws, fmt.Sprintf("%s was crawled for another scope than vendor.json's now (its content_hash differs): the echo check read it anyway; run sax-check crawl again", path))
	}
	return rec, ws, nil
}

// readPickChecks is runDir's pick-checks.json, nil when there's none or it can't be read.
func readPickChecks(runDir string) *pickChecks {
	b, err := os.ReadFile(filepath.Join(runDir, pickChecksFile))
	if err != nil || len(b) > 1<<20 {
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
	return &rec
}

// checkPickPrompts reads -inventory (readInventoryFlag), then runs the echo check when the pick study may run (pick set, no -no-pick, not
// -static-only or -report), keeping its record in o and its warnings in warns (printed now, but
// under -estimate-only, which prints every warning itself); a refusal is exit 2.
func checkPickPrompts(c *Config, o *options, now time.Time, warns *[]string, stderr io.Writer) int {
	if code := readInventoryFlag(c, o, now, warns, stderr); code != 0 {
		return code
	}
	if c.Pick == nil || o.noPick || o.staticOnly || o.reportOnly {
		return 0
	}
	var rec pickChecks
	var ws []string
	var err error
	if o.inv != nil {
		rec, err = echoCheck(c, o.inv, "") // -inventory: read, and its scope checked, already
	} else {
		rec, ws, err = pickEcho(c, o.runDir)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	o.pickChecks = &rec
	for _, w := range ws {
		*warns = append(*warns, w)
		if !o.estimateOnly {
			fmt.Fprintln(stderr, "warning:", w)
		}
	}
	return 0
}

// writePickChecks keeps, before the pick step runs, which neutrality checks its prompts passed
// (pick-checks.json), for the report and -report.
func writePickChecks(o options, stopped bool, warn func(string)) {
	if o.pickChecks == nil || stopped {
		return
	}
	if err := writeJSON(filepath.Join(o.runDir, pickChecksFile), o.pickChecks); err != nil {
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
	for _, pr := range c.Pick.Prompts {
		if !slices.Contains(ok, textSHA(pr.Text)) {
			return fmt.Errorf("pick.prompts %s changed after sax-check checked it: run sax-check again", pr.ID)
		}
	}
	return nil
}
