// Package outrec is the typed record of what a command planned or checked, passed from the place
// that knows it to the new command forms that print it (docs/check/output.md): an estimate (what
// --dry-run would run and what it would cost), the product key a plan would use, a reference run of
// validate --live, and a finding of validate. A site appends one Record to the file
// SAX_OUTPUT_RECORDS names, when it is set (it crosses into child sax processes through the
// environment), and nothing otherwise, so a command that never sets it prints and exits exactly as
// before. The command that set it reads every record back after the operation and builds its
// output from them, never from the text the sites printed.
//
// A leaf of the standard library, so the sites (internal/measure, internal/cli, the command's own
// package) can write it without importing the output contract.
package outrec

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
)

// EnvVar names the file records are appended to.
const EnvVar = "SAX_OUTPUT_RECORDS"

// The kinds of Record.
const (
	// KindEstimate is one stage's estimate (Estimate).
	KindEstimate = "estimate"
	// KindKey is the product key a plan would use (Key).
	KindKey = "key"
	// KindReference is one case's reference run under validate --live (Item).
	KindReference = "reference"
	// KindFinding is one of validate's findings, warnings or needs (Item).
	KindFinding = "finding"
)

// Kinds are every kind.
var Kinds = []string{KindEstimate, KindKey, KindReference, KindFinding}

// Record is one record: its kind, and the part that kind fills.
type Record struct {
	Kind     string    `json:"kind"`
	Estimate *Estimate `json:"estimate,omitempty"`
	Key      *Key      `json:"key,omitempty"`
	Item     *Item     `json:"item,omitempty"`
}

// Estimate is one stage's estimate as the command computed it: the stage, what it would run in
// words, on which harnesses, its expected cost (USD; MinUSD to MaxUSD for a range; nil with
// Unknown set when no part of it could be priced), whether part of it is unknown, what it is priced
// from in words, the cap that stops it, and its cases. A fix's sets PerRunUSD and Pairs (its -n).
type Estimate struct {
	Stage     string   `json:"stage"`
	Planned   string   `json:"planned"`
	Harnesses []string `json:"harnesses,omitempty"`
	USD       *float64 `json:"usd,omitempty"`
	MinUSD    *float64 `json:"min_usd,omitempty"`
	MaxUSD    *float64 `json:"max_usd,omitempty"`
	Unknown   bool     `json:"unknown,omitempty"`
	PricedAt  string   `json:"priced_at,omitempty"`
	CapUSD    *float64 `json:"cap_usd,omitempty"`
	PerRunUSD *float64 `json:"per_run_usd,omitempty"`
	Pairs     int      `json:"pairs,omitempty"`
	Cases     []Case   `json:"cases,omitempty"`
}

// Case is one case's (or harness's) part of an estimate: its plan in words and its expected cost,
// nil when unknown.
type Case struct {
	Case string   `json:"case"`
	Plan string   `json:"plan"`
	USD  *float64 `json:"usd,omitempty"`
}

// Key is the product key a plan would use: its reference (a name, never a value), its class, and
// whether it needs a live key's notice.
type Key struct {
	Ref        string `json:"ref"`
	Class      string `json:"class"`
	LiveNotice bool   `json:"live_notice"`
}

// Item is one row a check found: a reference run's case and state (pass, fail, error, skipped,
// unverified, accepted, refused) with its reason, or a finding's state (error, warning, needs),
// where it is and what it says.
type Item struct {
	Case    string `json:"case,omitempty"`
	State   string `json:"state"`
	Where   string `json:"where,omitempty"`
	Message string `json:"message,omitempty"`
	Dir     string `json:"dir,omitempty"`
}

// Check reports what makes r a record no site may write: an unknown kind, or a kind without its
// part, or with another kind's.
func (r Record) Check() error {
	parts := map[string]bool{KindEstimate: r.Estimate != nil, KindKey: r.Key != nil, KindReference: r.Item != nil, KindFinding: r.Item != nil}
	if !slices.Contains(Kinds, r.Kind) {
		return fmt.Errorf("outrec: unknown kind %q", r.Kind)
	}
	if !parts[r.Kind] {
		return fmt.Errorf("outrec: a %s record without its part", r.Kind)
	}
	n := 0
	for _, p := range []bool{r.Estimate != nil, r.Key != nil, r.Item != nil} {
		if p {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("outrec: a %s record carries another kind's part", r.Kind)
	}
	return nil
}

// Write appends r to the file EnvVar names, as getenv reads it; with EnvVar unset or empty it
// writes nothing and returns nil.
func Write(getenv func(string) string, r Record) error {
	path := getenv(EnvVar)
	if path == "" {
		return nil
	}
	return Append(path, r)
}

// Append appends r to path as one line of JSON, written in one call (O_APPEND), so records from
// several processes don't interleave. The record is checked first (Record.Check).
func Append(path string, r Record) error {
	if err := r.Check(); err != nil {
		return err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Read reads every record at path, in the order written: none (and no error) when there is no
// file, an error when a line isn't one valid record.
func Read(path string) ([]Record, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var r Record
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("outrec: %s line %d: %w", path, n, err)
		}
		if err := r.Check(); err != nil {
			return nil, fmt.Errorf("outrec: %s line %d: %w", path, n, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// USD is a pointer to x, for the amounts a missing one leaves out.
func USD(x float64) *float64 { return &x }
