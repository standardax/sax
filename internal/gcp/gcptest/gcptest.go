// Package gcptest is a stand-in for Cloud Storage's JSON API (the parts gcp.Bucket uses, with
// generation preconditions) and for the token endpoint, for tests.
package gcptest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GCS is an in-memory Cloud Storage.
type GCS struct {
	*httptest.Server
	// Token is the bearer token every request must carry.
	Token string

	mu      sync.Mutex
	objects map[string]map[string]*obj // bucket → name → object
	gen     int64
	// Requests counts requests by method.
	Requests map[string]int
	// Fault, when set, is asked about every request before it's served: a zero Fault serves it.
	Fault func(r *http.Request) Fault
}

// Fault is a failure the stand-in answers with: Status (and Retry-After) in place of the answer,
// or, with Landed, after serving the request (a write that landed whose answer was lost).
type Fault struct {
	Status     int
	RetryAfter string
	Message    string // the error's message ("" for a fixed one)
	Landed     bool
}

type obj struct {
	data    []byte
	gen     int64
	updated time.Time
}

// NewGCS starts a stand-in; Close it when done.
func NewGCS(token string) *GCS {
	g := &GCS{Token: token, objects: map[string]map[string]*obj{}, Requests: map[string]int{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	return g
}

// Object returns an object's content, and whether it exists.
func (g *GCS) Object(bucket, name string) ([]byte, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	o, ok := g.objects[bucket][name]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), o.data...), true
}

// Names lists a bucket's object names, sorted.
func (g *GCS) Names(bucket string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for n := range g.objects[bucket] {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// SetObject writes an object directly, as another writer would.
func (g *GCS) SetObject(bucket, name string, data []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.put(bucket, name, data)
}

func (g *GCS) put(bucket, name string, data []byte) *obj {
	if g.objects[bucket] == nil {
		g.objects[bucket] = map[string]*obj{}
	}
	g.gen++
	o := &obj{data: append([]byte(nil), data...), gen: g.gen, updated: time.Now().UTC()}
	g.objects[bucket][name] = o
	return o
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": msg}})
}

func resource(bucket, name string, o *obj) map[string]any {
	return map[string]any{"bucket": bucket, "name": name, "generation": strconv.FormatInt(o.gen, 10),
		"size": strconv.Itoa(len(o.data)), "updated": o.updated.Format(time.RFC3339Nano)}
}

// SetToken changes the token requests must carry (a revoked one fails every request).
func (g *GCS) SetToken(tok string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Token = tok
}

func (g *GCS) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	tok, fault := g.Token, g.Fault
	g.mu.Unlock()
	if fault != nil {
		if f := fault(r); f.Status != 0 {
			if f.Landed {
				g.serveOK(httptest.NewRecorder(), r, tok)
			}
			if f.RetryAfter != "" {
				w.Header().Set("Retry-After", f.RetryAfter)
			}
			msg := f.Message
			if msg == "" {
				msg = "a fault the test asked for"
			}
			jsonError(w, f.Status, msg)
			return
		}
	}
	g.serveOK(w, r, tok)
}

// SetFault sets Fault.
func (g *GCS) SetFault(f func(r *http.Request) Fault) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Fault = f
}

func (g *GCS) serveOK(w http.ResponseWriter, r *http.Request, tok string) {
	if r.Header.Get("authorization") != "Bearer "+tok {
		jsonError(w, 401, "no or wrong token")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Requests[r.Method]++
	path := r.URL.EscapedPath()
	q := r.URL.Query()
	var precond *int64
	if s := q.Get("ifGenerationMatch"); s != "" {
		n, _ := strconv.ParseInt(s, 10, 64)
		precond = &n
	}
	check := func(bucket, name string) bool {
		if precond == nil {
			return true
		}
		o, ok := g.objects[bucket][name]
		if *precond == 0 {
			return !ok
		}
		return ok && o.gen == *precond
	}
	switch {
	case r.Method == "POST" && strings.HasPrefix(path, "/upload/storage/v1/b/"):
		bucket := unescape(strings.TrimSuffix(strings.TrimPrefix(path, "/upload/storage/v1/b/"), "/o"))
		name := q.Get("name")
		if !check(bucket, name) {
			jsonError(w, 412, "conditionNotMet")
			return
		}
		data, _ := io.ReadAll(r.Body)
		o := g.put(bucket, name, data)
		_ = json.NewEncoder(w).Encode(resource(bucket, name, o))
	case strings.HasPrefix(path, "/storage/v1/b/"):
		rest := strings.TrimPrefix(path, "/storage/v1/b/")
		bucket, objPath, _ := strings.Cut(rest, "/o")
		bucket = unescape(bucket)
		name := unescape(strings.TrimPrefix(objPath, "/"))
		switch {
		case r.Method == "GET" && name == "":
			prefix := q.Get("prefix")
			var names []string
			glob := q.Get("matchGlob")
			for n := range g.objects[bucket] {
				if strings.HasPrefix(n, prefix) && globMatch(glob, n) {
					names = append(names, n)
				}
			}
			sort.Strings(names)
			// Two items a page, so paging is exercised.
			start := 0
			if t := q.Get("pageToken"); t != "" {
				start, _ = strconv.Atoi(t)
			}
			end := min(start+2, len(names))
			var items []map[string]any
			for _, n := range names[start:end] {
				items = append(items, resource(bucket, n, g.objects[bucket][n]))
			}
			resp := map[string]any{"items": items}
			if end < len(names) {
				resp["nextPageToken"] = strconv.Itoa(end)
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == "GET":
			o, ok := g.objects[bucket][name]
			if !ok {
				jsonError(w, 404, "No such object")
				return
			}
			w.Header().Set("x-goog-generation", strconv.FormatInt(o.gen, 10))
			_, _ = w.Write(o.data)
		case r.Method == "DELETE":
			if _, ok := g.objects[bucket][name]; !ok {
				jsonError(w, 404, "No such object")
				return
			}
			if !check(bucket, name) {
				jsonError(w, 412, "conditionNotMet")
				return
			}
			delete(g.objects[bucket], name)
			w.WriteHeader(204)
		default:
			jsonError(w, 405, "unsupported")
		}
	default:
		jsonError(w, 404, "unknown path")
	}
}

// globMatch supports the matchGlob shapes sax uses: "" (everything), and "**/" followed by a name
// that may hold one {a,b} group ("**/{record,classification}.json"): an object whose last path
// element is one of the names.
func globMatch(glob, name string) bool {
	if glob == "" {
		return true
	}
	pat := strings.TrimPrefix(glob, "**/")
	names := []string{pat}
	if i, j := strings.Index(pat, "{"), strings.Index(pat, "}"); i >= 0 && j > i {
		names = nil
		for _, a := range strings.Split(pat[i+1:j], ",") {
			names = append(names, pat[:i]+a+pat[j+1:])
		}
	}
	base := name[strings.LastIndex(name, "/")+1:]
	for _, n := range names {
		if n == base {
			return true
		}
	}
	return false
}

func unescape(s string) string {
	out := strings.Builder{}
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				out.WriteByte(byte(n))
				i += 2
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}
