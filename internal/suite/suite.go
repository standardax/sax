// Package suite is the contract between package sax and its command (internal/cli): a suite as
// plain data (its cases' metadata, pick studies, budgets and options) and Engine, the few things
// only package sax can do because they read its unexported types: what refuses a case, a case
// lowered to the runner's Spec and Hooks, Check over a record, validate's proofs, the manifest's
// model and a case's hash. Package sax lowers a *sax.Suite to a Suite; this package never imports
// sax.
package suite

import (
	"context"
	"fmt"
	"math"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/verdict"
)

// Suite is a suite as the command reads it.
type Suite struct {
	Product measure.Product // for pick studies
	// Formats are Product.SecretFormats and NotSecrets: what else a secret looks like.
	Formats      detect.Config
	Cases        []CaseInfo
	Picks        []measure.Study
	Budget       float64 // Suite's Budget: 0 for none
	VendorBudget float64 // VendorBudget's cap: 0 for none
	Docs         string  // Product.Docs
	PageSources  func(file string) []string
	Options      Options
	Engine       Engine
	// Offline is validate's offline proofs and the determinism analyzer over dir, the suite's
	// package directory ("" for the working directory), as saxtest.Validate and ValidateAt run
	// them under go test: findings fail, warnings (the analyzer checked nothing, say) don't.
	Offline func(dir string) (findings, warnings []string)
	// FixNotes say how fix decides its runs where a plain statement is owed (sax-check's for a
	// tasks config: HTTP statuses, not the outcome): printed by fix, and in fix.json's notes.
	FixNotes []string
	// FixStatusOnly marks a fix that compares statuses only, by the person's choice (sax-check
	// suite -status-only): fix.json's status_only, and its report's headline.
	FixStatusOnly bool
	// ConfigID is the identity of the config the suite was built from, set by a program that
	// builds it from a config of its own (sax-check, from vendor.json and sax.lock), so a spend
	// plan (-plan) sees one config whichever of its commands runs; "" for a Go suite, whose cases
	// are hashed instead.
	ConfigID string
	// Preflight, when set (sax-check suite's), checks the test accounts the cases about to run
	// use, once per run or fix invocation, just before its first run starts: after every refusal
	// that run would meet, never for -estimate-only, -keyless or a pick study's run. A
	// *PreflightBlocked blocks every run of the invocation (exit 1); nil lets them start.
	Preflight func(ctx context.Context, in PreflightInput) error
}

// PreflightInput is what Preflight checks: the cases about to run (selected, not skipped, and
// not refused here: Live ones only with -allow-live), and the invocation's folder (its
// preflight.json and preflight/ go there).
type PreflightInput struct {
	Cases  []string
	RunDir string
}

// PreflightBlocked is a preflight's setup failure or inconclusive check: no run of the
// invocation starts. Message says why, without a value.
type PreflightBlocked struct {
	Inconclusive bool
	Message      string
}

func (e *PreflightBlocked) Error() string {
	if e.Inconclusive {
		return "preflight inconclusive: " + e.Message + "; no agent ran"
	}
	return "setup failure: " + e.Message + "; no agent ran, and nothing here is the vendor's failure"
}

// Options are the suite's choices that flags and sax.lock override.
type Options struct {
	Judge   Judge  // JudgeWith and EscalateJudge
	Sandbox string // SandboxBackend ("" for the default)
	Inbox   string // InboxProvider ("" for the default)
}

// Judge is a judge's provider and model, and an escalation's fast judge, threshold and whether a
// failing fast answer escalates. Empty fields aren't chosen.
type Judge struct {
	Provider, Model, Fast, FastModel string
	Threshold                        float64
	OnFail                           bool
}

// CaseInfo is a case's plain data: what selection, the reports and the command read of it.
type CaseInfo struct {
	measure.CaseMeta
	Reference string // the Reference directory ("" for none)
	// Live names the case's Live credentials (real money or real data).
	Live []string
	// CredScopes are its credentials' scopes (a candidate's shims must stay inside them), and
	// Skills World.Skills' names (a candidate's skills mustn't reuse one).
	CredScopes []pattern.Spec
	Skills     []string
	// Credentials and Person are its world's, as a saved run's redaction reads them.
	Credentials []runner.CredentialSpec
	Person      *runner.PersonSpec
}

