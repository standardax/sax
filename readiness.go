package sax

import (
	"context"
	"errors"
	"os"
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
func readinessFacts(r *Record, c Case, s *Suite, v *verdict.Run) {
	rr := r.r
	if !v.Keyless || c.Local || c.KeyOptional || c.ReadyOff {
		return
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
// workspace; one that can't be sent safely isn't, and the parts stay unknown.
func judgeReadiness(r *Record, v *verdict.Run) {
	rd := v.ReadyUpToAuth
	if rd == nil || r.readyIn == nil {
		return
	}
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
