package crawl

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/redact"
)

// ServiceJob is one hosted crawl job: one seed host's start URL, the job's page limit (sent to the
// service, so it bounds the job even if sax dies), its deadline and the page bytes it may collect.
type ServiceJob struct {
	Seed     string
	Limit    int
	Deadline time.Time
	MaxBytes int64
	Exclude  []string
}

// JobResult is what one hosted job gave.
type JobResult struct {
	Result
	// ID is the service's job ID, once create returned one.
	ID string
	// Completed is whether sax saw the job reach its service's completed status.
	Completed bool
	// Returned is how many pages the service returned, those the plugin dropped included.
	Returned int
	// Credits is the count the service reported, nil when it reported none.
	Credits *float64
	// CompletedPages is the most pages the service reported the job completed, 0 when it reported
	// none: charged at the page price like the pages returned.
	CompletedPages int
}

// JobRunner runs one hosted job. Evidence, when not nil, is called with crawl.json's lines as
// soon as the job is created, so its ID is on disk before the job ends. An error that wraps
// ErrNotCreated, with an empty result, says the service made no job: it's charged nothing.
type JobRunner func(ctx context.Context, sj ServiceJob, evidence func([]Line)) (JobResult, error)

// Price is a crawl service's price in micro-dollars: per page, and per credit its count reports.
type Price struct {
	MicrosPerPage, MicrosPerCredit int64
	// CreditsPerPage is what one page costs in credits, with the options sax sends.
	CreditsPerPage float64
}

// MaxUSD is the most -max-usd may be for a crawl.
const MaxUSD = 1000

// Micros is dollars in micro-dollars, rounded.
func Micros(usd float64) int64 { return int64(math.Round(usd * 1e6)) }

// BudgetMicros is -max-usd in micro-dollars, rounded down: a budget never buys a fraction more.
func BudgetMicros(usd float64) int64 { return int64(math.Floor(usd * 1e6)) }

// MinJobTime is the least time a hosted job is created with.
const MinJobTime = 15 * time.Second

// HostedOverrun is how long a hosted crawl may run past max_minutes: a job's cancel (10 seconds)
// and the final read of what it did (60 seconds).
const HostedOverrun = 70 * time.Second

// maxCredits is where a reported count saturates, so nothing overflows.
const maxCredits = 1e9

