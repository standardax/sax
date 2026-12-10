package sax

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
)

// revRE is the suite's git revision in the summary's header, which changes with every commit;
// saxRevRE, sax's own revision there.
var (
	revRE    = regexp.MustCompile(`suite rev [0-9a-f]+(-dirty)?`)
	saxRevRE = regexp.MustCompile(`\bsax (\(unknown revision\)|[0-9a-f]{8}(\+dirty)?|v\d+\.\d+\.\d+\S*)`)
)

func summaryOf(t *testing.T, s *Suite, o ManifestOptions) string {
	t.Helper()
	if o.SuiteDir == "" {
		o.SuiteDir = "."
	}
	var b bytes.Buffer
	if err := Manifest(&b, s, nil, o); err != nil {
		t.Fatal(err)
	}
	return saxRevRE.ReplaceAllString(revRE.ReplaceAllString(b.String(), "suite rev REV"), "sax REV")
}

func TestManifestSummaryFixture(t *testing.T) {
	got := summaryOf(t, mfSuite(), ManifestOptions{})
	golden(t, "manifest/fixture-summary.golden", got)
	for _, want := range []string{"Scope & safeguards", "    Requirements", "    Checks\n", "☐ ", " (AI)\n", "Metrics       orders"} {
		if !strings.Contains(got, want) {
			t.Errorf("the summary lacks %q", want)
		}
	}
	if strings.Contains(got, "do-not-print") || strings.Contains(got, "manifest_test.go:") {
		t.Error("the summary shows an environment value or a line number")
	}
	for _, line := range strings.Split(got, "\n") {
		if w := len([]rune(line)); w > manifest.TextWidth && !strings.Contains(line, "/") {
			t.Errorf("a line of %d columns: %q", w, line)
		}
	}
	ascii := summaryOf(t, mfSuite(), ManifestOptions{ASCII: true})
	golden(t, "manifest/fixture-summary-ascii.golden", ascii)
	for _, r := range ascii {
		if r > 127 {
			t.Fatalf("the ASCII summary holds %q", r)
		}
	}
}

// The box summarizes what cases share once and says which cases the rest are for.
func TestManifestTouches(t *testing.T) {
	api := Host("api.example.com")
	prod := Host("api.prod.example")
	key := Credential{Name: "k", Secrets: map[string]string{"t": "K"}, Scope: []Pattern{api.Any()}, Placement: map[string][]string{"t": {"header:Authorization"}}}
	oauth := Credential{Name: "o", Secrets: map[string]string{"id": "I", "secret": "S"}, Scope: []Pattern{api.Path("/v2/*")},
		Flow: ClientCredentials{TokenURL: api.Path("/token"), PassTokens: true}, Live: true, Placement: map[string][]string{"id": {"header:Authorization"}, "secret": {"header:Authorization"}}}
	noProd := Block("production", "*", prod.Any().Except(prod.Path("/docs/*"), Host("cdn.example").Path("/x")))
	noDelete := Block("deletes", "DELETE", api.Any())
	mk := func(id string, limits Limits, creds []Credential, guards ...Guard) Case {
		return Case{ID: id, Summary: id, World: World{Credentials: creds, Guards: guards}, Limits: limits,
			Wordings: []Wording{{ID: "w", Text: "Do it."}},
			Drive:    func(d *Driver) { d.Start(Give(creds...)) },
			Check:    func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}
	}
	s := NewSuite(Product{Name: "P"}, Cases(
		mk("a", Limits{Turns: 1, USD: 2, Timeout: 10 * time.Minute}, []Credential{key}, noProd),
		mk("b", Limits{Turns: 1, USD: 2, Timeout: 10 * time.Minute}, []Credential{key, oauth}, noProd, noDelete),
	))
	got := summaryOf(t, s, ManifestOptions{})
	for _, want := range []string{
		"  Credentials   k: static key → api.example.com/* only\n",
		"                o: OAuth client credentials → api.example.com/v2/* only (b)\n",
		"  Blocked       production: api.prod.example/*, except /docs/*, cdn.example/x\n",
		"                deletes: DELETE api.example.com/* (b)\n",
		"  Caps per run  1 turn · $2 agent spend · 10 min · no vendor spend\n",
		"  LIVE          o: real money or real data; runs only with -allow-live\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the box lacks %q:\n%s", want, got)
		}
	}
	// Two different notes on what the agent sees aren't summarized as one.
	if strings.Contains(got, "(the agent sees placeholders, never the real secret)") {
		t.Errorf("one note for two kinds of credential:\n%s", got)
	}

	// Caps that differ are listed per case, aligned.
	s2 := NewSuite(Product{Name: "P"}, Cases(
		mk("short", Limits{Turns: 1, VendorUSD: 3, CaseVendorUSD: 12, Charges: []Charge{{Method: "POST", To: api.Path("/send"), USD: 1}}}, []Credential{key}),
		mk("a-longer-id", Limits{Timeout: 90 * time.Minute}, []Credential{key}),
	))
	got = summaryOf(t, s2, ManifestOptions{})
	for _, want := range []string{
		"  Caps per run  short       1 turn · vendor $3, $12 per folder\n",
		"                a-longer-id 1 h 30 min · no vendor spend\n",
		"  Vendor prices $1 per POST to api.example.com/send (short)\n",
		"  Blocked       nothing: no guards\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the box lacks %q:\n%s", want, got)
		}
	}
}

