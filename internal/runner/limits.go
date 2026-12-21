package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
)

// collectTimeout bounds collect (the mail, the proxy's record, the snapshots), which runs
// between Drive and Grade outside Limits.Timeout: a finished session whose snapshots take long
// isn't a timeout.
const collectTimeout = 20 * time.Minute

// teardownMargin is what a run's containers' deadline allows past its time limit and collect,
// for Judge, Cleanup and the teardown itself.
const teardownMargin = 2 * time.Hour

// containerDeadline is when the run's containers are certainly a dead run's: its time limit,
// collect, the exercise's budget (exerciseBudget) and teardownMargin from now (zero for a run with no time limit). Another machine's
// sweep removes them only after it (sandbox.SweepContainers).
func (r *run) containerDeadline() time.Time {
	if r.spec.Timeout <= 0 {
		return time.Time{}
	}
	return time.Now().Add(r.spec.Timeout + maxProviderExtension + collectTimeout + exerciseBudget(r.spec.Exercise) + teardownMargin)
}

// session runs Drive, collects the record and runs Grade. Drive and Grade together run within
// Limits.Timeout (Spec.Timeout): when it passes, the agent's turn is stopped (the agent container
// is killed, not just the docker CLI) and the run is incomplete. Collect isn't counted: it has its
// own bound (collectTimeout), and Grade gets what Drive left of the limit. Nor is the time the
// proxy held the harness's model calls through their provider's refusals, up to
// maxProviderExtension over the run (softLimit).
func (r *run) session(parent context.Context) {
	left := r.spec.Timeout
	// phase runs f under what's left of the limit, watched: the watcher kills the agent when it
	// passes. The timeout is read after the watcher has finished, so a deadline that passed
	// meanwhile is still recorded. The limit moves later by the provider's waits (softLimit); the
	// phase's context has a fixed deadline at the most it can move to.
	phase := func(f func()) {
		ctx, cancel := parent, context.CancelFunc(func() {})
		began := time.Now()
		var soft *softLimit
		if r.spec.Timeout > 0 {
			budget := max(maxProviderExtension-r.providerExt, 0)
			lim := max(left, time.Nanosecond)
			hctx, hcancel := context.WithDeadlineCause(parent, began.Add(lim+budget), errRunTimeout)
			cctx, ccancel := context.WithCancelCause(hctx)
			soft = startSoftLimit(began, lim, budget, r.providerWaitsNow, ccancel)
			ctx, cancel = cctx, func() { ccancel(nil); hcancel() }
			r.setSoft(soft)
		}
		done, watched := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(watched)
			r.watch(ctx, done)
		}()
		r.ctx = ctx
		f()
		var held time.Duration
		if soft != nil {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(parent), providerReadTimeout)
			held = soft.stop(rctx)
			rcancel()
			r.setSoft(nil)
		}
		left -= time.Since(began) - held
		r.providerExt += held
		close(done)
		<-watched
		if r.timeUp() { // a deadline that passed after f returned, which the watcher may have missed
			r.killAgent() // what the agent left running must not act during collect
		}
		cancel()
		r.ctx = parent
	}

	phase(r.drive)
	// Collect's own bound, outside the run's limit (and its cancel): each step's context comes from
	// it, so it bounds them all.
	cctx, ccancel := context.WithTimeout(context.WithoutCancel(parent), collectTimeout)
	r.ctx, r.collecting = cctx, true
	if c, ok := r.sess.(interface{ Close() }); ok {
		// A session's own processes (chat's MCP relays) end cleanly, their goodbyes (a streamable
		// HTTP session's DELETE) recorded as the harness's, before the kill would cut them off.
		c.Close()
	}
	r.harnessKeyOff()
	r.stopLeftovers("collecting the record")
	r.collect()
	r.sessionEnd = time.Since(r.rec.Started)
	ccancel()
	r.ctx, r.collecting = parent, false
	if r.spec.Exercise == nil && r.sess != nil {
		if parent.Err() == nil {
			r.verify(PhaseAfter) // the vendor's state after the session (with an exercise: after it)
		} else if r.hooks.Verify != nil {
			r.verifySkipped = true // canceled (Ctrl-C, a lost lock): the vendor isn't read again
		}
	}
	if r.spec.Exercise != nil && r.sess != nil && r.rec.Incomplete == "" && !r.timedOut.Load() {
		// Grading hasn't begun: the app counts as the agent, under its request cap and vendor cap.
		r.stopLeftovers("the exercise")
		if r.rec.Incomplete == "" {
			r.exercise()
		} else {
			r.exerciseSkipped = true // the exercise didn't run
		}
	} else if r.spec.Exercise != nil && r.sess != nil {
		r.exerciseSkipped = true // the exercise didn't run: part of the run sax didn't observe
	}
	if r.sess != nil && r.hooks.Grade != nil && r.rec.Incomplete == "" && !r.timedOut.Load() {
		r.stopLeftovers("Grade")
		r.beginGrading()
		if r.rec.Incomplete == "" {
			phase(r.grade)
		}
	} else if r.sess != nil && r.hooks.Grade != nil {
		r.gradeSkipped = true // the case's Grade didn't run: part of the run sax didn't observe
	}
	r.vendorSpend()

	// Teardown (stop, which removes the sandbox and the proxy's config) waits for the watcher,
	// and so for a kill it started; a timed-out run's agent is always killed before teardown,
	// whichever of done and the deadline the watcher saw first.
	timedOut := r.timedOut.Load()
	if timedOut {
		r.killAgent()
	}
	if timedOut && r.rec.Stopped == "" {
		// What the timeout interrupted (a turn's "context deadline exceeded") is its consequence.
		r.stopWith("timeout", fmt.Sprintf("timeout: the run passed the case's limit of %s (Drive and Grade)", r.spec.Timeout))
		r.rec.Incomplete = fmt.Sprintf("timeout: the run passed the case's limit of %s (Drive and Grade)", r.spec.Timeout)
	}
}

