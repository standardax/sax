package runfiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"github.com/standardax/sax/internal/verdict"
)

// JudgmentsFileName is the judge's cache in a run folder.
const JudgmentsFileName = "judgments.json"

// JudgmentsFile is a run folder's judgments.json.
type JudgmentsFile struct {
	Entries map[string]*CachedJudgment `json:"entries"` // by a hash of the rubric, the bundle, the judge's model and its framing
	Usage   Usage                      `json:"usage"`   // every judge's calls and tokens over the run folder
}

// ParseJudgments decodes a judgments.json's content. Content that isn't a JSON object is an
// error, and so is a usage with the names a build from before sax's first release wrote (Usage's
// UnmarshalJSON), so that spend is never read as zero.
func ParseJudgments(b []byte) (JudgmentsFile, error) {
	if t := bytes.TrimSpace(b); len(t) == 0 || t[0] != '{' {
		return JudgmentsFile{}, errors.New("it isn't a JSON object")
	}
	var jf JudgmentsFile
	if err := json.Unmarshal(b, &jf); err != nil {
		return JudgmentsFile{}, err
	}
	return jf, nil
}

// CachedJudgment is a rubric's decided samples over one bundle, by one provider's model.
// Undecided samples aren't kept, so the next judge tries again. Provider is empty for Anthropic.
type CachedJudgment struct {
	Rubric   string           `json:"rubric"`             // the rubric graded
	Provider string           `json:"provider,omitempty"` // the judge's provider, "" for Anthropic
	Model    string           `json:"model"`              // the judge's model
	Samples  []verdict.Sample `json:"samples"`            // the decided samples, in order
	At       time.Time        `json:"at"`                 // when it was graded
}

// Usage counts the judge's calls and tokens, over every judge of the run folder. ByModel splits
// them by provider and model ("anthropic/claude-opus-5-5", "openai-decisions/gpt-6-luna"), which
// is what prices them.
type Usage struct {
	Calls       int `json:"calls"` // model calls made
	InputTokens int `json:"input"` // input tokens, CachedTokens and CacheWriteTokens included
	// CachedTokens are the input tokens read from the provider's cache, a part of InputTokens
	// priced at the cached rate.
	CachedTokens int `json:"cached,omitempty"`
	// CacheWriteTokens are the input tokens written to the provider's cache, a part of
	// InputTokens priced at the cache-write rate.
	CacheWriteTokens int `json:"cache_write,omitempty"`
	OutputTokens     int `json:"output"` // output tokens
	// MaxInput is the largest single call's input tokens: whether any call's prompt was over a
	// model's long-prompt price threshold. 0 in files written before sax counted it, where the sum
	// stands in for it (priced as one call, an upper bound).
	MaxInput int              `json:"max_input,omitempty"`
	ByModel  map[string]Usage `json:"by_model,omitempty"` // the same, per model
}

// errOldUsage is a usage in the names a build from before sax's first release wrote.
var errOldUsage = errors.New("its usage was written by a build from before sax's first release (input_tokens, cached_tokens, output_tokens), which this sax doesn't read")

// UnmarshalJSON reads Usage, refusing the names a build from before sax's first release wrote
// (input_tokens, cached_tokens, output_tokens), here or in by_model: judgments.json has no
// schema_version to refuse it by, and those names would read as zero spend.
func (u *Usage) UnmarshalJSON(b []byte) error {
	type plain Usage
	var v struct {
		plain
		OldInput  json.RawMessage `json:"input_tokens"`
		OldCached json.RawMessage `json:"cached_tokens"`
		OldOutput json.RawMessage `json:"output_tokens"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v.OldInput != nil || v.OldCached != nil || v.OldOutput != nil {
		return errOldUsage
	}
	*u = Usage(v.plain)
	return nil
}

// Add adds o's calls and tokens to u.
func (u *Usage) Add(o Usage) {
	u.MaxInput = max(u.maxInput(), o.maxInput())
	u.Calls += o.Calls
	u.InputTokens += o.InputTokens
	u.CachedTokens += o.CachedTokens
	u.CacheWriteTokens += o.CacheWriteTokens
	u.OutputTokens += o.OutputTokens
	for k, v := range o.ByModel {
		if u.ByModel == nil {
			u.ByModel = map[string]Usage{}
		}
		w := u.ByModel[k]
		w.Add(v)
		u.ByModel[k] = w
	}
}

// maxInput is MaxInput, or InputTokens where it's 0 (a usage from before sax counted it): a bound
// on its largest call's input either way, so adding to an older usage never drops its own calls'.
func (u Usage) maxInput() int {
	if u.MaxInput > 0 {
		return u.MaxInput
	}
	return u.InputTokens
}

// Clone is u with its own ByModel (and theirs): Add writes ByModel in place, so a Usage kept to
// compare against later (Since) or copied into another record must not share it.
func (u Usage) Clone() Usage {
	if u.ByModel != nil {
		m := make(map[string]Usage, len(u.ByModel))
		for k, v := range u.ByModel {
			m[k] = v.Clone()
		}
		u.ByModel = m
	}
	return u
}

// Since is what u counts beyond before (an earlier Usage of the same engine).
func (u Usage) Since(before Usage) Usage {
	d := u.minus(before)
	for k, m := range u.ByModel {
		b := before.ByModel[k]
		if m.Calls == b.Calls && m.InputTokens == b.InputTokens && m.CachedTokens == b.CachedTokens &&
			m.CacheWriteTokens == b.CacheWriteTokens && m.OutputTokens == b.OutputTokens && m.MaxInput == b.MaxInput {
			continue
		}
		if d.ByModel == nil {
			d.ByModel = map[string]Usage{}
		}
		d.ByModel[k] = m.minus(b)
	}
	return d
}

// minus is u's counts less b's, without ByModel. Its MaxInput is u's (the largest of every call u
// counts, so at least the largest of those since b) capped at its own input, 0 without any.
func (u Usage) minus(b Usage) Usage {
	d := Usage{Calls: u.Calls - b.Calls, InputTokens: u.InputTokens - b.InputTokens, CachedTokens: u.CachedTokens - b.CachedTokens,
		CacheWriteTokens: u.CacheWriteTokens - b.CacheWriteTokens, OutputTokens: u.OutputTokens - b.OutputTokens}
	if d.InputTokens > 0 && u.MaxInput > 0 {
		d.MaxInput = min(u.MaxInput, d.InputTokens)
	}
	return d
}

// Tokens counts a model's tokens where it reports them by kind (Codex, the Responses API). Its
// names are record.json's (rec.Usage): input, cached, cache_write, output, reasoning.
type Tokens struct {
	Input      int `json:"input"`                 // input tokens, Cached and CacheWrite included
	Cached     int `json:"cached"`                // input tokens read from the cache
	CacheWrite int `json:"cache_write,omitempty"` // input tokens written to the cache
	Output     int `json:"output"`                // output tokens, Reasoning included
	Reasoning  int `json:"reasoning"`             // reasoning tokens
}

// Add adds o's tokens to t.
func (t *Tokens) Add(o Tokens) {
	t.Input += o.Input
	t.Cached += o.Cached
	t.CacheWrite += o.CacheWrite
	t.Output += o.Output
	t.Reasoning += o.Reasoning
}