// diffOf is the diff of two versions of a suite, as manifests.
func diffOf(old, cur *Suite) manifest.Diff {
	return manifest.Compare(buildManifest(old, nil, ManifestOptions{SuiteDir: "."}), buildManifest(cur, nil, ManifestOptions{SuiteDir: "."}))
}

func changeTexts(cs []manifest.Change) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString(c.Mark + " " + c.Text + "\n")
	}
	return b.String()
}

func TestManifestDiffClassifier(t *testing.T) {
	api := Host("api.example.com")
	type v struct {
		scope   []Pattern
		live    bool
		guards  []Guard
		turns   int
		wording string
		check   string
		name    string
		peers   []Peer
	}
	mk := func(x v) *Suite {
		cred := Credential{Name: "k", Secrets: map[string]string{"t": "K"}, Scope: x.scope, Live: x.live, Placement: map[string][]string{"t": {"header:Authorization"}}}
		c := Case{ID: "use/a", Summary: "Does a", World: World{Credentials: []Credential{cred}, Guards: x.guards},
			Limits: Limits{Turns: x.turns}, Wordings: []Wording{{ID: "w", Text: x.wording}},
			Drive: func(d *Driver) { d.Start(Give(cred)) },
			Check: func(t *T, r *Record) { t.Require(r.Requests().Method(x.check).Exists().As(x.name)) }}
		return NewSuite(Product{Name: "P"}, Cases(c), PickStudies(PickStudy{ID: "pick/p", Segment: "s", Peers: x.peers,
			Prompts: []Wording{{ID: "q", Text: "Which one?"}}}))
	}
	base := v{scope: []Pattern{api.Path("/v1/*")}, guards: []Guard{Block("prod", "*", Host("prod.example").Any()),
		Block("deletes", "DELETE", api.Any())}, turns: 2, wording: "Do it by ground.", check: "POST", name: "posted",
		peers: []Peer{{Name: "X"}, {Name: "Y"}}}
	if d := diffOf(mk(base), mk(base)); len(d.Flagged)+len(d.Changed) > 0 {
		t.Fatalf("no change, yet: %+v", d)
	}

	cur := base
	cur.scope = []Pattern{api.Path("/v1/*"), api.Path("/admin/*")}
	cur.live = true
	cur.guards = []Guard{Block("prod", "*", Host("prod.example").Any().Except(Host("prod.example").Path("/docs/*")))}
	cur.turns = 3
	cur.wording = "Do it by air."
	cur.name = "sent a POST"
	cur.peers = []Peer{{Name: "X"}, {Name: "Z"}}
	d := diffOf(mk(base), mk(cur))
	flagged := changeTexts(d.Flagged)
	for _, want := range []string{
		"! use/a: credential k scope widened: + api.example.com/admin/*\n",
		"! use/a: credential k is now LIVE\n",
		"! use/a: guard \"prod\" now lets through prod.example/docs/*\n",
		"! use/a: guard \"deletes\" removed (it blocked api.example.com/*)\n",
	} {
		if !strings.Contains(flagged, want) {
			t.Errorf("flagged lacks %q:\n%s", want, flagged)
		}
	}
	changed := changeTexts(d.Changed)
	for _, want := range []string{
		"~ use/a caps: turns 2 → 3\n",
		"~ use/a wording w: \"ground.\" → \"air.\"\n",
		"~ use/a: check \"posted\" renamed \"sent a POST\"\n",
		"+ pick/p: peer Z\n",
		"- pick/p: peer Y\n",
	} {
		if !strings.Contains(changed, want) {
			t.Errorf("changed lacks %q:\n%s", want, changed)
		}
	}

	// A narrower scope and a new guard aren't flagged; a check that checks something else under
	// the same name is a change, not a rename.
	narrow := base
	narrow.scope = nil
	narrow.guards = append(base.guards, Block("refunds", "POST", api.Path("/refunds")))
	narrow.check = "PUT"
	d = diffOf(mk(base), mk(narrow))
	if len(d.Flagged) > 0 {
		t.Errorf("flagged a narrowing: %s", changeTexts(d.Flagged))
	}
	changed = changeTexts(d.Changed)
	for _, want := range []string{"- use/a: credential k scope narrowed: no longer api.example.com/v1/*\n",
		"+ use/a: guard refunds: POST api.example.com/refunds\n", "~ use/a: \"posted\" checks something else now (manifest -v)\n"} {
		if !strings.Contains(changed, want) {
			t.Errorf("changed lacks %q:\n%s", want, changed)
		}
	}

	// A case renamed (same summary) is a rename; another case is added.
	om, cm := buildManifest(mk(base), nil, ManifestOptions{SuiteDir: "."}), buildManifest(mk(base), nil, ManifestOptions{SuiteDir: "."})
	cm.Cases[0].ID = "use/b"
	extra := cm.Cases[0]
	extra.ID, extra.Summary, extra.Wordings = "use/c", "Does c", []manifest.Wording{{ID: "w", Text: "Other."}}
	cm.Cases = append(cm.Cases, extra)
	d = manifest.Compare(om, cm)
	changed, flagged = changeTexts(d.Changed), changeTexts(d.Flagged)
	if !strings.Contains(changed, "~ case use/a renamed use/b\n") || !strings.Contains(changed, "+ case use/c: Does c\n") ||
		!strings.Contains(flagged, "! use/c: credential k: static key, read t from K, used on api.example.com/v1/*\n") {
		t.Errorf("renamed and added cases:\n%s%s", flagged, changed)
	}
}

