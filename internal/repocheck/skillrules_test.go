package repocheck

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// skillRuleFiles are the files a coding agent reads first when it drives sax: the skills' router
// and each skill. Each opens with the same hard rules, so an agent that reads only one still meets
// them all.
var skillRuleFiles = []string{
	"skills/README.md",
	"skills/sax/SKILL.md",
	"skills/sax-setup/SKILL.md",
	"skills/sax-fix/SKILL.md",
	"skills/sax-author/SKILL.md",
}

// TestSkillsHardRules: every skill file's first second-level section is "## Hard rules", and the
// section (to the next second-level heading) is the same, word for word, in all of them.
func TestSkillsHardRules(t *testing.T) {
	chdirRoot(t)
	var want, wantFrom string
	for _, name := range skillRuleFiles {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		block, ok := hardRules(string(b))
		if !ok {
			t.Errorf("%s: its first section isn't \"## Hard rules\" followed by another \"## \" section", name)
			continue
		}
		if want == "" {
			want, wantFrom = block, name
			continue
		}
		if block != want {
			t.Errorf("%s: its \"## Hard rules\" differs from %s's: keep the block the same in %s", name, wantFrom, strings.Join(skillRuleFiles, ", "))
		}
	}
}

// hardRules is text's first second-level section when it is "## Hard rules", up to the next
// second-level heading, with the section after it required.
func hardRules(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	start := -1
	for i, l := range lines {
		if !strings.HasPrefix(l, "## ") {
			continue
		}
		if start < 0 {
			if l != "## Hard rules" {
				return "", false
			}
			start = i
			continue
		}
		return strings.TrimSpace(strings.Join(lines[start:i], "\n")), true
	}
	return "", false
}

// TestSkillsFreeListPaysNothing: the commands the skills call free never call a paid judge.
// -rejudge (sax report --regrade) and validate --accept judge again where a judged outcome's
// evidence or criteria changed, so they're asked first, never on the Free list.
func TestSkillsFreeListPaysNothing(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("skills/README.md")
	if err != nil {
		t.Fatal(err)
	}
	var free string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "- **Free:**") {
			free = l
		}
	}
	if free == "" {
		t.Fatal("skills/README.md has no Free bullet")
	}
	c7, err := os.ReadFile("context7.json")
	if err != nil {
		t.Fatal(err)
	}
	var c7free string
	for _, s := range strings.Split(string(c7), `"`) {
		if strings.HasPrefix(s, "Free commands:") {
			c7free, _, _ = strings.Cut(s, " spends money")
		}
	}
	if c7free == "" {
		t.Fatal("context7.json has no Free commands rule")
	}
	for name, text := range map[string]string{"skills/README.md": free, "context7.json": c7free} {
		if strings.Contains(text, "with or without `-rejudge`") || strings.Contains(text, "with or without -rejudge") {
			t.Errorf("%s lists -rejudge as free", name)
		}
	}
	if !strings.Contains(free, "`sax validate` (without `--live`, `--judges` or `--accept`)") {
		t.Error("skills/README.md's Free bullet doesn't keep validate --accept out of it")
	}
}

// TestSkillsPickRegradeIsPaid: sax report <pick folder> --regrade lowers to the pick study's
// reclassify, a classifier run with an estimate and a cap, so the hard rules never class every
// --regrade among the commands that take no --max-usd.
func TestSkillsPickRegradeIsPaid(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile(skillRuleFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	block, ok := hardRules(string(b))
	if !ok {
		t.Fatal("skills/README.md has no Hard rules")
	}
	if !strings.Contains(block, "`sax report --regrade` on a check's folder or with `--case`") {
		t.Error("the Hard rules class sax report --regrade as taking no --max-usd without naming which folders")
	}
	if !strings.Contains(block, "`sax report <pick folder> --regrade`") || !strings.Contains(block, "the person's `--max-usd`") {
		t.Error("the Hard rules don't say a pick folder's --regrade needs its estimate and the person's --max-usd")
	}
}

// TestSkillsCapSentenceNamesCursor: each skill sentence saying the cap counts calls as
// the proxy meters them also says Cursor's count as Cursor reports them (the proxy doesn't meter
// them: docs/guarantees.md, "The limits, in short").
func TestSkillsCapSentenceNamesCursor(t *testing.T) {
	chdirRoot(t)
	for _, f := range skillRuleFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(strings.Fields(string(b)), " ")
		n, c := strings.Count(text, "as the proxy meters them"), strings.Count(text, "Cursor's as Cursor reports them")
		if n > c {
			t.Errorf("%s: %d sentences say the cap counts calls as the proxy meters them, %d say Cursor's count as Cursor reports them", f, n, c)
		}
	}
}