// CaseRef names a case: one of the suite's by ID, or a pick study's agent run, a case the suite
// doesn't list (the prompt as its one wording, one turn, no credentials, no checks).
type CaseRef struct {
	ID   string
	Pick *measure.AgentReq
}

// Engine is what only package sax can do. Each method takes the suite's package directory
// (-suite-dir) it works in: a relative World.Repo, Grading or Sources is read from it.
type Engine interface {
	// Refusals is why a case can't run here, as the run reports it: what this build or the harness
	// can't provide, Live credentials not asked for (both measure.Refused), what the sandbox
	// backend or the inbox provider can't guarantee, and the world's own mistakes; nil when it can
	// run.
	Refusals(ref CaseRef, in RefusalInput) error
	// WorldFindings are the case's own mistakes a keyed run refuses before it starts (credentials,
	// placements, the exercise, the world), every one of them, whatever the harness, backend or
	// inbox: config check reports them, so a config it passes isn't refused by record for them.
	WorldFindings(ref CaseRef, suiteDir string) []string
	// Judged reports whether the case's Check (or a baseline) judges anything, and whether its
	// judged assertions decide the verdict: such a case can't run without the judge's key.
	Judged(ref CaseRef, suiteDir string) (judged, deciding bool)
	// JudgeRefusal is why judge can't grade the case's judged assertions (criteria need one
	// generative judge), nil when it can: checked before a run or a judging starts.
	JudgeRefusal(ref CaseRef, suiteDir string, judge *llm.Engine) error
	// RunSpec lowers a case to the runner's Spec and Hooks: base is the Spec the command built from
	// its options, which RunSpec completes with the case's world, limits, wording and functions.
	// Hooks.Judge is left for the caller (Judge).
	RunSpec(ref CaseRef, base runner.Spec, in RunInput) (runner.Spec, runner.Hooks, error)
	// Judge runs the case's Check, and the suite's baselines, over a record: a live run's (env.Exec)
	// or a saved one (env.Saved, whose offline Exec it sets up). Check's notes follow its own.
	Judge(ctx context.Context, ref CaseRef, r *rec.Record, env JudgeEnv) verdict.Run
	// Validate is validate's offline proofs and checks, in the order the command prints them.
	Validate(in ValidateInput) Findings
	// Manifest is the manifest's model of the cases named, in the suite's order (all of them when
	// ids is nil).
	Manifest(ids []string, in ManifestInput) (manifest.Manifest, error)
	// CaseHash is a case's hash as sax.lock and a run's suite_rev record it, with the suite's
	// source src (nil when it can't be read).
	CaseHash(ref CaseRef, suiteDir string, src *srcscan.Pkg) (hash, basis string, err error)
}

// RefusalInput is what a case's refusals depend on.
type RefusalInput struct {
	SuiteDir string
	Harness  string
	Live     bool // -allow-live: Live credentials are allowed
	Backend  sandbox.Backend
	Inbox    string // the inbox provider spec
}

// RunInput is what RunSpec needs besides the base Spec.
type RunInput struct {
	Ctx context.Context // the run's: Grade's record reads it
	// Judge is the run's judge: Drive may branch on a judged assertion.
	Judge *llm.Engine
	// Wording is -wording ("": the run index's, mod the case's wordings).
	Wording  string
	RunIndex int
}

// JudgeEnv is what Check reads besides the record: the run folder and the values it redacts, the
// judge, and offline Exec.
type JudgeEnv struct {
	SuiteDir string
	RunDir   string
	Secrets  []string
	// Redactor is what the run folder is redacted with (the run's, or SavedRedactor's for a saved
	// run): the judge's evidence is redacted with it, so both render the same bytes. nil
	// redacts Secrets as "[redacted]".
	Redactor *redact.Redactor
	Judge    *llm.Engine
	// Strip, in a fix's runs, removes the candidate's words from a deliverable judge's evidence,
	// in both arms alike (bundle.Strip); nil strips nothing.
	Strip *bundle.Strip
	// Exec runs Record.Exec in a live run; Saved, for a saved one, says how offline Exec runs.
	Exec  func(runner.ExecSpec) runner.ExecResult
	Saved *SavedExec
}