// stopLeftovers stops every process the agent left running before what comes next (collecting
// the record, Grade): nothing of the agent's acts after its session unrecorded, or forges or reads
// grading's files. A backend that fails to makes the run incomplete, so it isn't judged on a
// record or checks the agent could still change. Nothing to do once the agent's container was
// killed (a timeout) or never started.
func (r *run) stopLeftovers(before string) {
	if r.sb == nil || r.sess == nil || r.timedOut.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(r.detached(), 2*time.Minute)
	defer cancel()
	if err := r.sb.KillProcesses(ctx); err != nil {
		// A container that stopped under the agent (its memory, or under gVisor its process limit)
		// left nothing running, but the run's environment ended: incomplete, saying why.
		why := "the agent's processes couldn't be stopped before " + before + ": " + err.Error()
		if errors.Is(err, sandbox.ErrContainerStopped) {
			why = strings.TrimPrefix(err.Error(), "sandbox: ") + ", before " + before
		}
		first := r.rec.Incomplete == ""
		r.markIncomplete(why)
		if !first && errors.Is(err, sandbox.ErrContainerStopped) {
			r.noteOnce(why)
		}
	}
	r.noteOOM(ctx)
}

// noteOOM notes the agent's processes the kernel killed for memory since it last looked (its
// container's cgroup's oom_kill count, where the backend has one): a build that died that way
// otherwise reads as the agent's failure.
func (r *run) noteOOM(ctx context.Context) {
	res, err := r.sb.Exec(ctx, []string{"/bin/cat", "/sys/fs/cgroup/memory.events"}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err != nil || res.ExitCode != 0 {
		return
	}
	for _, line := range strings.Split(string(res.Stdout), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > r.oomKills {
				r.notes = append(r.notes, fmt.Sprintf("the agent's container ran out of memory: the kernel killed %d of its processes (its limit is %s; raise it with -agent-resources)",
					n-r.oomKills, r.spec.Resources.MemoryLimit()))
				r.oomKills = n
			}
		}
	}
}

// noteStorage notes when the agent's storage limit (Resources.Disk) isn't in force: the size of
// its container's root filesystem, as df reads it, is more than the limit, or can't be read. A
// backend or storage driver that doesn't cap storage leaves the daemon's disk to the agent; a full
// disk still makes the run incomplete (record-status.json), but may stop other runs on the daemon.
func (r *run) noteStorage(ctx context.Context) {
	d := r.spec.Resources.Disk
	if d == 0 {
		d = sandbox.DefaultResources.Disk
	}
	if d < 0 {
		return
	}
	limit := r.spec.Resources.DiskLimit()
	res, err := r.sb.Exec(ctx, []string{"/bin/df", "-Pk", "/"}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	var total int64
	if err == nil && res.ExitCode == 0 {
		if lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n"); len(lines) == 2 {
			if f := strings.Fields(lines[1]); len(f) >= 2 {
				total, _ = strconv.ParseInt(f[1], 10, 64)
			}
		}
	}
	switch {
	case total <= 0:
		r.noteOnce("the agent's storage limit (" + limit + ") couldn't be confirmed: its container's size couldn't be read")
	case total > (d+d/10)>>10:
		r.noteOnce(fmt.Sprintf("the agent's storage isn't capped at %s: this sandbox backend or the Docker daemon's storage driver doesn't apply the limit (its container has %d MiB), so the agent could fill the daemon's disk", limit, total>>10))
	}
}

