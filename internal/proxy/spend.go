package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// Charge is what one request to the product costs, as the case declares it: requests with Method
// ("*" or empty for any) to To cost USD, or, with PerItem (a body path to an array, "@root" for a
// body that is one), USD per element, or, with PerBody (a body path to a number: a crawl's
// limit), USD per unit of it, or, with PerResponse (a path to a number in a 2xx response's JSON
// body: a page count), USD per unit of it. A request matching several charges pays the most
// specific one's (pattern.Spec.Specificity). PerItem and PerBody are priced from the request, so
// the cap stops the request that would pass it.
//
// A charge priced from the response is known only once the vendor has answered, so the cap can
// stop the calls after the one that passed it, never that one: under a cap, such requests go one
// at a time (a second waits for the first's answer), and one is refused once the spend has
// reached the cap.
type Charge struct {
	Method      string       `json:"method,omitempty"`
	To          pattern.Spec `json:"to"`
	USD         float64      `json:"usd"`
	PerItem     string       `json:"per_item,omitempty"`
	PerBody     string       `json:"per_body,omitempty"`
	PerResponse string       `json:"per_response,omitempty"`
	// Unit names what PerBody or PerResponse counts ("pages"), for the notes.
	Unit string `json:"unit,omitempty"`
}

// SpendFile is where the proxy keeps the run's counted vendor spend (Spend), rewritten atomically
// as it changes.
const SpendFile = "spend.json"

// Spend is the run's vendor spend, counted from the declared charges: what the requests that
// went through (and got a 2xx, or reached the vendor whole and got no answer) cost, the cap (0 for none), the requests refused at it, and the
// 2xx answers whose cost couldn't be counted (Uncounted: a PerResponse charge that couldn't read
// its count, or a request whose count couldn't be read, let through without a cap; their cost is
// unknown, so under a cap every later charged request is refused).
type Spend struct {
	USD       float64 `json:"usd"`
	CapUSD    float64 `json:"cap_usd,omitempty"`
	Charged   int     `json:"charged"`
	Blocked   int     `json:"blocked"`
	Uncounted int     `json:"uncounted,omitempty"`
	// ReservedUSD is what requests in flight hold against the cap, for the host's Meter.
	ReservedUSD float64 `json:"reserved_usd,omitempty"`
	// Grade, with Config.GradeVendorUSD, is grading's own count under its own cap (its CapUSD); the
	// fields above are then the agent's alone. Without it they count both.
	Grade *Spend `json:"grade,omitempty"`
}

// HostSpend is HostSpendFile's content: what the host's clients have spent and hold reserved, and
// how many of their 2xx responses a PerResponse charge couldn't count (Uncounted: the host's spend
// is then unknown, so under the cap the proxy refuses every later charge, as the host's Meter does
// on the proxy's own Uncounted).
type HostSpend struct {
	// USD and Uncounted are the host's spend under the agent's cap (the verify reads', and with
	// one cap for both Grader.Client's): the proxy's agent count reads them.
	USD       float64 `json:"usd"`
	Uncounted int     `json:"uncounted,omitempty"`
	// GradeUSD and GradeUncounted, with Config.GradeVendorUSD, are Grader.Client's under grading's
	// own cap: the proxy's grading count reads them, never the agent's spend.
	GradeUSD       float64 `json:"grade_usd,omitempty"`
	GradeUncounted int     `json:"grade_uncounted,omitempty"`
	// Grading says grading has begun: with Config.GradeVendorUSD, the proxy's later charges are
	// grading's, under its own cap, and the agent's container's requests no longer count against
	// Config.MaxRequests. Only the host writes the file, out of the agent's reach.
	Grading bool `json:"grading,omitempty"`
	// Session says the agent's session has begun: with Config.MaxRequests, the agent's keyed
	// requests count from then on (Prepare's, the pre-flight's and sax's own tools listing, before
	// it, don't).
	Session bool `json:"session,omitempty"`
	// Exercise is the case's exercise's phase while it runs ("startup", "request:<id>",
	// "settle"; "" otherwise): every request from the agent's container is then the exercised
	// app's, recorded with Source "exercise" and this phase.
	Exercise string `json:"exercise,omitempty"`
	// RunToken is the run's token ({{run.token}}), from the exercise's start: a value sax made, never
	// a secret, so a vendor's echo of it (in a field named token or key) isn't redacted as an
	// unrecognized one, and the record keeps it for the checks that read it.
	RunToken string `json:"run_token,omitempty"`
	// Grade, with Config.StampStage, is the grading command running, by name: written before each
	// one starts, with every process of the agent's (and of the command before) stopped, and kept
	// until the next. "" before grading. The proxy stamps each request with it as it arrives
	// (rec.Request.Stage).
	Grade string `json:"grade,omitempty"`
	// HarnessKey, with HarnessKey.Phased, says whether the harness's key may be used: "on" from the
	// session's start, "off" (latched) once it ends; "" before it. Its calls are refused while
	// it isn't on: Prepare's, the exercise's and Grade's commands run no harness.
	HarnessKey string `json:"harness_key,omitempty"`
}

