package saxcmd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/configv2"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/spendplan"
)

// A spend plan (-plan, created with -plan-usd; package spendplan) over sax-check's commands: the
// whole sax-check run holds what it may spend in the plan (its steps aren't given -plan: they're
// capped at what's left of that, as under -max-usd), and settles what they spent.

// checkPlanFlags refuses -plan with what a plan never covers: -yes, -allow-live, -max-usd 0;
// -plan-usd without -plan.
func checkPlanFlags(o options, stderr io.Writer) int {
	switch {
	case o.plan == "" && o.planUSD > 0:
		fmt.Fprintln(stderr, "-plan-usd goes with -plan, the plan file it creates")
	case o.plan == "":
		return 0
	case o.yes:
		fmt.Fprintln(stderr, "refused: -yes under a plan: a command over what's left of the plan goes back to the person")
	case o.live:
		fmt.Fprintln(stderr, "refused: -allow-live under a plan: a live key is the person's to allow for each command, with its own cap, outside a plan")
	case o.maxUSDSet && o.maxUSD == 0:
		fmt.Fprintln(stderr, "-max-usd 0 under a plan lets nothing run: leave -max-usd out to use what's left of the plan")
	default:
		return 0
	}
	return 2
}

// configIdentity is the identity of the config vendor.json describes, for a plan: its bytes and
// sax.lock's beside it. sax-check suite sets it on the suites it builds (suite.Suite.ConfigID), so
// a plan sees one config whichever command runs. exp is the expansion the command loaded (nil
// for a v1 config): a v2 config's identity is its digest (its includes, the folders its cases
// copy in, the defaults and the sax it was expanded with, every case), the very expansion the
// command runs, never one read again.
func configIdentity(configPath string, exp *configv2.Expansion) (string, error) {
	var b []byte
	if exp != nil {
		b = []byte("config-v2 " + exp.Digest)
	} else {
		var err error
		if b, err = configv2.ReadFile(configPath); err != nil {
			return "", err
		}
		// A v2 config the caller didn't load: its expansion's digest all the same.
		if _, x, _, err := configv2.Document(configPath, b); err != nil {
			return "", err
		} else if x != nil {
			b = []byte("config-v2 " + x.Digest)
		}
	}
	lock, err := os.ReadFile(filepath.Join(filepath.Dir(configPath), "sax.lock"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte("vendor-json\n"))
	h.Write(b)
	h.Write([]byte("\nsax.lock\n"))
	h.Write(lock)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// identityVar carries, to a full check's steps, the identity (configIdentity) of the v2 config
// the parent loaded, estimated and had approved: each step reads the config again, and one that
// changed since (its expansion, its assets, sax.lock) is refused before it runs anything.
const identityVar = "SAX_CHECK_CONFIG_IDENTITY"

// identityEnv is identityVar for a step: a v2 config's identity as the check loaded it, before
// anything was estimated or approved (options.identity); empty for a v1 config (whose pick
// prompts its steps check: checkedTextsEnv), which its step then requires to still be v1.
func identityEnv(o options) []string {
	return []string{identityVar + "=" + o.identity}
}

// identityHolds refuses a step whose config isn't the one its parent approved (id, from
// identityVar; empty: a v1 config, which must still be one).
func identityHolds(c *Config, configPath, id string) error {
	if id == "" && c.expansion == nil {
		return nil
	}
	got, err := configIdentity(configPath, c.expansion)
	if err != nil || c.expansion == nil || got != id {
		return fmt.Errorf("refused: %s changed after sax-check estimated and approved it (its expansion, assets or sax.lock): run sax-check again", filepath.Base(configPath))
	}
	return nil
}

// checkPlan is a sax-check run under a plan.
type checkPlan struct {
	req    spendplan.Request
	capUSD float64
	h      *spendplan.Hold
}

// startCheckPlan checks a sax-check run against its plan (-plan) before anything spends: nil, 0
// without one. A live key in keyed runs, a model with no price, and anything the plan wasn't
// approved for are refused (exit 2); a plan whose money is spent, or an estimate over what's left
// (exit 3).
func startCheckPlan(ctx context.Context, c *Config, o options, mode string, pick bool, est checkconfig.Estimate, stderr io.Writer) (*checkPlan, int) {
	if o.plan == "" {
		return nil, 0
	}
	if mode == modeKeyed && c.Credential != nil && c.Credential.Live {
		fmt.Fprintln(stderr, "refused: the credential is live: a live key is the person's to allow for each command, with its own cap, outside a plan")
		return nil, 2
	}
	var unpriced []string
	for _, l := range est.Lines {
		if !l.Priced {
			unpriced = append(unpriced, cmp.Or(l.Harness, l.Kind)+" "+l.Model)
		}
	}
	if len(unpriced) > 0 || len(est.Flat) > 0 {
		fmt.Fprintf(stderr, "refused: under a plan, sax prices every model: %s has no price; which model to run is the person's to decide\n", strings.Join(append(unpriced, est.Flat...), ", "))
		return nil, 2
	}
	cfg, err := configIdentity(o.config, c.expansion)
	if err != nil {
		fmt.Fprintln(stderr, "-plan:", err)
		return nil, 2
	}
	id := spendplan.Identity{Config: cfg}
	models := runModels(o, filepath.Dir(o.config))
	for _, h := range splitHarnesses(o.harness) {
		id.Agents = append(id.Agents, h+"="+measure.RunModel(h, models[h]))
	}
	judge := strings.TrimRight(o.judgeProvider+"/"+o.judgeModel, "/")
	id.Judge = &judge
	if pick {
		classifier := strings.TrimRight(o.classifierProvider+"/"+o.classifierModel, "/")
		id.Classifier = &classifier
	}
	slices.Sort(id.Agents)
	req := spendplan.Request{Path: o.plan, Create: o.planUSD, ID: id, Summary: "sax-check " + mode}
	if o.maxUSDSet {
		req.MaxUSD = o.maxUSD
	}
	capUSD, line, err := spendplan.Peek(ctx, req)
	if line != "" {
		fmt.Fprintln(stderr, "sax-check: "+line)
	}
	if err != nil {
		fmt.Fprintln(stderr, "refused:", err)
		return nil, planExit(err)
	}
	return &checkPlan{req: req, capUSD: capUSD}, 0
}

// planExit is a plan's refusal's exit code: 3 for its money, its record written
// (refusal.KindCap, when SAX_REFUSAL_FILE is set), 2 for a hard stop.
func planExit(err error) int {
	var r *spendplan.Refused
	if errors.As(err, &r) && r.Cap {
		measure.WriteRefusal(refusal.Record{Kind: refusal.KindCap, Code: "R-CAP", Notice: r.Error()})
		return 3
	}
	return 2
}

// hold records the run's cap as held in the plan before its first paid step: its exit code, 0
// when the steps may start (or there's no plan).
func (p *checkPlan) hold(ctx context.Context, est float64, stderr io.Writer) int {
	if p == nil {
		return 0
	}
	h, err := spendplan.Reserve(ctx, p.req, p.capUSD, est)
	if err != nil {
		fmt.Fprintln(stderr, "refused:", err)
		return planExit(err)
	}
	p.h = h
	return 0
}

// settle records what the steps spent in the plan; unknown says why part of it is unknown.
func (p *checkPlan) settle(spent float64, unknown string, stderr io.Writer) {
	if p == nil || p.h == nil {
		return
	}
	line, err := p.h.Settle(spent, unknown)
	if err != nil {
		fmt.Fprintln(stderr, "sax-check:", err)
		return
	}
	fmt.Fprintln(stderr, "sax-check: "+line)
}
