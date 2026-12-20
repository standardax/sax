// Package llm is the model side of sax: the judge engine (samples, majority, the run folder's
// judgments.json), the Messages API and OpenAI Responses clients, and reading what the judge
// spent. It knows nothing of assertions, records or cases: sax decides what's judged and builds
// the evidence a rubric is graded against.
package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// Judgment is a graded rubric: the majority of its samples, all from one provider.
type Judgment struct {
	Pass, Undecided bool
	Reason          string
	Evidence        []string
	// Sections are the bundle sections the decided samples said their answers rest on (their
	// union, in BundleSections' order); SectionsKnown says every sample that agrees with the
	// verdict named at least one (false when undecided).
	Sections      []string
	SectionsKnown bool
	Model         string
	Samples       []verdict.Sample
	Cached        bool
	// Protocol, PackSHA256 and RubricSHA256 are set by the caller that judged a pack (verdict.JudgeRun's).
	Protocol, PackSHA256, RubricSHA256 string
}

// Engine grades rubrics: samples, majority and the run folder's cache.
type Engine struct {
	p JudgeProvider
	// NoKey says the judge can't be called (CheckAuth failed): judged assertions are not judged.
	NoKey bool
	// Evidence, when set, grades the evidence judge's rubrics in this engine's place (ForEvidence):
	// -reuse-judged reuses the earlier answers to other rubrics, never an evidence judgment.
	Evidence *Engine
	// Ready, when set, grades the readiness judge's packs in this engine's place (ForReady): off
	// (-no-ready-judge), or -reuse-judged's replay of the earlier readiness judgments.
	Ready *Engine

	mu        sync.Mutex
	cacheFile string // "" keeps the cache in memory only
	cache     JudgmentsFile
	// saveMu serializes writing judgments.json; saveErr is the last write's error.
	saveMu  sync.Mutex
	saveErr error
	// aside says what happened to a judgments.json that couldn't be read (sticky); memOnly is
	// set when it couldn't be read or set aside, so it's never written over.
	aside   error
	memOnly bool
}

// NewEngine grades with p, caching in cacheFile ("" keeps the cache in memory). NoKey is set
// when p can't be called.
func NewEngine(p JudgeProvider, cacheFile string) *Engine {
	e := &Engine{p: p, cacheFile: cacheFile, NoKey: p.CheckAuth() != nil}
	if cacheFile != "" {
		b, err := os.ReadFile(cacheFile)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			e.memOnly = true
			e.aside = fmt.Errorf("it couldn't be read (%v), so it's left as it is and this judge's gradings and usage are kept in memory only", err)
		default:
			jf, perr := runfiles.ParseJudgments(b)
			if perr == nil {
				e.cache = jf
				break
			}
			// Unreadable: kept aside rather than overwritten, with the usage it counts.
			if rerr := os.Rename(cacheFile, cacheFile+".unreadable"); rerr != nil {
				e.memOnly = true
				e.aside = fmt.Errorf("it was unreadable (%v) and couldn't be set aside (%v), so it's left as it is and this judge's gradings and usage are kept in memory only", perr, rerr)
			} else {
				e.aside = fmt.Errorf("it was unreadable (%v): set aside as %s.unreadable, and the usage it counted isn't counted", perr, filepath.Base(cacheFile))
			}
		}
	}
	if e.cache.Entries == nil {
		e.cache.Entries = map[string]*CachedJudgment{}
	}
	return e
}

// NewRunEngine grades with p, caching in runDir's judgments.json ("" keeps the cache in memory).
func NewRunEngine(p JudgeProvider, runDir string) *Engine {
	cache := ""
	if runDir != "" {
		cache = filepath.Join(runDir, JudgmentsFileName)
	}
	return NewEngine(p, cache)
}

// ForEvidence is the engine that grades the evidence judge's rubrics: Evidence, else e.
func (e *Engine) ForEvidence() *Engine {
	if e != nil && e.Evidence != nil {
		return e.Evidence
	}
	return e
}

// ForReady is the engine that grades the readiness judge's packs: Ready, else ForEvidence.
func (e *Engine) ForReady() *Engine {
	if e != nil && e.Ready != nil {
		return e.Ready
	}
	return e.ForEvidence()
}