// TestSkillHostedStatusContract: the hosted skill asks hosted's status for the product's domain,
// treats either daily limit as unavailable and keeps the caller's wait, sends a keyless start's key
// prefix, and rereads a finished test whose read has warnings.
func TestSkillHostedStatusContract(t *testing.T) {
	chdirRoot(t)
	read := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	skill, names := read("skills/sax/SKILL.md"), read("skills/sax/names.md")
	for _, c := range []struct{ file, text, want string }{
		{"skills/sax/SKILL.md", skill, `--data-urlencode "domain=<product URL>"`},
		{"skills/sax/SKILL.md", skill, "domain_can_start"},
		{"skills/sax/SKILL.md", skill, "caller_retry_after"},
		{"skills/sax/SKILL.md", skill, "`key_prefix`"},
		{"skills/sax/SKILL.md", skill, "`warnings`"},
		{"skills/sax/names.md", names, "`GET /v1/status?domain=<product URL>`"},
		{"skills/sax/names.md", names, "caller_retry_after"},
		{"skills/sax/names.md", names, "`key_prefix`"},
		{"skills/sax/names.md", names, "`warnings`"},
		{"skills/sax/SKILL.md", skill, "never from memory"},
		{"skills/sax/SKILL.md", skill, "free tests left today from this network"},
		{"skills/sax/names.md", names, "never from memory"},
	} {
		if !strings.Contains(c.text, c.want) {
			t.Errorf("%s doesn't say %s", c.file, c.want)
		}
	}
	// Unavailable on either daily limit wherever the skill decides it.
	if n := strings.Count(skill, "`caller_can_start` or `domain_can_start` false") + strings.Count(skill, "`caller_can_start` or `domain_can_start` is false"); n < 2 {
		t.Errorf("skills/sax/SKILL.md decides hosted availability on both daily limits in %d places, want at least 2", n)
	}
	// The daily limits change: no skill states one as a number.
	num := regexp.MustCompile(`\b\d+ (free )?tests? a day|\b\d+ a day from`)
	for _, f := range []string{"skills/sax/SKILL.md", "skills/sax/names.md", "skills/sax/findings.md", "skills/sax/local.md"} {
		if m := num.FindString(read(f)); m != "" {
			t.Errorf("%s states a daily limit as a number (%q): state it only as hosted-status gives it", f, m)
		}
	}
}

// TestSkillPlanCardBeforeConsent: the hosted skill shows the whole plan card as its own text before
// any question, with a question tool too, and asks consent only after it was shown.
func TestSkillPlanCardBeforeConsent(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("skills/sax/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	skill := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"Print the plan card in chat, in full, as visible chat text before any of this step's questions",
		"This holds with a question tool too.",
		"only once step 3's full card",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("skills/sax/SKILL.md doesn't say %q", want)
		}
	}
	if strings.Contains(skill, "one-line title per task") {
		t.Errorf("skills/sax/SKILL.md's card shows task titles only: it shows each task's text")
	}
}

// TestSkillKeylessWords: the hosted skill writes keyless use's readiness in the agreed words, the same as hosted's
// report, and never as a pass.
func TestSkillKeylessWords(t *testing.T) {
	chdirRoot(t)
	read := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	names, findings := read("skills/sax/names.md"), read("skills/sax/findings.md")
	for _, c := range []struct{ file, text, want string }{
		{"skills/sax/names.md", names, `"Use, without a key: N of M agent runs did everything up to the key. K got stuck before it. J couldn't be told."`},
		{"skills/sax/names.md", names, `"Got to the key"`},
		{"skills/sax/names.md", names, `"Stuck before the key: <why>"`},
		{"skills/sax/names.md", names, `"Can't tell"`},
		{"skills/sax/names.md", names, `"Whether the calls work: agents had no working key. A test key would check this."`},
		{"skills/sax/findings.md", findings, `"Use, without a key: N of M agent runs did everything up to the key. K got stuck before it. J couldn't be told."`},
		{"skills/sax/findings.md", findings, `"Whether the calls work: agents had no working key. A test key would check this."`},
		{"skills/sax/findings.md", findings, "Never call getting to the key a pass"},
	} {
		if !strings.Contains(c.text, c.want) {
			t.Errorf("%s doesn't say %s", c.file, c.want)
		}
	}
}

// TestSkillKeyUploadAndSummaryVisible: a keyed run prints key_upload_command visibly and pauses for
// the upload before polling, and step 6 prints the summary and report link visibly before step 7's
// question tool, so harnesses that collapse active-turn narration don't hide either from the person.
func TestSkillKeyUploadAndSummaryVisible(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("skills/sax/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	skill := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"do not start polling yet: print the command in chat as visible chat text",
		`immediately ask "Key upload"`,
		"print a short summary in chat as visible chat text before calling step 7's question tool",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("skills/sax/SKILL.md doesn't say %q", want)
		}
	}
}

