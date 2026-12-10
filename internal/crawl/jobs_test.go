package crawl

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var testPrice = Price{MicrosPerPage: 5000, MicrosPerCredit: 5000, CreditsPerPage: 1}

func publicResolve(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("23.0.0.10")}, nil
}

// jobsService is a Service over a fake runner that answers each job with fn.
func jobsService(budget int64, fn func(sj ServiceJob) (JobResult, error)) (*Service, *[]ServiceJob) {
	var jobs []ServiceJob
	return &Service{Price: testPrice, Budget: budget, Key: Key("k-" + strings.Repeat("z", 20)), Resolve: publicResolve,
		Run: func(_ context.Context, sj ServiceJob, _ func([]Line)) (JobResult, error) {
			jobs = append(jobs, sj)
			return fn(sj)
		}}, &jobs
}

func pagesOf(n int) []Page {
	var out []Page
	for range n {
		out = append(out, Page{URL: "https://acme.example/p", Status: 200, Body: []byte("<html>x</html>")})
	}
	return out
}

func credits(v float64) *float64 { return &v }

func TestMicros(t *testing.T) {
	if Micros(0.35)/testPrice.MicrosPerPage != 70 || Micros(0.29) != 290000 || Micros(0.005) != 5000 {
		t.Errorf("micros: %d %d", Micros(0.35)/testPrice.MicrosPerPage, Micros(0.29))
	}
}

// A budget under one page creates no job.
func TestSpendUnderOnePage(t *testing.T) {
	s, jobs := jobsService(4999, func(ServiceJob) (JobResult, error) { return JobResult{}, nil })
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example", "www.acme.example"}, MaxPages: 100, MaxBytes: 1 << 20})
	if !errors.Is(err, ErrNoJob) || res.Stopped != "spend" || len(*jobs) != 0 {
		t.Errorf("err %v, stopped %q, %d jobs", err, res.Stopped, len(*jobs))
	}
}

// What a created job is charged: its whole reservation, never refunded on the service's word, or more when
// its count or its pages say more; a bad count changes nothing.
func TestSpendCharges(t *testing.T) {
	for _, c := range []struct {
		name      string
		jr        JobResult
		reserved  int64
		want      int64
		overbills bool
	}{
		{"completed under", JobResult{Completed: true, Returned: 50, Credits: credits(50)}, 500000, 500000, false},
		{"pages past the count", JobResult{Completed: true, Returned: 120, Credits: credits(50)}, 500000, 600000, true},
		{"completed over", JobResult{Completed: true, Returned: 10, Credits: credits(200)}, 500000, 1000000, true},
		{"completed, no count", JobResult{Completed: true, Returned: 10}, 500000, 500000, false},
		{"completed, NaN", JobResult{Completed: true, Returned: 10, Credits: credits(math.NaN())}, 500000, 500000, false},
		{"completed, negative", JobResult{Completed: true, Returned: 10, Credits: credits(-5)}, 500000, 500000, false},
		{"canceled under", JobResult{Returned: 10, Credits: credits(10)}, 500000, 500000, false},
		{"canceled over", JobResult{Returned: 10, Credits: credits(150)}, 500000, 750000, true},
		{"huge count saturates", JobResult{Credits: credits(1e300)}, 500000, int64(maxCredits) * 5000, true},
		{"completed pages over, no count", JobResult{Returned: 0, CompletedPages: 120}, 500000, 600000, true},
		{"completed pages under, no count", JobResult{Completed: true, Returned: 10, CompletedPages: 90}, 500000, 500000, false},
		{"completed pages past the count", JobResult{Completed: true, Returned: 10, CompletedPages: 130, Credits: credits(110)}, 500000, 650000, true},
		{"completed pages past a lower count", JobResult{CompletedPages: 120, Credits: credits(50)}, 500000, 600000, true},
		{"negative completed pages", JobResult{CompletedPages: -5}, 500000, 500000, false},
		{"huge completed saturates", JobResult{CompletedPages: math.MaxInt}, 500000, int64(maxCredits) * 5000, true},
	} {
		s := &Service{Price: testPrice}
		if got := s.charge(c.jr, c.reserved); got != c.want {
			t.Errorf("%s: charged %d, want %d", c.name, got, c.want)
		}
	}
}

