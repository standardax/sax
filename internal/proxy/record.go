package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// Line is one line of requests.jsonl.
type Line struct {
	T       time.Time   `json:"t"` // when the request arrived
	Request rec.Request `json:"request"`
	// Truncated gives the full size in bytes of each body cut to max_body in the record ("body",
	// "resp_body"; for a response, the size as it came over the wire, encoded), of a body left
	// out (one the proxy can't decode, or a package registry's large answer: registryBody), and of
	// a WebSocket's messages when any were left out ("frames").
	Truncated map[string]int64 `json:"truncated,omitempty"`
	// Unrecognized are the values that looked random in a secret slot of the response (its headers, body or the
	// server's WebSocket messages) from the vendor's API (Proxy.apiHost), matching no known format: redacted where
	// they stood, described here without a byte of them.
	Unrecognized []rec.UnrecognizedSecret `json:"unrecognized,omitempty"`
}

// found returns where a response's findings go (recordBody, redactHeaderWith): the line's list when the response is
// from the vendor's API (loud), nil (quiet) otherwise. note adds them to the line.
func (l *Line) found(loud bool) *[]detect.Finding {
	if !loud {
		return nil
	}
	return new([]detect.Finding)
}

// note adds fs to the line's Unrecognized, each once.
func (l *Line) note(fs *[]detect.Finding) {
	if fs == nil {
		return
	}
	for _, f := range *fs {
		l.Unrecognized = rec.AddUnrecognized(l.Unrecognized, rec.UnrecognizedSecret{Where: f.Where.String(), Name: f.Name,
			Host: f.Host, Length: f.Length, Classes: f.Classes})
	}
}

// Issued is one entry of issued.json: a substitute the proxy handed out (or, with pass_tokens,
// the stand-in the record shows for a real token).
type Issued struct {
	T          time.Time `json:"t"`
	Credential string    `json:"credential"`
	Field      string    `json:"field"` // "access_token", "refresh_token", "id_token"
	Substitute string    `json:"substitute"`
	PassedReal bool      `json:"passed_real,omitempty"` // pass_tokens: the agent got the real token
}

// PassedFile is the file in out_dir listing the real tokens a pass_tokens credential handed the
// agent (0600, never mounted into the agent's container), so the runner can redact them from
// what it keeps. The runner removes it with proxy.json.
const PassedFile = "passed-tokens.json"

// ObtainedCredential is the credential name an older proxy listed the secrets it learned under (a secret the agent
// obtained itself). Nothing is learned now: the runner reads such entries in an older run's PassedFile and ignores
// them, and Workspace.Secrets still counts their "[redacted obtained/<field>]" markers.
const ObtainedCredential = "obtained"

// Passed is one entry of PassedFile: a real token the agent was given.
type Passed struct {
	Credential string `json:"credential"`
	Field      string `json:"field"`
	Real       string `json:"real"`
}

// RecordErrorFile is the file in out_dir that says requests.jsonl lost lines: written (as
// RecordError) when a line couldn't be written, and rewritten with each later loss. Its presence
// means the record is incomplete; once it's there, the proxy refuses every later request rather
// than let it go unrecorded.
const RecordErrorFile = "record-error.json"

// RecordError is RecordErrorFile's and RecordStatusFile's content: how many lines were lost and
// the first error.
type RecordError struct {
	Lost  int    `json:"lost"`
	Error string `json:"error"`
}

// RecordStatusFile is the file in out_dir that says, without needing a free block on the disk,
// whether the record lost lines: written at start (RecordError with Lost 0, padded to
// recordStatusSize) and overwritten in place, never grown, with each loss, so a full disk that
// can't take RecordErrorFile still records it. Lost above 0 means the record is incomplete.
const RecordStatusFile = "record-status.json"

// recordStatusSize is RecordStatusFile's fixed size in bytes.
const recordStatusSize = 512

// ReadRecordStatus reads RecordStatusFile's content (trailing padding allowed).
func ReadRecordStatus(b []byte) (RecordError, error) {
	var e RecordError
	err := json.Unmarshal(bytes.TrimRight(b, " \n\x00"), &e)
	return e, err
}

// statusBytes is e as RecordStatusFile holds it: its JSON, its error cut to fit, padded with
// spaces to recordStatusSize, a newline last.
func statusBytes(e RecordError) []byte {
	for {
		b, _ := json.Marshal(e)
		if len(b) < recordStatusSize {
			return append(append(b, bytes.Repeat([]byte{' '}, recordStatusSize-1-len(b))...), '\n')
		}
		e.Error = e.Error[:len(e.Error)/2]
	}
}

