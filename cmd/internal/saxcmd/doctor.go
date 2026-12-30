package saxcmd

// sax-check doctor: env-precheck as its own command, per stage, with a fix for every failure.
// It spends nothing and starts no agent: it runs the gate's checks (keys, prices, images, the
// proxy's build) and Docker's, and resolves the config's key references without printing them.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/internal/prebuilt"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/saxconfig"
)

// doctorStages are doctor's --for values, in the order it checks them.
var doctorStages = []string{"find", "pick", "use"}

// doctorCheck is one of doctor's lines: a gate item and the fix for a failure.
type doctorCheck struct {
	Stages []string `json:"stages"`
	Name   string   `json:"name"`
	Status string   `json:"status"` // pass, warn or fail
	Detail string   `json:"detail"`
	Fix    string   `json:"fix,omitempty"`
}

// doctorDocker checks that Docker's daemon answers (tests replace it).
var doctorDocker = func(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if err != nil {
		return errors.New(firstLines(string(out)+" "+err.Error(), 2))
	}
	return nil
}

// doctorResolve resolves a key reference without returning its value (tests replace it).
var doctorResolve = func(ctx context.Context, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	m, err := secrets.Default().Resolve(ctx, []string{ref})
	if err != nil {
		return err
	}
	if m[ref] == "" {
		return errors.New("it resolves to nothing")
	}
	return nil
}

func doctorFlagSet(forP, config, harnesses, saxDir, format *string) *flag.FlagSet {
	fs := flag.NewFlagSet("sax-check doctor", flag.ContinueOnError)
	fs.StringVar(forP, "for", "", "only what this stage needs: find, pick or use (default: all three; find needs no Docker and no key)")
	fs.StringVar(config, "config", "", "the config (default: the one config file in this folder; none: the checks that need none)")
	fs.StringVar(harnesses, "harness", "", "the agents, comma-separated (default: "+defaultHarnessList+")")
	fs.StringVar(saxDir, "sax-dir", "", "a sax checkout's module folder, for a sax-check built from it (its proxy is built from there)")
	fs.StringVar(format, "format", "text", "text or json")
	return fs
}

func runDoctorCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var forVal, configVal, harnessesVal, saxDirVal, formatVal string
	fs := doctorFlagSet(&forVal, &configVal, &harnessesVal, &saxDirVal, &formatVal)
	fs.SetOutput(stderr)
	forP, config, harnesses, saxDir, format := &forVal, &configVal, &harnessesVal, &saxDirVal, &formatVal
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 || (*forP != "" && !slices.Contains(doctorStages, *forP)) || (*format != "text" && *format != "json") {
		fmt.Fprintln(stderr, "usage: sax doctor [--for find|pick|use] [--config F] [--harness h,...] [--sax-dir dir] [--format json]")
		return 2
	}
	path := *config
	if path == "" {
		wd, _ := os.Getwd()
		p, err := findConfig(wd)
		if err != nil && strings.HasPrefix(err.Error(), "several") {
			fmt.Fprintln(stderr, err)
			return 2
		}
		path = p
	}
	c := &Config{}
	cfgDir := "."
	if path != "" {
		var err error
		if c, err = LoadConfig(path); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		c.sayConfigWarnings(stderr)
		cfgDir = filepath.Dir(path)
	}
	var hs []string
	var skipped []Gate
	if *harnesses != "" {
		if err := checkHarnesses(*harnesses); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		hs = splitHarnesses(*harnesses)
	} else if *forP != "find" {
		// As a run without -harness: each default agent whose key is set; the others are skipped.
		sel, err := selectHarnesses(options{harness: defaultHarnessList, harnessKeys: map[string]string{}, models: map[string]string{}}, cfgDir, os.Getenv)
		if err != nil {
			skipped = append(skipped, Gate{Name: "harness keys", Status: "fail", Detail: err.Error()})
		}
		hs = sel.Harnesses
		for _, sk := range sel.Skipped {
			skipped = append(skipped, Gate{Name: "harness " + sk.Harness, Status: "warn", Detail: "skipped: " + sk.Why})
		}
	}
	stages := doctorStages
	if *forP != "" {
		stages = []string{*forP}
	}
	checks := doctorChecks(ctx, c, path, cfgDir, *saxDir, hs, *harnesses != "", stages)
	for _, g := range skipped {
		d := doctorCheck{Stages: stages, Name: g.Name, Status: g.Status, Detail: g.Detail}
		if g.Status == "fail" {
			d.Fix = "export the key of at least one agent (ANTHROPIC_API_KEY, CODEX_API_KEY, GEMINI_API_KEY), or pass -harness"
		}
		checks = append(checks, d)
	}
	failed := slices.ContainsFunc(checks, func(d doctorCheck) bool { return d.Status == "fail" })
	if *format == "json" {
		shown := ""
		if path != "" {
			shown = filepath.Base(path)
		}
		printJSON(stdout, map[string]any{"ok": !failed, "for": stages, "config": shown, "checks": checks})
	} else {
		for _, d := range checks {
			mark := map[string]string{"pass": "ok  ", "warn": "warn", "fail": "FAIL"}[d.Status]
			fmt.Fprintf(stdout, "%s %s: %s\n", mark, d.Name, d.Detail)
			if d.Fix != "" {
				fmt.Fprintf(stdout, "     fix: %s\n", d.Fix)
			}
		}
		if failed {
			fmt.Fprintln(stdout, "doctor: some checks failed; each says its fix")
		} else {
			fmt.Fprintln(stdout, "doctor: ready for "+strings.Join(stages, ", "))
		}
	}
	if failed {
		return 1
	}
	return 0
}