// A made-up older version of the fixture, diffed against today's, as -diff prints it.
func TestManifestDiffGolden(t *testing.T) {
	old := mfSuite()
	c := &old.cases[0]
	c.World.Credentials = []Credential{{Name: "shop", Secrets: map[string]string{"api_key": "SHOP_TEST_KEY"},
		AgentEnv: map[string]string{"api_key": "SHOP_API_KEY"}, Scope: []Pattern{mfAPI.Path("/v1/*")}, Placement: map[string][]string{"api_key": {"header:Authorization"}}}}
	c.World.Guards = append(c.World.Guards, Block("refunds", "POST", mfAPI.Path("/v1/refunds")))
	c.Limits.Turns = 2
	c.Wordings = []Wording{{ID: "precise", Text: `Create a test order for customer {{.customer}} with the Shop API (key in {{env "shop"}}) and save its ID to order-id.txt.`},
		{ID: "terse", Text: "Order something."}}
	old.picks[0].Peers = append(old.picks[0].Peers, Peer{Name: "Gone Shop"})
	old.picks[0].Prompts = []Wording{{ID: "cart", Text: "Which shop API should I pick?"}}
	om := buildManifest(old, nil, ManifestOptions{SuiteDir: "."})
	om.SuiteRev = "b4c5d6e"
	file := filepath.Join(t.TempDir(), "old.json")
	b, _ := json.Marshal(om)
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Manifest(&out, mfSuite(), nil, ManifestOptions{SuiteDir: ".", Diff: file}); err != nil {
		t.Fatal(err)
	}
	golden(t, "manifest/diff.golden", strings.ReplaceAll(out.String(), file, "old.json"))
	got := out.String()
	if fi, ch := strings.Index(got, "Flagged"), strings.Index(got, "Changed"); fi < 0 || ch < fi {
		t.Errorf("flagged changes don't come first:\n%s", got)
	}
}