// detached is the context a step that must finish whatever stopped the run derives its own
// timeout from: during collect, collect's (already detached from the run's cancel, with
// collectTimeout's deadline, which then bounds every step); otherwise the run's without its cancel.
func (r *run) detached() context.Context {
	if r.collecting {
		return r.ctx
	}
	return context.WithoutCancel(r.ctx)
}

// watch stops the agent when the run's time is up.
func (r *run) watch(ctx context.Context, done <-chan struct{}) {
	select {
	case <-done:
	case <-ctx.Done():
		if context.Cause(ctx) != errRunTimeout {
			return
		}
		r.timedOut.Store(true)
		r.killAgent()
	}
}

// killAgent stops the agent for good, once: a second caller (the watcher, setKill, session's
// teardown) waits for the first's kill to finish. Nothing happens before the sandbox has started.
func (r *run) killAgent() {
	r.mu.Lock()
	k := r.kill
	r.mu.Unlock()
	if k != nil {
		r.killOnce.Do(k)
	}
}

// timeUp reports whether Limits.Timeout has passed (also before the watcher has noticed).
func (r *run) timeUp() bool {
	if r.timedOut.Load() {
		return true
	}
	if r.ctx != nil && context.Cause(r.ctx) == errRunTimeout {
		r.timedOut.Store(true)
		return true
	}
	return false
}

// setKill sets how to stop the agent for good.
func (r *run) setKill(k func()) {
	r.mu.Lock()
	r.kill = k
	r.mu.Unlock()
	if r.timedOut.Load() {
		r.killAgent() // the time ran out while the sandbox started
	}
}

// stopWith marks the run stopped by a limit: what stopped it and how.
func (r *run) stopWith(limit, reason string) {
	if r.rec.Stopped != "" {
		return
	}
	r.rec.Stopped = limit
	r.markIncomplete(reason)
}

// stopIfLimited unwinds Drive or Grade when a limit stopped the run.
func (r *run) stopIfLimited() {
	if r.timeUp() || r.rec.Stopped != "" {
		panic(stopRun{})
	}
}

// usdCap is the most the run may spend: the case's Limits.USD (Spec.USD), or what's left of the suite's
// Budget when that's less. 0 means no cap.
func (r *run) usdCap() (cap float64, limit string) {
	if l := r.spec.USD; l > 0 {
		cap, limit = l, "usd limit"
	}
	if r.spec.BudgetSet && (cap == 0 || r.spec.BudgetLeft < cap) {
		cap, limit = r.spec.BudgetLeft, "suite budget"
	}
	return cap, limit
}

// checkSpend, after each turn, stops the run once the agent's spend so far is past its cap. A
// turn whose cost is unknown stops it too: a model the price table lacks, which refuseUnpriced
// couldn't foresee (Codex rerouted, or chose a model of its own), or a turn that ended before its
// spend was reported. Its spend can't be counted against the cap, and counting it as $0 would let
// it run past. A turn the run's time limit (or the harness at it: harness.ErrTimeLimit) or an interrupt cut short is left to them: the run
// stops for that reason, its unknown spend still recorded (AgentUnpriced) for the caps after it.
func (r *run) checkSpend() {
	cap, limit := r.usdCap()
	if r.rec.Stopped != "" || (cap <= 0 && !r.spec.BudgetSet) || r.timeUp() || (r.ctx != nil && r.ctx.Err() != nil) {
		return
	}
	if r.unpriced != "" {
		r.stopWith(limit, fmt.Sprintf("%s: the spend of model %s is unknown (no price for it, a turn that didn't report it, or a model call the proxy couldn't meter), so the run's spend can't be counted against the cap of $%.2f (the run's notes say which)",
			limit, r.unpriced, cap))
		return
	}
	if r.rec.AgentUSD <= cap {
		return
	}
	switch limit {
	case "usd limit":
		r.stopWith(limit, fmt.Sprintf("usd limit: the run spent $%.2f, past the case's limit of $%.2f", r.rec.AgentUSD, cap))
	default:
		r.stopWith(limit, fmt.Sprintf("suite budget: the run spent $%.2f, past the $%.2f left of the suite's budget of $%.2f",
			r.rec.AgentUSD, cap, r.spec.Budget))
	}
}

