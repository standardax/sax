package sax

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/runfiles"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready"
)

// readinessFacts sets v's ReadyUpToAuth for a keyless use attempt that needs the key: the parts
// ready.Assess decides from the record. A local case's work and a key-optional case's never needs
// the key; a run given no credential has no key to refuse; a case with Ready off opts out. The
// credentials' declared refusals and the case's Ready declaration go to Assess. verdict.Settle limits it by the state.
//
// A panic while assessing leaves the readiness unknown, saying so (ready.Unassessed): never a crash,
// and never anything of the run's state.
func readinessFacts(r *Record, c Case, s *Suite, v *verdict.Run) {
	rr := r.r
	if !v.Keyless || c.Local || c.KeyOptional || c.ReadyOff {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			v.ReadyUpToAuth, r.readyIn = ready.Unassessed("sax couldn't assess it: "+panicWhy(p)), nil
		}
	}()
	if readyPanic != nil {
		readyPanic("facts")
	}
	given := givenCredentials(rr, c)
	if len(given) == 0 {
		return
	}
	var scopes []ready.Scope
	for _, cr := range given {
		sc := ready.Scope{Placeholders: placeholdersOf(rr.Placeholders, cr.Name), Refusals: cr.Refusals}
		for _, p := range cr.Scope {
			if p.host != "" {
				sc.Hosts = append(sc.Hosts, p.host)
			}
		}
		if cc, ok := cr.Flow.(ClientCredentials); ok && cc.TokenURL.host != "" {
			sc.TokenURL = "https://" + cc.TokenURL.host + cc.TokenURL.path
		}
		for _, ps := range cr.Placement {
			sc.Placement = append(sc.Placement, ps...)
		}
		slices.Sort(sc.Placement)
		sc.Placement = slices.Compact(sc.Placement)
		for _, env := range cr.AgentEnv {
			sc.EnvVars = append(sc.EnvVars, env)
		}
		slices.Sort(sc.EnvVars)
		scopes = append(scopes, sc)
	}
	var p ready.Product
	if s != nil {
		cfg := s.product.formats()
		p = ready.Product{Domains: s.product.Domains, Home: s.product.URL, SecretFormats: cfg.Formats, NotSecrets: cfg.NotSecrets}
		if s.product.Docs != "" {
			p.Docs = []string{s.product.Docs}
		}
	}
	in := ready.Input{Record: rr, Scopes: scopes, Product: p, Expect: c.Ready}
	v.ReadyUpToAuth = ready.Assess(in)
	r.readyIn = &in
}

