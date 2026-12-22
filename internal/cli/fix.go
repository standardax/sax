package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	pricing "github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/suite"
)

// This file wires sax fix (the Improve loop): flags, the candidate's pages and shims checked
// against the case, and each arm's replay settings for the runner. The loop itself is
// internal/measure's Fix; the cassette, overlays and shims are internal/proxy's.

// FixArgs is sax fix's command line.
type FixArgs struct {
	O        RunOptions
	N        int
	Cand     CandidateArgs
	History  StringList
	Cost     CostFlags
	Strict   bool
	Cassette string
	Base     string
	// SerialPairs runs each pair's two runs one after the other, in a random order, not at once
	// (-serial-pairs: a product whose test account or key can't take two runs at once).
	SerialPairs bool
	// Plan is -plan and -plan-usd, and JudgeID the judge flags as given (JudgeIdentity), which a
	// plan compares.
	Plan    PlanFlags
	JudgeID string
	// LivePackages is -live-package: the live side's version of a -package, in place of the
	// registry's latest release; NoLivePackage is -no-live-package: the live side starts without
	// the -package packages.
	LivePackages  StringList
	NoLivePackage bool
}

// StringList is a repeatable string flag.
type StringList []string

// String is the values, comma-separated.
func (l *StringList) String() string { return strings.Join(*l, ",") }

// Set adds a value.
func (l *StringList) Set(v string) error { *l = append(*l, v); return nil }

// fixMain is `sax fix`: it returns the process's exit code.
func fixMain(ctx context.Context, w io.Writer, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("fix", flag.ContinueOnError)
	var f fixFlags
	f.register(fs)
	jsel, confirmPrices := f.jsel, f.confirmPrices
	if code, ok := parseFlagsTo(fs, args, w, os.Stderr); !ok {
		return code
	}
	a := f.a
	if limitsRefused(s, a.Cost.EstimateOnly) {
		return 2
	}
	if code := usePrices(&a.O.Prices, a.O.PricesFile, *confirmPrices, a.Cost.EstimateOnly, os.Stderr); code != 0 {
		return code
	}
	a.O.JudgeSel, a.JudgeID = jsel.choice(), judgeID(fs)
	if _, err := RunFix(ctx, w, s, a, RunSuiteCase); err != nil {
		code := exitOf(err)
		if code != 0 {
			fmt.Fprintln(os.Stderr, "sax:", err)
		}
		return code
	}
	return 0
}