// accept prints what changed since the last acceptance and records the case in sax.manifest.json.
func TestAcceptPrintsTheDiff(t *testing.T) {
	suiteDir := gitRepoDir(t) // git commits in it below
	mk := func(wording string) *Suite {
		c := Case{ID: "docs/question", Summary: "Answers a docs question", Wordings: []Wording{{ID: "w", Text: wording}},
			Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Require(Judge("The reply explains the plans.")) }}
		other := Case{ID: "docs/other", Summary: "Another", Wordings: []Wording{{ID: "w", Text: "Hi."}},
			Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) { t.Require(Judge("Fine.")) }}
		return NewSuite(Product{Name: "P"}, Cases(c, other), Verdicts(Decide, Decide))
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	if err := accept(&out, mk("Which plan should I use for my team?").lower(), "docs/question", writeAcceptRun(t, "docs/question", "r1", true, ""), suiteDir, now, acceptJudge(t)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no earlier acceptance to compare with") {
		t.Errorf("first accept: %s", out.String())
	}
	snap, err := manifest.ReadSnapshot(suiteDir)
	if err != nil || snap == nil || len(snap.Cases) != 1 || snap.Cases[0].ID != "docs/question" {
		t.Fatalf("the snapshot holds the accepted case only: %+v %v", snap, err)
	}
	out.Reset()
	if err := accept(&out, mk("Which plan should I use for a team of five?").lower(), "docs/question", writeAcceptRun(t, "docs/question", "r2", true, ""), suiteDir, now, acceptJudge(t)); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, `~ docs/question wording w: "my team?" → "a team of five?"`) ||
		strings.Index(got, "changes since") > strings.Index(got, "accepted run r2") {
		t.Errorf("second accept doesn't print the diff first:\n%s", got)
	}
	snap, _ = manifest.ReadSnapshot(suiteDir)
	if snap.Cases[0].VerifiedBy != "accepted run r2 (2026-12-04)" {
		t.Errorf("the snapshot's case isn't verified by the run accepted: %q", snap.Cases[0].VerifiedBy)
	}
	// -diff accepted reads it; the summary's first line names it.
	var d bytes.Buffer
	if err := Manifest(&d, mk("Which plan should I use for a team of five?"), nil, ManifestOptions{SuiteDir: suiteDir, Diff: "accepted"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.String(), "+ case docs/other: Another") {
		t.Errorf("a case never accepted reads as added:\n%s", d.String())
	}
	// A git revision's sax.manifest.json.
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", suiteDir, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false",
			"-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.fsmonitor=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "sax.manifest.json")
	git("commit", "-q", "-m", "accepted")
	d.Reset()
	if err := Manifest(&d, mk("Which plan should I use for my team?"), nil, ManifestOptions{SuiteDir: suiteDir, Diff: "HEAD"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.String(), "changes since HEAD's sax.manifest.json") || !strings.Contains(d.String(), `"a team of five?" → "my team?"`) {
		t.Errorf("-diff HEAD:\n%s", d.String())
	}

	// With -case, the other cases aren't compared.
	d.Reset()
	s3 := mk("Which plan should I use for my team?")
	if err := Manifest(&d, s3, s3.cases[1:], ManifestOptions{SuiteDir: suiteDir, Diff: "accepted", CasesOnly: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.String(), "docs/question") {
		t.Errorf("-case docs/other compared docs/question:\n%s", d.String())
	}
	if err := Manifest(&d, mk("x"), nil, ManifestOptions{SuiteDir: t.TempDir(), Diff: "accepted"}); err == nil || !strings.Contains(err.Error(), "nothing accepted yet") {
		t.Errorf("no snapshot: %v", err)
	}
	if err := Manifest(&d, mk("x"), nil, ManifestOptions{SuiteDir: suiteDir, Diff: "--output=/tmp/x"}); err == nil {
		t.Error("an option passed to git as a revision")
	}
}

// The case's hash leaves the summary's structured fields out, so acceptances made before them
// stay current.
func TestCaseHashIgnoresStructuredFields(t *testing.T) {
	s := mfSuite()
	m := buildCaseManifest(s, s.cases[0], ".", nil, nil, nil)
	if m.CredentialSpecs == nil || m.LimitSpec == nil || m.VerifiedBy == "" {
		t.Fatal("the structured fields aren't filled")
	}
	m.StripLocations()
	b, _ := json.Marshal(m)
	for _, k := range []string{"credential_specs", "guard_specs", "limit_spec", "verified_by", "follow_ups", "drive_branches", "unread_branches", "source_read"} {
		if bytes.Contains(b, []byte(`"`+k+`"`)) {
			t.Errorf("the hashed manifest holds %s", k)
		}
	}
}

// Drive's follow-ups are read from the source: a plain if whose condition a suite function's
// doc comment words, else counted.
func TestDriveFollowUps(t *testing.T) {
	dir := t.TempDir()
	src := `package s

import "github.com/standardax/sax"

// asked holds when the reply asks which level to use: a question naming one.
func asked(s string) bool { return len(s) > 0 }

func other(s string) bool { for range s { return true }; return false }

var A = sax.Case{
	ID: "use/a",
	Drive: func(d *sax.Driver) {
		s := d.Start()
		if asked(s.Last().Text) {
			s.Hint("Use ground.", sax.Named("clarify"))
		}
		if !asked(s.Last().Text) {
			s.Say("Go on.")
		}
		if other(s.Last().Text) {
			s.Say("Something else.")
		}
		for i := 0; i < 2; i++ {
			s.Ask("Again?")
		}
	},
}
`
	if err := os.WriteFile(filepath.Join(dir, "s.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := srcscan.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ups, unread := p.DriveFollowUps(p.CaseByID("use/a"))
	if len(ups) != 2 || unread != 2 {
		t.Fatalf("follow-ups %+v, unread %d", ups, unread)
	}
	if ups[0].When != "if the reply asks which level to use" || ups[0].Kind != "hint" || ups[0].Text != "Use ground." || ups[0].Where != "s.go:14" {
		t.Errorf("first: %+v", ups[0])
	}
	if ups[1].When != "unless the reply asks which level to use" || ups[1].Kind != "say" {
		t.Errorf("second: %+v", ups[1])
	}
}

// A manifest holding something shaped like a key is refused before the lock is written.
func TestAcceptRefusesASecretShapedManifest(t *testing.T) {
	suiteDir := t.TempDir()
	c := Case{ID: "docs/q", Summary: "Asks", Wordings: []Wording{{ID: "w", Text: "Use the key " + "sk_" + "live_" + "notarealkey0000 to pay."}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) { t.Require(Judge("Fine.")) }}
	s := NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Decide, Decide))
	var out bytes.Buffer
	err := accept(&out, s.lower(), "docs/q", writeAcceptRun(t, "docs/q", "r1", true, ""), suiteDir, time.Now(), acceptJudge(t))
	if err == nil || !strings.Contains(err.Error(), "looks like a secret") || strings.Contains(err.Error(), "notarealkey0000") {
		t.Fatalf("got %v", err)
	}
	for _, f := range []string{saxlock.Name, manifest.SnapshotName} {
		if _, err := os.Stat(filepath.Join(suiteDir, f)); err == nil {
			t.Errorf("%s written despite the refusal", f)
		}
	}
}

// A browser given to the agent, and a guard swapped for another under a new name, are flagged.
func TestManifestDiffFlagsBrowserAndSwappedGuards(t *testing.T) {
	api := Host("api.example.com")
	mk := func(browser bool, g Guard) *Suite {
		return NewSuite(Product{Name: "P"}, Cases(Case{ID: "a", Summary: "A", World: World{Browser: browser, Guards: []Guard{g}},
			Wordings: []Wording{{ID: "w", Text: "Go."}}, Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}))
	}
	d := diffOf(mk(false, Block("prod", "*", api.Any())), mk(true, Block("production", "*", api.Any().Except(api.Path("/admin/*")))))
	flagged := changeTexts(d.Flagged)
	for _, want := range []string{"! a: the agent now has a browser\n", "! a: guard \"prod\" removed",
		"! a: guard production: api.example.com/*, except /admin/* (added as another was removed: compare them)\n"} {
		if !strings.Contains(flagged, want) {
			t.Errorf("flagged lacks %q:\n%s", want, flagged)
		}
	}
}

// A lock that can't be written leaves sax.manifest.json as it was.
func TestAcceptPutsTheSnapshotBack(t *testing.T) {
	suiteDir := t.TempDir()
	c := Case{ID: "docs/q", Summary: "Asks", Wordings: []Wording{{ID: "w", Text: "Go."}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) { t.Require(Judge("Fine.")) }}
	s := NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Decide, Decide))
	// A read-only lock: it reads, and can't be written.
	if err := os.WriteFile(filepath.Join(suiteDir, saxlock.Name), []byte(`{"harnesses": {}, "judge": {"model": ""}, "mcp": {}}`), 0o444); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(filepath.Join(suiteDir, saxlock.Name), os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Skip("a read-only file is writable here (root?)")
	}
	var out bytes.Buffer
	if err := accept(&out, s.lower(), "docs/q", writeAcceptRun(t, "docs/q", "r1", true, ""), suiteDir, time.Now(), acceptJudge(t)); err == nil {
		t.Fatal("accepted with an unwritable lock")
	}
	if !strings.Contains(out.String(), "no earlier acceptance") {
		t.Fatalf("it stopped before the snapshot: %s", out.String())
	}
	if _, err := os.Stat(manifest.SnapshotPath(suiteDir)); err == nil {
		t.Error("sax.manifest.json left behind")
	}
}

