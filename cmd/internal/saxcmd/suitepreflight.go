package saxcmd

// The preflight in sax-check suite: the test accounts the cases about to run use, checked once per
// run or fix invocation just before its first run (internal/cli calls Suite.Preflight there, after
// every refusal those runs would meet). -mode keyed checks vendor.json's key with its declared
// checks; -mode cases checks each credential that declares a preflight.

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/standin"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// keyedSuitePreflight is sax-check suite -mode keyed's preflight: vendor.json's declared checks
// (credential.preflight). The default check compares a keyed answer with the static probe's
// unauthenticated one, which suite doesn't take, so without a declaration it's skipped.
func keyedSuitePreflight(c *Config, stderr io.Writer) func(context.Context, suite.PreflightInput) error {
	return func(ctx context.Context, in suite.PreflightInput) error {
		var out runfiles.Preflight
		checks, why := c.declaredPreflight()
		switch {
		case c.Credential == nil || c.Credential.Secret == "":
			out = skippedPreflight("vendor.json's credential names no secret: no check of the test account")
		case why != "":
			out = skippedPreflight(why)
		case checks == nil:
			out = skippedPreflight("sax-check suite runs no static probe, so the default check can't tell a refused key: declare credential.preflight to check the test account")
		default:
			out = keyedPreflight(ctx, c, options{runDir: in.RunDir}, nil)
		}
		return finishPreflight(in.RunDir, out, stderr)
	}
}

// casesPreflight is sax-check suite -mode cases' preflight: each credential the cases use that
// declares checks (decl, by credential), in name order. Every part of every one is read and held
// to its require_prefix before any check is sent.
func casesPreflight(s *suite.Suite, suiteDir string, decl map[string][]preflight.Check, stderr io.Writer) func(context.Context, suite.PreflightInput) error {
	return func(ctx context.Context, in suite.PreflightInput) error {
		type use struct {
			spec  runner.CredentialSpec
			cases []string
		}
		uses := map[string]*use{}
		for _, id := range in.Cases {
			ci := s.Case(id)
			if ci == nil {
				continue
			}
			for _, cr := range ci.Credentials {
				if len(decl[cr.Name]) == 0 {
					continue
				}
				if uses[cr.Name] == nil {
					uses[cr.Name] = &use{spec: cr}
				}
				uses[cr.Name].cases = append(uses[cr.Name].cases, id)
			}
		}
		if len(uses) == 0 {
			return finishPreflight(in.RunDir, skippedPreflight("no credential the cases use declares a preflight: no check of the test accounts"), stderr)
		}
		names := slices.Sorted(maps.Keys(uses))
		// Every real value first: a wrong one (a live key where a test key belongs) stops the
		// preflight before any credential's check is sent.
		reals := map[string]map[string]string{}
		for _, name := range names {
			sp := uses[name].spec
			reals[name] = map[string]string{}
			for _, part := range slices.Sorted(maps.Keys(sp.Secrets)) {
				ref := sp.Secrets[part]
				rctx, cancel := context.WithTimeout(ctx, time.Minute) // a secret source that hangs doesn't hold the run
				real, err := resolveSecret(rctx, ref)
				cancel()
				switch {
				case err != nil || real == "":
					return finishPreflight(in.RunDir, blockedPreflight(runfiles.PreflightInconclusive,
						fmt.Sprintf("credential %s part %s: its reference %s couldn't be read for the preflight", name, part, secrets.Shown(ref))), stderr)
				case len(real) < redact.MinLen:
					return finishPreflight(in.RunDir, blockedPreflight(runfiles.PreflightSetupFailure,
						fmt.Sprintf("credential %s part %s is shorter than %d characters, too short to be a key sax redacts", name, part, redact.MinLen)), stderr)
				case sp.RequirePrefix[part] != "" && !strings.HasPrefix(real, sp.RequirePrefix[part]):
					return finishPreflight(in.RunDir, blockedPreflight(runfiles.PreflightSetupFailure,
						fmt.Sprintf("credential %s part %s doesn't start with the prefix its require_prefix asks for: is it a live key where a test key belongs?", name, part)), stderr)
				}
				reals[name][part] = real
			}
		}
		// The guards too, before anything is sent.
		guards := map[string][]proxy.Guard{}
		for _, name := range names {
			gs, err := casesGuards(ctx, s, suiteDir, uses[name].cases)
			if err != nil {
				return finishPreflight(in.RunDir, blockedPreflight(runfiles.PreflightInconclusive,
					fmt.Sprintf("credential %s: the cases' guards couldn't be read (%v)", name, err)), stderr)
			}
			guards[name] = gs
		}
		out := runfiles.Preflight{SchemaVersion: verdict.SchemaVersion}
		for _, name := range names {
			u := uses[name]
			key := preflight.Key{Credential: name, Scope: u.spec.Scope}
			for _, part := range slices.Sorted(maps.Keys(reals[name])) {
				real := reals[name][part]
				key.Parts = append(key.Parts, preflight.Part{Name: part, Real: real, Placement: u.spec.Placement[part],
					Placeholder: standin.For(u.spec.PlaceholderLike[part], real)})
			}
			res := preflightRun(ctx, preflight.Spec{Dir: filepath.Join(in.RunDir, preflightDir, name), Key: key,
				Checks: decl[name], Guards: guards[name], Formats: s.Formats, UserAgent: probe.UserAgent})
			out.Checks = append(out.Checks, res.Checks...)
			out.Warnings = append(out.Warnings, res.Warnings...)
		}
		out.Result, out.Message = worstPreflight(out.Checks)
		return finishPreflight(in.RunDir, out, stderr)
	}
}

