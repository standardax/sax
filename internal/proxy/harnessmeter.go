package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

// HarnessSpendFile is where the proxy keeps what the harness's model calls cost (HarnessSpend), as
// it metered them from the provider's own answers: rewritten atomically after each call.
const HarnessSpendFile = "harness-spend.json"

// HarnessSpend is the harness's model spend as the proxy metered it, from every process in the
// sandbox: each answered call's usage priced with sax's table (HarnessKey.Prices).
type HarnessSpend struct {
	// USD is the metered calls' spend, and what usage the unmetered ones read before they broke.
	USD    float64 `json:"usd"`
	CapUSD float64 `json:"cap_usd,omitempty"`
	// Calls are the metered calls answered and counted.
	Calls int `json:"calls"`
	// Unmetered are answered calls whose usage couldn't be read (a stream cut before it, a body
	// that couldn't be read, a call whose answer never came after it was sent): their spend is
	// unknown, so under a cap no later call is sent.
	Unmetered int `json:"unmetered,omitempty"`
	// Unpriced are calls to a model the table lacks, priced at its highest rates (HarnessKey.Ceiling).
	Unpriced int `json:"unpriced,omitempty"`
	// Partial are metered calls a provider's error cut after they reported usage, priced
	// conservatively: the reported input at the full rate, and the more of the reported output and
	// an estimate from the output streamed.
	Partial int `json:"partial,omitempty"`
	// Refused are calls refused at the cap.
	Refused int `json:"refused,omitempty"`
	// RefusedTools counts the model calls refused for a provider-side tool their harness isn't
	// allowed, by the tool's family (HarnessKey.ProviderTools), over HTTP and WebSocket alike.
	RefusedTools map[string]int `json:"refused_tools,omitempty"`
	// SocketRefused counts the WebSocket messages refused, by reason (rec.HarnessRefused*): a socket's
	// refusal has no line of its own in requests.jsonl.
	SocketRefused map[string]int `json:"socket_refused,omitempty"`
	// Models is each model's tokens and spend.
	Models map[string]*HarnessModelSpend `json:"models,omitempty"`
}

// HarnessModelSpend is one model's metered calls.
type HarnessModelSpend struct {
	Calls      int     `json:"calls"`
	Input      int64   `json:"input"`
	Cached     int64   `json:"cached,omitempty"`
	CacheWrite int64   `json:"cache_write,omitempty"`
	Output     int64   `json:"output"`
	Searches   int64   `json:"searches,omitempty"`
	USD        float64 `json:"usd"`
	Unpriced   bool    `json:"unpriced,omitempty"`
}

// HarnessPrice is a model's price for the meter, in dollars per million tokens (price.Price's
// fields) and per 1,000 searches.
type HarnessPrice struct {
	Input           float64 `json:"input"`
	CachedInput     float64 `json:"cached_input"`
	CacheWrite      float64 `json:"cache_write"`
	Output          float64 `json:"output"`
	WebSearch       float64 `json:"web_search,omitempty"`
	LongAbove       int64   `json:"long_above,omitempty"`
	LongInput       float64 `json:"long_input,omitempty"`
	LongCachedInput float64 `json:"long_cached_input,omitempty"`
	LongCacheWrite  float64 `json:"long_cache_write,omitempty"`
	LongOutput      float64 `json:"long_output,omitempty"`
}

// HarnessPriceOf is p as the meter's price.
func HarnessPriceOf(p price.Price) HarnessPrice {
	return HarnessPrice{Input: p.Input, CachedInput: p.CachedInput, CacheWrite: p.CacheWrite, Output: p.Output, WebSearch: p.WebSearch,
		LongAbove: p.LongAbove, LongInput: p.LongInput, LongCachedInput: p.LongCachedInput, LongCacheWrite: p.LongCacheWrite, LongOutput: p.LongOutput}
}

func (h HarnessPrice) price() price.Price {
	return price.Price{Input: h.Input, CachedInput: h.CachedInput, CacheWrite: h.CacheWrite, Output: h.Output, WebSearch: h.WebSearch,
		LongAbove: h.LongAbove, LongInput: h.LongInput, LongCachedInput: h.LongCachedInput, LongCacheWrite: h.LongCacheWrite, LongOutput: h.LongOutput}
}