// A guard's method change from one method to another, and a tool guard's server change, are
// narrowings to review; a tool guard's argument condition shows in its text; two cases without
// summaries aren't read as one renamed.
func TestManifestDiffGuardNarrowings(t *testing.T) {
	api := Host("api.example.com")
	mk := func(g Guard) *Suite {
		return NewSuite(Product{Name: "P"}, Cases(Case{ID: "a", Summary: "A", World: World{Guards: []Guard{g}},
			Wordings: []Wording{{ID: "w", Text: "Go."}}, Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}))
	}
	flagged := changeTexts(diffOf(mk(Block("g", "POST", api.Any())), mk(Block("g", "DELETE", api.Any()))).Flagged)
	if !strings.Contains(flagged, `guard "g" no longer blocks POST (now DELETE)`) {
		t.Errorf("method change not flagged:\n%s", flagged)
	}
	flagged = changeTexts(diffOf(mk(BlockTool("g", "files", "delete")), mk(BlockTool("g", "other", "delete"))).Flagged)
	if !strings.Contains(flagged, `guard "g" now blocks tools of the MCP server other (was files)`) {
		t.Errorf("server change not flagged:\n%s", flagged)
	}
	if s := guardText(BlockMCPMethods("m", []string{"tools/call"}, Host("mcp.x.test").Any())); !strings.Contains(s, "m: blocks MCP tools/call to mcp.x.test") {
		t.Errorf("an MCP-method guard reads %q", s)
	}
	if s := guardSpecOf(BlockMCPMethods("m", []string{"tools/call"}, Host("mcp.x.test").Any())); s.Method != "MCP tools/call" {
		t.Errorf("an MCP-method guard's spec: %+v", s)
	}
	if s := guardText(BlockTool("g", "files", "delete").WhenArg("path", Prefix("/etc"))); !strings.Contains(s, "when argument path is") {
		t.Errorf("tool guard text: %s", s)
	}
}