// Two seed hosts share the pages and time; a completed job's unused pages roll forward; a www.
// pair is one job; an include host gets its own at its root; the spend is what was charged.
func TestJobsSplit(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s, jobs := jobsService(Micros(10), func(sj ServiceJob) (JobResult, error) {
		return JobResult{Result: Result{Pages: pagesOf(3), Stopped: "done", Bytes: 30}, Completed: true, Returned: 3, Credits: credits(3)}, nil
	})
	s.Now = func() time.Time { return now }
	res, err := s.Crawl(context.Background(), Job{
		Seeds:    []string{"https://www.acme.example/", "https://acme.example/pricing", "https://docs.acme.example/"},
		Hosts:    []string{"acme.example", "blog.acme.example", "docs.acme.example", "www.acme.example", "www.docs.acme.example"},
		MaxPages: 15, MaxBytes: 1 << 20, Deadline: now.Add(5 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	got := *jobs
	if len(got) != 3 || got[0].Seed != "https://www.acme.example/" || got[1].Seed != "https://docs.acme.example/" || got[2].Seed != "https://blog.acme.example/" {
		t.Fatalf("jobs: %+v", got)
	}
	if got[0].Limit != 5 || got[1].Limit != 6 || got[2].Limit != 9 {
		t.Errorf("limits %d %d %d, want 5 6 9 (15 pages, completed jobs' unused pages rolling forward)", got[0].Limit, got[1].Limit, got[2].Limit)
	}
	if d := got[0].Deadline.Sub(now); d != 100*time.Second {
		t.Errorf("the first job's time %v, want a third of 5 minutes", d)
	}
	if res.Jobs != 3 || len(res.Pages) != 9 || res.SpendUSD != 0.1 || res.Bytes != 90 || res.Stopped != "done" {
		t.Errorf("result: jobs %d pages %d spend %v bytes %d stopped %q", res.Jobs, len(res.Pages), res.SpendUSD, res.Bytes, res.Stopped)
	}
}

// A job not seen to complete is charged its whole limit; a job billed past its reservation is
// charged in full, warned about, and ends the crawl with spend: its true bill is uncertain.
func TestJobsOverbillingAndCaps(t *testing.T) {
	s, jobs := jobsService(Micros(0.1), func(sj ServiceJob) (JobResult, error) {
		return JobResult{Returned: 2, Credits: credits(12), Result: Result{Stopped: "time"}}, nil
	})
	var warns []string
	s.Warn = func(w string) { warns = append(warns, w) }
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"},
		Hosts: []string{"acme.example", "docs.acme.example"}, MaxPages: 15, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if g := *jobs; len(g) != 1 || g[0].Limit != 7 {
		t.Errorf("jobs: %+v", g)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "billed $0.0600") || res.SpendUSD != 0.06 || res.Stopped != "spend" {
		t.Errorf("warnings %q, spend %v, stopped %q", warns, res.SpendUSD, res.Stopped)
	}
}

// A job's error ends the crawl with its reservation spent, and the key never appears in the error,
// the pages or the evidence; hosts that aren't public are refused before any job.
func TestJobsErrorRedactsAndKeepsReservation(t *testing.T) {
	key := "fck-" + strings.Repeat("Q", 24)
	s, jobs := jobsService(Micros(1), func(sj ServiceJob) (JobResult, error) {
		return JobResult{Result: Result{Pages: []Page{{URL: "https://acme.example/?k=" + key, Body: []byte("<p>" + key + "</p>")}},
			Evidence: []Line{{Kind: "call", Path: "/v2/crawl/" + key}}}}, errors.New("the service said " + key)
	})
	s.Key = Key(key)
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example"}, MaxPages: 10, MaxBytes: 1 << 20})
	if err == nil || strings.Contains(err.Error(), key) || len(*jobs) != 1 || res.SpendUSD != 0.05 {
		t.Errorf("err %v, %d jobs, spend %v", err, len(*jobs), res.SpendUSD)
	}
	if strings.Contains(res.Pages[0].URL+string(res.Pages[0].Body)+res.Evidence[0].Path, key) {
		t.Errorf("key in %+v", res)
	}
	s.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
	}
	*jobs = nil
	if _, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example"}, MaxPages: 10, MaxBytes: 1 << 20}); err == nil || len(*jobs) != 0 {
		t.Errorf("a private host: err %v, %d jobs", err, len(*jobs))
	}
}

// Time: under 15 seconds left creates no job.
func TestJobsTimeLeft(t *testing.T) {
	now := time.Now()
	s, jobs := jobsService(Micros(1), func(ServiceJob) (JobResult, error) { return JobResult{}, nil })
	s.Now = func() time.Time { return now }
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example"}, MaxPages: 10,
		MaxBytes: 1 << 20, Deadline: now.Add(10 * time.Second)})
	if !errors.Is(err, ErrNoJob) || res.Stopped != "time" || len(*jobs) != 0 {
		t.Errorf("err %v stopped %q jobs %d", err, res.Stopped, len(*jobs))
	}
}