func (h HarnessPrice) valid() bool {
	for _, v := range []float64{h.Input, h.CachedInput, h.CacheWrite, h.Output, h.WebSearch, h.LongInput, h.LongCachedInput, h.LongCacheWrite, h.LongOutput} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return h.LongAbove >= 0
}

// harnessSlots is how many metered calls (open metered WebSockets included) may be in flight at
// once under a cap: the cap is checked before each, so it's passed by at most the calls in flight
// when it's reached. A harness's CLI runs fewer at once (its main loop, a side call or two).
var harnessSlots = 4

// harnessMeter counts the harness's metered calls under the run's cap (HarnessKey.CapUSD).
type harnessMeter struct {
	wmu     sync.Mutex // held across a write, so the file's last write is the latest count
	mu      sync.Mutex
	cap     float64
	shut    bool // HarnessKey.Closed: every metered call refused
	prices  map[string]price.Price
	ceiling price.Price
	search  float64 // a search's fee per 1,000 where a price has none
	spend   HarnessSpend
	file    string
	lost    bool // the file couldn't be written: no later call is sent under a cap
	slots   chan struct{}
	active  int        // metered calls admitted and not yet over (their exchange still going)
	idle    *sync.Cond // signaled when active drops (drain)
	drained bool       // the proxy has stopped: the count is final, and nothing later changes it
	key     *HarnessKey
	// seen and seenOrder are the IDs of the responses the proxy saw answered (markSeen).
	seen      map[string]bool
	seenOrder []string
	// tainted are the IDs of responses the provider reported with a provider-side tool the
	// harness isn't allowed (taint): never seen, so never continued. The last 4,096 are kept.
	tainted      map[string]bool
	taintedOrder []string
}

func newHarnessMeter(cfg Config) *harnessMeter {
	k := cfg.Harness
	if k == nil {
		return nil
	}
	m := &harnessMeter{key: k, cap: k.CapUSD, shut: k.Closed, prices: map[string]price.Price{}, ceiling: k.Ceiling.price(),
		file: filepath.Join(cfg.OutDir, HarnessSpendFile), slots: make(chan struct{}, harnessSlots)}
	m.search = price.HighestWebSearch
	m.idle = sync.NewCond(&m.mu)
	for name, p := range k.Prices {
		m.prices[strings.ToLower(name)] = p.price()
	}
	m.spend.CapUSD = k.CapUSD
	m.write()
	return m
}

// closed reports whether no metered call may be sent: a closed key's never; under a cap, once the
// spend has reached it, or is unknown (an unmetered call), or the count couldn't be kept.
func (m *harnessMeter) closed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closedLocked()
}

func (m *harnessMeter) closedLocked() bool {
	return m.shut || m.cap > 0 && (m.spend.USD >= m.cap || m.spend.Unmetered > 0 || m.lost)
}

// refuse counts a call refused at the cap.
func (m *harnessMeter) refuse() {
	m.mu.Lock()
	m.spend.Refused++
	m.mu.Unlock()
	m.write()
}

// markSeen keeps a response's ID as one the provider answered on a call the proxy checked
// (seenResponse): over HTTP from the stream's first event naming it, or the whole answer; on a
// socket from the response's first event. The last 4,096 are kept.
func (m *harnessMeter) markSeen(id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tainted[id] {
		return
	}
	if m.seen == nil {
		m.seen = map[string]bool{}
	}
	if !m.seen[id] {
		m.seen[id] = true
		if m.seenOrder = append(m.seenOrder, id); len(m.seenOrder) > 4096 {
			delete(m.seen, m.seenOrder[0])
			m.seenOrder[0] = ""
			m.seenOrder = m.seenOrder[1:]
		}
	}
}

// taint keeps a response's ID as one the provider reported with a provider-side tool the harness
// isn't allowed (its backstop, HarnessKey.serverTool): it's no longer seen, and never will be, so
// no request may continue it.
func (m *harnessMeter) taint(id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.seen, id)
	if m.tainted == nil {
		m.tainted = map[string]bool{}
	}
	if !m.tainted[id] {
		m.tainted[id] = true
		if m.taintedOrder = append(m.taintedOrder, id); len(m.taintedOrder) > 4096 {
			delete(m.tainted, m.taintedOrder[0])
			m.taintedOrder[0] = ""
			m.taintedOrder = m.taintedOrder[1:]
		}
	}
}