// doctorChecks are Docker's check, then each stage's gate, a check once however many stages
// need it (find's none: it runs no agent).
func doctorChecks(ctx context.Context, c *Config, path, cfgDir, saxDir string, hs []string, explicit bool, stages []string) []doctorCheck {
	var out []doctorCheck
	// addFix adds g to stage p's checks; a failure's fix is fix, else its name's (fixFor).
	addFix := func(p string, g Gate, fix string) {
		for i := range out {
			if out[i].Name == g.Name && out[i].Detail == g.Detail {
				out[i].Stages = append(out[i].Stages, p)
				return
			}
		}
		d := doctorCheck{Stages: []string{p}, Name: g.Name, Status: g.Status, Detail: g.Detail}
		if g.Status == "fail" {
			d.Fix = cmp.Or(fix, fixFor(g.Name))
		}
		out = append(out, d)
	}
	add := func(p string, g Gate) { addFix(p, g, "") }
	all := func(g Gate) {
		for _, p := range stages {
			add(p, g)
		}
	}
	// find runs no agent: the probe reads public pages, with no Docker, proxy or key.
	agents := slices.DeleteFunc(slices.Clone(stages), func(p string) bool { return p == "find" })
	if len(agents) == 0 {
		if path == "" {
			all(Gate{Name: "config", Status: "warn", Detail: "no config here: the checks that read one were skipped (pass -config)"})
		}
		return out
	}
	all = func(g Gate) {
		for _, p := range agents {
			add(p, g)
		}
	}
	if err := doctorDocker(ctx); err != nil {
		all(Gate{Name: "docker", Status: "fail", Detail: "Docker's daemon doesn't answer: " + err.Error()})
	} else {
		all(Gate{Name: "docker", Status: "pass", Detail: "Docker's daemon answers"})
	}
	tmp, err := os.MkdirTemp("", "sax-check-doctor-")
	if err != nil {
		add(agents[0], Gate{Name: "proxy build", Status: "fail", Detail: err.Error()})
		return out
	}
	defer os.RemoveAll(tmp)
	// A -sax-dir the runs would refuse fails the proxy build as they would (a release binary
	// builds nothing, so buildModule alone would pass it).
	buildDir, buildErr := "", checkSaxDir(saxDir)
	saxDirRefused := buildErr != nil && saxDir != "" && prebuilt.Available()
	if buildErr == nil {
		buildDir, buildErr = buildModule(ctx, tmp, saxDir, cfgDir)
	}
	defer func() {
		// The row's fix for a release binary given -sax-dir is to leave it out (fixFor's
		// says to pass one).
		for i := range out {
			if saxDirRefused && out[i].Name == "proxy build" && out[i].Status == "fail" {
				out[i].Fix = "leave -sax-dir out: this binary carries its proxy"
			}
		}
	}()
	proxy := func(ctx context.Context) error {
		if buildErr != nil {
			return buildErr
		}
		return gateProxy(ctx, buildDir)
	}
	built := false
	for _, p := range agents {
		o := gateOptions{harnesses: hs, suiteDir: cfgDir, docker: gateDocker, getenv: os.Getenv, explicit: explicit, mode: modeKeyless}
		switch p {
		case "pick":
			switch {
			case path == "":
				// No config: no pick study to check (the config row says so); what any pick run needs of the
				// machine (the classifier's key, the pick models' prices) is checked below.
				o.pick = true
			case c.Pick == nil && picksOfFile(path):
				// The config suite's own pick studies: found, and their runs need the same
				// sandbox, keys and classifier as any pick study's, checked below.
				add(p, Gate{Name: "pick study", Status: "pass", Detail: "the config's own pick studies (picks) run in its cases' mode"})
				o.pick = true
			case c.Pick == nil:
				add(p, Gate{Name: "pick study", Status: "fail", Detail: "the config has no pick study: sax test pick has nothing to run"})
				continue
			case c.guardsLeft != nil:
				add(p, Gate{Name: "pick guards", Status: "fail", Detail: "sax test pick refuses this config: its guards are in the config-suite form, which the pick step doesn't apply"})
				continue
			default:
				o.pick, o.noTasks, o.runners = true, true, c.Pick.RunnersOn(hs)
			}
		case "use":
			o.mode = modeKeyed
		}
		if !built {
			o.proxy, built = proxy, true // once: every stage's runs use the same proxy
		}
		for _, g := range envPrecheck(ctx, c, o) {
			if p != "use" && g.Name == "keyed secret" {
				continue
			}
			add(p, g)
		}
		if p == "use" {
			for _, g := range keyGates(ctx, c) {
				addFix(p, g.Gate, g.fix)
			}
			for _, g := range suiteKeyGates(ctx, path) {
				addFix(p, g.Gate, g.fix)
			}
		}
	}
	if path == "" {
		for _, p := range stages {
			add(p, Gate{Name: "config", Status: "warn", Detail: "no config here: the checks that read one were skipped (pass -config)"})
		}
	}
	return out
}