// A completed last job billed past -max-usd makes the crawl's stop "spend".
func TestJobsBilledPastTheBudget(t *testing.T) {
	s, _ := jobsService(Micros(0.05), func(ServiceJob) (JobResult, error) {
		return JobResult{Completed: true, Returned: 10, Credits: credits(40), Result: Result{Stopped: "done"}}, nil
	})
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example"}, MaxPages: 10, MaxBytes: 1 << 20})
	if err != nil || res.Stopped != "spend" || res.SpendUSD != 0.2 {
		t.Errorf("err %v stopped %q spend %v", err, res.Stopped, res.SpendUSD)
	}
}

// A job the service reports completing more pages than its limit, with no count, is charged its
// completed pages at the page price, warned about, and ends the crawl: the next host's job never
// starts.
func TestJobsCompletedPastTheLimit(t *testing.T) {
	s, jobs := jobsService(Micros(1), func(sj ServiceJob) (JobResult, error) {
		return JobResult{CompletedPages: sj.Limit + 5}, nil
	})
	var warns []string
	s.Warn = func(w string) { warns = append(warns, w) }
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"},
		Hosts: []string{"acme.example", "docs.acme.example"}, MaxPages: 14, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if g := *jobs; len(g) != 1 || g[0].Limit != 7 {
		t.Errorf("jobs: %+v", g)
	}
	if len(warns) != 1 || res.SpendUSD != 0.06 || res.Stopped != "spend" || res.Jobs != 1 {
		t.Errorf("warnings %q, spend %v, stopped %q, jobs %d", warns, res.SpendUSD, res.Stopped, res.Jobs)
	}
}

// A job stopped for spend ends the crawl even when its charge fits its reservation.
func TestJobsSpendStopEndsTheCrawl(t *testing.T) {
	s, jobs := jobsService(Micros(1), func(sj ServiceJob) (JobResult, error) {
		return JobResult{Result: Result{Stopped: "spend"}}, nil
	})
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"},
		Hosts: []string{"acme.example", "docs.acme.example"}, MaxPages: 14, MaxBytes: 1 << 20})
	if err != nil || len(*jobs) != 1 || res.Stopped != "spend" || res.SpendUSD != 0.035 {
		t.Errorf("err %v, %d jobs, stopped %q, spend %v", err, len(*jobs), res.Stopped, res.SpendUSD)
	}
}

// A job's error after it was billed past its reservation still counts the spend and the stop.
func TestJobsErrorAfterOverbilling(t *testing.T) {
	s, jobs := jobsService(Micros(1), func(sj ServiceJob) (JobResult, error) {
		return JobResult{CompletedPages: 30}, errors.New("reading the job's pages: timed out")
	})
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"},
		Hosts: []string{"acme.example", "docs.acme.example"}, MaxPages: 14, MaxBytes: 1 << 20})
	if err == nil || len(*jobs) != 1 || res.Stopped != "spend" || res.SpendUSD != 0.15 || res.Jobs != 1 {
		t.Errorf("err %v, %d jobs, stopped %q, spend %v, jobs %d", err, len(*jobs), res.Stopped, res.SpendUSD, res.Jobs)
	}
}

// A crawl canceled between jobs keeps what the finished jobs spent.
func TestJobsCanceledKeepsSpend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s, jobs := jobsService(Micros(1), func(sj ServiceJob) (JobResult, error) {
		cancel()
		return JobResult{Completed: true, Returned: 2, Result: Result{Stopped: "done"}}, nil
	})
	res, err := s.Crawl(ctx, Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"},
		Hosts: []string{"acme.example", "docs.acme.example"}, MaxPages: 14, MaxBytes: 1 << 20})
	if !errors.Is(err, context.Canceled) || len(*jobs) != 1 || res.Jobs != 1 || res.SpendUSD != 0.035 {
		t.Errorf("err %v, %d jobs, jobs %d, spend %v", err, len(*jobs), res.Jobs, res.SpendUSD)
	}
}

