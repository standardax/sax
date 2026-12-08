package price

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
)

// defaultJSON is sax's own price table, sourced in PRICES.md beside it (a test keeps them the
// same): the models sax's harnesses and judge use by default.
//
//go:embed default.json
var defaultJSON []byte

// Default is sax's built-in price table: every model a harness or the judge uses by default, in
// US dollars per million tokens. Each call returns a fresh copy.
func Default() map[string]Price {
	out, err := parse(defaultJSON, "the built-in price table")
	if err != nil {
		panic(err) // the embedded table is checked by its test
	}
	return out
}

// Table is the price table a run uses: Default, with the table at path (if any) laid over it, so
// -prices adds models and changes the prices of the built-in ones without having to repeat the
// rest.
func Table(path string) (map[string]Price, error) {
	out := Default()
	if path == "" {
		return out, nil
	}
	over, err := Load(path)
	if err != nil {
		return nil, err
	}
	for m, p := range over {
		out[m] = p
	}
	return out, nil
}

// Load reads a price table: a JSON object from model name to {"input", "cached_input",
// "cache_write", "output"}, each in US dollars per million tokens. A model without cached_input
// pays input for cached tokens too, and one without cache_write pays input for cache writes (as does a cache_write of 0).
func Load(path string) (map[string]Price, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(b, "price table "+path)
}

func parse(b []byte, what string) (map[string]Price, error) {
	var raw map[string]struct {
		Input       *float64 `json:"input"`
		CachedInput *float64 `json:"cached_input"`
		CacheWrite  *float64 `json:"cache_write"`
		Output      *float64 `json:"output"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	out := map[string]Price{}
	for m, p := range raw {
		if p.Input == nil || p.Output == nil {
			return nil, fmt.Errorf("%s: model %s needs input and output", what, m)
		}
		pr := Price{Input: *p.Input, Output: *p.Output, CachedInput: *p.Input, CacheWrite: *p.Input}
		if p.CachedInput != nil {
			pr.CachedInput = *p.CachedInput
		}
		if p.CacheWrite != nil {
			pr.CacheWrite = *p.CacheWrite
		}
		if pr.Input < 0 || pr.CachedInput < 0 || pr.CacheWrite < 0 || pr.Output < 0 {
			return nil, fmt.Errorf("%s: model %s has a negative price", what, m)
		}
		out[m] = pr
	}
	return out, nil
}