// SavedExec is how a saved run's Record.Exec runs: in the image, on the sandbox backend (with a
// test's stand-in for Docker).
type SavedExec struct {
	Image, Sandbox string
	Launcher       *runner.Launcher
}

// ValidateInput is validate's: the judge for -judges (nil without), the sandbox backend, the
// inbox provider and the harnesses the cases are checked against.
type ValidateInput struct {
	SuiteDir  string
	Judge     *llm.Engine
	Backend   string
	Inbox     string
	Harnesses []string
}

// Findings are validate's result: Needs are judged assertions offline validation can't prove,
// Warnings don't fail it, Findings do.
type Findings struct {
	Needs, Warnings, Findings []string
}

// ManifestInput is the manifest's: the suite's directory, a reference run whose turns stand for
// Drive's, and whether the pick studies are left out (a case or a selection).
type ManifestInput struct {
	SuiteDir, ReferenceRun string
	CasesOnly              bool
}

// Case is the suite's case with id, or nil.
func (s Suite) Case(id string) *CaseInfo {
	for i := range s.Cases {
		if s.Cases[i].ID == id {
			return &s.Cases[i]
		}
	}
	return nil
}

// CaseEngine is one case as saxtest reaches it (saxhook.Case): its arguments are sax's own types,
// which this package can't name.
type CaseEngine interface {
	// Judge runs the case's Check and baselines against the record proof (an sax.Proof, or a
	// func(*sax.Fake)) builds; stub, if not nil, is a func(rubric, evidence string) (bool, string)
	// that grades judged assertions.
	Judge(proof, stub any) verdict.Run
	// JudgeSaved runs the case's Check and baselines against a saved run's record r, with its
	// folder runDir's workspace snapshots, offline (no Exec), its judged assertions graded by stub,
	// a func(rubric, evidence string) verdict.Sample, one call a sample.
	JudgeSaved(r *rec.Record, runDir string, stub any) verdict.Run
	// Drive plays the case's Drive with each turn's reply from reply, a func(f *sax.Fake, kind,
	// name, msg string) string; setup, if not nil, is an sax.Proof that builds the record before
	// Drive starts. It returns the turns sent and why the run would be incomplete.
	Drive(reply, setup any) ([]rec.Turn, string)
	// Blocks reports whether guard (an sax.Guard), its refs resolved against the record proof
	// builds, blocks req: an *http.Request, or a saxhook.ToolCall for a tool guard.
	Blocks(guard, req, proof any) (bool, error)
}

// LimitErrors are the suite's spend limits that aren't a number of dollars zero or more: the
// suite's Budget and VendorBudget, each pick study's MaxUSD, each case's Limits.USD and
// CaseVendorUSD. A negative or NaN cap would let the scheduler skip it (uncapped), so run, fix and
// pick refuse to start (exit 2), and validate reports each as a finding.
func (s *Suite) LimitErrors() []string {
	var out []string
	check := func(what string, v float64) {
		if !ValidUSD(v) {
			out = append(out, fmt.Sprintf("%s is %v: a spend limit is zero (none) or more dollars", what, v))
		}
	}
	check("the suite's Budget", s.Budget)
	check("the suite's VendorBudget", s.VendorBudget)
	for _, st := range s.Picks {
		check("pick "+st.ID+": MaxUSD", st.MaxUSD)
	}
	for _, c := range s.Cases {
		check(c.ID+": Limits.USD", c.LimitUSD)
		check(c.ID+": Limits.CaseVendorUSD", c.VendorUSD)
	}
	return out
}

// ValidUSD reports whether v is a usable spend limit or price: finite and zero or more.
func ValidUSD(v float64) bool { return v >= 0 && !math.IsInf(v, 0) }