// keyGates resolve the config's key references that aren't variables (op://, gcpsm://, file://),
// never printing a value; a variable's is the gate's keyed-secret row.
// A key that isn't live is held to its require_prefix, or asked about when it looks live, as a
// keyed run does (shapeGate).
func keyGates(ctx context.Context, c *Config) []keyGate {
	cr := c.Credential
	if cr == nil || cr.Secret == "" {
		return nil
	}
	var out []keyGate
	if !checkconfig.IsEnvName(cr.Secret) {
		g := refGate(ctx, "key reference", cr.Secret)
		out = append(out, keyGate{Gate: g})
		if g.Status != "pass" {
			return out
		}
	}
	if !cr.Live {
		if g, ok := shapeGate(ctx, "key shape", cr.Secret, cr.RequirePrefix); ok {
			out = append(out, g)
		}
	}
	return out
}

// refGate checks one key reference: a variable is set, any other reference resolves; the value is
// never printed, and a resolver's failure is said as a category, never its text (which may hold
// what it read).
func refGate(ctx context.Context, name, ref string) Gate {
	shown := secrets.Shown(ref)
	if checkconfig.IsEnvName(ref) {
		if os.Getenv(ref) == "" {
			return Gate{Name: name, Status: "fail", Detail: shown + " isn't set"}
		}
		return Gate{Name: name, Status: "pass", Detail: shown + " is set (its value is never printed)"}
	}
	if err := doctorResolve(ctx, ref); err != nil {
		return Gate{Name: name, Status: "fail", Detail: shown + " doesn't resolve: " + resolveCategory(err)}
	}
	return Gate{Name: name, Status: "pass", Detail: shown + " resolves (its value is never printed)"}
}