// casesGuards are the guards of every case in ids, as their proxies would enforce them before
// setup has saved any state: a guard that needs a run's state reads it empty, so one under
// "not" blocks the preflight's request, named in its reason.
func casesGuards(ctx context.Context, s *suite.Suite, suiteDir string, ids []string) ([]proxy.Guard, error) {
	var out []proxy.Guard
	seen := map[string]bool{}
	for _, id := range ids {
		spec, _, err := s.Engine.RunSpec(suite.CaseRef{ID: id}, runner.Spec{SuiteDir: suiteDir}, suite.RunInput{Ctx: ctx})
		if err != nil {
			return nil, fmt.Errorf("case %s: %w", id, err)
		}
		if spec.RenderGuards == nil {
			continue
		}
		gs, err := spec.RenderGuards(runner.TemplateContext{State: map[string]string{}})
		if err != nil {
			return nil, fmt.Errorf("case %s: %w", id, err)
		}
		for _, g := range gs {
			if !seen[g.Name] { // guards are named once in a config: a case's is the config's
				seen[g.Name] = true
				out = append(out, g)
			}
		}
	}
	return out, nil
}

// worstPreflight is the outcome of several credentials' checks: any setup failure (its message
// the first's), else any inconclusive check, else a pass when any passed, else skipped.
func worstPreflight(cs []runfiles.PreflightCheck) (string, string) {
	for _, want := range []string{runfiles.PreflightSetupFailure, runfiles.PreflightInconclusive} {
		for _, c := range cs {
			if c.Result == want {
				return want, c.Reason
			}
		}
	}
	for _, c := range cs {
		if c.Result == runfiles.PreflightPass {
			return runfiles.PreflightPass, ""
		}
	}
	if len(cs) > 0 {
		return runfiles.PreflightSkipped, cs[0].Reason
	}
	return runfiles.PreflightSkipped, ""
}

func skippedPreflight(msg string) runfiles.Preflight {
	return runfiles.Preflight{SchemaVersion: verdict.SchemaVersion, Result: runfiles.PreflightSkipped, Message: msg}
}

func blockedPreflight(result, msg string) runfiles.Preflight {
	return runfiles.Preflight{SchemaVersion: verdict.SchemaVersion, Result: result, Message: msg}
}

// finishPreflight writes out to dir's preflight.json, says it on stderr, and returns the block
// when out blocks the runs (a setup failure or an inconclusive check).
func finishPreflight(dir string, out runfiles.Preflight, stderr io.Writer) error {
	if err := os.MkdirAll(dir, 0o700); err == nil {
		err = writePreflight(dir, out)
		if err != nil {
			fmt.Fprintf(stderr, "sax-check: writing %s: %v\n", runfiles.PreflightFile, err)
		}
	}
	for _, w := range out.Warnings {
		fmt.Fprintln(stderr, "sax-check: warning: "+w)
	}
	switch out.Result {
	case runfiles.PreflightPass:
		fmt.Fprintf(stderr, "sax-check: preflight: the test account passed %d check(s)\n", len(out.Checks))
	case runfiles.PreflightSkipped:
		fmt.Fprintln(stderr, "sax-check: preflight skipped: "+out.Message)
	case runfiles.PreflightSetupFailure:
		return &suite.PreflightBlocked{Message: out.Message}
	case runfiles.PreflightInconclusive:
		return &suite.PreflightBlocked{Inconclusive: true, Message: out.Message}
	}
	return nil
}
