package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const storageEndpoint = "https://storage.googleapis.com"

// ErrNotFound is an object (or bucket) that isn't there.
var ErrNotFound = errors.New("not found")

// ErrPrecondition is a generation precondition that failed: someone else wrote the object first.
var ErrPrecondition = errors.New("precondition failed")

// Bucket is one Cloud Storage bucket, through the JSON API.
type Bucket struct {
	Name     string
	Tokens   *Tokens      // nil for DefaultTokens
	Endpoint string       // "" for storage.googleapis.com; a stand-in for tests
	Client   *http.Client // nil for a default
}

// Object is an object's listing.
type Object struct {
	Name       string
	Generation int64
	Size       int64
	Updated    time.Time
}

// ParseURL splits gs://bucket/prefix into the bucket and the prefix (without slashes at either
// end; "" for the bucket's root).
func ParseURL(u string) (bucket, prefix string, err error) {
	rest, ok := strings.CutPrefix(u, "gs://")
	if !ok {
		return "", "", fmt.Errorf("%q isn't a gs:// URL", u)
	}
	bucket, prefix, _ = strings.Cut(rest, "/")
	if !validBucket(bucket) {
		return "", "", fmt.Errorf("%q: %q isn't a bucket name", u, bucket)
	}
	return bucket, strings.Trim(prefix, "/"), nil
}

func validBucket(b string) bool {
	if len(b) < 3 || len(b) > 222 {
		return false
	}
	for _, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func (b *Bucket) endpoint() string {
	if b.Endpoint != "" {
		return strings.TrimSuffix(b.Endpoint, "/")
	}
	return storageEndpoint
}

// client never follows a redirect: Go would resend the request, and its body, to wherever it
// points.
func (b *Bucket) client() *http.Client {
	return noRedirects(b.Client, 10*time.Minute)
}

func (b *Bucket) tokens() *Tokens {
	if b.Tokens != nil {
		return b.Tokens
	}
	return DefaultTokens()
}

// maxObject is the most a response's body may hold (an object read whole): a larger one is an
// error, never a truncated body. A variable for tests.
var maxObject int64 = 1 << 30

// retryable is a status worth sending again: a timeout, a rate limit, or a server error.
func retryable(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// maxAttempts is how many times a request is sent before its error is returned.
const maxAttempts = 5

// backoff is the wait before attempt n+1 (n from 1): full jitter on 0.5s·2^(n-1), at most 8s,
// or the server's Retry-After (seconds, at most 30s) when it gave one.
func backoff(n int, retryAfter string) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s >= 0 {
		return min(time.Duration(s)*time.Second, 30*time.Second)
	}
	ceil := min(500*time.Millisecond<<(n-1), 8*time.Second)
	return time.Duration(rand.Int64N(int64(ceil) + 1))
}

// sleep waits d or until ctx is done (a variable: tests don't wait).
var sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// do sends a request with the bearer token and returns a 2xx response's body. A network error, a
// body cut short, 408, 429 or a 5xx is sent again, up to maxAttempts, with backoff, never past ctx:
// every request sax sends is safe to resend (reads, whole-object uploads, and writes and deletes
// conditional on a generation, whose landed first try comes back as 412 or 404 for the caller to
// read). A 401 is sent once more with a fresh token (a cached one may have been revoked or expired
// early).
func (b *Bucket) do(ctx context.Context, method, u string, body []byte, hdr map[string]string) ([]byte, http.Header, error) {
	refreshed := false
	for attempt := 1; ; attempt++ {
		rb, h, status, retryAfter, err := b.once(ctx, method, u, body, hdr)
		switch {
		case err == nil:
			return rb, h, nil
		case status == http.StatusUnauthorized && !refreshed:
			refreshed = true
			attempt-- // not counted: a different request, with a new token
			continue
		case ctx.Err() != nil || attempt >= maxAttempts || (status != 0 && !retryable(status)):
			return nil, nil, err
		}
		if serr := sleep(ctx, backoff(attempt, retryAfter)); serr != nil {
			return nil, nil, err
		}
	}
}

// once sends the request once. status is the response's (0 when none came, or its body couldn't
// be read: both worth retrying), with its Retry-After.
func (b *Bucket) once(ctx context.Context, method, u string, body []byte, hdr map[string]string) ([]byte, http.Header, int, string, error) {
	ts := b.tokens()
	tok, err := ts.Token(ctx)
	if err != nil {
		return nil, nil, -1, "", err // not retried here: Token has its own sources and timeouts
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, nil, -1, "", err
	}
	req.Header.Set("authorization", "Bearer "+tok)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return nil, nil, 0, "", plainErr(err)
	}
	rb, err := io.ReadAll(io.LimitReader(resp.Body, maxObject+1))
	resp.Body.Close()
	if err != nil {
		return nil, nil, 0, "", plainErr(err)
	}
	if int64(len(rb)) > maxObject {
		return nil, nil, -1, "", fmt.Errorf("Cloud Storage: a response over %d bytes", maxObject)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, resp.StatusCode, "", ErrNotFound
	case resp.StatusCode == http.StatusPreconditionFailed:
		return nil, nil, resp.StatusCode, "", ErrPrecondition
	case resp.StatusCode == http.StatusUnauthorized:
		ts.invalidate(tok)
		fallthrough
	case resp.StatusCode/100 != 2:
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(rb, &e)
		// Clipped and scrubbed as a token endpoint's message is: it names buckets, objects and
		// principals, and nothing key-shaped, nor the bearer token it was sent, should ride along.
		return nil, nil, resp.StatusCode, resp.Header.Get("Retry-After"), fmt.Errorf("Cloud Storage: HTTP %d %s", resp.StatusCode, scrubMessage(e.Error.Message, []string{tok}))
	}
	return rb, resp.Header, resp.StatusCode, "", nil
}