// RunFix checks the candidate against the case, then runs measure.Fix with run (runSuiteCase, or a
// test's stand-in) making each arm's runs.
func RunFix(ctx context.Context, w io.Writer, s *suite.Suite, a FixArgs, run runFunc) (measure.FixOutput, error) {
	if a.O.RunDir == "" && !a.Cost.EstimateOnly { // an estimate alone needs no folder
		return measure.FixOutput{}, errors.New("a run folder is required (-run-dir)")
	}
	if a.O.Case == "" {
		return measure.FixOutput{}, errors.New("give -case")
	}
	c := s.Case(a.O.Case)
	if c == nil {
		return measure.FixOutput{}, fmt.Errorf("no case %q", a.O.Case)
	}
	if err := resolveSingleHarnessFlags(&a.O); err != nil {
		return measure.FixOutput{}, err
	}
	if !a.Cost.EstimateOnly { // an estimate runs nothing, so there's nothing to sweep for
		if err := SweepStale(os.Stderr, a.O.RunDir); err != nil { // diagnostics: stderr
			return measure.FixOutput{}, err
		}
	}
	if a.O.SuiteDir == "" {
		a.O.SuiteDir = "."
	}
	a.O = a.O.WithHarnessDefaults()
	dir := ""
	if a.O.RunDir != "" {
		var err error
		if dir, err = filepath.Abs(a.O.RunDir); err != nil {
			return measure.FixOutput{}, err
		}
	}
	cands, err := a.Cand.ResolveCandidates(ctx, c, []string{a.O.Harness}, s.Formats)
	if err != nil {
		return measure.FixOutput{}, err
	}
	pages, shims, raw, pkgs, skills := cands.pages, cands.shims, cands.raw, cands.pkgs, cands.skills
	cas := a.Cassette
	if cas == "" {
		cas = filepath.Join(dir, "cassette")
	}
	if cas, err = filepath.Abs(cas); err != nil {
		return measure.FixOutput{}, err
	}
	backend, err := sandbox.Lookup(resolveSandbox(s, a.O.SuiteDir, a.O.Sandbox))
	if err != nil {
		return measure.FixOutput{}, err
	}
	if !backend.Capabilities().ProxyMounts {
		return measure.FixOutput{}, fmt.Errorf("the %s sandbox backend has no proxy mounts, which fix's cassette needs", backend.Name())
	}
	// After the local refusals above: the registry is asked only for a fix that can run.
	live, err := fixLiveSide(ctx, a, pkgs)
	if err != nil {
		return measure.FixOutput{}, &measure.Refused{Err: err}
	}
	hosts := cassetteHosts(s, pages, cands.urls)
	arms := map[string]*runner.Replay{
		"record":    {Cassette: cas, Hosts: hosts, Packages: live},
		"baseline":  {Cassette: cas, Strict: a.Strict, Hosts: hosts, Packages: live},
		"candidate": {Cassette: cas, Strict: a.Strict, Hosts: hosts, Pages: pages, PageURLs: cands.urls, Shims: shims, Packages: pkgs, Skills: skills, Files: cands.files},
	}
	var mp []measure.FixPage
	for _, p := range pages {
		mp = append(mp, measure.FixPage{Prefix: p.Prefix, Dir: p.Dir})
	}
	var mpk []measure.FixPackage
	released := map[string]string{}
	for _, l := range live {
		released[pkgKey(l)] = l.Version
	}
	for _, p := range pkgs {
		mpk = append(mpk, measure.FixPackage{Manager: p.Manager, Name: p.Name, Version: p.Version, File: p.File, Released: released[pkgKey(p)]})
	}
	var msk []measure.FixSkill
	for _, sk := range skills {
		msk = append(msk, measure.FixSkill{Name: sk.Name, Dir: sk.Dir})
	}
	var mpu []measure.FixPageURL
	for _, u := range cands.urls {
		mpu = append(mpu, measure.FixPageURL{Origin: u.Origin, Preview: u.Preview})
	}
	var mf []measure.FixFile
	for _, f := range cands.files {
		mf = append(mf, measure.FixFile{Host: f.Host, Dest: f.Dest})
	}
	suiteDir, _ := filepath.Abs(a.O.SuiteDir)
	pr, err := fixPlan(ctx, w, s, &a)
	if err != nil {
		return measure.FixOutput{}, err
	}
	defer pr.settleOnPanic()
	run = pr.meter(run)
	cc := a.Cost.Check(s.Budget)
	s = a.Cost.Capped(s) // -max-usd stops the runs, not only the estimate
	prices, err := pricing.Table(a.O.PricesFile)
	if err != nil {
		return measure.FixOutput{}, err
	}
	cfg := measure.FixConfig{Prices: prices, Dir: dir, N: a.N, Harness: a.O.Harness, Model: a.O.Model, Image: a.O.Image, KeyEnv: a.O.HarnessKeyEnv,
		Wording: a.O.Wording, History: a.History, Budget: s.Budget, VendorBudget: s.VendorBudget, Strict: a.Strict, Cassette: cas, SuiteDir: suiteDir,
		Pages: mp, PageURLs: mpu, Shims: raw, Packages: mpk, Skills: msk, Files: mf, GitBase: a.Base, Cost: cc, Notes: s.FixNotes, NoLivePackage: a.NoLivePackage}
	for _, m := range Measured(s).Cases {
		if m.ID == c.ID {
			cfg.Case = m
		}
	}
	if a.SerialPairs && cfg.Case.Serial == "" {
		cfg.Case.Serial = "-serial-pairs asked for it"
	}
	// Both arms' deliverable judges read their evidence without the candidate's words.
	if a.O.JudgeStrip, err = fixStrip(pages, skills, cands.files, shims); err != nil {
		return measure.FixOutput{}, fmt.Errorf("reading the candidate for the judge: %w", err)
	}
	cfg.StatusOnly = s.FixStatusOnly
	a.O.preflight = newPreflightGate(s, dir, []string{c.ID}, a.O, a.Cost.EstimateOnly)
	if a.O.TestKeys == nil {
		a.O.TestKeys = NewTestKeys()
	}
	// A class: test key that looks live is asked about first (TestKeys), before the preflight
	// sends anything and before the folder is claimed: a refusal is exit 2 and leaves it free.
	tk, keyless, gate := a.O.TestKeys, a.O.Keyless, a.O.preflight
	cfg.Before = func(ctx context.Context) error {
		if err := tk.Check(ctx, s, []string{c.ID}, keyless); err != nil {
			return err
		}
		return gate.check(ctx)
	}
	// The cassette is made only once the checks in Fix pass; it's the proxy's alone, so owner-only.
	inner := FixRuns(s, a.O, arms, cands.record, run)
	// A pair's two runs call it at once.
	var mkMu sync.Mutex
	made := false
	runs := func(ctx context.Context, q measure.RunReq) (measure.Result, error) {
		mkMu.Lock()
		if !made {
			if err := os.MkdirAll(cas, 0o700); err != nil {
				mkMu.Unlock()
				return measure.Result{}, err
			}
			made = true
		}
		mkMu.Unlock()
		return inner(ctx, q)
	}
	out, err := measure.Fix(ctx, w, cfg, runs)
	pr.settle(w, err)
	return out, err
}