// recorder writes requests.jsonl (one unbuffered write per line), issued.json, PassedFile and
// RotatedFile.
type recorder struct {
	mu      sync.Mutex
	f       *os.File
	dir     string
	issued  []Issued
	passed  []Passed
	rotated []Rotated
	closed  bool
	failed  RecordError // lines the record lost (requests.jsonl, tool-calls.jsonl), sticky
	status  *os.File    // RecordStatusFile, held open to be overwritten in place
}

func newRecorder(dir string) (*recorder, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "requests.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	r := &recorder{f: f, dir: dir, issued: []Issued{}}
	if err := r.writeIssued(); err != nil {
		f.Close()
		return nil, err
	}
	st, err := os.OpenFile(filepath.Join(dir, RecordStatusFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		if _, err = st.Write(statusBytes(RecordError{})); err == nil {
			err = st.Sync()
		}
		if err != nil {
			st.Close()
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	r.status = st
	return r, nil
}

func (r *recorder) line(l Line) error {
	b, err := json.Marshal(l)
	if err != nil {
		// A line lost, counted as a failed write is.
		r.fail(err)
		return err
	}
	b = append(b, '\n')
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return os.ErrClosed
	}
	if _, err = r.f.Write(b); err != nil {
		r.lost(err)
	}
	return err
}

// fail notes a line another part of the record (tool-calls.jsonl) lost: the record is broken as if
// requests.jsonl had lost it.
func (r *recorder) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lost(err)
}

// lost counts a lost line and says so in RecordStatusFile (in place: no new block needed) and
// RecordErrorFile; callers hold mu.
func (r *recorder) lost(err error) {
	r.failed.Lost++
	if r.failed.Error == "" {
		r.failed.Error = err.Error()
	}
	if r.status != nil {
		if _, werr := r.status.WriteAt(statusBytes(r.failed), 0); werr == nil {
			_ = r.status.Sync()
		}
	}
	mb, _ := json.Marshal(r.failed)
	_ = writeAtomic(filepath.Join(r.dir, RecordErrorFile), mb, 0o600)
}

// broken reports whether requests.jsonl has lost a line.
func (r *recorder) broken() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed.Lost > 0
}

func (r *recorder) issue(i Issued) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issued = append(r.issued, i)
	return r.writeIssued()
}

// writeIssued rewrites issued.json atomically; callers hold mu (or own r).
func (r *recorder) writeIssued() error {
	b, err := json.MarshalIndent(r.issued, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(r.dir, "issued.json"), append(b, '\n'), 0o600)
}

// pass records a real token handed to the agent, rewriting PassedFile atomically, owner-only. A
// token already written isn't written again; one whose write failed is kept out of the list, so
// the next call tries again.
func (r *recorder) pass(p Passed) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.passed {
		if q.Real == p.Real {
			return nil
		}
	}
	list := append(append([]Passed(nil), r.passed...), p)
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(r.dir, PassedFile), append(b, '\n'), 0o600); err != nil {
		return err
	}
	r.passed = list
	return nil
}

// rotate records a credential's tokens after a refresh (or a refresh pending), replacing its
// earlier entry, and rewrites RotatedFile atomically, owner-only. On a failed write the list is
// left as it was.
func (r *recorder) rotate(e Rotated) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var list []Rotated
	for _, q := range r.rotated {
		if q.Credential != e.Credential {
			list = append(list, q)
		}
	}
	list = append(list, e)
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(r.dir, RotatedFile), append(b, '\n'), 0o600); err != nil {
		return err
	}
	r.rotated = list
	return nil
}

func (r *recorder) close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.status != nil {
		r.status.Close()
	}
	if err := r.f.Sync(); err != nil {
		r.f.Close()
		return err
	}
	return r.f.Close()
}