// TestSkillReportCleanAndRanked: pins the report, polling and hosted-summary guardrails in
// SKILL.md, findings.md and names.md: needs_key for key-free tasks, printing hosted's
// summary.brief and following summary.takeaway.finding / kind, plain-English <=90-char finding
// titles without effort guesses, skipped-docs agent quirks out of vendor findings (except
// retired/legacy endpoints), keyless API-goal honesty, and recurring polling progress updates.
func TestSkillReportCleanAndRanked(t *testing.T) {
	chdirRoot(t)
	read := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	skill, findings, names := read("skills/sax/SKILL.md"), read("skills/sax/findings.md"), read("skills/sax/names.md")
	for _, c := range []struct{ file, text, want string }{
		{"skills/sax/findings.md", findings, "A test agent skipping clear, reachable docs is not a vendor-facing finding and never a top fix"},
		{"skills/sax/findings.md", findings, "don't relabel it `unsure` to keep it"},
		{"skills/sax/findings.md", findings, "when the agent called a retired, renamed or legacy host, endpoint or version"},
		{"skills/sax/findings.md", findings, "Lead with the finding `summary.takeaway` names (`takeaway.finding`"},
		{"skills/sax/findings.md", findings, "whose `ready_up_to_auth.failed_parts` has a part other than `docs.read` above `0`"},
		{"skills/sax/findings.md", findings, "Keep every finding `title` **90 characters or fewer**"},
		{"skills/sax/findings.md", findings, "Omit `suggestion.effort`"},
		{"skills/sax/findings.md", findings, "Fallback (when no hosted test ran, or `post-findings` failed or isn't open):"},
		{"skills/sax/findings.md", findings, "follow `summary.takeaway` even when it names an observation"},
		{"skills/sax/findings.md", findings, "hosted's `summary.brief` (printed exactly as returned) and the whole `ready-up-to-auth` sentence"},
		{"skills/sax/findings.md", findings, "open with hosted's `summary.brief` verbatim"},
		{"skills/sax/findings.md", findings, "Your API workflow goal wasn't fully tested: agents had no working key."},
		{"skills/sax/findings.md", findings, "every other `confirmed` run finding with fault `vendor` or `unsure`"},
		{"skills/sax/findings.md", findings, "No confirmed top fix from keyless checks"},
		{"skills/sax/findings.md", findings, "exempt from the zero-count rule and is always written whole"},
		{"skills/sax/findings.md", findings, "**Limits and next check**"},
		{"skills/sax/names.md", names, "write counts in plain words with non-zero outcomes only"},
		{"skills/sax/names.md", names, "`worth-checking`"},
		{"skills/sax/names.md", names, "`summary.takeaway.finding`"},
		{"skills/sax/names.md", names, "`needs_key`"},
		{"skills/sax/names.md", names, "`reached_api`"},
		{"skills/sax/names.md", names, "`not_graded_reasons`"},
		{"skills/sax/SKILL.md", skill, `"needs_key": false`},
		{"skills/sax/SKILL.md", skill, "ask plainly in chat rather than putting a dummy option"},
		{"skills/sax/SKILL.md", skill, "again after every ~3 minutes without a change, naming what's still running"},
		{"skills/sax/SKILL.md", skill, "call `post-findings` using `write_token` from the temp file and read its returned `summary`"},
		{"skills/sax/SKILL.md", skill, "Then write `sax/report.md`"},
		{"skills/sax/SKILL.md", skill, "open with hosted's `summary.brief` verbatim"},
		{"skills/sax/SKILL.md", skill, "takeaway is `worth_checking`"},
		{"skills/sax/SKILL.md", skill, "`pending` with no findings written"},
		{"skills/sax/SKILL.md", skill, "`cases[].not_graded_reasons`"},
	} {
		if !strings.Contains(c.text, c.want) {
			t.Errorf("%s doesn't say %q", c.file, c.want)
		}
	}
	for _, c := range []struct{ file, text, forbid string }{
		{"skills/sax/SKILL.md", skill, "On a read with no new stage, print nothing"},
		{"skills/sax/SKILL.md", skill, `ending with "Say stop to end here"`},
		{"skills/sax/SKILL.md", skill, `Hosted ran; rank 1 is "Worth checking"`},
		{"skills/sax/findings.md", findings, "Only `vendor` and `agent` are about the product"},
		{"skills/sax/findings.md", findings, "What more would show"},
		{"skills/sax/findings.md", findings, "A `pick` finding can be the top fix only when"},
		{"skills/sax/findings.md", findings, "only public discovery and pick ran so far"},
		{"skills/sax/findings.md", findings, `"effort":`},
		{"skills/sax/names.md", names, "Quote the report's own words"},
	} {
		if strings.Contains(c.text, c.forbid) {
			t.Errorf("%s still contains removed rule %q", c.file, c.forbid)
		}
	}

	// Verify the JSON example in findings.md follows its own plain-English headline and no-effort rules.
	raw, err := os.ReadFile("skills/sax/findings.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)```json\\n(.*?)\\n```").FindSubmatch(raw)
	if m == nil {
		t.Fatal("skills/sax/findings.md has no json example block")
	}
	var sample struct {
		Findings []struct {
			ID         string         `json:"id"`
			Title      string         `json:"title"`
			Suggestion map[string]any `json:"suggestion"`
		} `json:"findings"`
	}
	if err := json.Unmarshal(m[1], &sample); err != nil {
		t.Fatalf("skills/sax/findings.md json example invalid: %v", err)
	}
	if len(sample.Findings) == 0 {
		t.Fatal("skills/sax/findings.md json example has no findings")
	}
	jargon := regexp.MustCompile(`https?://|\b(GET|POST|PUT|DELETE|PATCH)\s+/|\bHTTP\s+\d{3}\b|\bError\s+\d{3,}\b|\b(find|pick|use)/[a-z0-9_-]+|[a-zA-Z0-9_-]+\.(txt|json|yaml|yml|md|go|py|js|ts)\b|Python-urllib`)
	for _, f := range sample.Findings {
		if n := utf8.RuneCountInString(f.Title); n > 90 {
			t.Errorf("findings.md sample %s title is %d chars (>90): %q", f.ID, n, f.Title)
		}
		if bad := jargon.FindString(f.Title); bad != "" {
			t.Errorf("findings.md sample %s title contains jargon %q: %q", f.ID, bad, f.Title)
		}
		if _, hasEffort := f.Suggestion["effort"]; hasEffort {
			t.Errorf("findings.md sample %s includes suggestion.effort (should be omitted)", f.ID)
		}
	}
}