// seenResponse reports whether the proxy saw the response id answered on one of the harness's
// calls: a request may continue only one of those (previous_response_id), which carries the tools
// it was made with, all read when it was asked for.
func (m *harnessMeter) seenResponse(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seen[id]
}

// refuseTool counts a call refused for a provider-side tool; refuseSocket a socket message refused
// for reason.
func (m *harnessMeter) refuseTool(family string) {
	m.mu.Lock()
	if m.spend.RefusedTools == nil {
		m.spend.RefusedTools = map[string]int{}
	}
	if _, ok := m.spend.RefusedTools[family]; ok || len(m.spend.RefusedTools) < 32 {
		m.spend.RefusedTools[family]++
	} else {
		m.spend.RefusedTools["other"]++
	}
	m.mu.Unlock()
	m.write()
}

func (m *harnessMeter) refuseSocket(reason string) {
	m.mu.Lock()
	if m.spend.SocketRefused == nil {
		m.spend.SocketRefused = map[string]int{}
	}
	m.spend.SocketRefused[reason]++
	m.mu.Unlock()
	m.write()
}

// begin and end bracket a metered call's exchange, for drain.
func (m *harnessMeter) begin() {
	m.mu.Lock()
	m.active++
	m.mu.Unlock()
}

func (m *harnessMeter) end() {
	m.mu.Lock()
	if m.active > 0 {
		m.active--
	}
	m.idle.Broadcast()
	m.mu.Unlock()
}

// drain waits up to d for the metered calls in flight to end, as the proxy shuts down: one still
// going then is counted unmetered (its spend is unknown), and the count is written a last time.
func (m *harnessMeter) drain(d time.Duration) {
	deadline := time.Now().Add(d)
	t := time.AfterFunc(d, func() {
		m.mu.Lock()
		m.idle.Broadcast()
		m.mu.Unlock()
	})
	defer t.Stop()
	m.mu.Lock()
	for m.active > 0 && time.Now().Before(deadline) {
		m.idle.Wait()
	}
	if m.active > 0 {
		m.spend.Unmetered += m.active
		m.active = 0
	}
	m.drained = true
	m.mu.Unlock()
	m.write()
}

// acquire takes a slot for a metered call under a cap, waiting for one; false when ctx ends first.
func (m *harnessMeter) acquire(ctx context.Context) bool {
	if m.cap <= 0 {
		return true
	}
	select {
	case m.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *harnessMeter) release() {
	if m.cap > 0 {
		<-m.slots
	}
}

// dateSuffixRE is a model name's trailing date: -20261001, -2026-10-01.
var dateSuffixRE = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)

// priceOf is model's price: the table's (exactly, any case, then without a trailing date), else
// the table's highest rates (unpriced).
func (m *harnessMeter) priceOf(model string) (price.Price, bool) {
	for _, name := range MeterNames(model) {
		if p, ok := m.prices[name]; ok {
			return p, true
		}
	}
	return m.ceiling, false
}

// MeterNames are the names the meter looks a model's price up under, in order (HarnessKey.Prices,
// lowercased): the model's, then without a trailing date; none for no model.
func MeterNames(model string) []string {
	name := strings.ToLower(strings.TrimSpace(model))
	if name == "" {
		return nil
	}
	return []string{name, dateSuffixRE.ReplaceAllString(name, "")}
}

// usage is one call's usage as a provider reported it.
type usage struct {
	model    string // the model the answer named
	reqModel string // the model the request named, priced when the answer names none
	variants bool   // the answer may name a variant of the request's model (Chat Completions' providers)
	tokens   price.Tokens
	free     bool    // the call ended in the provider's error before any usage: nothing billed
	partial  bool    // an error cut it after usage was reported: priced conservatively (callMeter.partial)
	usd      float64 // a fixed price (MeterPerCall), used instead of tokens
	id       string  // the response's ID (the Responses API's), "" when it named none
}

// count adds one answered call: its usage priced, or unmetered (its spend unknown, what usage it
// read still priced and added).
func (m *harnessMeter) count(u usage, metered bool) {
	m.markSeen(u.id)
	m.mu.Lock()
	if m.drained { // counted unmetered at the drain already
		m.mu.Unlock()
		return
	}
	switch {
	case !metered:
		// Its spend is unknown past what it read: that counts, priced as a metered call's is.
		m.spend.Unmetered++
		if u.usd > 0 {
			m.spend.USD += u.usd
		} else if t := u.tokens; !u.free && t.Input+t.Cached+t.CacheWrite+t.Output+t.Searches > 0 {
			m.price(u, false)
		}
	case u.free:
	case u.usd > 0:
		m.spend.USD += u.usd
		m.spend.Calls++
	default:
		if m.price(u, true) {
			m.spend.Calls++
			if u.partial {
				m.spend.Partial++
			}
		} else {
			m.spend.Unmetered++
		}
	}
	m.mu.Unlock()
	m.write()
}