func writeAtomic(path string, b []byte, mode os.FileMode) (err error) {
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp) // a passed-tokens.json.tmp holds real values: never left behind
		}
	}()
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err = f.Chmod(mode); err != nil { // the umask doesn't loosen it
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RegistryBodyMax is the largest response body from a package registry that the record keeps
// (registryBody); a larger one, as sent or decoded, is left out.
const RegistryBodyMax = 16 << 10

// registryBody reports whether the response's body is left out of the record: from a package
// registry's host (DefaultRegistries, and Config.Replay's Registries), over RegistryBodyMax as
// sent (sent) or decoded (decoded), not a page (HTML or Markdown: a package's page an agent reads
// as docs), and not the harness's, a remote MCP server's, or on a host the world names (a
// credential's scope or token URL, keyed or keyless, a guard or a charge: a registry that is the
// product under test, whose answers a case may judge). The registries' large
// answers are package documents and archives a package manager fetches on a cold start, which
// would otherwise fill the record (megabytes each, up to max_body); nothing judges on them.
func (p *Proxy) registryBody(e *entry, sent int64, decoded int) bool {
	if e.harness || e.mc != nil || e.inScope || (sent <= RegistryBodyMax && decoded <= RegistryBodyMax) {
		return false
	}
	if !p.registryHost(e.host) || p.worldHost(e.host) {
		return false
	}
	if mt, _, err := mime.ParseMediaType(http.Header(e.respHeader).Get("Content-Type")); err == nil {
		switch mt {
		case "text/html", "application/xhtml+xml", "text/markdown", "text/x-markdown":
			return false
		}
	}
	return true
}

// registryHost reports whether host is a package registry's.
func (p *Proxy) registryHost(host string) bool {
	regs := DefaultRegistries
	if p.cfg.Replay != nil {
		regs = append(slices.Clip(regs), p.cfg.Replay.Registries...)
	}
	for _, r := range regs {
		if pattern.HostMatch(r, host) {
			return true
		}
	}
	return false
}

// worldHost reports whether the world names host: a credential's scope or token URL (keyed or
// keyless, any path), a guard's or a charge's pattern.
func (p *Proxy) worldHost(host string) bool {
	if p.credHost(host) {
		return true
	}
	var specs []pattern.Spec
	for _, k := range p.cfg.Keyless {
		specs = append(specs, k.Scope...)
		if k.TokenURL != nil {
			specs = append(specs, *k.TokenURL)
		}
	}
	for _, g := range p.cfg.Guards {
		specs = append(specs, g.To...)
	}
	for _, c := range p.cfg.Charges {
		specs = append(specs, c.To)
	}
	for _, s := range specs {
		if pattern.HostMatch(s.Host, host) {
			return true
		}
	}
	return false
}

// registryNote is what the record holds in place of a registry's body left out (registryBody).
func registryNote(sent int64) []byte {
	return fmt.Appendf(nil, "[sax: a package registry's response body, %d bytes as sent, not recorded]", sent)
}

// hostname is the exchange's host name, without a port, as scopes name hosts.
func (e *entry) hostname() string {
	if e.u != nil && e.u.Hostname() != "" {
		return strings.ToLower(e.u.Hostname())
	}
	return bareHost(e.host)
}

// bareHost is a host without its port, lower case.
func bareHost(h string) string {
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return strings.ToLower(strings.Trim(h, "[]"))
}

func (e *entry) truncate(field string, n int64) {
	if e.line.Truncated == nil {
		e.line.Truncated = map[string]int64{}
	}
	e.line.Truncated[field] = n
}

// recordBody caps and redacts a body for the record, read whole at the exchange's host (detect.Body, or detect.Form
// when h's Content-Type says it's a form). A body cut
// (here or by its capture) loses what the cut left of a secret of a known shape (detect.TrimCut) before it's
// redacted, since a broken-off start no longer matches its format. With found (a response from the vendor's API), the
// body is read at a Loud position and its findings added there.
func (p *Proxy) recordBody(b []byte, cut bool, host string, h http.Header, found *[]detect.Finding) ([]byte, bool) {
	max := int(p.cfg.MaxBody)
	if len(b) > max {
		b, cut = b[:max], true
	}
	if cut {
		b = detect.TrimCut(b)
	}
	if len(b) > 0 {
		at := detect.Position{Where: detect.Body, Host: host, Loud: found != nil}
		if h != nil && formType(h.Get("Content-Type")) {
			at.Where = detect.Form // read pair by pair only when it says it's a form
		}
		s, fs := p.sec.redactor().AtFindings(string(b), at)
		b = []byte(s)
		if found != nil {
			*found = append(*found, fs...)
		}
	}
	if len(b) > max {
		b, cut = b[:max], true
	}
	if cut {
		b = p.sec.trimPartial(b)
	}
	if len(b) == 0 {
		return nil, cut
	}
	return b, cut
}