// resolveCategory is a resolver's failure as one of a few fixed words.
func resolveCategory(err error) string {
	low := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(low, "timeout") || strings.Contains(low, "timed out"):
		return "the resolver timed out"
	case strings.Contains(low, "not found") || strings.Contains(low, "no such") || strings.Contains(low, "doesn't exist"):
		return "nothing is there"
	case strings.Contains(low, "denied") || strings.Contains(low, "unauthor") || strings.Contains(low, "forbidden") || strings.Contains(low, "permission"):
		return "access was refused"
	case strings.Contains(low, "resolves to nothing"):
		return "it resolves to nothing"
	case strings.Contains(low, "not linked") || strings.Contains(low, "integration"):
		return "this build can't read that kind of reference"
	}
	return "the resolver failed"
}

// suiteKeyGates are a config suite's key checks for use (a v2 config, or a vendor.json
// with cases): every part of every credential it declares (its API key and keys, read from the
// document it loads to), and the judge's keys when a case is judged. Nil for a vendor.json of
// tasks or no config; a config that doesn't load is a failed check.
func suiteKeyGates(ctx context.Context, path string) []keyGate {
	if path == "" {
		return nil
	}
	if kind, err := kindOfFile(path); err != nil || kind != kindSuite {
		return nil
	}
	sc, err := saxconfig.Open(path, nil)
	if err != nil {
		return []keyGate{{Gate: Gate{Name: "config suite", Status: "fail", Detail: "the config doesn't load: " + firstLines(err.Error(), 2)}}}
	}
	doc := []byte(nil)
	if sc.Expansion != nil {
		doc = sc.Expansion.Document
	} else if doc, err = configv2.ReadFile(path); err != nil {
		return []keyGate{{Gate: Gate{Name: "config suite", Status: "fail", Detail: "the config can't be read"}}}
	}
	var out []keyGate
	for _, r := range suiteKeyRefs(doc) {
		out = append(out, keyRefGate(ctx, r))
	}
	for _, g := range judgeKeyGates(ctx, sc, filepath.Dir(path)) {
		out = append(out, keyGate{Gate: g})
	}
	return out
}

// keyGate is a doctor row with its own fix ("" for its name's: fixFor).
type keyGate struct {
	Gate
	fix string
}

// keyRef is a credential part's reference, by "credential/part", with what the run holds its
// value to: the credential's live marking and the part's require_prefix.
type keyRef struct {
	name, ref, requirePrefix string
	live                     bool
}

// suiteKeyRefs are a config document's credential parts' references, in order: each part of each
// credential, a reference two credentials share checked for each (one may be class: test).
func suiteKeyRefs(doc []byte) []keyRef {
	var d struct {
		Credentials []struct {
			Name          string            `json:"name"`
			Secrets       map[string]string `json:"secrets"`
			Live          bool              `json:"live"`
			RequirePrefix map[string]string `json:"require_prefix"`
			Flow          json.RawMessage   `json:"flow"`
		} `json:"credentials"`
	}
	if json.Unmarshal(doc, &d) != nil {
		return nil
	}
	var out []keyRef
	for _, c := range d.Credentials {
		for _, part := range slices.Sorted(maps.Keys(c.Secrets)) {
			ref := c.Secrets[part]
			if ref == "" {
				continue
			}
			r := keyRef{name: c.Name + "/" + part, ref: ref, requirePrefix: c.RequirePrefix[part], live: c.Live}
			if mcpOAuthFlow(c.Flow) {
				r.live = true // an OAuth token bundle, not a key: its shape isn't checked
			}
			out = append(out, r)
		}
	}
	return out
}