// placeholdersOf are the placeholders the record holds for credential name's parts ("name/part").
func placeholdersOf(all map[string]string, name string) []string {
	var out []string
	for k, v := range all {
		if k == name || strings.HasPrefix(k, name+"/") {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// readyFileMax is the most of each changed file the readiness pack reads: all of any source file,
// so an excerpt (ready.BuildPack) can reach the lines that matter wherever they are.
const readyFileMax = 256 << 10

// judgeReadiness asks the readiness judge about the parts of v's readiness the facts left open
// (ready.OpenParts), with the suite's judge (ForReady): its answers only ever change those parts,
// and it adds no fault and voids nothing. It isn't called when there's no judge or it's off
// (-no-ready-judge), when the facts already decide (not ready), or when the run's state would drop
// or decide the readiness anyway (void, a pick, a failure: settled on a copy first). The pack is
// built from the record, the task and the files the agent changed, read redacted through the
// workspace; one that can't be sent safely isn't, and the parts stay unknown. A panic while judging
// (on the pack, or on the judge's answers) leaves the readiness as the facts gave it and records a
// skipped judgment saying so: never a crash, and never anything of the run's state.
func judgeReadiness(r *Record, v *verdict.Run) {
	rd := v.ReadyUpToAuth
	if rd == nil || r.readyIn == nil {
		return
	}
	// A panic anywhere below keeps the facts' readiness; once the judge would be asked (asking), the
	// judgment is recorded as skipped, saying so.
	facts := cloneReadiness(rd)
	runs := len(v.ReadyJudgeRuns)
	var asking *verdict.ReadyJudgeRun
	defer func() {
		if p := recover(); p != nil {
			*rd = *facts
			v.ReadyJudgeRuns = v.ReadyJudgeRuns[:runs:runs]
			if asking != nil {
				run := *asking
				run.PackSHA256, run.Samples, run.Skipped = "", nil, "not judged: "+panicWhy(p)
				v.ReadyJudgeRuns = append(v.ReadyJudgeRuns, run)
			}
		}
	}()
	asked := ready.OpenParts(rd)
	if len(asked) == 0 {
		return
	}
	eng := r.judge.ForReady()
	if eng == nil || eng.NoKey {
		return // not judged: its parts stay unknown
	}
	cp := *v
	cp.Faults = slices.Clone(v.Faults)
	cp.Assertions = slices.Clone(v.Assertions)
	cp.ReadyUpToAuth = rd
	verdict.Settle(&cp, runfiles.Facts(r.r))
	if cp.ReadyUpToAuth == nil || cp.State == verdict.StateFail || cp.ReadyUpToAuth.Result == verdict.ReadyNotReady {
		return
	}
	run := verdict.ReadyJudgeRun{Protocol: verdict.ReadyRules, RubricSHA256: ready.RubricSHA256(), Model: eng.Model(), Parts: asked}
	asking = &run
	if readyPanic != nil {
		readyPanic("judge")
	}
	if err := llm.CanJudgeParts(eng.Provider()); err != nil {
		run.Skipped = "not judged: " + err.Error()
		v.ReadyJudgeRuns = append(v.ReadyJudgeRuns, run)
		return
	}
	in := *r.readyIn
	in.Task, in.Redact = r.r.Prompt, r.bundler().Redact
	if r.workspaceMissing() {
		in.FilesMissing = true
	} else {
		for _, f := range r.bundler().ChangedFiles(readyFileMax) {
			in.Files = append(in.Files, ready.WorkspaceFile{Path: f.Path, Content: f.Content, Truncated: f.Truncated})
		}
	}
	pack, b, err := ready.BuildPack(in, rd)
	if err == nil {
		// The run's own redaction once more over the whole pack: it must change nothing (each text
		// was redacted as it was read), or the pack isn't sent.
		if s := r.bundler().Redact(string(b)); s != string(b) {
			err = errors.New("the readiness pack changed under the run's redaction, so it isn't sent")
		}
	}
	if err != nil {
		run.Skipped = "not judged: " + err.Error()
		v.ReadyJudgeRuns = append(v.ReadyJudgeRuns, run)
		return
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	samples, _ := eng.GradeParts(ctx, ready.JudgeSystem, ready.JudgeRubric, string(b), ready.JudgeSamples, ready.ParseAnswer(asked))
	checked := ready.CheckSamples(pack, asked, samples)
	ready.Apply(rd, asked, checked)
	run.PackSHA256, run.Samples = ready.SHA256(b), checked
	v.ReadyJudgeRuns = append(v.ReadyJudgeRuns, run)
}

// workspaceMissing reports whether the run's workspace snapshot couldn't be read: none recorded,
// or its folder gone.
func (r *Record) workspaceMissing() bool {
	ws := r.Workspace()
	if r.wsMissing || ws == nil {
		return true
	}
	if d, ok := ws.fs.(*dirFS); ok {
		fi, err := os.Stat(d.root)
		return err != nil || !fi.IsDir()
	}
	return false
}

// cloneReadiness is a copy of r that shares none of its parts.
func cloneReadiness(r *verdict.Readiness) *verdict.Readiness {
	c := *r
	c.Checks.Docs.Parts = cloneParts(r.Checks.Docs.Parts)
	c.Checks.Request.Parts = cloneParts(r.Checks.Request.Parts)
	c.Checks.AuthWall.Parts = cloneParts(r.Checks.AuthWall.Parts)
	if r.Wall != nil {
		w := *r.Wall
		c.Wall = &w
	}
	return &c
}

func cloneParts(ps []verdict.ReadyPart) []verdict.ReadyPart {
	out := slices.Clone(ps)
	for i := range out {
		out[i].Evidence = slices.Clone(out[i].Evidence)
	}
	return out
}

// panicWhy says what a recovered panic was, never quoting what it carried: a runtime error's own
// text (an index out of range, with its numbers), else "a panic".
func panicWhy(p any) string {
	if e, ok := p.(runtime.Error); ok {
		return "an internal error (" + e.Error() + ")"
	}
	return "an internal error (a panic)"
}

// readyPanic, set by tests only, panics at a stage of readiness ("facts", "judge") to show a panic is
// recovered.
var readyPanic func(stage string)