// Service is a hosted crawl service as a Crawler: one job per seed host (a host and its www. pair
// one), the home host first, then each include host's at https://<host>/; each job's page limit
// within its share of the pages left and what's left of the budget, reserved before it's created
// and kept, never refunded on the service's word, unless the service refused to create it;
// the hosts' addresses checked public before any job; and the key redacted from everything a job
// returns.
type Service struct {
	Run    JobRunner
	Price  Price
	Budget int64 // micro-dollars: -max-usd
	Key    Key
	// Resolve is DNS for the hosts' address check (default net.DefaultResolver).
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Warn says what the operator should know (an overbilling); Evidence gets crawl.json's lines
	// as soon as a job is created.
	Warn     func(string)
	Evidence func([]Line)
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// ErrNoJob is a hosted crawl that created no job: there's nothing to inventory.
var ErrNoJob = errors.New("no crawl job was created")

// Crawl runs j as one job per seed host. It returns ErrNoJob when none could be created (the
// budget, the pages or the time left too little), with Stopped saying which.
func (s *Service) Crawl(ctx context.Context, j Job) (Result, error) {
	now := s.Now
	if now == nil {
		now = time.Now
	}
	resolve := s.Resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	starts := jobStarts(j)
	for _, st := range starts {
		u, _ := url.Parse(st)
		if _, err := publicAddrs(ctx, resolve, u.Hostname()); err != nil {
			return Result{}, fmt.Errorf("%w: a crawl service is never sent a host that isn't public", err)
		}
	}
	red := keyRedactor(s.Key)
	var out Result
	out.Skipped = map[string]int{}
	left, spent := s.Budget, int64(0)
	pages, bytesLeft := j.MaxPages, j.MaxBytes
	stop := ""
	var runErr error
	for i, st := range starts {
		if ctx.Err() != nil {
			runErr = ctx.Err()
			break
		}
		hostsLeft := len(starts) - i
		limit := min(max(pages/hostsLeft, 1), int(left/s.Price.MicrosPerPage))
		timeLeft := j.Deadline.Sub(now())
		switch {
		case pages < 1:
			stop = "pages"
		case bytesLeft <= 0:
			stop = "bytes"
		case limit < 1:
			stop = "spend"
		case !j.Deadline.IsZero() && timeLeft < MinJobTime:
			stop = "time"
		}
		if stop != "" {
			break
		}
		sj := ServiceJob{Seed: st, Limit: limit, MaxBytes: bytesLeft, Exclude: j.Exclude}
		if !j.Deadline.IsZero() {
			sj.Deadline = now().Add(min(timeLeft, max(timeLeft/time.Duration(hostsLeft), MinJobTime)))
		}
		reserved := int64(limit) * s.Price.MicrosPerPage
		left -= reserved
		jr, err := s.Run(ctx, sj, func(ls []Line) {
			if s.Evidence != nil {
				s.Evidence(callLines(append(slices.Clone(out.Evidence), redactLines(red, ls)...), red))
			}
		})
		redactJob(red, &jr)
		if errors.Is(err, ErrNotCreated) && jr.ID == "" && !jr.Completed && jr.Returned == 0 && jr.CompletedPages == 0 &&
			jr.Credits == nil && len(jr.Pages) == 0 && jr.Bytes == 0 {
			// The service made no job (it refused the key): nothing to charge or count, only the call
			// kept, in the evidence. The crawl ends here, so its reservation goes to no other job.
			out.Evidence = append(out.Evidence, jr.Evidence...)
			runErr = redacted(red, err)
			break
		}
		charge := s.charge(jr, reserved)
		if charge > reserved && s.Warn != nil {
			s.Warn(fmt.Sprintf("the job for %s was billed $%.4f, more than the $%.4f reserved for its %d pages: charged in full",
				st, float64(charge)/1e6, float64(reserved)/1e6, limit))
		}
		left = max(left+reserved-charge, 0)
		spent += charge
		if charge > reserved || jr.Stopped == "spend" {
			// The true bill of a job billed past its reservation, or stopped for spend by its plugin,
			// is uncertain: no more jobs.
			stop = "spend"
		}
		if jr.Completed {
			pages -= jr.Returned
		} else {
			pages -= limit
		}
		bytesLeft -= jr.Bytes
		if c := jr.Credits; c != nil && validCount(*c) {
			jr.Result.Credits = min(*c, maxCredits)
		}
		merge(&out, jr.Result)
		out.Jobs++
		if err != nil {
			runErr = redacted(red, err)
			break
		}
		if stop != "" {
			break
		}
	}
	// A failed or interrupted crawl keeps what it spent and its stop, as a finished one does.
	out.SpendUSD = float64(spent) / 1e6
	if spent > s.Budget {
		stop = "spend" // a service billed past -max-usd: the crawl says so (exit 3)
	}
	out.Stopped = worstStop(out.Stopped, stop)
	if runErr != nil {
		return out, runErr
	}
	if out.Jobs == 0 {
		return out, ErrNoJob
	}
	return out, nil
}

// charge is what a created job is charged, in micro-dollars: its whole reservation, never refunded
// on the service's word, or more when its count, the pages it returned or the pages it reported completed
// say more.
func (s *Service) charge(jr JobResult, reserved int64) int64 {
	pages := min(int64(max(jr.Returned, jr.CompletedPages, 0)), int64(maxCredits))
	cost := pages * s.Price.MicrosPerPage
	if c := jr.Credits; c != nil && validCount(*c) {
		cost = max(cost, int64(math.Ceil(min(*c, maxCredits)*float64(s.Price.MicrosPerCredit))))
	}
	return max(reserved, cost)
}

// validCount reports whether a reported count can be used: finite and not negative.
func validCount(c float64) bool { return !math.IsNaN(c) && !math.IsInf(c, 0) && c >= 0 }

// jobStarts are where the jobs start: one URL per host in scope, a host and its www. pair one, the
// home seed's host first, a seed's own URL for a seed host and https://<host>/ for the others.
func jobStarts(j Job) []string {
	var out []string
	done := map[string]bool{}
	add := func(raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		h := strings.TrimPrefix(canonHost(u.Hostname()), "www.")
		if done[h] || !slices.ContainsFunc(j.Hosts, func(x string) bool { return strings.TrimPrefix(x, "www.") == h }) {
			return
		}
		done[h] = true
		out = append(out, raw)
	}
	for _, s := range j.Seeds {
		add(s)
	}
	for _, h := range j.Hosts {
		add("https://" + h + "/")
	}
	return out
}

// merge adds one job's result to the crawl's.
func merge(out *Result, r Result) {
	out.Pages = append(out.Pages, r.Pages...)
	out.Evidence = append(out.Evidence, r.Evidence...)
	out.Bytes += r.Bytes
	out.Credits += r.Credits
	for k, n := range r.Skipped {
		out.Skipped[k] += n
	}
	out.Stopped = worstStop(out.Stopped, r.Stopped)
}

// stopRank orders stops by what the operator most needs to know: spend first.
var stopRank = []string{"spend", "bytes", "pages", "time", "blocked", "requests", "done", ""}

// worstStop is the higher-ranked of two stops.
func worstStop(a, b string) string {
	ia, ib := slices.Index(stopRank, a), slices.Index(stopRank, b)
	if ia < 0 {
		ia = len(stopRank)
	}
	if ib < 0 {
		ib = len(stopRank)
	}
	if ib < ia {
		return b
	}
	return a
}

// redactJob replaces the key's forms in everything a job returned: pages (their bodies before the
// filter's 4 MiB cut, and a key the cut would open trimmed), headers, URLs and evidence.
func redactJob(r *redact.Redactor, jr *JobResult) {
	for i, p := range jr.Pages {
		p.URL, p.SourceURL = r.String(p.URL), r.String(p.SourceURL)
		p.ContentType, p.XRobots = r.String(p.ContentType), r.String(p.XRobots)
		p.Body = r.Bytes(p.Body)
		if len(p.Body) > PageMaxBody {
			p.Body, p.Truncated, p.cut = r.TrimPartial(p.Body[:PageMaxBody]), true, true
		}
		jr.Pages[i] = p
	}
	jr.Evidence = redactLines(r, jr.Evidence)
	jr.ID = r.String(jr.ID)
}

func redactLines(r *redact.Redactor, ls []Line) []Line {
	out := make([]Line, len(ls))
	for i, l := range ls {
		l.Method, l.Path, l.Job, l.URL, l.Reason = r.String(l.Method), r.String(l.Path), r.String(l.Job), r.String(l.URL), r.String(l.Reason)
		out[i] = l
	}
	return out
}

// redacted is err's text with the key redacted. It still matches ErrUnauthorized and ErrNotCreated
// (errors.Is) when err does, and unwraps to nothing else, so no wrapped error's text can carry the
// key out.
func redacted(red *redact.Redactor, err error) error {
	e := redactedErr{msg: red.String(err.Error())}
	if errors.Is(err, ErrUnauthorized) {
		e.cause = ErrUnauthorized
	}
	e.notCreated = errors.Is(err, ErrNotCreated)
	return e
}

// Is reports whether the error was ErrNotCreated's too.
func (e redactedErr) Is(target error) bool {
	return target == ErrNotCreated && e.notCreated
}

type redactedErr struct {
	msg        string
	cause      error
	notCreated bool
}

func (e redactedErr) Error() string { return e.msg }
func (e redactedErr) Unwrap() error { return e.cause }
