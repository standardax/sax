package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
)

// providerReadTimeout bounds one live read of the proxy's record for providerRefused: a read
// that takes longer gives no answer, and the harness doesn't cut its turn.
const providerReadTimeout = 10 * time.Second

// harnessCall is what providerRefused keeps of a request carrying the harness's key: when it
// arrived (the sandbox's clock) and how it was answered.
type harnessCall struct {
	t                 time.Time
	status            int
	waitMS            int64 // how long the proxy held it through its provider's refusals
	gaveUp            bool  // the proxy gave up holding it and passed the refusal on
	blocked, refused  bool
	harness, usingKey bool
}

// providerRefused is harnessapi.SessionEnv.ProviderRefused for a run in sb: it reads the proxy's
// record as it is now and applies providerSeen's rule live. Of the harness's model calls (its own
// traffic, carrying its key) that arrived since since (the host's clock, less providerSeen's 2s
// margin; the proxy's times are the sandbox's, corrected by skew), it takes the last to arrive:
// when the provider answered it 429 or 529, and sax neither blocked nor refused it, it returns
// that status, else 0. A record that can't be read gives 0. It reads only what's new since its
// last read, and is safe to call from any goroutine.
func providerRefused(sb sandbox.Instance, skew time.Duration) func(ctx context.Context, since time.Time) int {
	var mu sync.Mutex
	var off int64
	var calls []harnessCall
	return func(ctx context.Context, since time.Time) int {
		mu.Lock()
		defer mu.Unlock()
		ctx, cancel := context.WithTimeout(ctx, providerReadTimeout)
		defer cancel()
		b, err := readProxyFrom(ctx, sb, off)
		if err != nil {
			return 0
		}
		// Only whole lines: the proxy may be writing the next one.
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			calls = append(calls, harnessCalls(b[:i+1])...)
			off += int64(i + 1)
		}
		return lastRefusal(calls, since.Add(-2*time.Second), skew)
	}
}

// readProxyFrom is requests.jsonl from off: read from there where the sandbox can, else whole and
// cut.
func readProxyFrom(ctx context.Context, sb sandbox.Instance, off int64) ([]byte, error) {
	if fr, ok := sb.(sandbox.ProxyFileFrom); ok && off > 0 {
		if b, err := fr.ReadProxyFileFrom(ctx, "requests.jsonl", off); err == nil {
			return b, nil
		}
	}
	b, err := sb.ReadProxyFile(ctx, "requests.jsonl")
	if err != nil || int64(len(b)) <= off {
		return nil, err
	}
	return b[off:], nil
}

// harnessCalls are the harness's own requests among whole lines of requests.jsonl. A line
// that isn't the harness's traffic is skipped before it's parsed (a big body never is).
func harnessCalls(b []byte) []harnessCall {
	var out []harnessCall
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		if !bytes.Contains(line, []byte(`"harness_traffic":true`)) {
			continue
		}
		var l struct {
			T       time.Time `json:"t"`
			Request struct {
				Status  int      `json:"status"`
				WaitMS  int64    `json:"provider_wait_ms"`
				GaveUp  bool     `json:"provider_gave_up"`
				Blocked string   `json:"blocked"`
				Refused string   `json:"refused"`
				Harness bool     `json:"harness_traffic"`
				Using   []string `json:"using"`
			} `json:"request"`
		}
		if json.Unmarshal(line, &l) != nil {
			continue
		}
		q := l.Request
		out = append(out, harnessCall{t: l.T, status: q.Status, waitMS: q.WaitMS, gaveUp: q.GaveUp, blocked: q.Blocked != "", refused: q.Refused != "",
			harness: q.Harness, usingKey: slices.Contains(q.Using, proxy.HarnessCredential)})
	}
	return out
}

// lastRefusal is providerSeen's rule over calls, live: the last of the harness's key-carrying
// calls answered (its arrival plus the proxy's wait for it) of those arriving at or after from
// (host time; a call's time is the sandbox's less skew), when it was answered as its provider's
// refusal (providerRefusal) and not blocked or refused by sax; else 0.
func lastRefusal(calls []harnessCall, from time.Time, skew time.Duration) int {
	var last *harnessCall
	answered := func(c *harnessCall) time.Time { return c.t.Add(time.Duration(c.waitMS) * time.Millisecond) }
	for i := range calls {
		c := &calls[i]
		if !c.harness || !c.usingKey || c.t.Add(-skew).Before(from) {
			continue
		}
		if last == nil || !answered(c).Before(answered(last)) {
			last = c
		}
	}
	if last == nil || last.blocked || last.refused || !providerRefusal(last.status, last.gaveUp) {
		return 0
	}
	return last.status
}

// proxySource is the sandbox whose proxy record providerRefused reads: the run's own (which may
// read from an offset), else the one the session runs in.
func proxySource(run, sb sandbox.Instance) sandbox.Instance {
	if run != nil {
		return run
	}
	return sb
}
