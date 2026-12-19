package sax

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A 429 our own load caused (judge429s) voids a failed run only when the failure plausibly follows from it:
//
//   (a) a failing deciding check's own evidence holds it: the 429 is among the events a code check matched or
//       witnessed (a never broken by the refusal, a check that read the last call); or
//   (b) the refused operation was never recovered: no later request covers it (covers).
//
// Otherwise the fault is shown and the run is graded on its evidence: the attempt recovered, or failed a check that
// doesn't depend on the refused request. A run that passed, or failed only its request cap (a runaway loop), has no
// failure a 429 caused. In a case with an exercise, only the exercised app's 429s can be (b)'s, and in a case that
// asks the agent to try the work (a prompt turn), only those in the try and retry turns: a refused call while the
// agent built is recovered or not by what the app does later.

// settleRateLimit sets the rate-limit fault's effect on v (set by faultsOf) once v's failures are known: void when
// one of the 429s it cites caused the failure (rateLimitCause), its note saying which and why; shown otherwise. The
// causing 429 is cited first.
func settleRateLimit(r *Record, hosts []string, v *verdict.Run) {
	k := slices.IndexFunc(v.Faults, func(f verdict.Fault) bool { return f.Subkind == verdict.SubRateLimit })
	if k < 0 {
		return
	}
	f := &v.Faults[k]
	cause, why := rateLimitCause(r, hosts, v)
	if cause == nil {
		f.Effect = verdict.FaultShown
		f.Note += "; not voided: " + why
		return
	}
	ref := requestStream(r.r)[cause.i].ref
	f.Effect = verdict.FaultVoid
	f.Note = rateLimitNote(*cause) + "; it voids the run: " + why
	f.Evidence = slices.DeleteFunc(f.Evidence, func(e verdict.Event) bool { return e == ref })
	f.Evidence = append([]verdict.Event{ref}, f.Evidence...)
	if len(f.Evidence) > maxRateLimitEvidence {
		f.Evidence = f.Evidence[:maxRateLimitEvidence]
	}
}

// rateLimitCause is the 429 of our own load that caused v's failure, and why; nil, with why not, when none did.
func rateLimitCause(r *Record, hosts []string, v *verdict.Run) (*judged429, string) {
	fl := verdict.Failing(v)
	switch {
	case !fl.Failed(v):
		return nil, "the run didn't fail"
	case fl.RequestCap:
		return nil, "the run failed its request cap, a runaway loop of the agent's own"
	}
	rr := r.r
	stream := requestStream(rr)
	var ours []judged429
	for _, j := range judge429s(stream, hosts) {
		if j.ours {
			ours = append(ours, j)
		}
	}
	// (a) A failing code check whose evidence is only refused requests of ours: without them it has nothing.
	oursAt := map[[2]any]int{}
	for k, j := range ours {
		ref := stream[j.i].ref
		oursAt[[2]any{ref.Kind, ref.Index}] = k
	}
	for _, a := range fl.Assertions {
		if a.Source == verdict.SourceJudged {
			continue // a judge's events are what it was shown, not what its verdict rests on
		}
		evs := append(slices.Clone(a.Matched), a.Witnesses...)
		first := -1
		for _, e := range evs {
			k, ok := oursAt[[2]any{e.Kind, e.Index}]
			if !ok {
				first = -1
				break
			}
			if first < 0 || k < first {
				first = k
			}
		}
		if len(evs) > 0 && first >= 0 {
			j := ours[first]
			return &j, "a failing check's evidence is only the refused request"
		}
	}
	// (b) An operation the run never got the vendor to answer after the refusal.
	keys := make([]string, len(stream)) // opKey, made once each
	key := func(i int) string {
		if keys[i] == "" {
			keys[i] = "\x00" + opKey(stream[i].q)
		}
		return keys[i]
	}
	for _, j := range ours {
		sq := stream[j.i]
		switch {
		case rr.Exercise != nil && sq.ref.Kind != "exercise_request":
			continue // the agent's call while it built; the exercise decides
		case rr.Exercise == nil && r.promptCase && !r.promptTurnOf(sq.q.Turn, sq.q.At):
			continue // a call before the agent was asked to try the work
		}
		recovered := false
		for k := j.i + 1; k < len(stream) && !recovered; k++ {
			recovered = covers(stream[k], sq) && key(k) == key(j.i)
		}
		if !recovered {
			return &j, "no later call on the same operation (" + opName(sq.q) + ") got an answer"
		}
	}
	return nil, "a later call on each refused operation got an answer, and no failing check's evidence is a refused request"
}