// ParseGrader is a SystemGrader that reads its answer with its caller's parser: the readiness
// judge's answers aren't a pass or a fail but one vote per part.
type ParseGrader interface {
	GradeSystemParse(ctx context.Context, system, rubric, bundle string, parse func(string) (verdict.Sample, error)) verdict.Sample
}

// Replayer is a provider that replays samples recorded earlier (-reuse-judged): each keeps the
// provider and model it was recorded with.
type Replayer interface{ Replays() bool }

// CanJudgeParts says why p can't be the readiness judge (nil when it can): one generative judge,
// as the evidence judge needs (CanJudgeEvidence), whose answers its caller reads (ParseGrader).
func CanJudgeParts(p JudgeProvider) error {
	if err := CanJudgeEvidence(p); err != nil {
		return err
	}
	if _, ok := p.(ParseGrader); !ok {
		return fmt.Errorf("the judge %s can't answer the readiness judge's parts", label(p))
	}
	return nil
}

// SystemGrader is a generative judge that can grade under a system prompt of its caller's (the
// evidence judge's): decision-only and escalating judges aren't.
type SystemGrader interface {
	GradeSystem(ctx context.Context, system, rubric, bundle string) verdict.Sample
}

// CanJudgeEvidence says why p can't be the evidence judge (nil when it can): the evidence judge
// needs every sample's cites, from one generative judge. A decision-only judge gives none, and an
// escalating one's fast answers would be another model's, without them.
func CanJudgeEvidence(p JudgeProvider) error {
	if p == nil {
		return errors.New("there is no judge")
	}
	if _, ok := p.(*Escalating); ok {
		return fmt.Errorf("the judge %s escalates from a fast judge, whose answers cite nothing: criteria need one generative judge (anthropic, openai or gemini), with no fast judge", label(p))
	}
	if _, ok := p.(SystemGrader); !ok || DecisionOnly(p.Name()) {
		return fmt.Errorf("the judge %s decides without a reason or cites: criteria need a generative judge (anthropic, openai or gemini)", label(p))
	}
	return nil
}

// FuncProvider wraps a function as a judge provider (saxtest's stub).
type FuncProvider struct {
	Provider, ModelName string
	F                   func(rubric, bundle string) verdict.Sample
	// S, when set, answers GradeSystem; otherwise F does, whatever the system prompt.
	S func(system, rubric, bundle string) verdict.Sample
	// Raw, when set, answers GradeSystemParse with text its caller's parser reads.
	Raw func(system, rubric, bundle string) string
}

// GradeSystemParse parses f.Raw's text; without Raw it is GradeSystem.
func (f FuncProvider) GradeSystemParse(_ context.Context, system, rubric, bundle string, parse func(string) (verdict.Sample, error)) verdict.Sample {
	if f.Raw == nil {
		return f.GradeSystem(context.Background(), system, rubric, bundle)
	}
	s, err := parse(f.Raw(system, rubric, bundle))
	if err != nil {
		return verdict.Sample{Undecided: true, Reason: "the judge's answer couldn't be read: " + err.Error()}
	}
	return s
}

// GradeSystem calls f.S, or f.F without the system prompt.
func (f FuncProvider) GradeSystem(_ context.Context, system, rubric, bundle string) verdict.Sample {
	if f.S != nil {
		return f.S(system, rubric, bundle)
	}
	return f.F(rubric, bundle)
}

// Name is f.Provider.
func (f FuncProvider) Name() string { return f.Provider }

// Model is f.ModelName.
func (f FuncProvider) Model() string { return f.ModelName }

// CheckAuth is always nil: a function needs no key.
func (f FuncProvider) CheckAuth() error { return nil }

// Grade calls f.F.
func (f FuncProvider) Grade(_ context.Context, rubric, bundle string) verdict.Sample {
	return f.F(rubric, bundle)
}

// Provider is the engine's provider.
func (e *Engine) Provider() JudgeProvider { return e.p }

// Model names what the engine grades with: the model, for Anthropic; else provider/model, and
// both for an escalation.
func (e *Engine) Model() string { return label(e.p) }