// A key the service refused at create made no job: charged nothing and not counted, its call kept
// in the evidence. A 500 at create, or a refusal once the job exists, keeps the reservation.
func TestJobsRefusedKeyAtCreate(t *testing.T) {
	job := Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example"}, MaxPages: 10, MaxBytes: 1 << 20}
	s, _ := jobsService(Micros(1), func(ServiceJob) (JobResult, error) {
		return JobResult{Result: Result{Evidence: []Line{{Kind: "call", Method: "POST", Path: "/v2/crawl", Status: 401}}}},
			fmt.Errorf("creating the crawl job: %w (%w)", ErrUnauthorized, ErrNotCreated)
	})
	res, err := s.Crawl(context.Background(), job)
	if !errors.Is(err, ErrUnauthorized) || res.SpendUSD != 0 || res.Jobs != 0 || len(res.Evidence) != 1 {
		t.Errorf("refused at create: err %v, spend %v, jobs %d, evidence %v", err, res.SpendUSD, res.Jobs, res.Evidence)
	}
	for name, jr := range map[string]JobResult{"a 500 at create": {}, "a refusal after the job was made": {ID: "job-1"}} {
		jerr := errors.New("POST /v2/crawl: 500")
		if jr.ID != "" {
			jerr = fmt.Errorf("polling: %w", ErrUnauthorized)
		}
		s, _ := jobsService(Micros(1), func(ServiceJob) (JobResult, error) { return jr, jerr })
		if res, _ := s.Crawl(context.Background(), job); res.SpendUSD != 0.05 || res.Jobs != 1 {
			t.Errorf("%s: spend %v, jobs %d", name, res.SpendUSD, res.Jobs)
		}
	}
}

// A key refused at a later job's create: the earlier job keeps its charge and count, the refused
// one adds neither, and its error is redacted.
func TestJobsRefusedKeyLater(t *testing.T) {
	key := "fck-" + strings.Repeat("R", 24)
	n := 0
	s, _ := jobsService(Micros(1), func(ServiceJob) (JobResult, error) {
		n++
		if n == 1 {
			return JobResult{ID: "job-1", Completed: true, Returned: 5, Result: Result{Stopped: "done"}}, nil
		}
		return JobResult{Result: Result{Evidence: []Line{{Kind: "call", Method: "POST", Path: "/v2/crawl", Status: 403}}}},
			fmt.Errorf("refused %s: %w (%w)", key, ErrUnauthorized, ErrNotCreated)
	})
	s.Key = Key(key)
	res, err := s.Crawl(context.Background(), Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"},
		Hosts: []string{"acme.example", "docs.acme.example"}, MaxPages: 20, MaxBytes: 1 << 20})
	if !errors.Is(err, ErrUnauthorized) || strings.Contains(err.Error(), key) || res.Jobs != 1 || res.SpendUSD != 0.05 {
		t.Errorf("err %v, jobs %d, spend %v", err, res.Jobs, res.SpendUSD)
	}
}

// A refusal at the first job's create ends the crawl: no later job is created on the reservation
// it didn't spend, and a 401 that isn't marked ErrNotCreated keeps the reservation.
func TestJobsRefusedKeyEndsTheCrawl(t *testing.T) {
	job := Job{Seeds: []string{"https://acme.example/", "https://docs.acme.example/"}, Hosts: []string{"acme.example", "docs.acme.example"},
		MaxPages: 20, MaxBytes: 1 << 20}
	s, jobs := jobsService(Micros(1), func(ServiceJob) (JobResult, error) {
		return JobResult{}, fmt.Errorf("create: %w (%w)", ErrUnauthorized, ErrNotCreated)
	})
	if res, err := s.Crawl(context.Background(), job); err == nil || len(*jobs) != 1 || res.SpendUSD != 0 {
		t.Errorf("err %v, %d runs, spend %v", err, len(*jobs), res.SpendUSD)
	}
	s, _ = jobsService(Micros(1), func(ServiceJob) (JobResult, error) { return JobResult{}, fmt.Errorf("create: %w", ErrUnauthorized) })
	if res, _ := s.Crawl(context.Background(), job); res.SpendUSD != 0.05 || res.Jobs != 1 {
		t.Errorf("unmarked: spend %v, jobs %d", res.SpendUSD, res.Jobs)
	}
}