// mcpOAuthFlow reports whether a credential's flow is "mcp_oauth" (its secret a token bundle, never
// a key).
func mcpOAuthFlow(raw json.RawMessage) bool {
	var name string
	return json.Unmarshal(raw, &name) == nil && name == "mcp_oauth"
}

// The fixes of a key a run would refuse or ask about.
const (
	liveShapedFix  = "a test key: set require_prefix in the config to the start its test keys share (sk_test_, say), and sax doesn't ask; a live key: mark it live (class: live; in a vendor.json, \"live\": true), and its runs need -allow-live"
	wrongPrefixFix = "give it the test key, which starts with the config's require_prefix (or correct require_prefix)"
)

// keyRefGate is one credential part's row: set (or resolving), then, for a key that isn't live,
// held to its require_prefix as a run holds it, or with none asked about when it looks live
// (secrets.LiveShaped), as a run asks. The row never holds the value or any part of it, nor the
// prefix.
func keyRefGate(ctx context.Context, r keyRef) keyGate {
	name := "key " + r.name
	g := refGate(ctx, name, r.ref)
	if g.Status != "pass" || r.live {
		return keyGate{Gate: g}
	}
	if sg, ok := shapeGate(ctx, name, r.ref, r.requirePrefix); ok {
		return sg
	}
	return keyGate{Gate: g}
}

// shapeGate is the failing row for a key that isn't live whose value a run would refuse (not
// starting with its require_prefix) or ask about (no require_prefix, and it looks live); ok false
// when neither.
func shapeGate(ctx context.Context, name, ref, prefix string) (keyGate, bool) {
	shown := secrets.Shown(ref)
	switch doctorKeyShape(ctx, ref, prefix) {
	case keyWrongPrefix:
		return keyGate{Gate: Gate{Name: name, Status: "fail", Detail: shown + " doesn't start with the prefix its require_prefix asks for: is it a live key where a test key belongs?"}, fix: wrongPrefixFix}, true
	case keyLiveShaped:
		return keyGate{Gate: Gate{Name: name, Status: "fail", Detail: shown + " looks like a live key, but the config says it's a test key (class: test). Did you mean live?"}, fix: liveShapedFix}, true
	}
	return keyGate{}, false
}

// A key's shape, as doctor reads it.
type keyShape int

const (
	keyFine        keyShape = iota // fine, or unread (refGate's row says so)
	keyLiveShaped                  // no require_prefix, and it looks live
	keyWrongPrefix                 // it doesn't start with its require_prefix
)

// doctorKeyShape reads ref's value only to say its shape (tests replace it): with prefix, whether
// it starts with it; without, whether it looks live.
var doctorKeyShape = func(ctx context.Context, ref, prefix string) keyShape {
	var v string
	if checkconfig.IsEnvName(ref) {
		v = os.Getenv(ref)
	} else {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		m, err := secrets.Default().Resolve(ctx, []string{ref})
		if err != nil {
			return keyFine
		}
		v = m[ref]
	}
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return keyFine
	case prefix != "":
		if !strings.HasPrefix(v, prefix) {
			return keyWrongPrefix
		}
		return keyFine
	case secrets.LiveShaped(v):
		return keyLiveShaped
	}
	return keyFine
}