// price adds a call's usage, priced from the table, to the spend and its model's (under m.mu);
// call says it's a metered call answered. False when it can't be priced (a number out of range).
func (m *harnessMeter) price(u usage, call bool) bool {
	// The answer's model is priced, the request's only when the answer names none: an answer
	// naming a model the table lacks is priced at its highest rates, and counted unpriced. A Chat
	// Completions provider's answer often names a variant of the model asked for (a provider's
	// prefix, a version): one the table lacks is priced as the request's, still counted unpriced.
	if strings.TrimSpace(u.model) == "" {
		u.model = u.reqModel
	}
	p, known := m.priceOf(u.model)
	if !known && u.variants {
		if rp, ok := m.priceOf(u.reqModel); ok {
			p = rp
		}
	}
	usd := p.SearchFeeOr(m.search).Cost(u.tokens)
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0 {
		return false
	}
	m.spend.USD += usd
	name := strings.ToLower(strings.TrimSpace(u.model))
	if name == "" {
		name = "unknown"
	}
	if !known {
		m.spend.Unpriced++
	}
	if m.spend.Models == nil {
		m.spend.Models = map[string]*HarnessModelSpend{}
	}
	ms := m.spend.Models[name]
	if ms == nil {
		if len(m.spend.Models) >= 64 {
			name = "other"
			if ms = m.spend.Models[name]; ms == nil {
				ms = &HarnessModelSpend{}
			}
		} else {
			ms = &HarnessModelSpend{}
		}
		m.spend.Models[name] = ms
	}
	if call {
		ms.Calls++
	}
	ms.Input += u.tokens.Input
	ms.Cached += u.tokens.Cached
	ms.CacheWrite += u.tokens.CacheWrite
	ms.Output += u.tokens.Output
	ms.Searches += u.tokens.Searches
	ms.USD += usd
	ms.Unpriced = ms.Unpriced || !known
	return true
}

// write rewrites the spend file atomically; one it can't write closes the cap.
func (m *harnessMeter) write() {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.mu.Lock()
	b, err := json.Marshal(m.spend)
	m.mu.Unlock()
	if err == nil {
		tmp := m.file + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, m.file)
		}
	}
	if err != nil {
		m.mu.Lock()
		m.lost = true
		m.mu.Unlock()
	}
}

// validate checks the meter's settings: a cap and prices that are numbers at or above 0.
func (k *HarnessKey) validateMeter() error {
	if k.CapUSD < 0 || math.IsNaN(k.CapUSD) || math.IsInf(k.CapUSD, 0) {
		return fmt.Errorf("config: harness cap_usd %v", k.CapUSD)
	}
	if !k.Ceiling.valid() {
		return fmt.Errorf("config: harness ceiling price isn't valid")
	}
	for name, p := range k.Prices {
		if !p.valid() {
			return fmt.Errorf("config: harness price for %q isn't valid", name)
		}
	}
	return nil
}

