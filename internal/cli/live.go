package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
)

// FailedRequests prints the run's failed requests (4xx, 5xx, blocked, refused): method, URL, status and
// the start of the response, from the proxy's record, which holds placeholders, never real
// values.
func FailedRequests(w interface{ Write([]byte) (int, error) }, r *rec.Record) {
	const max = 300
	n := 0
	for _, q := range r.Requests {
		if q.Harness || (q.Status < 400 && q.Blocked == "" && q.Refused == "") {
			continue
		}
		if n++; n > 10 {
			fmt.Fprintf(w, "              (more failed requests in record.json)\n")
			return
		}
		body := strings.Join(strings.Fields(string(q.RespBody)), " ")
		if r := []rune(body); len(r) > max { // by rune: a cut never splits a character
			body = string(r[:max]) + "…"
		}
		blocked := ""
		if q.Blocked != "" {
			blocked = " blocked by " + q.Blocked
		}
		if q.Refused != "" {
			blocked = " refused by sax: " + q.Refused
		}
		fmt.Fprintf(w, "              %s %s -> %d%s: %s\n", q.Method, q.URL, q.Status, blocked, body)
	}
}

// ValidateLiveV runs each case's Reference against the real product, in place of an agent, and
// reports whether the case passes there: the proof that a case's expectations match the product.
// Cases without a Reference are reported unverified. It reports whether any case failed; verbose
// also prints every case's assertions (PrintAssertions: each by the checklist's name, a failed one's
// description, a judged one's reason).
func ValidateLiveV(ctx context.Context, w interface{ Write([]byte) (int, error) }, s *suite.Suite, o RunOptions, verbose bool) bool {
	failed := false
	if err := SweepStale(os.Stderr, o.RunDir); err != nil { // diagnostics: stderr
		fmt.Fprintf(w, "error       %v\n", err)
		return true
	}
	lock, err := saxlock.Read(o.SuiteDir)
	if err != nil {
		fmt.Fprintf(w, "error       %v\n", err)
		return true
	}
	var src *srcscan.Pkg
	if lock != nil && len(lock.Accepted) > 0 {
		src, _ = srcscan.Load(o.SuiteDir)
	}
	for _, c := range s.Cases {
		if o.Case != "" && c.ID != o.Case {
			continue
		}
		switch {
		case c.Skip != "":
			fmt.Fprintf(w, "skip        %s: %s\n", c.ID, c.Skip)
			continue
		case c.Reference == "":
			// A reviewed run a person accepted stands in for a Reference while the case is unchanged.
			a, ok := lock.AcceptedRun(c.ID)
			if !ok {
				fmt.Fprintf(w, "unverified  %s: no Reference and no accepted run (sax accept)\n", c.ID)
				continue
			}
			h, basis, err := s.Engine.CaseHash(suite.CaseRef{ID: c.ID}, o.SuiteDir, src)
			if st := saxlock.AcceptanceState(a, h, basis, err); st != "" {
				fmt.Fprintf(w, "unverified  %s: %s\n", c.ID, st)
				continue
			}
			fmt.Fprintf(w, "verified    %s (accepted run %s, %s)\n", c.ID, a.RunID, a.Date)
			continue
		}
		if len(c.Live) > 0 && !o.Live {
			// Live credentials reach real money or real data: only with -allow-live.
			failed = true
			fmt.Fprintf(w, "refused     %s: its credentials %s are Live (real money or real data); validate -live runs such a case only with -allow-live\n",
				c.ID, strings.Join(c.Live, ", "))
			continue
		}
		co := o
		co.Case, co.Reference = c.ID, true
		co.RunDir = filepath.Join(o.RunDir, strings.ReplaceAll(c.ID, "/", "_"))
		if ctx.Err() != nil {
			failed = true
			fmt.Fprintf(w, "error       %s: interrupted\n", c.ID)
			continue
		}
		v, r, err := RunSuiteCase(ctx, s, co)
		switch {
		case err != nil:
			failed = true
			fmt.Fprintf(w, "error       %s: %v\n", c.ID, err)
		case r.Incomplete != "":
			failed = true
			fmt.Fprintf(w, "incomplete  %s: %s\n", c.ID, r.Incomplete)
			FailedRequests(w, r)
		case !v.Passed():
			failed = true
			fmt.Fprintf(w, "FAIL        %s: the Reference doesn't pass; the case's expectations may not match the product\n", c.ID)
			for _, a := range v.Assertions {
				if a.Applied && !a.Pass && a.Role != "advises" {
					fmt.Fprintf(w, "              %s %s: %s\n", a.Kind, a.Source, a.Description)
				}
			}
			FailedRequests(w, r)
		default:
			fmt.Fprintf(w, "verified    %s (%d requests)\n", c.ID, len(r.Requests))
		}
		if verbose && err == nil {
			measure.PrintAssertions(w, v, "              ")
			for _, n := range v.Notes {
				fmt.Fprintf(w, "              note    %s\n", n)
			}
		}
	}
	return failed
}