// judgeKeyGates are the judge's key checks of a loaded config suite (dir its folder): none when
// no case judges anything, as the run's own check reads its cases (Engine.Judged), never a field
// that happens to be named like a judge's. The keys are the ones a run chooses without flags
// (sax.lock's judge, else the suite's, else the default: cli.ResolveJudge), its fast judge's
// too. A missing key fails when a judged check decides (the run refuses the case without it),
// and only warns when every judged check advises.
func judgeKeyGates(ctx context.Context, sc *saxconfig.Config, dir string) []Gate {
	s := saxhook.Suite(sc.Suite)
	if s == nil || s.Engine == nil {
		return nil
	}
	judged, deciding := false, false
	var refs []suite.CaseRef
	for _, cs := range s.Cases {
		ref := suite.CaseRef{ID: cs.ID}
		j, d := s.Engine.Judged(ref, dir)
		judged, deciding = judged || j, deciding || d
		if j {
			refs = append(refs, ref)
		}
	}
	if !judged {
		return nil
	}
	choice := cli.ResolveJudge(s, dir, cli.JudgeChoice{})
	var out []Gate
	// The judge itself, as the run checks it before any session: criteria need one that can
	// cite (not a decision-only judge, nor one escalating from a fast judge).
	if judge, err := choice.Engine(""); err != nil {
		out = append(out, Gate{Name: "judge", Status: "fail", Detail: err.Error()})
	} else {
		for _, ref := range refs {
			if err := s.Engine.JudgeRefusal(ref, dir, judge); err != nil {
				out = append(out, Gate{Name: "judge", Status: "fail", Detail: err.Error()})
				break
			}
		}
	}
	for _, ref := range choice.KeyRefs() {
		g := Gate{Name: "judge key", Status: "fail", Detail: "the judge's provider isn't one this sax runs, so no key for it can be checked"}
		if ref != "" {
			g = refGate(ctx, "judge key", ref)
		}
		if g.Status == "fail" && !deciding {
			g.Status, g.Detail = "warn", g.Detail+": the judged checks only advise, so they would go unjudged"
		}
		out = append(out, g)
	}
	return out
}

// fixFor is the fix for a failed gate item, by its name.
func fixFor(name string) string {
	switch {
	case name == "docker":
		return "start Docker, or point DOCKER_HOST at a running daemon (docs/run/remote-docker.md)"
	case strings.HasPrefix(name, "harness key"):
		return "export the variable it names in this shell, or pass -harness without that agent"
	case strings.HasPrefix(name, "harness "):
		return "pass -harness with agents sax runs (docs/check/harnesses.md)"
	case strings.HasPrefix(name, "pricing classifier"), name == "classifier key":
		return "export the classifier's key, or pass -classifier-provider and -classifier-model for one you hold"
	case strings.HasPrefix(name, "pricing"):
		return "pass -model with a model sax prices (sax.lock pins one)"
	case strings.HasPrefix(name, "sandbox"):
		return "build the image: make -C <sax>/images proxy-base <harness>, or update sax.lock's pin"
	case name == "proxy build" && prebuilt.Available():
		// A release binary carries its proxy: what failed is around it (Docker, the folder), never a checkout.
		return "start Docker, or point DOCKER_HOST at a running daemon, and check the detail; this binary carries its proxy and needs no -sax-dir"
	case name == "proxy build":
		return "run the sax installed in its checkout's .bin, or pass -sax-dir <the checkout it was built from>; a release binary carries its proxy and needs neither"
	case name == "pick study":
		return "add a pick study (pick, or preference in sax.yaml) with prompts and peers"
	case name == "judge":
		return "choose a judge that can cite for criteria (no escalation, not a decision-only provider) in sax.lock or the suite's judge"
	case name == "judge key":
		return "export the judge's key (its provider's variable), or pass -judge-key-env naming one you hold"
	case name == "config suite":
		return "run sax validate to see why the config doesn't load"
	case name == "pick guards":
		return "keep the pick study in a config of its own, without those guards (its runs carry no key)"
	case name == "keyed secret", name == "key reference", strings.HasPrefix(name, "key "):
		return "set the variable, or fix the reference (a variable name, op://, gcpsm:// or file://) in the config's secret"
	case name == "docs hosts":
		return "narrow the guard that blocks the docs host, so agents can read the docs"
	}
	return "see docs/check/README.md, env-precheck"
}