// admitMetered admits a metered call under the meter: refused at the cap (the spend cap's 402,
// recorded "harness spend cap"), then, for one that isn't a WebSocket (whose responses each take
// a slot as they're asked for: harnessSocket), refused when its body can't be read (callBody: a
// field named twice could hide a tier), asks for a premium tier or (under a cap) names a model the
// table doesn't price, and given a slot under a cap (waiting for one; a
// client that gives up gets the canceled 503).
func (p *Proxy) admitMetered(w http.ResponseWriter, r *http.Request, e *entry) bool {
	refuse := func() bool {
		p.hm.refuse()
		e.call = nil
		e.line.Request.Refused, e.line.Request.HarnessRefusal = rec.RefusedHarnessSpendCap, rec.HarnessRefusedSpendCap
		p.respondBody(w, e, http.StatusPaymentRequired, []byte(rec.SpendCapBody))
		return false
	}
	if p.hm.closed() {
		return refuse()
	}
	if !e.call.WebSocket && e.call.Meter != MeterPerCall {
		f, ok := callBody(e)
		e.reqModel = requestModel(e)
		reason, why := rec.HarnessRefusedUnreadableBody, "its body can't be read for its model, service tier and tools"
		if ok {
			tool := p.cfg.Harness.refusedTool(e.call.Meter, f)
			if tool == "" && e.call.Meter == MeterOpenAIResponses {
				tool = p.hm.unseenPrevious(f)
			}
			if tool != "" {
				p.logf("%s %s: declares the provider-side tool %s, which its harness isn't allowed", r.Method, e.u.String(), tool)
				p.hm.refuseTool(tool)
				e.call = nil
				e.line.Request.Refused, e.line.Request.HarnessRefusal, e.line.Request.HarnessTool = rec.RefusedHarnessTool, rec.HarnessRefusedProviderTool, tool
				p.forbid(w, e)
				return false
			}
			e.reqMaxOut = requestMaxOut(f)
			reason, why = p.hm.refuseRequest(e.reqModel, f)
		}
		if why != "" {
			p.logf("%s %s: %s", r.Method, e.u.String(), why)
			e.call = nil
			e.line.Request.Refused, e.line.Request.HarnessRefusal = rec.RefusedHarnessCall, reason
			p.forbid(w, e)
			return false
		}
	}
	p.hm.begin()
	e.metered = true
	if e.call.WebSocket {
		return true
	}
	if !p.hm.acquire(r.Context()) {
		e.call = nil
		p.respond(w, e, http.StatusServiceUnavailable, "canceled", "the request was canceled")
		return false
	}
	e.callSlot = true
	if p.hm.closed() { // reached while it waited
		return refuse()
	}
	return true
}

// admitBody reads an unmetered call's body as its API's (HarnessCall.Body: a token count) before
// the key goes into it, as admitMetered does a metered call's: one that can't be read, or that
// declares a provider-side tool the harness isn't allowed or content the provider would fetch
// itself, is refused. It bills nothing, so it takes no slot and meets no cap or price.
func (p *Proxy) admitBody(w http.ResponseWriter, r *http.Request, e *entry) bool {
	f, ok := callBody(e)
	if !ok {
		p.logf("%s %s: its body can't be read for its tools", r.Method, e.u.String())
		e.call = nil
		e.line.Request.Refused, e.line.Request.HarnessRefusal = rec.RefusedHarnessCall, rec.HarnessRefusedUnreadableBody
		p.forbid(w, e)
		return false
	}
	if tool := p.cfg.Harness.refusedTool(e.call.Body, f); tool != "" {
		p.logf("%s %s: declares the provider-side tool %s, which its harness isn't allowed", r.Method, e.u.String(), tool)
		p.hm.refuseTool(tool)
		e.call = nil
		e.line.Request.Refused, e.line.Request.HarnessRefusal, e.line.Request.HarnessTool = rec.RefusedHarnessTool, rec.HarnessRefusedProviderTool, tool
		p.forbid(w, e)
		return false
	}
	return true
}

// premiumTiers are the request fields that buy a provider's pricier service (a priority tier,
// a fast mode), billed at a multiple of the table's price: no call may ask for one.
var premiumTiers = map[string][]string{"service_tier": {"auto", "default", "flex", "standard_only"}, "speed": {"standard"},
	"inference_geo": {"global"}} // Anthropic's: a region's inference is billed at a multiple

// refuseRequest says why a metered call mustn't go (its rec.HarnessRefused* reason and words, ""
// for none): a premium tier asked for, or, under a cap, a model the table doesn't price (its spend
// couldn't be held to the cap).
func (m *harnessMeter) refuseRequest(model string, f map[string]json.RawMessage) (reason, why string) {
	for _, field := range slices.Sorted(maps.Keys(premiumTiers)) {
		ok := premiumTiers[field]
		if v, set := f[field]; set {
			var s string
			if t := string(bytes.TrimSpace(v)); t != "null" && (json.Unmarshal(v, &s) != nil || !slices.Contains(ok, s)) {
				return rec.HarnessRefusedPremiumTier, "asks for a premium service (" + field + ")"
			}
		}
	}
	if m.cap > 0 {
		if _, known := m.priceOf(model); !known {
			return rec.HarnessRefusedUnpricedModel, fmt.Sprintf("names a model the price table lacks (%q) under a spend cap", model)
		}
	}
	return "", ""
}