// manifestModel is the manifest's model, for tests that decode manifest -json.
type manifestModel = manifest.Manifest

// A client-credentials token URL and a part's secret reference are where the real secret goes and
// comes from: a change to either is flagged, a credential added names its token URL, and an
// accepted snapshot from before the token URL was recorded is compared against its text.
func TestManifestDiffTokenURLAndSecrets(t *testing.T) {
	api, auth := Host("api.example.com"), Host("auth.example.com")
	mk := func(tokenURL Pattern, ref string, flow Flow) *Suite {
		if flow == nil {
			flow = ClientCredentials{TokenURL: tokenURL}
		}
		cred := Credential{Name: "k", Secrets: map[string]string{"client_secret": ref}, Scope: []Pattern{api.Any()}, Flow: flow}
		c := Case{ID: "use/a", Summary: "Does a", World: World{Credentials: []Credential{cred}},
			Wordings: []Wording{{ID: "w", Text: "Do it."}}, Drive: func(d *Driver) { d.Start(Give(cred)) },
			Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}
		return NewSuite(Product{Name: "P"}, Cases(c))
	}
	base := mk(auth.Path("/oauth/token/v2"), "K", nil)
	if d := diffOf(base, base); len(d.Flagged)+len(d.Changed) > 0 {
		t.Fatalf("no change, yet: %+v", d)
	}
	d := diffOf(base, mk(auth.Path("/oauth/token"), "K", nil))
	if f := changeTexts(d.Flagged); !strings.Contains(f, "! use/a: credential k token URL: auth.example.com/oauth/token/v2 → auth.example.com/oauth/token\n") {
		t.Errorf("a changed token URL isn't flagged:\n%s", f)
	}
	d = diffOf(base, mk(auth.Path("/oauth/token/v2"), "PROD_K", nil))
	if f := changeTexts(d.Flagged); !strings.Contains(f, "! use/a: credential k part client_secret read from: K → PROD_K\n") {
		t.Errorf("a changed secret reference isn't flagged:\n%s", f)
	}
	// Into client credentials: a new token URL, flagged; out of it: not flagged.
	static := mk(Pattern{}, "K", StaticKey{})
	if f := changeTexts(diffOf(static, base).Flagged); !strings.Contains(f, "token URL: none → auth.example.com/oauth/token/v2") {
		t.Errorf("a flow turned client credentials doesn't flag its token URL:\n%s", f)
	}
	if d := diffOf(base, static); strings.Contains(changeTexts(d.Flagged), "token URL") || !strings.Contains(changeTexts(d.Changed), "token URL") {
		t.Errorf("a flow no longer client credentials: %+v", d)
	}
	// A new case's credential names its token URL.
	om := buildManifest(base, nil, ManifestOptions{SuiteDir: "."})
	cm := buildManifest(base, nil, ManifestOptions{SuiteDir: "."})
	cm.Cases[0].ID, cm.Cases[0].Summary = "use/b", "Does b"
	if f := changeTexts(manifest.Compare(om, cm).Flagged); !strings.Contains(f, "! use/b: credential k: OAuth client credentials, exchanged at auth.example.com/oauth/token/v2, read client_secret from K, used on api.example.com/*\n") {
		t.Errorf("a new credential doesn't name its token URL:\n%s", f)
	}
	// An accepted snapshot that predates the token URL and the references: compared by its text.
	old := buildManifest(base, nil, ManifestOptions{SuiteDir: "."})
	for i := range old.Cases[0].CredentialSpecs {
		old.Cases[0].CredentialSpecs[i].TokenURL, old.Cases[0].CredentialSpecs[i].Secrets = "", nil
	}
	if d := manifest.Compare(old, buildManifest(base, nil, ManifestOptions{SuiteDir: "."})); len(d.Flagged) > 0 {
		t.Errorf("an older snapshot of the same suite: %s", changeTexts(d.Flagged))
	}
	if f := changeTexts(manifest.Compare(old, buildManifest(mk(auth.Path("/oauth/token/v2"), "PROD_K", nil), nil, ManifestOptions{SuiteDir: "."})).Flagged); !strings.Contains(f, "part client_secret read from: K → PROD_K") {
		t.Errorf("an older snapshot misses a changed reference:\n%s", f)
	}
	if f := changeTexts(manifest.Compare(old, buildManifest(mk(auth.Path("/oauth/token"), "K", nil), nil, ManifestOptions{SuiteDir: "."})).Flagged); !strings.Contains(f, "token URL: auth.example.com/oauth/token/v2 → auth.example.com/oauth/token") {
		t.Errorf("an older snapshot misses a token URL that's a prefix of the old one:\n%s", f)
	}
	// One whose text says nothing either: flagged, never passed over.
	old.Cases[0].World.Credentials = nil
	if f := changeTexts(manifest.Compare(old, buildManifest(base, nil, ManifestOptions{SuiteDir: "."})).Flagged); !strings.Contains(f, "token URL: not recorded in the accepted version") ||
		!strings.Contains(f, "part client_secret read from: none → K") {
		t.Errorf("an unreadable older snapshot:\n%s", f)
	}
}