// refuseUnpriced refuses, before anything starts, a run with a spend cap (Limits.USD or the
// suite's budget; Limits.VendorUSD counts charges, which need no price) whose agent reports tokens, not dollars (Codex, agy,
// OpenCode, Pi, Cursor, chat), when the price table lacks its model: its spend would count as $0 and the cap wouldn't
// hold. Claude Code reports its own cost, but the proxy meters its model calls under the cap and
// refuses one naming a model the table lacks, so its model is checked too (by the name it asks
// for: an alias such as "sonnet", which Claude Code resolves itself, can't be checked before the
// run); reference scripts spend nothing.
func (r *run) refuseUnpriced() error {
	s := r.spec
	// The vendor cap counts the product's charges, not the model's spend: it needs no price.
	if s.Reference || (s.USD <= 0 && !s.BudgetSet) {
		return nil
	}
	if r.h.SelfPriced {
		return r.refuseUnpricedMetered()
	}
	model := r.priceModel()
	if model == "" {
		return fmt.Errorf("case %s: a spend cap applies and the %s run names no model, so its spend can't be priced: give -model", s.CaseID, s.Harness)
	}
	if _, ok := r.prices[model]; !ok {
		hint := "run a model sax prices"
		if r.h.Defaults.Model != "" {
			hint += " (the harness's default is one)"
		}
		return fmt.Errorf("case %s: a spend cap applies and sax has no price for %s's model %s, so its spend can't be counted against the cap: %s", s.CaseID, s.Harness, model, hint)
	}
	return nil
}

// refuseUnpricedMetered is refuseUnpriced for a harness that reports its own cost: refused only
// when its calls are metered (the proxy refuses each naming a model the table lacks, under a
// cap) and the model it asks for, a full ID, is one the table lacks by the meter's own lookup
// (proxy.MeterNames).
func (r *run) refuseUnpricedMetered() error {
	s := r.spec
	metered := false
	for _, c := range r.h.Calls(s.Model, s.ProviderURL) {
		metered = metered || c.Meter != "" && c.Meter != harnessapi.MeterPerCall
	}
	model := strings.ToLower(strings.TrimSpace(cmpOr(s.Model, r.h.Defaults.Model)))
	if i := strings.LastIndex(model, "["); i > 0 && strings.HasSuffix(model, "]") {
		model = model[:i] // a context-window variant ("[1m]"), which Claude Code drops from its calls
	}
	if !metered || !strings.Contains(model, "-") {
		return nil
	}
	names := proxy.MeterNames(model)
	for n := range r.prices {
		if slices.Contains(names, strings.ToLower(n)) {
			return nil
		}
	}
	hint := "run a model sax prices"
	if _, ok := r.prices[r.h.Defaults.Model]; ok {
		hint += " (the harness's default is one)"
	}
	return fmt.Errorf("case %s: a spend cap applies and sax has no price for %s's model %s, so the proxy would refuse its model calls: %s", s.CaseID, s.Harness, model, hint)
}

// priceModel is the name the run's turns are priced under, as far as it's known before they run
// (harness.Def.PriceName): the model asked for, else the harness's default or the one it's known
// to choose (Codex's).
func (r *run) priceModel() string { return r.h.PriceName(r.spec.Model, r.prices) }

// setSoft sets the phase's soft limit (nil between phases), which a harness reads its own time
// limit for a turn from (deadlineNow).
func (r *run) setSoft(s *softLimit) {
	r.mu.Lock()
	r.soft = s
	r.mu.Unlock()
}

// deadlineNow is harness.SessionEnv.Deadline: the phase's limit as the provider's waits have moved
// it, read now; false with no limit.
func (r *run) deadlineNow(ctx context.Context) (time.Time, bool) {
	r.mu.Lock()
	s := r.soft
	r.mu.Unlock()
	if s == nil {
		return time.Time{}, false
	}
	return s.current(ctx), true
}

// providerWaitsNow reads the proxy's waits file through the run's sandbox, once its harness's
// session has one (waitSource); false before.
func (r *run) providerWaitsNow(ctx context.Context) (providerWaits, bool) {
	ws := r.waitSource.Load()
	if ws == nil {
		return providerWaits{}, false
	}
	return readProviderWaits(ctx, ws.sb, ws.skew)
}

// waitSource is where the proxy's waits file is read from: the run's sandbox, and its clock's skew.
type waitSource struct {
	sb   sandbox.Instance
	skew time.Duration
}