// TestSkillTestKeyRecommended: with no key set, the hosted skill recommends a test key, asks everyone, says what the
// choice attests, and offers a keyed test again after a keyless one.
func TestSkillTestKeyRecommended(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("skills/sax/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	skill := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"**A. Yes, I have one ready** (recommended",
		"ask everyone, not only engineers",
		"They may create, change and delete things in its account.",
		"Only the person's own A starts a keyed test",
		"A production key, or one they're unsure about, is never used in the free test",
		"**Test again with a test key**",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("skills/sax/SKILL.md doesn't say %q", want)
		}
	}
	if strings.Contains(skill, "**A. No key** (recommended") {
		t.Error("skills/sax/SKILL.md recommends no key")
	}
}

// TestSkillKeyPaste runs names.md's key-paste command as written against a stand-in for the upload link: it sends the
// pasted key as the service's body, and prints nothing of it.
func TestSkillKeyPaste(t *testing.T) {
	for _, tool := range []string{"bash", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s isn't installed", tool)
		}
	}
	chdirRoot(t)
	b, err := os.ReadFile("skills/sax/names.md")
	if err != nil {
		t.Fatal(err)
	}
	command := regexp.MustCompile(`(?m)^bash -c 'read -rsp .*$`).FindString(string(b))
	if strings.Count(command, "<key_upload_url>") != 1 {
		t.Fatalf("skills/sax/names.md has no key-paste command with one <key_upload_url>: %q", command)
	}
	var method, contentType, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		method, contentType, body = r.Method, r.Header.Get("Content-Type"), string(got)
		_, _ = io.WriteString(w, `{"sealed":true}`)
	}))
	defer srv.Close()
	key := strings.Join([]string{"made", "up", "test", "value", "%s", "100%"}, "-")
	cmd := exec.Command("bash", "-c", strings.Replace(command, "<key_upload_url>", srv.URL+"/keys/a/b", 1))
	cmd.Stdin = strings.NewReader(key + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("key-paste: %v\n%s", err, out)
	}
	if want := `{"class":"test","value":"` + key + `"}`; method != http.MethodPut || contentType != "application/json" || body != want {
		t.Errorf("key-paste sent %s %q %q, want PUT application/json %q", method, contentType, body, want)
	}
	if strings.Contains(string(out), key) || !strings.Contains(string(out), `"sealed":true`) {
		t.Errorf("key-paste printed %q, want the service's answer and never the key", out)
	}
}