// resolveSingleHarnessFlags parses -model, -image and -harness-key-env for a single-harness
// command (fix, or a non-repeating run) with measure.PerHarness: a matching "harness=value"
// unwraps to its bare value so history matching and downstream harnesses see the model name, and
// a value naming another harness or several harnesses fails with exit 2.
func resolveSingleHarnessFlags(o *RunOptions) error {
	h := o.Harness
	if h == "" {
		h = harness.Default
	}
	hs := measure.SplitList(h)
	if len(hs) > 1 {
		return &measure.Refused{Err: fmt.Errorf("one harness at a time (-harness), not %q", o.Harness)}
	}
	if len(hs) == 1 {
		h = hs[0]
		if o.Harness != "" {
			o.Harness = h
		}
	} else {
		hs = []string{h}
	}
	models, err := measure.PerHarness("model", o.Model, hs)
	if err != nil {
		return &measure.Refused{Err: err}
	}
	images, err := measure.PerHarness("image", o.Image, hs)
	if err != nil {
		return &measure.Refused{Err: err}
	}
	keyEnvs, err := measure.PerHarness("harness-key-env", o.HarnessKeyEnv, hs)
	if err != nil {
		return &measure.Refused{Err: err}
	}
	if v, ok := models[h]; ok {
		o.Model = v
	}
	if v, ok := images[h]; ok {
		o.Image = v
	}
	if v, ok := keyEnvs[h]; ok {
		o.HarnessKeyEnv = v
	}
	return nil
}

// fixLiveSide is the live runs' packages: for each -package, its released version (-live-package's,
// else the registry's latest release), so the pair differs only in the version; none with
// -no-live-package. Refused before anything runs: -no-live-package or -live-package without
// -package, both together, a package named twice, a lookup that fails, the same version on both
// sides.
func fixLiveSide(ctx context.Context, a FixArgs, pkgs []runner.Package) ([]runner.Package, error) {
	switch {
	case a.NoLivePackage && len(pkgs) == 0:
		return nil, errors.New("-no-live-package goes with -package")
	case len(a.LivePackages) > 0 && len(pkgs) == 0:
		return nil, errors.New("-live-package goes with -package")
	case a.NoLivePackage && len(a.LivePackages) > 0:
		return nil, errors.New("-live-package names the live side's version, which -no-live-package leaves out: give one")
	}
	seen := map[string]bool{}
	for _, p := range pkgs {
		if seen[pkgKey(p)] {
			return nil, fmt.Errorf("-package names %s twice: give one version of each package", pkgKey(p))
		}
		seen[pkgKey(p)] = true
	}
	if a.NoLivePackage || len(pkgs) == 0 {
		return nil, nil
	}
	pinned, err := fixLivePackages(a.LivePackages, pkgs)
	if err != nil {
		return nil, err
	}
	return livePackages(ctx, pkgs, pinned)
}