// Put writes an object. ifGeneration, when not nil, is a precondition: 0 means the object
// mustn't exist yet, any other value that its generation is that one (ErrPrecondition otherwise).
// It returns the new generation.
func (b *Bucket) Put(ctx context.Context, object string, data []byte, ifGeneration *int64) (int64, error) {
	q := url.Values{"uploadType": {"media"}, "name": {object}}
	if ifGeneration != nil {
		q.Set("ifGenerationMatch", strconv.FormatInt(*ifGeneration, 10))
	}
	u := b.endpoint() + "/upload/storage/v1/b/" + url.PathEscape(b.Name) + "/o?" + q.Encode()
	rb, _, err := b.do(ctx, "POST", u, data, map[string]string{"content-type": "application/octet-stream"})
	if err != nil {
		return 0, fmt.Errorf("writing gs://%s/%s: %w", b.Name, object, err)
	}
	var o objectJSON
	if err := json.Unmarshal(rb, &o); err != nil {
		return 0, fmt.Errorf("writing gs://%s/%s: the response isn't JSON", b.Name, object)
	}
	return o.object().Generation, nil
}

// Get reads an object and its generation.
func (b *Bucket) Get(ctx context.Context, object string) ([]byte, int64, error) {
	u := b.endpoint() + "/storage/v1/b/" + url.PathEscape(b.Name) + "/o/" + url.PathEscape(object) + "?alt=media"
	rb, hdr, err := b.do(ctx, "GET", u, nil, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("reading gs://%s/%s: %w", b.Name, object, err)
	}
	gen, _ := strconv.ParseInt(hdr.Get("x-goog-generation"), 10, 64)
	return rb, gen, nil
}

// Delete removes an object; ifGeneration, when not nil, is a precondition as in Put.
func (b *Bucket) Delete(ctx context.Context, object string, ifGeneration *int64) error {
	u := b.endpoint() + "/storage/v1/b/" + url.PathEscape(b.Name) + "/o/" + url.PathEscape(object)
	if ifGeneration != nil {
		u += "?ifGenerationMatch=" + strconv.FormatInt(*ifGeneration, 10)
	}
	if _, _, err := b.do(ctx, "DELETE", u, nil, nil); err != nil {
		return fmt.Errorf("deleting gs://%s/%s: %w", b.Name, object, err)
	}
	return nil
}

// List lists the objects whose names start with prefix, every page.
func (b *Bucket) List(ctx context.Context, prefix string) ([]Object, error) {
	return b.ListGlob(ctx, prefix, "")
}

// ListGlob lists the objects whose names start with prefix and match glob (Cloud Storage's
// matchGlob: ** spans folders, {a,b} alternatives; "" for every object), every page.
func (b *Bucket) ListGlob(ctx context.Context, prefix, glob string) ([]Object, error) {
	var out []Object
	token := ""
	for {
		q := url.Values{"prefix": {prefix}, "fields": {"items(name,generation,size,updated),nextPageToken"}}
		if glob != "" {
			q.Set("matchGlob", glob)
		}
		if token != "" {
			q.Set("pageToken", token)
		}
		u := b.endpoint() + "/storage/v1/b/" + url.PathEscape(b.Name) + "/o?" + q.Encode()
		rb, _, err := b.do(ctx, "GET", u, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("listing gs://%s/%s: %w", b.Name, prefix, err)
		}
		var page struct {
			Items         []objectJSON `json:"items"`
			NextPageToken string       `json:"nextPageToken"`
		}
		if err := json.Unmarshal(rb, &page); err != nil {
			return nil, fmt.Errorf("listing gs://%s/%s: the response isn't JSON", b.Name, prefix)
		}
		for _, it := range page.Items {
			out = append(out, it.object())
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		token = page.NextPageToken
	}
}

// objectJSON is the JSON API's object resource: generation and size are strings.
type objectJSON struct {
	Name       string    `json:"name"`
	Generation string    `json:"generation"`
	Size       string    `json:"size"`
	Updated    time.Time `json:"updated"`
}

func (o objectJSON) object() Object {
	g, _ := strconv.ParseInt(o.Generation, 10, 64)
	s, _ := strconv.ParseInt(o.Size, 10, 64)
	return Object{Name: o.Name, Generation: g, Size: s, Updated: o.Updated}
}