// spender counts charges and holds the cap.
type spender struct {
	mu       sync.Mutex
	charges  []Charge
	cap      float64
	spend    Spend
	reserved float64
	file     *spendFile // nil writes no file (a Meter)
	grading  bool       // which of file's counts is this spender's: grading's, or the agent's
	maxBody  int64
	// peer is what the cap's other side (the host's Meter for the proxy, the proxy for a Meter)
	// has spent and holds reserved; false when that can't be read, which refuses. post tells
	// that side this one's (spent and reserved). Both nil: this side is the cap's only one. A
	// reservation is posted before peer is read, and the peer does the same, so of two charges
	// racing for the last of the cap at least one sees the other.
	peer func() (float64, bool)
	post func(usd float64, uncounted int) bool
	// closed refuses every charge from now on under a cap (Meter.Close).
	closed bool
	// oneAtATime holds the one response-priced request in flight under a cap: such a request's
	// cost is known only when it's answered, so they go one at a time and the cap is passed by
	// at most the call that reached it.
	oneAtATime chan struct{}
}

// perResponseSlot waits for the turn of a response-priced request under a cap; false when ctx
// ends first (the agent gave up, or the proxy is shutting down), and the request isn't sent.
func (s *spender) perResponseSlot(ctx context.Context) bool {
	if s.cap <= 0 {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case s.oneAtATime <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// releaseSlot ends a response-priced request's turn.
func (s *spender) releaseSlot() {
	if s.cap > 0 {
		<-s.oneAtATime
	}
}

// spending is the proxy's count of the run's vendor spend: one spender under VendorUSD, or, with
// GradeVendorUSD, the agent's and grading's apart, each under its own cap. Charges go to the
// agent's until the host's file says grading has begun, and the agent container's go to
// grading's from then on (latched); a sidecar's (the browser's, a local MCP server's, the
// person's: they outlive the agent's processes) stay the agent's throughout.
type spending struct {
	agent   *spender
	grade   *spender // nil: one cap for both
	host    *hostReader
	grading atomic.Bool
}

// spendFile writes spend.json from the agent's and grading's counts; each spender puts its own,
// holding its mu (the file's mu is always taken after a spender's, never before).
type spendFile struct {
	mu    sync.Mutex
	dir   string
	agent Spend
	grade *Spend
}

// put sets one side's count and rewrites the file; false when it couldn't be written.
func (f *spendFile) put(grading bool, sp Spend) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if grading {
		f.grade = &sp
	} else {
		f.agent = sp
	}
	out := f.agent
	if f.grade != nil {
		g := *f.grade
		out.Grade = &g
	}
	b, err := json.Marshal(out)
	if err != nil {
		return false // never an empty spend.json: the last good one stays
	}
	return writeAtomic(filepath.Join(f.dir, SpendFile), b, 0o600) == nil
}

func newSpending(cfg Config, host *hostReader) *spending {
	if len(cfg.Charges) == 0 {
		return nil
	}
	var file *spendFile
	if cfg.OutDir != "" {
		file = &spendFile{dir: cfg.OutDir}
	}
	sp := &spending{host: host}
	newOne := func(capUSD float64, grading bool) *spender {
		return &spender{charges: cfg.Charges, cap: capUSD, spend: Spend{CapUSD: capUSD}, file: file, grading: grading,
			maxBody: cfg.MaxBody, oneAtATime: make(chan struct{}, 1)}
	}
	sp.agent = newOne(cfg.VendorUSD, false)
	if cfg.HostSpendFile != "" {
		// The agent's cap is shared with the host's clients under it (the verify reads, and
		// Grader.Client's when grading has no cap of its own).
		sp.agent.peer = host.readSpend
	}
	if cfg.GradeVendorUSD > 0 {
		// Grading's own cap is shared with Grader.Client's meter alone.
		sp.grade = newOne(cfg.GradeVendorUSD, true)
		sp.grade.peer = host.readGradeSpend
		sp.grade.write() // its count is in spend.json from the start
	}
	sp.agent.write() // nothing spent yet; New has made OutDir
	return sp
}

// charge counts r, from source (Proxy.source: "" for the agent's container, else a sidecar's),
// against the agent's count or grading's (spender.charge). Only a request from the agent's
// container a charge matches reads the host's file, which, unreadable before grading's start was
// seen, refuses the request (counted as the agent's).
func (sp *spending) charge(r guardReq, source string) (settle settleFunc, ok bool) {
	if sp == nil {
		return nil, true
	}
	if sp.grade == nil {
		return sp.agent.charge(r)
	}
	cands := sp.agent.candidates(r)
	if len(cands) == 0 {
		return nil, true
	}
	if source != "" {
		return sp.agent.chargeCands(cands) // a sidecar's: never grading's
	}
	if !sp.grading.Load() {
		h, ok := sp.host.read()
		if !ok {
			sp.agent.refuse()
			return nil, false
		}
		if h.Grading {
			sp.grading.Store(true)
		}
	}
	if sp.grading.Load() {
		return sp.grade.chargeCands(cands)
	}
	return sp.agent.chargeCands(cands)
}

// hostReader reads HostSpendFile for every reader in the proxy (the exercise's phase, the request
// cap, the spend), with one latch: until the file was first seen there's none (nothing spent, no
// session, no phase); once it was, one missing is being replaced (docker cp) and is read again,
// and a read that still fails is a failure, never an empty file. The host's writes only ever add
// to what it says, so a reader never sees it go back.
type hostReader struct {
	file string
	// mu is held across a read and the latch it sets, so no reader finds the file missing as never
	// written while another has already seen it.
	mu   sync.Mutex
	seen bool
}

// read reads the host's file: false when it couldn't be read.
func (h *hostReader) read() (HostSpend, bool) { return h.readTries(5) }

// readTries is read, trying tries times before it's false.
func (h *hostReader) readTries(tries int) (HostSpend, bool) {
	if h == nil || h.file == "" {
		return HostSpend{}, true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	hs, existed, ok := readHostFileTries(h.file, h.seen, tries)
	h.seen = h.seen || existed
	return hs, ok
}

// readHostFileAt reads file: nothing when there's none and it wasn't seen before; read again
// before false when it can't be read (caught half-written), or is missing after it was seen.
// existed says a read found it.
func readHostFileAt(file string, seen bool) (h HostSpend, existed, ok bool) {
	return readHostFileTries(file, seen, 5)
}

// readHostFileTries is readHostFileAt, trying tries times.
func readHostFileTries(file string, seen bool, tries int) (h HostSpend, existed, ok bool) {
	for i := 0; ; i++ {
		b, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) && !seen && !existed {
			return HostSpend{}, false, true
		}
		existed = existed || err == nil
		h = HostSpend{}
		if err == nil && json.Unmarshal(b, &h) == nil && h.USD >= 0 && !math.IsInf(h.USD, 0) && h.Uncounted >= 0 &&
			h.GradeUSD >= 0 && !math.IsInf(h.GradeUSD, 0) && h.GradeUncounted >= 0 {
			return h, true, true
		}
		if i >= tries-1 {
			return HostSpend{}, existed, false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readSpend reads what the host has spent under the agent's cap: false when that can't be read,
// or is unknown (an uncounted response of the host's), which refuses.
func (h *hostReader) readSpend() (float64, bool) {
	hs, ok := h.read()
	if !ok {
		return 0, false
	}
	return hs.USD, hs.Uncounted == 0
}

// readGradeSpend is readSpend under grading's own cap.
func (h *hostReader) readGradeSpend() (float64, bool) {
	hs, ok := h.read()
	if !ok {
		return 0, false
	}
	return hs.GradeUSD, hs.GradeUncounted == 0
}

// validateCharges checks the charges.
func validateCharges(c *Config) error {
	if c.VendorUSD < 0 || math.IsNaN(c.VendorUSD) || math.IsInf(c.VendorUSD, 0) {
		return fmt.Errorf("config: vendor_usd must be zero or more")
	}
	for i, ch := range c.Charges {
		if err := checkCharge(ch); err != nil {
			return fmt.Errorf("config: charge %d: %v", i, err)
		}
	}
	if c.VendorUSD > 0 && len(c.Charges) == 0 {
		return fmt.Errorf("config: vendor_usd needs charges to count")
	}
	if c.GradeVendorUSD < 0 || math.IsNaN(c.GradeVendorUSD) || math.IsInf(c.GradeVendorUSD, 0) {
		return fmt.Errorf("config: grade_vendor_usd must be zero or more")
	}
	if c.GradeVendorUSD > 0 && len(c.Charges) == 0 {
		return fmt.Errorf("config: grade_vendor_usd needs charges to count")
	}
	if c.GradeVendorUSD > 0 && c.HostSpendFile == "" {
		return fmt.Errorf("config: grade_vendor_usd needs a host_spend_file, where the host says grading has begun")
	}
	if c.MaxRequests < 0 {
		return fmt.Errorf("config: max_requests must be zero (none) or more")
	}
	return nil
}

// checkCharge checks one charge.
func checkCharge(ch Charge) error {
	if ch.To.Host == "" {
		return fmt.Errorf("it has no pattern")
	}
	if err := pattern.CheckPath(ch.To.Path); err != nil {
		return err
	}
	if ch.USD < 0 || math.IsNaN(ch.USD) || math.IsInf(ch.USD, 0) {
		return fmt.Errorf("usd must be zero or more")
	}
	n := 0
	for _, by := range []string{ch.PerItem, ch.PerBody, ch.PerResponse} {
		if by != "" {
			n++
		}
	}
	if n > 1 {
		return fmt.Errorf("give one of per_item, per_body and per_response")
	}
	return nil
}

// candidate is a charge r may pay, with the readings of its body (r, and r.withAlt for a streamed
// body) it's priced on.
type candidate struct {
	ch   Charge
	reqs []guardReq
}

// candidates are the charges r may pay, each once: under each reading a server may make of r
// (reads: each method an override names, the path read loosely, the query beside the body's
// fields, both readings of a streamed body), every charge tied at the top of that reading's order:
// specificity, then a charge naming the method over one for any ("*" or none). The body's fields
// alone aren't a reading here: a query naming a carve-out (?model=cheap) beside a body without the
// key is the carve-out.
func (s *spender) candidates(r guardReq) []candidate {
	if !slices.ContainsFunc(s.charges, func(ch Charge) bool { return r.names(ch.To) }) {
		return nil // no charge names the host: its body isn't parsed for them
	}
	specs := make([]pattern.Spec, len(s.charges))
	for i, ch := range s.charges {
		specs[i] = ch.To
	}
	reqs := []guardReq{r}
	if r.alt != nil {
		reqs = append(reqs, r.withAlt())
	}
	var out []candidate
	at := map[int]int{} // charge index → its place in out
	for ri, rr := range reqs {
		rd := newReads(rr)
		methods := rd.methods
		if rd.anyMethod {
			methods = []string{"*"}
		}
		for _, m := range methods {
			for _, v := range rd.readingsFor(specs, false) {
				var tied []int
				bestScore := -1
				for i, ch := range s.charges {
					named := ch.Method != "" && ch.Method != "*"
					if m != "*" && named && !strings.EqualFold(ch.Method, m) {
						continue
					}
					if _, ok := rd.matchIn(v, ch.To); !ok {
						continue
					}
					sc := 2 * ch.To.Specificity()
					if named {
						sc++
					}
					switch {
					case sc > bestScore:
						tied, bestScore = []int{i}, sc
					case sc == bestScore:
						tied = append(tied, i)
					}
				}
				for _, i := range tied {
					j, ok := at[i]
					if !ok {
						j, at[i] = len(out), len(out)
						out = append(out, candidate{ch: s.charges[i]})
					}
					if n := len(out[j].reqs); n == 0 || n < ri+1 {
						out[j].reqs = append(out[j].reqs, rr)
					}
				}
			}
		}
	}
	return out
}

// costOf is what a candidate costs counted on each of its body readings: the larger, counted only
// when every reading counts it; an uncountable one costs at least its unit price.
func (s *spender) costOf(c candidate) (float64, bool) {
	most, counted := 0.0, true
	for _, rr := range c.reqs {
		cost, ok := s.cost(c.ch, rr)
		if !ok {
			cost = max(cost, c.ch.USD)
		}
		most, counted = max(most, cost), counted && ok
	}
	return most, counted
}

// cost is what r costs under ch (priced per request, per item or per unit of a body number),
// and whether it could be counted: a per-item charge needs the array at its path, and a per-body
// one a number (zero or more) there, so a body the proxy couldn't read whole, or without that
// array or number, can't be counted.
func (s *spender) cost(ch Charge, r guardReq) (float64, bool) {
	if ch.PerItem == "" && ch.PerBody == "" {
		return ch.USD, true
	}
	if !r.bodyOK {
		return 0, false
	}
	if query.DuplicateKeys(r.body) {
		return ch.USD, false // a repeated key: the vendor may count the other value
	}
	var root any = query.AbsentV
	if parsed, ok := query.Parse(r.body, r.header.Get("Content-Type")); ok {
		root = parsed
	}
	// A server merging the query and the body may read the count from either: the larger counts,
	// and one in the query that isn't a count leaves the request uncountable.
	// "@root" names the body itself, which a query can't be: the query isn't read for it, unless a
	// key could add to a root array where a server merges the query into the body (Laravel's
	// json + query: "?1[to]=b" is a second item; "_json" a body's array in some frameworks): that
	// can't be counted.
	var qroot any = query.AbsentV
	atRoot := ch.PerItem == "@root" || ch.PerBody == "@root"
	if r.u != nil && r.u.RawQuery != "" {
		if !atRoot {
			qroot = query.ParseForm(r.u.RawQuery)
		} else if rootMergeKey(r.u.RawQuery) {
			return ch.USD, false
		}
	}
	if ch.PerItem != "" {
		n, found := -1, false
		for i, rt := range []any{root, qroot} {
			if v, ok := query.Value(rt, ch.PerItem); ok {
				if arr, isArr := v.([]any); isArr {
					n, found = max(n, len(arr)), true
				} else if i == 1 && !query.IsAbsent(v) {
					return ch.USD, false
				}
			}
		}
		if found {
			return ch.USD * float64(n), true
		}
	} else {
		best, found := 0.0, false
		for i, rt := range []any{root, qroot} {
			v, ok := query.Value(rt, ch.PerBody)
			if !ok || query.IsAbsent(v) {
				continue
			}
			// A form body's numbers are strings ("limit=5"), which Num reads.
			n, ok := query.Num(v)
			if !ok || n < 0 {
				if i == 1 {
					return ch.USD, false
				}
				continue
			}
			best, found = max(best, n), true
		}
		// A product too large to count (+Inf) is uncountable too, never added to the spend.
		if found && !math.IsInf(ch.USD*best, 0) && !math.IsNaN(ch.USD*best) {
			return ch.USD * best, true
		}
	}
	// No array or number at the path (a body in a format the proxy doesn't parse, or malformed):
	// it can't be counted, so it pays once without a cap and is refused under one.
	return ch.USD, false
}

// rootMergeKey reports whether a query has a top-level key a server merging it into a body that is
// an array could read as an element: a number, or "_json".
func rootMergeKey(rawQuery string) bool {
	for k := range query.LenientForm(rawQuery) {
		base := query.FormKey(k)[0]
		if base == "_json" {
			return true
		}
		if _, err := strconv.ParseUint(strings.TrimSpace(base), 10, 64); err == nil {
			return true
		}
	}
	return false
}

// capClosed reports, holding mu, whether a charged request must be refused before it's priced:
// under a cap, once the spend can't be counted (a response's count couldn't be read).
func (s *spender) capClosed() bool { return s.cap > 0 && (s.closed || s.spend.Uncounted > 0) }

// reserve holds cost against the cap: false (and the request counted as blocked) when it would
// pass it, or the spend so far is unknown. The peer is read without holding mu (reading the
// host's file may wait and retry): the reservation, posted first, stands meanwhile.
func (s *spender) reserve(cost float64) bool {
	s.mu.Lock()
	if s.capClosed() || s.cap > 0 && s.spend.USD+s.reserved+cost > s.cap+1e-9 {
		s.spend.Blocked++
		s.write()
		s.mu.Unlock()
		return false
	}
	s.reserved += cost
	if s.cap <= 0 || s.peer == nil {
		s.mu.Unlock()
		return true
	}
	// Posted first, then the peer read: see the spender's peer.
	ok := s.write()
	s.mu.Unlock()
	other := 0.0
	if ok {
		other, ok = s.peer()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || s.spend.USD+s.reserved+other > s.cap+1e-9 {
		s.reserved -= cost
		s.spend.Blocked++
		s.write()
		return false
	}
	return true
}

// admitPerResponse admits a request priced from its response: under a cap, only while the spend
// so far (with what's reserved) is below it. With a peer, this side's spend is posted first (as
// reserve does), and a post that fails refuses; the peer is read without holding mu. Each side
// holds its own one-at-a-time slot, so the shared cap is passed by at most two such calls, one a
// side.
func (s *spender) admitPerResponse() bool {
	other, ok := 0.0, true
	s.mu.Lock()
	withPeer := s.cap > 0 && s.peer != nil
	if withPeer {
		ok = s.write()
	}
	s.mu.Unlock()
	if withPeer && ok {
		other, ok = s.peer()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || s.capClosed() || s.cap > 0 && s.spend.USD+s.reserved+other >= s.cap-1e-9 {
		s.spend.Blocked++
		s.write()
		return false
	}
	return true
}

// refuse counts a request refused at the cap without being priced (its body couldn't be read).
func (s *spender) refuse() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spend.Blocked++
	s.write()
}

// settle ends a reservation: a 2xx is charged, anything else (an error, a refusal) isn't.
func (s *spender) settle(cost float64, charged bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reserved -= cost
	if charged {
		s.spend.USD += cost
		s.spend.Charged++
	}
	s.write()
}

// settleResponse charges a 2xx response priced from its body: USD times the number at
// PerResponse in its JSON (decoded up to maxBody; the body is restored for the agent). A
// count it can't read leaves the response uncounted, and so does a request the vendor had whole
// (sent) that got no response: it may have been served and billed, at a count nobody saw.
func (s *spender) settleResponse(ch Charge, resp *http.Response, sent bool) {
	if resp == nil && sent {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.spend.Uncounted++
		s.write()
		return
	}
	if resp == nil || resp.StatusCode/100 != 2 {
		s.settle(0, false)
		return
	}
	n, ok := s.responseCount(ch, resp)
	if math.IsInf(ch.USD*n, 0) || math.IsNaN(ch.USD*n) {
		ok = false // a count so large its price overflows: unknown, which closes the cap
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		s.spend.Uncounted++
	} else {
		s.spend.USD += ch.USD * n
		s.spend.Charged++
	}
	s.write()
}

// responseCount reads the number at ch.PerResponse in resp's JSON body, restoring the body.
func (s *spender) responseCount(ch Charge, resp *http.Response) (float64, bool) {
	if resp.Body == nil || streamed(resp) {
		return 0, false
	}
	max := s.maxBody
	if max <= 0 {
		max = 32 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	resp.Body = restoredBody(raw, resp.Body)
	if err != nil || int64(len(raw)) > max {
		return 0, false
	}
	dec, ok := decodeHeader(resp.Header, raw, max)
	if !ok || query.DuplicateKeys(dec) {
		return 0, false
	}
	root, ok := query.Parse(dec, resp.Header.Get("Content-Type"))
	if !ok {
		return 0, false
	}
	v, ok := query.Value(root, ch.PerResponse)
	if !ok {
		return 0, false
	}
	n, ok := query.Num(v)
	if !ok || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

// streamed reports whether a response is a stream the proxy mustn't hold up to read a count from:
// an event stream, or one of unknown length that isn't JSON. Read whole first, it would reach the
// agent only once it ended.
func streamed(resp *http.Response) bool {
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt == "text/event-stream" {
		return true
	}
	return resp.ContentLength < 0 && mt != "application/json" && !strings.HasSuffix(mt, "+json")
}

// write rewrites spend.json (its own side's count), and posts the spend to the cap's other side;
// callers hold mu. false when either couldn't be written.
func (s *spender) write() bool {
	ok := true
	if s.file != nil {
		sp := s.spend
		sp.ReservedUSD = s.reserved
		ok = s.file.put(s.grading, sp)
	}
	if s.post != nil {
		ok = s.post(s.spend.USD+s.reserved, s.spend.Uncounted) && ok
	}
	return ok
}

// settleFunc settles a request's vendor charge: on the vendor's response, or with none (resp nil),
// sent saying whether the vendor had the whole request (the agent gave up waiting for the answer,
// the connection broke after it was written), in which case it may have been served and billed.
type settleFunc func(resp *http.Response, sent bool)

// wroteTrace marks sent once the whole request was written to the vendor (WroteRequest with no
// error): from then on the vendor may serve and bill it whether or not an answer comes back. A body
// streamed on past what the proxy read (streamed) counts as sent once its headers are written: a
// vendor may act on its start while the agent stalls the rest. The mark can come late (HTTP/2
// reports it after its last frame, and a cancel can end the exchange first), or, written to a
// connection the vendor had just closed, early: both are rare, and the early one charges, the safe
// side for a cap.
func wroteTrace(sent *atomic.Bool, streamed bool) *httptrace.ClientTrace {
	t := &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
		if i.Err == nil {
			sent.Store(true)
		}
	}}
	if streamed {
		t.WroteHeaders = func() { sent.Store(true) }
	}
	return t
}

// paid reports whether a request is charged at its reserved price: a 2xx, or no response to a
// request the vendor had whole. Any other response (an error, a refusal) isn't charged.
func paid(resp *http.Response, sent bool) bool {
	if resp == nil {
		return sent
	}
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// charge counts r against the declared charges. It returns how to settle the charge once the
// response is known (nil when none came; nil settle when r costs nothing), or ok false when r
// must be refused at the cap: it would pass it, the cap is reached (a charge priced from the
// response), the spend so far is unknown, or r can't be counted (a per-item or per-body charge
// on a body without its array or number, or one the proxy couldn't read) while a cap is set. Without a cap an
// uncountable request pays once, or nothing when its body couldn't be read.
//
// A request several charges may apply to (candidates: readings that disagree, charges equally
// specific) is never undercharged: the server runs one of them and the proxy can't tell which, so it
// reserves the largest cost it can count among them (a response-priced one's unit price counting
// as a floor), and when any of them can't be counted up front (response-priced, or uncountable) the
// request is uncountable: refused under a cap, and without one charged that amount with the spend
// marked uncounted.
func (s *spender) charge(r guardReq) (settle settleFunc, ok bool) {
	if s == nil {
		return nil, true
	}
	return s.chargeCands(s.candidates(r))
}

// chargeCands is charge on r's candidates.
func (s *spender) chargeCands(cands []candidate) (settle settleFunc, ok bool) {
	if len(cands) == 0 {
		return nil, true
	}
	if len(cands) == 1 {
		return s.chargeOne(cands[0])
	}
	most, unbounded := 0.0, false
	for _, c := range cands {
		if c.ch.PerResponse != "" {
			most, unbounded = max(most, c.ch.USD), true
			continue
		}
		cost, counted := s.costOf(c)
		most, unbounded = max(most, cost), unbounded || !counted
	}
	if !unbounded {
		return s.reserveSettle(most)
	}
	if s.cap > 0 {
		s.refuse()
		return nil, false
	}
	return s.settleUncounted(most), true
}

// settleUncounted settles a request whose cost couldn't be counted, without a cap (under one it's
// refused): the most it can count is charged, and a 2xx marks the spend uncounted, as a response
// whose count can't be read does (settleResponse).
func (s *spender) settleUncounted(most float64) settleFunc {
	return func(resp *http.Response, sent bool) {
		ok := paid(resp, sent)
		s.mu.Lock()
		if ok {
			s.spend.USD += most
			s.spend.Charged++
			s.spend.Uncounted++
		}
		s.write()
		s.mu.Unlock()
	}
}

// chargeOne counts r against the one charge it may pay.
func (s *spender) chargeOne(c candidate) (settle settleFunc, ok bool) {
	ch := c.ch
	if ch.PerResponse != "" {
		if !s.perResponseSlot(c.reqs[0].ctx) {
			return nil, false
		}
		if !s.admitPerResponse() {
			s.releaseSlot()
			return nil, false
		}
		return func(resp *http.Response, sent bool) {
			defer s.releaseSlot()
			s.settleResponse(ch, resp, sent)
		}, true
	}
	var cost float64
	counted := true
	for _, rr := range c.reqs {
		cc, ok := s.cost(ch, rr)
		cost, counted = max(cost, cc), counted && ok
	}
	if !counted {
		if s.cap > 0 {
			s.refuse()
			return nil, false
		}
		return s.settleUncounted(cost), true
	}
	return s.reserveSettle(cost)
}

// reserveSettle reserves cost against the cap and settles it on the response: nothing for a cost of
// zero.
func (s *spender) reserveSettle(cost float64) (settle settleFunc, ok bool) {
	if cost == 0 {
		return nil, true
	}
	if !s.reserve(cost) {
		return nil, false
	}
	return func(resp *http.Response, sent bool) {
		s.settle(cost, paid(resp, sent))
	}, true
}

// charge counts r against the proxy's charges (spender.charge).
func (p *Proxy) charge(r guardReq, source string) (settle settleFunc, ok bool) {
	return p.spend.charge(r, source)
}

// Meter counts the declared charges for requests sent outside the proxy (Grader.Client's, through
// a SwapTransport on the host), as the proxy does. It writes no file: Spend reads it.
type Meter struct{ s *spender }

// NewMeter makes a meter over charges with capUSD (0: no cap); nil without charges. Under a cap
// shared with a running proxy, give it SharedWith first: alone, it is a second budget.
func NewMeter(charges []Charge, capUSD float64) *Meter {
	if len(charges) == 0 {
		return nil
	}
	return &Meter{s: &spender{charges: charges, cap: capUSD, spend: Spend{CapUSD: capUSD}, maxBody: 32 << 20, oneAtATime: make(chan struct{}, 1)}}
}

// SharedWith makes the meter's cap the proxy's too: before each charge it posts what it has spent
// and holds reserved (post: into the proxy's HostSpendFile), then reads what the proxy has
// (proxySpend: its spend.json's USD and ReservedUSD), and charges only while both together stay
// under the cap. Either failing refuses the charge. Call it before the meter's first use.
func (m *Meter) SharedWith(proxySpend func() (Spend, error), post func(HostSpend) error) {
	if m == nil {
		return
	}
	m.s.peer = func() (float64, bool) {
		sp, err := proxySpend()
		if err != nil || sp.Uncounted > 0 {
			return 0, false
		}
		return sp.USD + sp.ReservedUSD, true
	}
	m.s.post = func(usd float64, uncounted int) bool { return post(HostSpend{USD: usd, Uncounted: uncounted}) == nil }
}

// Close refuses every charged request from now on, when the meter has a cap: its phase is over
// (Reset's, once the proxy's cap took over what's left). A meter without a cap keeps counting.
func (m *Meter) Close() {
	if m == nil {
		return
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	m.s.closed = true
}

// Spend is what the meter has counted.
func (m *Meter) Spend() Spend {
	if m == nil {
		return Spend{}
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	return m.s.spend
}

// CheckCharges checks declared charges as the proxy's config does.
func CheckCharges(cs []Charge) error {
	for i, ch := range cs {
		if err := checkCharge(ch); err != nil {
			return fmt.Errorf("charge %d: %v", i, err)
		}
	}
	return nil
}