// fixPlan starts fix's plan (startPlan): nil without -plan.
func fixPlan(ctx context.Context, w io.Writer, s *suite.Suite, a *FixArgs) (*planRun, error) {
	if a.Plan.Path == "" && a.Plan.USD == 0 {
		return nil, nil
	}
	id, err := planIdentity(s, a.O, a.JudgeID, []string{a.O.Harness}, map[string]string{a.O.Harness: a.O.Model})
	if err != nil {
		return nil, err
	}
	return startPlan(ctx, w, a.Plan, &a.Cost, id, a.O.PricesFile, "fix", a.O.Live)
}

// FixRuns makes fix's runs: caseRuns with each arm's replay settings; the candidate arm's
// records list the candidates.
func FixRuns(s *suite.Suite, o RunOptions, arms map[string]*runner.Replay, cands []rec.Candidate, run runFunc) measure.RunFunc {
	return func(ctx context.Context, q measure.RunReq) (measure.Result, error) {
		co := o
		co.Replay = arms[q.Arm]
		if co.Replay == nil {
			return measure.Result{}, fmt.Errorf("fix: unknown arm %q", q.Arm)
		}
		if q.Arm == "candidate" {
			co.Candidates = cands
		} else {
			// The live runs' released packages were installed by sax, not found by the agent:
			// their records say so, so accept refuses them and report marks them.
			for _, p := range co.Replay.Packages {
				co.Candidates = append(co.Candidates, rec.Candidate{Flag: "-live-package", Value: p.Manager + ":" + p.Name + "@" + p.Version})
			}
		}
		return CaseRuns(s, co, run)(ctx, q)
	}
}

// fixPages reads -pages: <url-prefix>=<dir>, an http(s) URL with no query, and a folder.
func fixPages(specs []string) ([]runner.Page, error) {
	var out []runner.Page
	for _, sp := range specs {
		i := strings.LastIndex(sp, "=")
		if i <= 0 {
			return nil, fmt.Errorf("-pages wants <url-prefix>=<dir>, not %q", sp)
		}
		prefix, dir := sp[:i], sp[i+1:]
		u, err := url.Parse(prefix)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("-pages %q: the prefix must be an http(s) URL with no query", sp)
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("-pages %q: %s is not a folder", sp, dir)
		}
		out = append(out, runner.Page{Prefix: prefix, Dir: abs})
	}
	return out, nil
}

// FixShims reads -shim files and checks every rule against the case's credentials: inside a
// declared scope, never changing a 2xx or making one.
func FixShims(files []string, c *suite.CaseInfo) ([]proxy.Shim, []json.RawMessage, error) {
	scopes := c.CredScopes
	var shims []proxy.Shim
	var raw []json.RawMessage
	for _, f := range files {
		ss, err := proxy.LoadShims(f)
		if err != nil {
			return nil, nil, fmt.Errorf("-shim: %w", err)
		}
		if err := proxy.CheckShims(ss, scopes); err != nil {
			return nil, nil, fmt.Errorf("-shim %s: %w", f, err)
		}
		for _, sh := range ss {
			b, err := json.Marshal(sh)
			if err != nil {
				return nil, nil, err
			}
			raw = append(raw, b)
		}
		shims = append(shims, ss...)
	}
	return shims, raw, nil
}

