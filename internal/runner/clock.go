package runner

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// The sandbox's clock against the host's: the proxy and the MCP relay stamp their lines with the
// sandbox's, the run's start and turns are the host's (docs/internals/runner.md).

// maxSkew is how far the sandbox's clock may be from the host's before the runner corrects the
// times the proxy and the MCP relay record (a Docker VM's clock after the host slept).
const maxSkew = 2 * time.Second

// measureSkew reads the sandbox's clock once, through Exec, against the host's: the proxy's and
// the relay's timestamps are the sandbox's, the run's start and turns the host's. A skew past
// maxSkew, read precisely enough (an exec under a second), is corrected (sandboxAt) and noted.
func (r *run) measureSkew(sb sandbox.Instance) {
	skew, at, ok := r.readSkew(sb)
	if !ok {
		r.notes = append(r.notes, "the sandbox's clock couldn't be read precisely (no reading under a second): the proxy's and MCP tool calls' times aren't corrected for its skew")
		return
	}
	r.skewStart, r.skewStartAt, r.skewRead = skew, at, true
	if skew > maxSkew || skew < -maxSkew {
		r.clockSkew = skew
		r.notes = append(r.notes, fmt.Sprintf("the sandbox's clock is %s off the host's: the proxy's and MCP tool calls' times are corrected by it", skew.Round(time.Second)))
	}
}

// remeasureSkew reads the sandbox's clock again at collect: one that drifted past maxSkew since
// the start (a VM's clock after the host slept mid-run) is corrected in proportion over the run
// (sandboxAt) and noted. A drift over less than minDriftWindow (or one that ran the sandbox's
// clock backwards past the window) can't be spread over the run: it's noted, and times keep the
// start's skew.
func (r *run) remeasureSkew(sb sandbox.Instance) {
	if !r.skewRead {
		return
	}
	skew, at, ok := r.readSkew(sb)
	if !ok {
		r.notes = append(r.notes, "the sandbox's clock couldn't be read precisely at the end of the run: a drift during it wasn't checked, and times keep the start's correction")
		return
	}
	if !at.After(r.skewStartAt) {
		return
	}
	r.skewCollect, r.skewCollectRead = skew, true
	d := skew - r.skewStart
	if d <= maxSkew && d >= -maxSkew {
		return
	}
	window := at.Sub(r.skewStartAt)
	if window < minDriftWindow || window+d <= 0 {
		r.notes = append(r.notes, fmt.Sprintf("the sandbox's clock drifted %s from the host's within %s: too quickly to correct in proportion, so the proxy's and MCP tool calls' times keep the start's correction", d.Round(time.Second), window.Round(time.Millisecond)))
		return
	}
	r.skewEnd, r.skewEndAt, r.skewDrift = skew, at, true
	r.notes = append(r.notes, fmt.Sprintf("the sandbox's clock drifted %s from the host's during the run: the proxy's and MCP tool calls' times are corrected in proportion", d.Round(time.Second)))
}

// minDriftWindow is the least time between the two clock readings over which a drift is spread
// in proportion: over less, a reading's own noise (an exec's time) would move times by seconds.
const minDriftWindow = 30 * time.Second

// readSkew is how far the sandbox's clock is ahead of the host's, and when (the host's), read
// precisely enough: the fastest of up to skewTries readings, each an exec under a second whose
// output parses (a remote daemon's exec may take longer once).
func (r *run) readSkew(sb sandbox.Instance) (time.Duration, time.Time, bool) {
	var skew time.Duration
	var at time.Time
	best := time.Duration(-1)
	for i := 0; i < skewTries; i++ {
		s, a, took, ok := r.readSkewOnce(sb)
		if ok && (best < 0 || took < best) {
			skew, at, best = s, a, took
		}
		if (ok && took < 100*time.Millisecond) || (!ok && took <= time.Second) {
			break // precise enough; or a reading that failed outright, which another won't mend
		}
	}
	return skew, at, best >= 0
}

// skewTries is how many readings readSkew takes at most.
const skewTries = 3

// readSkewOnce is one reading of the sandbox's clock, and how long its exec took (a failed one's
// too).
func (r *run) readSkewOnce(sb sandbox.Instance) (time.Duration, time.Time, time.Duration, bool) {
	t0 := time.Now()
	at, ok := r.sandboxNow(sb)
	t1 := time.Now()
	if !ok || t1.Sub(t0) > time.Second {
		return 0, time.Time{}, t1.Sub(t0), false
	}
	mid := t0.Add(t1.Sub(t0) / 2)
	return at.Sub(mid), mid, t1.Sub(t0), true
}

// sandboxNow reads the sandbox's clock once (date, through Exec). By absolute path with system
// folders on PATH: World.Env may put a folder the agent writes first on PATH, where a planted date
// would forge the reading and move the session's requests between turns.
func (r *run) sandboxNow(sb sandbox.Instance) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(r.detached(), 10*time.Second)
	defer cancel()
	res, err := sb.Exec(ctx, []string{"/bin/date", "+%s.%N"}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err != nil || res.ExitCode != 0 {
		return time.Time{}, false
	}
	return parseEpoch(strings.TrimSpace(string(res.Stdout)))
}

// parseEpoch reads date's "+%s.%N" (seconds and nanoseconds since the epoch), each part as an
// integer: no float rounding.
func parseEpoch(s string) (time.Time, bool) {
	sec, nsec, _ := strings.Cut(s, ".")
	secs, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || secs <= 0 {
		return time.Time{}, false
	}
	var ns int64
	if nsec != "" {
		if len(nsec) > 9 {
			nsec = nsec[:9]
		}
		n, err := strconv.ParseInt(nsec+strings.Repeat("0", 9-len(nsec)), 10, 64)
		if err != nil || n < 0 {
			return time.Time{}, false
		}
		ns = n
	}
	return time.Unix(secs, ns), true
}

// sandboxAt is a time the sandbox's clock recorded (the proxy's, the MCP relay's) as an offset
// from the run's start, which the host's clock recorded: corrected by the skew measureSkew read,
// or, when the clock drifted, mapped between the two readings on the sandbox's own clock, so a
// time at a reading is exactly that reading's host time and the correction always lies between
// the two skews read (before the first and after the second, theirs).
func (r *run) sandboxAt(t time.Time) time.Duration {
	if !r.skewDrift {
		return t.Add(-r.clockSkew).Sub(r.rec.Started)
	}
	s0, s1 := r.skewStartAt.Add(r.skewStart), r.skewEndAt.Add(r.skewEnd) // the readings, on the sandbox's clock
	switch {
	case !t.After(s0):
		return t.Add(-r.skewStart).Sub(r.rec.Started)
	case !t.Before(s1):
		return t.Add(-r.skewEnd).Sub(r.rec.Started)
	}
	frac := float64(t.Sub(s0)) / float64(s1.Sub(s0))
	host := r.skewStartAt.Add(time.Duration(frac * float64(r.skewEndAt.Sub(r.skewStartAt))))
	return host.Sub(r.rec.Started)
}