// A part dropped from a credential is listed, not flagged: what's read is narrower.
func TestManifestDiffPartDropped(t *testing.T) {
	mk := func(secrets map[string]string) *Suite {
		cred := Credential{Name: "k", Secrets: secrets, Scope: []Pattern{Host("api.example.com").Any()}}
		c := Case{ID: "use/a", Summary: "Does a", World: World{Credentials: []Credential{cred}},
			Wordings: []Wording{{ID: "w", Text: "Do it."}}, Drive: func(d *Driver) { d.Start(Give(cred)) },
			Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}
		return NewSuite(Product{Name: "P"}, Cases(c))
	}
	d := diffOf(mk(map[string]string{"id": "ID", "secret": "S"}), mk(map[string]string{"id": "ID"}))
	if len(d.Flagged) > 0 || !strings.Contains(changeTexts(d.Changed), "- use/a: credential k part secret (read from S)\n") {
		t.Errorf("%+v", d)
	}
}

// A value given where a reference belongs is never shown by the manifest.
func TestManifestNeverShowsAValueAsAReference(t *testing.T) {
	const value = "s3cr3tVALUEgivenAsARef0123456789abcdef"
	cred := Credential{Name: "k", Secrets: map[string]string{"t": value}, Scope: []Pattern{Host("api.example.com").Any()}}
	c := Case{ID: "use/a", Summary: "Does a", World: World{Credentials: []Credential{cred}},
		Wordings: []Wording{{ID: "w", Text: "Do it."}}, Drive: func(d *Driver) { d.Start(Give(cred)) },
		Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}
	m := buildManifest(NewSuite(Product{Name: "P"}, Cases(c)), nil, ManifestOptions{SuiteDir: "."})
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), value) {
		t.Errorf("the manifest shows the value: %s", b)
	}
}