// Package names and versions -package accepts: npm's (scoped or not) and PyPI's names, and a
// version or tag of letters, digits and . _ + -.
var (
	npmName    = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	pipName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	pkgVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

// fixPackages reads -package: npm:<name>@<version or tarball>, pip:<name>@<version or wheel or
// sdist>. What follows the last @ is a file when it names a path (a / or a known archive
// extension), else a version.
func fixPackages(specs []string) ([]runner.Package, error) {
	var out []runner.Package
	for _, sp := range specs {
		mgr, rest, ok := strings.Cut(sp, ":")
		if !ok || (mgr != "npm" && mgr != "pip") {
			return nil, fmt.Errorf("-package %q: want npm:<name>@<version or tarball> or pip:<name>@<version or file>", sp)
		}
		i := strings.LastIndex(rest, "@")
		if i <= 0 || i == len(rest)-1 {
			return nil, fmt.Errorf("-package %q: want %s:<name>@<version or file>", sp, mgr)
		}
		p := runner.Package{Manager: mgr, Name: rest[:i]}
		if re := map[string]*regexp.Regexp{"npm": npmName, "pip": pipName}[mgr]; !re.MatchString(p.Name) {
			return nil, fmt.Errorf("-package %q: %q isn't a %s package name", sp, p.Name, mgr)
		}
		v := rest[i+1:]
		if strings.ContainsAny(v, `/\`) || packageFile(v) {
			abs, err := filepath.Abs(v)
			if err != nil {
				return nil, err
			}
			if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() {
				return nil, fmt.Errorf("-package %q: %s is not a file", sp, v)
			}
			p.File = abs
		} else if pkgVersion.MatchString(v) {
			p.Version = v
		} else {
			return nil, fmt.Errorf("-package %q: %q is neither a version nor a file", sp, v)
		}
		out = append(out, p)
	}
	return out, nil
}

// packageFile reports whether v names an archive a package manager installs from.
func packageFile(v string) bool {
	for _, ext := range []string{".tgz", ".tar.gz", ".whl", ".zip", ".tar.bz2"} {
		if strings.HasSuffix(strings.ToLower(v), ext) {
			return true
		}
	}
	return false
}

// FixSkills reads -skill: a folder holding SKILL.md, the skill named by the folder, which the
// case's World.Skills mustn't name. Skills reach Claude Code, OpenCode, Pi and Cursor, which load
// ~/.claude/skills.
func FixSkills(dirs []string, c *suite.CaseInfo, name string) ([]runner.Skill, error) {
	if len(dirs) > 0 && !harness.Of(name).ClaudeSkills {
		return nil, fmt.Errorf("-skill: skills are installed in ~/.claude/skills, which Claude Code, OpenCode, Pi and Cursor load, not %s", name)
	}
	var out []runner.Skill
	seen := map[string]bool{}
	for _, name := range c.Skills {
		seen[name] = true
	}
	for _, d := range dirs {
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, err
		}
		sk := runner.Skill{Name: filepath.Base(abs), Dir: abs}
		if err := runner.CheckSkill(sk); err != nil {
			return nil, fmt.Errorf("-skill %s: %w (the folder's name is the skill's)", d, err)
		}
		if fi, err := os.Stat(filepath.Join(abs, "SKILL.md")); err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("-skill %s: the folder has no SKILL.md", d)
		}
		if seen[sk.Name] {
			return nil, fmt.Errorf("-skill %s: a skill named %s is already installed (World.Skills or another -skill)", d, sk.Name)
		}
		seen[sk.Name] = true
		out = append(out, sk)
	}
	return out, nil
}

// cassetteHosts are what fix's cassette may serve, the same in every arm: the product's domains,
// its docs root's host, and each candidate page prefix's and preview origin's
// host. Every other host (a third party's page, a request catcher the agent made) is read live.
func cassetteHosts(s *suite.Suite, pages []runner.Page, urls []runner.PageURL) []string {
	var out []string
	add := func(h string) {
		h = strings.ToLower(strings.TrimSuffix(h, "/"))
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, d := range s.Product.Domains {
		add(strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://"))
	}
	host := func(raw string) {
		if u, err := url.Parse(raw); err == nil {
			add(u.Hostname())
		}
	}
	host(s.Docs)
	for _, p := range pages {
		host(p.Prefix)
	}
	for _, u := range urls {
		host(u.Origin)
	}
	return out
}