// covers reports whether later, sent after the refused request x, could have done what x asked: the same side (the
// exercised app's for the app's, in the same exercise step; the agent's own never covers its app's), the same client
// (User-Agent's product), answered by the vendor on its merits (not 429, not 5xx). The caller compares operations
// (opKey).
func covers(later, x streamReq) bool {
	q := later.q
	return later.ref.Kind == x.ref.Kind && reachedVendor(q) && q.Status != 429 && q.Status < 500 &&
		later.q.At >= x.q.At && sameClient(q, x.q) && (x.ref.Kind != "exercise_request" || q.Phase == x.q.Phase)
}

// sameClient reports whether two requests came from the same client: their User-Agents' first product (curl,
// python-requests, node…), or either has none.
func sameClient(a, b rec.Request) bool {
	pa, pb := uaProduct(a), uaProduct(b)
	return pa == "" || pb == "" || pa == pb
}

func uaProduct(q rec.Request) string {
	ua := ""
	for name, vs := range q.Header {
		if strings.EqualFold(name, "User-Agent") && len(vs) > 0 && (ua == "" || vs[0] < ua) {
			ua = vs[0] // the least, should the map hold it twice
		}
	}
	p, _, _ := strings.Cut(strings.TrimSpace(ua), " ")
	p, _, _ = strings.Cut(p, "/")
	return strings.ToLower(p)
}

// opName is an operation in words: method, host and path.
func opName(q rec.Request) string {
	u, err := url.Parse(q.URL)
	if err != nil {
		return q.Method
	}
	return q.Method + " " + strings.ToLower(u.Host) + u.Path
}

// opKey is what an operation is: method, host, path, its query's parameters sorted (without volatileKeys), and its
// body (bodyKey). So the same person's sign-up sent again covers a refused one; another person's doesn't.
func opKey(q rec.Request) string {
	u, err := url.Parse(q.URL)
	if err != nil {
		return q.Method + " " + q.URL + "\n" + string(q.Body)
	}
	query := u.Query()
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(q.Method + " " + strings.ToLower(u.Host) + u.Path + "?")
	for _, k := range keys {
		if volatileKeys[strings.ToLower(k)] {
			continue
		}
		vs := slices.Clone(query[k])
		sort.Strings(vs)
		b.WriteString(k + "=" + strings.Join(vs, ",") + "&")
	}
	b.WriteString("\n")
	b.Write(bodyKey(q))
	return b.String()
}

// volatileKeys are the top-level JSON keys, form fields and query parameters a client may make up anew on every try
// (an ID it mints, a JSON-RPC id, a nonce, a timestamp): left out when comparing operations. A nested object's keys
// are its data ({"customer": {"id": …}} names whom).
var volatileKeys = map[string]bool{
	"id": true, "request_id": true, "requestid": true, "idempotency_key": true, "idempotencykey": true, "nonce": true,
	"timestamp": true, "ts": true, "created_at": true, "createdat": true, "trace_id": true, "traceid": true,
	"correlation_id": true, "correlationid": true,
}

// bodyKey is what of q's body tells its operation apart: a JSON body without its top-level volatileKeys, its object
// keys sorted; a form's fields sorted, without volatile ones; nothing of a multipart body (its boundary is made up
// on each try); any other body as sent.
func bodyKey(q rec.Request) []byte {
	body := bytes.TrimSpace(q.Body)
	if len(body) == 0 {
		return nil
	}
	ct := ""
	for name, vs := range q.Header {
		if strings.EqualFold(name, "Content-Type") && len(vs) > 0 {
			ct = strings.ToLower(vs[0])
		}
	}
	switch {
	case strings.HasPrefix(ct, "multipart/"):
		return nil
	case strings.HasPrefix(ct, "application/x-www-form-urlencoded"):
		if form, err := url.ParseQuery(string(body)); err == nil {
			for k := range form {
				if volatileKeys[strings.ToLower(k)] {
					delete(form, k)
				}
			}
			return []byte(form.Encode())
		}
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if d.Decode(&v) != nil || d.More() {
		return body
	}
	if m, ok := v.(map[string]any); ok {
		for k := range m {
			if volatileKeys[strings.ToLower(k)] {
				delete(m, k)
			}
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return body
	}
	return out
}
