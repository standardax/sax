// Package refusal is the typed record of a refusal that needs a person's answer (a spend
// question, a live key's notice, an approval code, an accountless run, custom prices) or that a
// hard cap made, passed from the place that refuses to the command that reports it. A refusal
// site writes one Record to the file SAX_REFUSAL_FILE names, when it is set (it crosses into
// child sax processes through the environment), and nothing otherwise, so a command that never
// sets it prints and exits exactly as before. The command that set it reads the record back
// after the operation and reports it from the record, never from the text the site printed. The
// last refusal written stands, and a command may go on past one (a step sax-check runs can stop at
// a cap while later steps run), so a record counts only when the command's exit is its kind's:
// 3 for KindCap, 2 for a live notice, an approval code or custom prices, 3 for the spend question
// (the old forms' exit; the new forms map it to 2).
//
// A leaf of the standard library, so the refusal sites (internal/measure, internal/cli, the
// command's own package) can write it without importing the output contract.
package refusal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// EnvVar names the file a refusal is written to.
const EnvVar = "SAX_REFUSAL_FILE"

// The kinds of refusal.
const (
	// KindSpend is the spend question: the estimate is over the cap a person may raise or accept.
	KindSpend = "spend"
	// KindLiveNotice is a live key's notice, answered with -allow-live -live-notice <code>.
	KindLiveNotice = "live_notice"
	// KindApprovalCode is sax config record's approval code, answered with -approve <code>; its
	// code is never in the record.
	KindApprovalCode = "approval_code"
	// KindAccountless is an accountless run, answered with -allow-accountless.
	KindAccountless = "accountless"
	// KindPrices is a run at prices the config sets, confirmed with -confirm-prices.
	KindPrices = "prices"
	// KindCap is a hard cap no flag answers but a higher -max-usd (-max-usd 0, a cap reached).
	KindCap = "cap"
)

// codeOf is each kind's code: a hard cap is R-CAP, a live key's notice R-LIVE, every other
// question for a person R-APPROVAL (docs/check/errors.md).
var codeOf = map[string]string{KindSpend: "R-APPROVAL", KindLiveNotice: "R-LIVE", KindApprovalCode: "R-APPROVAL",
	KindAccountless: "R-APPROVAL", KindPrices: "R-APPROVAL", KindCap: "R-CAP"}

// approveRE is an -approve flag and its value.
var approveRE = regexp.MustCompile(`--?approve(?:=|\s+)(\S+)`)

// Cost is an estimate: Kind free, est (USD) or range (MinUSD to MaxUSD), as the output contract
// writes it.
type Cost struct {
	Kind   string   `json:"kind"`
	USD    *float64 `json:"usd,omitempty"`
	MinUSD *float64 `json:"min_usd,omitempty"`
	MaxUSD *float64 `json:"max_usd,omitempty"`
}

// Record is one refusal.
type Record struct {
	// Kind is one of the Kind constants.
	Kind string `json:"kind"`
	// Code is the refusal's error code: R-APPROVAL, R-LIVE or R-CAP (docs/check/errors.md).
	Code string `json:"code"`
	// Notice is the exact text the person must read, as the refusal printed it.
	Notice string `json:"notice"`
	// NoticeHash is the hash of the notice an answer must name (a live key's), or empty.
	NoticeHash string `json:"notice_hash,omitempty"`
	// RequiredFlags are the flags that answer the refusal, written as a person types them, with
	// placeholders (`-approve <code>`, `--max-usd <cap>`) where the value is the person's.
	RequiredFlags []string `json:"required_flags"`
	// Codes are the codes the text printed for the person to type (a live notice's); always
	// empty for KindApprovalCode.
	Codes []string `json:"codes"`
	// Est is the estimate the refusal weighed, when it weighed one.
	Est *Cost `json:"est,omitempty"`
	// CapUSD is the cap in force, when there was one.
	CapUSD *float64 `json:"cap_usd,omitempty"`
	// Declined: the spend question was put to a person on a terminal and they answered no. Only
	// a KindSpend record is ever declined; nothing is left for anyone to answer.
	Declined bool `json:"declined,omitempty"`
}

// Check reports what makes r a record no site may write: an unknown kind, a code other than its
// kind's, no notice, or an approval code's record carrying the code (in Codes, or as an -approve
// flag's value other than <code>).
func (r Record) Check() error {
	want, ok := codeOf[r.Kind]
	switch {
	case !ok:
		return fmt.Errorf("refusal: unknown kind %q", r.Kind)
	case r.Code != want:
		return fmt.Errorf("refusal: a %s refusal's code is %s, not %q", r.Kind, want, r.Code)
	case strings.TrimSpace(r.Notice) == "":
		return errors.New("refusal: no notice")
	case r.Kind == KindApprovalCode && len(r.Codes) > 0:
		return errors.New("refusal: an approval code's refusal never carries the code")
	case r.Declined && r.Kind != KindSpend:
		return fmt.Errorf("refusal: only the spend question is declined, not a %s refusal", r.Kind)
	}
	for _, f := range r.RequiredFlags {
		for _, m := range approveRE.FindAllStringSubmatch(f, -1) {
			if m[1] != "<code>" {
				return fmt.Errorf("refusal: required flag %q: -approve takes <code>, never the code", f)
			}
		}
	}
	return nil
}

// Write writes r to the file EnvVar names, as getenv reads it; with EnvVar unset or empty it
// writes nothing and returns nil.
func Write(getenv func(string) string, r Record) error {
	path := getenv(EnvVar)
	if path == "" {
		return nil
	}
	return WriteFile(path, r)
}

// WriteFile writes r to path atomically: a temporary file in path's folder, renamed over path, so
// a reader sees the whole record or none. The record is checked first (Record.Check).
func WriteFile(path string, r Record) error {
	if err := r.Check(); err != nil {
		return err
	}
	if r.RequiredFlags == nil {
		r.RequiredFlags = []string{}
	}
	if r.Codes == nil {
		r.Codes = []string{}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".refusal-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// Read reads the record at path: ok false (and no error) when there is no file, an error when
// the file isn't one valid record.
func Read(path string) (r Record, ok bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Record{}, false, fmt.Errorf("refusal: %s: %w", path, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Record{}, false, fmt.Errorf("refusal: %s: more than one record", path)
	}
	if err := r.Check(); err != nil {
		return Record{}, false, err
	}
	return r, true, nil
}
