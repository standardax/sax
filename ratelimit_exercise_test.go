package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// The rate-limit and stale-replay rules read the exercised app's requests with the agent's, in
// the order sent: the app's 429 its own traffic doesn't explain is the account's, and a burst
// counts both.
func TestRateLimitReadsTheApp(t *testing.T) {
	hosts := []string{"api.acme.example"}
	app := func(at time.Duration, status int) rec.Request {
		return rec.Request{Event: rec.Event{Source: string(FromExercise), Phase: "request:go", At: at}, Method: "POST",
			URL: "https://api.acme.example/v1/send", Status: status}
	}
	rr := &rec.Record{Exercise: &rec.Exercise{Requests: []rec.Request{app(100*time.Second, 429)}}}
	f, ok := rateLimitFault(rr, hosts)
	if !ok || len(f.Evidence) != 1 || f.Evidence[0].Kind != "exercise_request" || f.Evidence[0].Index != 0 {
		t.Fatalf("the app's 429: fault %+v, %v", f, ok)
	}
	// Nine of the agent's requests just before the app's tenth: the run's own burst.
	for i := range 9 {
		rr.Requests = append(rr.Requests, rec.Request{Event: rec.Event{At: 95*time.Second + time.Duration(i)*100*time.Millisecond}, Method: "POST",
			URL: "https://api.acme.example/v1/send", Status: 200})
	}
	if f, ok := rateLimitFault(rr, hosts); ok {
		t.Errorf("the run's own burst voided: %+v", f)
	}
	// The app polling a page the cassette froze: a stale replay, cited as the app's.
	poll := func(at time.Duration) rec.Request {
		return rec.Request{Event: rec.Event{Source: string(FromExercise), At: at}, Method: "GET", URL: "https://jobs.example.net/status/1",
			Status: 200, Replay: proxy.ReplayHit}
	}
	rr = &rec.Record{Exercise: &rec.Exercise{Requests: []rec.Request{poll(100 * time.Second), poll(101 * time.Second), poll(102 * time.Second)}}}
	if ev := staleReplays(rr, hosts); len(ev) != 2 || ev[0].Kind != "exercise_request" || ev[0].Index != 1 {
		t.Errorf("the app's frozen polls: %+v", ev)
	}
}
