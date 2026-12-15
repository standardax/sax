package price

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// defaultJSON is sax's own price table, sourced in PRICES.md beside it (a test keeps them the
// same): the models sax's harnesses and judge use by default.
//
//go:embed default.json
var defaultJSON []byte

// Default is sax's built-in price table: every model a harness or the judge uses by default, in
// US dollars per million tokens. Each call returns a fresh copy.
func Default() map[string]Price {
	out, _, err := parse(defaultJSON, "the built-in price table")
	if err != nil {
		panic(err) // the embedded table is checked by its test
	}
	return out
}

// Table is the price table a run uses: Default, with the table at path (if any) laid over it, so
// -prices adds models and changes the prices of the built-in ones without having to repeat the
// rest. An entry without web_search keeps the built-in model's search fee, and one without long its
// long-prompt tier: changing a model's token prices never drops either.
func Table(path string) (map[string]Price, error) {
	out := Default()
	if path == "" {
		return out, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return overlay(out, b, "price table "+path)
}

// overlay lays the table b over out (Default's), as Table does, and returns out.
func overlay(out map[string]Price, b []byte, what string) (map[string]Price, error) {
	over, given, err := parse(b, what)
	if err != nil {
		return nil, err
	}
	for m, p := range over {
		if !given.search[m] {
			p.WebSearch = builtIn(out, m).WebSearch
		}
		if built := builtIn(out, m); !given.long[m] {
			p.LongAbove, p.LongInput, p.LongCachedInput, p.LongCacheWrite, p.LongOutput =
				built.LongAbove, built.LongInput, built.LongCachedInput, built.LongCacheWrite, built.LongOutput
		}
		out[m] = p
	}
	return out, nil
}

// builtIn is the built-in entry an overlay's model m inherits a long-prompt tier from: m's own, else
// that of the model ID after a provider prefix ("anthropic/claude-haiku-5-5", "openai:gpt-6.2-sol",
// the last part of "openrouter/openai/gpt-6.2-sol"), as lookups fall back to it: a table keyed by
// a harness's full model name never drops the model's tier.
func builtIn(table map[string]Price, m string) Price {
	if p, ok := table[m]; ok {
		return p
	}
	for _, sep := range []string{"/", ":"} {
		if i := strings.LastIndex(m, sep); i >= 0 {
			if p, ok := table[m[i+1:]]; ok {
				return p
			}
		}
	}
	return Price{}
}

// Load reads a price table: a JSON object from model name to {"input", "cached_input",
// "cache_write", "output"}, each in US dollars per million tokens, and "web_search", in US dollars
// per 1,000 searches. A model without cached_input pays input for cached tokens too, one without
// cache_write pays input for cache writes (as does a cache_write of 0), and one without web_search
// (or with 0) has its searches charged at its provider's highest fee (Codex's OpenAIWebSearch,
// agy's GoogleWebSearch), and Cursor's, and other harnesses' estimates, at HighestWebSearch. An
// optional "long": {"above", "input", "cached_input", "cache_write", "output"} is the model's
// long-prompt tier (Price.LongAbove): above (prompt tokens, over 0), input and output required,
// cached_input and cache_write defaulting to its input.
func Load(path string) (map[string]Price, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out, _, err := parse(b, "price table "+path)
	return out, err
}

// parse reads a table, and which models' entries give web_search and long.
func parse(b []byte, what string) (map[string]Price, set, error) {
	var raw map[string]struct {
		Input       *float64 `json:"input"`
		CachedInput *float64 `json:"cached_input"`
		CacheWrite  *float64 `json:"cache_write"`
		Output      *float64 `json:"output"`
		WebSearch   *float64 `json:"web_search"`
		Long        *struct {
			Above       int64    `json:"above"`
			Input       *float64 `json:"input"`
			CachedInput *float64 `json:"cached_input"`
			CacheWrite  *float64 `json:"cache_write"`
			Output      *float64 `json:"output"`
		} `json:"long"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, set{}, fmt.Errorf("%s: %w", what, err)
	}
	out, searchSet, longSet := map[string]Price{}, map[string]bool{}, map[string]bool{}
	for m, p := range raw {
		if !modelName(m) {
			return nil, set{}, fmt.Errorf("%s: model name %q: want printable characters and no spaces", what, m)
		}
		if p.Input == nil || p.Output == nil {
			return nil, set{}, fmt.Errorf("%s: model %s needs input and output", what, m)
		}
		pr := Price{Input: *p.Input, Output: *p.Output, CachedInput: *p.Input, CacheWrite: *p.Input}
		if p.CachedInput != nil {
			pr.CachedInput = *p.CachedInput
		}
		if p.CacheWrite != nil {
			pr.CacheWrite = *p.CacheWrite
		}
		if p.WebSearch != nil {
			pr.WebSearch, searchSet[m] = *p.WebSearch, true
		}
		if l := p.Long; l != nil {
			if l.Above <= 0 || l.Input == nil || l.Output == nil {
				return nil, set{}, fmt.Errorf("%s: model %s's long needs above (over 0), input and output", what, m)
			}
			pr.LongAbove, pr.LongInput, pr.LongOutput = l.Above, *l.Input, *l.Output
			pr.LongCachedInput, pr.LongCacheWrite = *l.Input, *l.Input
			if l.CachedInput != nil {
				pr.LongCachedInput = *l.CachedInput
			}
			if l.CacheWrite != nil {
				pr.LongCacheWrite = *l.CacheWrite
			}
		}
		if pr.Input < 0 || pr.CachedInput < 0 || pr.CacheWrite < 0 || pr.Output < 0 || pr.WebSearch < 0 ||
			pr.LongInput < 0 || pr.LongCachedInput < 0 || pr.LongCacheWrite < 0 || pr.LongOutput < 0 {
			return nil, set{}, fmt.Errorf("%s: model %s has a negative price", what, m)
		}
		longSet[m] = p.Long != nil
		out[m] = pr
	}
	return out, set{search: searchSet, long: longSet}, nil
}

// modelName reports whether m can name a model: not empty, printable, no spaces, so a name can't
// forge a line in what sax prints.
func modelName(m string) bool {
	if m == "" {
		return false
	}
	for _, r := range m {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// set is which of a table's models give web_search, and which give long.
type set struct{ search, long map[string]bool }
