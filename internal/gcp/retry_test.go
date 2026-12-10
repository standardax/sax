package gcp

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/gcp/gcptest"
)

// noSleep records the waits do asks for instead of waiting them.
func noSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var mu sync.Mutex
	var waits []time.Duration
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	return &waits
}

// A 503 or 429 on one object doesn't fail a run's upload: the request is sent again, with backoff,
// honoring Retry-After.
func TestBucketRetriesTransientErrors(t *testing.T) {
	waits := noSleep(t)
	g := gcptest.NewGCS("tok-1")
	defer g.Close()
	b := &Bucket{Name: "bkt", Endpoint: g.URL, Tokens: staticTokens(t, "tok-1")}
	var n atomic.Int32
	g.SetFault(func(r *http.Request) gcptest.Fault {
		switch n.Add(1) {
		case 1:
			return gcptest.Fault{Status: 503}
		case 2:
			return gcptest.Fault{Status: 429, RetryAfter: "7"}
		}
		return gcptest.Fault{}
	})
	if _, err := b.Put(context.Background(), "a", []byte("x"), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := g.Object("bkt", "a"); string(got) != "x" {
		t.Fatalf("stored %q", got)
	}
	if len(*waits) != 2 || (*waits)[1] != 7*time.Second || (*waits)[0] > 500*time.Millisecond {
		t.Fatalf("waits %v", *waits)
	}

	// A 400 isn't sent again; five 503s give up with GCS's message, clipped.
	n.Store(0)
	g.SetFault(func(r *http.Request) gcptest.Fault { n.Add(1); return gcptest.Fault{Status: 400} })
	if _, _, err := b.Get(context.Background(), "a"); err == nil || n.Load() != 1 {
		t.Fatalf("a 400: %v after %d requests", err, n.Load())
	}
	n.Store(0)
	g.SetFault(func(r *http.Request) gcptest.Fault { n.Add(1); return gcptest.Fault{Status: 503} })
	if _, _, err := b.Get(context.Background(), "a"); err == nil || n.Load() != maxAttempts {
		t.Fatalf("persistent 503s: %v after %d requests", err, n.Load())
	}

	// A canceled context stops the retries.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n.Store(0)
	if _, _, err := b.Get(ctx, "a"); err == nil || n.Load() > 1 {
		t.Fatalf("canceled: %v after %d requests", err, n.Load())
	}
}

// GCS's error message is scrubbed and clipped as a token endpoint's is.
func TestBucketErrorMessageClipped(t *testing.T) {
	noSleep(t)
	msg := "denied sk-ant-api03-" + strings.Repeat("A", 40) + " " + strings.Repeat("x", 600)
	srv := newJSONErrorServer(t, 403, msg)
	b := &Bucket{Name: "bkt", Endpoint: srv, Tokens: staticTokens(t, "tok-1")}
	_, _, err := b.Get(context.Background(), "a")
	if err == nil || len(err.Error()) > 450 || strings.Contains(err.Error(), "sk-ant-api03-AAAA") {
		t.Fatalf("%d bytes: %v", len(err.Error()), err)
	}
}

// A message that echoes the request's bearer token doesn't carry it into the error, key-shaped or
// not.
func TestBucketErrorMessageScrubsTheToken(t *testing.T) {
	noSleep(t)
	const tok = "plain-bearer-token-0123456789"
	srv := newJSONErrorServer(t, 403, "token "+tok+" lacks storage.objects.get")
	b := &Bucket{Name: "bkt", Endpoint: srv, Tokens: staticTokens(t, tok)}
	_, _, err := b.Get(context.Background(), "a")
	if err == nil || strings.Contains(err.Error(), tok) || !strings.Contains(err.Error(), "lacks storage.objects.get") {
		t.Fatalf("%v", err)
	}
}

// Requests refused with a 401 at once (a revoked cached token) fetch one new token between them,
// and each is sent again with it.
func TestBucket401RefreshesTheTokenOnce(t *testing.T) {
	noSleep(t)
	g := gcptest.NewGCS("tok-2")
	defer g.Close()
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	gcloud := filepath.Join(dir, "gcloud")
	// The first fetch gives tok-1 (revoked), every later one tok-2.
	script := "#!/bin/sh\necho x >> " + count + "\nif [ $(wc -l < " + count + ") -eq 1 ]; then echo tok-1; else echo tok-2; fi\n"
	if err := os.WriteFile(gcloud, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &Bucket{Name: "bkt", Endpoint: g.URL, Tokens: &Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}}
	if _, err := b.tokens().Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Put(context.Background(), "o"+string(rune('a'+i)), []byte("x"), nil); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	c, _ := os.ReadFile(count)
	if n := strings.Count(string(c), "x"); n != 2 {
		t.Fatalf("gcloud ran %d times, want 2", n)
	}
}

func TestBucketNotFoundIsNotRetried(t *testing.T) {
	noSleep(t)
	g := gcptest.NewGCS("tok-1")
	defer g.Close()
	b := &Bucket{Name: "bkt", Endpoint: g.URL, Tokens: staticTokens(t, "tok-1")}
	if _, _, err := b.Get(context.Background(), "none"); !errors.Is(err, ErrNotFound) || g.Requests["GET"] != 1 {
		t.Fatalf("%v after %d", err, g.Requests["GET"])
	}
}

func newJSONErrorServer(t *testing.T, status int, msg string) string {
	t.Helper()
	g := gcptest.NewGCS("tok-1")
	t.Cleanup(g.Close)
	g.SetFault(func(*http.Request) gcptest.Fault { return gcptest.Fault{Status: status, Message: msg} })
	return g.URL
}