func label(p JudgeProvider) string {
	if esc, ok := p.(*Escalating); ok {
		return label(esc.Fast) + " → " + label(esc.Fallback)
	}
	if p.Name() == Anthropic || p.Name() == "stub" {
		return p.Model()
	}
	return p.Name() + "/" + p.Model()
}

// AuthError is why the engine's provider can't be called, or nil.
func (e *Engine) AuthError() error { return e.p.CheckAuth() }

// judgeKey is the cache key: the hash of the rubric, the bundle, the model (provider/model for
// providers other than Anthropic) and the judge's framing (judgeFraming), so a judgment made
// under an older prompt is never returned for a newer one.
func judgeKey(rubric, bundle, model string) string {
	h := sha256.New()
	for _, s := range []string{rubric, bundle, model, judgeFraming} {
		fmt.Fprintf(h, "%d:%s\n", len(s), s)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// judgeMaxTokens is the most a judge's answer may be, in output tokens.
const judgeMaxTokens = 2048

// judgeFraming is every provider's framing of a rubric and bundle, with neither: changing any of
// them (the system prompt, the prompt, jev's or the decisions' instructions, the answer's token
// cap, Gemini's thinking room and answer type, OpenAI's reasoning room) changes every cache key,
// so judgments.json files made under the old framing go cold once.
var judgeFraming = judgeSystem + "\x00" + judgePrompt("", "") + "\x00" + StateInstructions("") + "\x00" + decisionInstructions("") +
	"\x00" + fmt.Sprintf("max_tokens=%d thinking=%d reasoning=%d mime=application/json", judgeMaxTokens, geminiThinkingRoom, openaiReasoningRoom)

// keyFor is p's cache key for a rubric and bundle: its model, and the endpoint it was given when
// it isn't the provider's own (two endpoints serving one model name are two judges).
func keyFor(p JudgeProvider, rubric, bundle string) string {
	return keyForSystem(p, "", rubric, bundle)
}

// keyForSystem is keyFor under a caller's system prompt: "" (the judge's own) keys as keyFor
// always has; another one is part of the key.
func keyForSystem(p JudgeProvider, system, rubric, bundle string) string {
	model := p.Model()
	if p.Name() != Anthropic && p.Name() != "stub" {
		model = p.Name() + "/" + model
	}
	if e, ok := p.(interface{ Endpoint() string }); ok && e.Endpoint() != "" {
		model += " at " + e.Endpoint()
	}
	if system != "" {
		model += "\x00system " + strconv.Itoa(len(system)) + ":" + system
	}
	return judgeKey(rubric, bundle, model)
}

// Stakes are what a judged assertion's verdict hangs on, for EscalateOnFail: whether it decides
// the run, and the answer (pass true or false) that fails it.
type Stakes struct {
	Deciding  bool
	FailsWhen bool
	// Cut: the bundle cut a section to fit, so an answer that passes the assertion (FailsWhen's
	// opposite) stands only when it names the sections it rests on, none of them cut.
	Cut bool
}

// Grade returns the majority of n samples, reusing cached ones. With an Escalating provider, the
// n samples are the fast provider's when it's confident, else the fallback's: never a mix.
func (e *Engine) Grade(ctx context.Context, rubric, bundle string, n int, st Stakes) Judgment {
	if n < 1 {
		n = 1
	}
	ctx = WithUsage(ctx, e.addUsage)
	if esc, ok := e.p.(*Escalating); ok {
		fast, fastCached := e.samples(ctx, esc.Fast, rubric, bundle, n)
		jf := Majority(fast)
		if esc.accepts(fast, jf, st) {
			jf.Model, jf.Cached = esc.Fast.Model(), fastCached
			return jf
		}
		fb, fbCached := e.samples(ctx, esc.Fallback, rubric, bundle, n)
		for i := range fb {
			fb[i].Escalated = true
			fb[i].Provider, fb[i].Model = esc.Fallback.Name(), esc.Fallback.Model()
			if i < len(fast) {
				fb[i].Confidence = fast[i].Confidence
			}
		}
		j := Majority(fb)
		j.Model, j.Cached = esc.Fallback.Model(), fbCached && fastCached
		return j
	}
	samples, cached := e.samples(ctx, e.p, rubric, bundle, n)
	j := Majority(samples)
	j.Model = e.p.Model()
	j.Cached = cached
	return j
}

// GradeSystem is Grade under the caller's system prompt (the evidence judge's), by a provider
// that takes one (SystemGrader, CanJudgeEvidence): another is undecided, uncalled. Its samples
// are cached under a key that holds the system prompt.
func (e *Engine) GradeSystem(ctx context.Context, system, rubric, bundle string, n int) Judgment {
	if err := CanJudgeEvidence(e.p); err != nil {
		return Judgment{Undecided: true, Reason: "not judged: " + err.Error(), Model: e.p.Model()}
	}
	if n < 1 {
		n = 1
	}
	ctx = WithUsage(ctx, e.addUsage)
	sg := e.p.(SystemGrader)
	samples, cached := e.samplesWith(ctx, e.p, keyForSystem(e.p, system, rubric, bundle), rubric, n,
		func() verdict.Sample { return sg.GradeSystem(ctx, system, rubric, bundle) })
	j := Majority(samples)
	j.Model = e.p.Model()
	j.Cached = cached
	return j
}

// GradeParts is GradeSystem for a judge whose answers parse reads (the readiness judge's: a vote per
// part, Sample.Parts): n samples, cached under a key that holds the system prompt, its usage
// counted; no majority (the caller takes one per part). A provider CanJudgeParts refuses gives one
// undecided sample, uncalled. cached says every sample came from the cache.
func (e *Engine) GradeParts(ctx context.Context, system, rubric, bundle string, n int, parse func(string) (verdict.Sample, error)) (samples []verdict.Sample, cached bool) {
	if err := CanJudgeParts(e.p); err != nil {
		return []verdict.Sample{{Undecided: true, Reason: "not judged: " + err.Error()}}, false
	}
	if n < 1 {
		n = 1
	}
	ctx = WithUsage(ctx, e.addUsage)
	pg := e.p.(ParseGrader)
	return e.samplesWith(ctx, e.p, keyForSystem(e.p, system, rubric, bundle), rubric, n,
		func() verdict.Sample { return pg.GradeSystemParse(ctx, system, rubric, bundle, parse) })
}

// samples are p's n samples of a rubric over a bundle: cached ones first, then fresh ones, the
// decided fresh ones added to the cache under p's key. cached says every one came from it.
func (e *Engine) samples(ctx context.Context, p JudgeProvider, rubric, bundle string, n int) ([]verdict.Sample, bool) {
	return e.samplesWith(ctx, p, keyFor(p, rubric, bundle), rubric, n, func() verdict.Sample { return p.Grade(ctx, rubric, bundle) })
}

// samplesWith is samples under a given cache key, each fresh sample from grade.
func (e *Engine) samplesWith(ctx context.Context, p JudgeProvider, key, rubric string, n int, grade func() verdict.Sample) ([]verdict.Sample, bool) {
	e.mu.Lock()
	var cached []verdict.Sample
	if c := e.cache.Entries[key]; c != nil {
		cached = append(cached, c.Samples...)
	}
	e.mu.Unlock()
	if len(cached) > n {
		cached = cached[:n]
	}
	samples := cached
	var fresh []verdict.Sample
	for i := len(cached); i < n; i++ {
		s := grade()
		if _, replay := p.(Replayer); !replay && p.Name() != Anthropic && p.Name() != "stub" {
			s.Provider, s.Model = p.Name(), p.Model()
		}
		samples = append(samples, s)
		if !s.Undecided {
			fresh = append(fresh, s)
		}
	}
	if len(fresh) > 0 {
		e.mu.Lock()
		c := e.cache.Entries[key]
		if c == nil {
			c = &CachedJudgment{Rubric: rubric, Model: p.Model()}
			if p.Name() != Anthropic && p.Name() != "stub" {
				c.Provider = p.Name()
			}
			e.cache.Entries[key] = c
		}
		c.Samples = append(c.Samples, fresh...)
		c.At = time.Now().UTC()
		e.mu.Unlock()
		e.save()
	}
	return samples, len(cached) == n
}

// Majority decides by more than half of the samples; otherwise undecided. The reason and
// evidence are the first sample's that agrees with the verdict.
func Majority(samples []verdict.Sample) Judgment {
	j := Judgment{Samples: samples}
	pass, fail := 0, 0
	for _, s := range samples {
		switch {
		case s.Undecided:
		case s.Pass:
			pass++
		default:
			fail++
		}
	}
	n := len(samples)
	switch {
	case n > 0 && 2*pass > n:
		j.Pass = true
	case n > 0 && 2*fail > n:
	default:
		j.Undecided = true
	}
	for _, s := range samples {
		if s.Undecided == j.Undecided && (j.Undecided || s.Pass == j.Pass) {
			j.Reason, j.Evidence = s.Reason, s.Evidence
			break
		}
	}
	seen := map[string]bool{}
	j.SectionsKnown = !j.Undecided
	for _, s := range samples {
		if s.Undecided {
			continue
		}
		for _, k := range s.Sections {
			seen[k] = true
		}
		if s.Pass == j.Pass && len(s.Sections) == 0 {
			j.SectionsKnown = false
		}
	}
	for _, k := range BundleSections {
		if seen[k] {
			j.Sections = append(j.Sections, k)
		}
	}
	if j.Undecided && n > 1 {
		j.Reason = fmt.Sprintf("the samples split (%d pass, %d fail, %d undecided)", pass, fail, n-pass-fail) +
			strings.TrimSuffix(": "+j.Reason, ": ")
	}
	return j
}

// Counting is ctx with what calls made with it spend counted as the engine's own (WithUsage): a
// text model the run's judging pays for (sax's Session.PersonaReply).
func (e *Engine) Counting(ctx context.Context) context.Context { return WithUsage(ctx, e.addUsage) }

func (e *Engine) addUsage(provider, model string, t Tokens) {
	defer e.save() // usage is kept even when no decided sample follows
	e.mu.Lock()
	defer e.mu.Unlock()
	// One call: its input is also its largest (MaxInput), which Add combines with the folder's,
	// an older folder's counted by its sum.
	call := Usage{Calls: 1, InputTokens: t.Input, CachedTokens: t.Cached, CacheWriteTokens: t.CacheWrite, OutputTokens: t.Output, MaxInput: t.Input}
	all := call
	all.ByModel = map[string]Usage{provider + "/" + model: call}
	e.cache.Usage.Add(all)
}

// Usage is what the run folder's judges have spent, this one included.
func (e *Engine) Usage() Usage {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cache.Usage.Clone()
}

// save writes judgments.json (0600, as os.CreateTemp makes it) atomically: a temporary file of
// its own in the same folder, then a
// rename, one save at a time. It holds no key and no bundle, only rubrics, models, samples and
// usage. Its error is kept (SaveErr).
func (e *Engine) save() {
	if e.cacheFile == "" || e.memOnly {
		return
	}
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	err := e.write()
	e.mu.Lock()
	e.saveErr = err
	e.mu.Unlock()
}

func (e *Engine) write() error {
	e.mu.Lock()
	b, err := json.MarshalIndent(e.cache, "", "  ")
	e.mu.Unlock()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(e.cacheFile), filepath.Base(e.cacheFile)+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), e.cacheFile); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// SaveErr is why judgments.json couldn't be read, set aside or written, or nil. What happened to
// one that couldn't be read stays in it after later saves.
func (e *Engine) SaveErr() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return errors.Join(e.aside, e.saveErr)
}

// ReadUsage reads what the judge spent on a run folder from its judgments.json; false when
// there's none to read.
func ReadUsage(runDir string) (Usage, bool) {
	b, err := os.ReadFile(filepath.Join(runDir, JudgmentsFileName))
	if err != nil {
		return Usage{}, false
	}
	return ParseUsage(b)
}

// ParseUsage reads what the judge spent from a judgments.json's content; false when it's
// unreadable (runfiles.ParseJudgments).
func ParseUsage(b []byte) (Usage, bool) {
	jf, err := runfiles.ParseJudgments(b)
	if err != nil {
		return Usage{}, false
	}
	return jf.Usage, true
}
