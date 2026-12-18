package saxconfig

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// pollSteps is a config's verify step polling a stand-in vendor for "paid", every second for at
// most max seconds, its on_timeout "continue".
func pollSteps(t *testing.T, srv *httptest.Server, max int) []*step {
	t.Helper()
	cfg := strings.Replace(portalConfig, `"tests": TESTS`, `"tests": []`, 1)
	cfg = strings.Replace(cfg, `"api.billing.example/*"`, `"`+strings.TrimPrefix(srv.URL, "http://")+`/*"`, 1)
	cfg = strings.Replace(cfg, `"expect": {"errors"`, `"verify": [{"name": "order", "credential": "acme", "url": "`+srv.URL+`/v1/orders/o1",
	  "poll": {"until": {"fields": {"status": "paid"}}, "every_seconds": 1, "max_seconds": `+strconv.Itoa(max)+`, "on_timeout": "continue"}}],
	  "expect": {"errors"`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.verifySteps["goal/portal"]
}

// vendorSeq answers each request in turn with one of answers ("<status> <body>", or "sleep" first
// to answer only after a delay), repeating the last.
func vendorSeq(answers ...string) (*httptest.Server, func() int) {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		a := answers[min(n, len(answers)-1)]
		n++
		mu.Unlock()
		if rest, ok := strings.CutPrefix(a, "sleep "); ok {
			time.Sleep(2500 * time.Millisecond)
			a = rest
		}
		status, body, _ := strings.Cut(a, " ")
		code := map[string]int{"200": 200, "503": 503, "429": 429, "404": 404}[status]
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// A poll stops at an answer that isn't the vendor's state: a 5xx makes the read unavailable
// (never hidden by a later 200), a 429 is kept with why, for the fault rules to void.
func TestVerifyPollStopsOnUnavailable(t *testing.T) {
	withLoopback(t)
	for _, tc := range []struct {
		name   string
		answer string
		status int
	}{
		{"a 503", `503 {"error": "down"}`, 0},
		{"a 429", `429 {"error": "slow down"}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, count := vendorSeq(`200 {"status": "pending"}`, tc.answer, `200 {"status": "paid"}`)
			defer srv.Close()
			var got []rec.Request
			_ = runVerify(newFakeSetup(), nil, pollSteps(t, srv, 5), "after", func(_ string, q rec.Request) { got = append(got, q) })
			if len(got) != 1 || got[0].Status != tc.status || got[0].Error == "" || count() != 2 {
				t.Errorf("read %+v after %d requests", got, count())
			}
		})
	}
}

// A poll's condition reads only a 2xx answer: a 404 before the object exists is waited past.
func TestVerifyPollWaitsPastA404(t *testing.T) {
	withLoopback(t)
	srv, _ := vendorSeq(`404 {"status": "paid"}`, `200 {"status": "paid"}`)
	defer srv.Close()
	var got []rec.Request
	_ = runVerify(newFakeSetup(), nil, pollSteps(t, srv, 5), "after", func(_ string, q rec.Request) { got = append(got, q) })
	if len(got) != 1 || got[0].Status != 200 || got[0].Polls != 2 {
		t.Errorf("read %+v", got)
	}
}

// An answer that comes back after the poll's window is never taken: the vendor's last answer in
// the window stands, and the poll ran out (a failing condition, not an unavailable read).
func TestVerifyPollLateAnswer(t *testing.T) {
	withLoopback(t)
	srv, _ := vendorSeq(`200 {"status": "pending"}`, `sleep 200 {"status": "paid"}`)
	defer srv.Close()
	var got []rec.Request
	_ = runVerify(newFakeSetup(), nil, pollSteps(t, srv, 2), "after", func(_ string, q rec.Request) { got = append(got, q) })
	if len(got) != 1 || got[0].Status != 200 || !strings.Contains(string(got[0].RespBody), "pending") || got[0].Error != "" {
		t.Errorf("read %+v", got)
	}
}

// A run that ends (canceled, a lost lease) stops a verify step's wait at once.
func TestVerifyStepsStopWithTheRun(t *testing.T) {
	rs := newRunState(newFakeSetup(), nil, nil, false)
	ctx, cancel := context.WithCancel(context.Background())
	rs.ctx = ctx
	cancel()
	start := time.Now()
	if err := rs.sleep(time.Minute); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("sleep %v after %s", err, time.Since(start))
	}
}
