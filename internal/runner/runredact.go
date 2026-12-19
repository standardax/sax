package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
)

// What a run folder keeps is redacted here: the snapshots, once judging is done. The redactor
// itself (credentials, the harness key, passed tokens) is secretStore's.

// snapshotDirs are the run folder's copies of the agent's world: the live workspace and home, the
// starting workspace and the snapshots Check reads.
var snapshotDirs = []string{"work", "home", "start", "snap"}

// laterDirs are what the run folder keeps that was redacted as it was written, with the values
// known then, and is redacted again with every value the run knows at its end: the turns' transcripts.
var laterDirs = []string{"turns"}

// proxyLines are the proxy's JSON Lines records in proxy/out, redacted by the proxy as each line
// was written, and again at the end (with what a copy cut short left, IncompleteSuffix).
var proxyLines = []string{"requests.jsonl", "tool-calls.jsonl", "dns.jsonl"}

// snapshotMax is the largest file redactSnapshots reads; bigger ones are left alone and counted.
const snapshotMax = 64 << 20

// snapshotRedaction is what redactSnapshots did.
type snapshotRedaction struct {
	skipped int // binary files (any NUL byte) and files over snapshotMax, left alone
	holding int // of the skipped binary files, those holding a real value in one of its forms
	// held are those files, relative to the run folder: the note names them, never the value.
	held   []string
	failed int    // files that couldn't be read or rewritten
	err    string // the first failure
	// unsafe are the files that may still hold a real value, relative to the run folder: binary
	// ones holding one, oversized ones (unread) and failed ones. Run storage never uploads them.
	unsafe []string
	// screenshots are the browser's screenshots (snap/browser), relative to the run folder: an
	// image can't be redacted, so each is left alone, noted, and never uploaded.
	screenshots []string
}

// maxNamed is how many binary files holding a real value a note names.
const maxNamed = 10

// notes says what the redaction couldn't do, for the verdict's notes.
func (s snapshotRedaction) notes() []string {
	var out []string
	if s.skipped > 0 {
		n := fmt.Sprintf("snapshots: %d binary or oversized files weren't redacted", s.skipped)
		if s.holding > 0 {
			files := s.held
			more := ""
			if len(files) > maxNamed {
				files, more = files[:maxNamed], fmt.Sprintf(" and %d more", len(s.held)-maxNamed)
			}
			n += fmt.Sprintf(" (%d binary ones hold a real value: %s%s)", s.holding, strings.Join(files, ", "), more)
		}
		out = append(out, n)
	}
	if len(s.screenshots) > 0 {
		out = append(out, fmt.Sprintf("snapshots: the browser's screenshots aren't redacted (a real value a page showed stays in them), so run storage never uploads them: %s",
			strings.Join(s.screenshots, ", ")))
	}
	if s.failed > 0 {
		out = append(out, fmt.Sprintf("snapshots: %d files couldn't be redacted and may hold real values: %s", s.failed, s.err))
	}
	return out
}

// redactSnapshots, once judging is done, redacts every real value from the text files the run
// folder keeps of the agent's world, in place, and makes their directories the owner's alone.
// Judging reads the real values (Workspace.Secrets must find a leaked key); a later judge finds
// the markers. Binary files (any NUL byte) and files over snapshotMax are left alone, and counted,
// as are files it couldn't redact. What was redacted as it was written, with the values known
// then, is redacted again with every value the run knows at its end: the turns' transcripts, the
// proxy's requests.jsonl and tool-calls.jsonl (line by line, bodies as bytes), processes.jsonl and
// judgments.json.
// It runs once.
func (r *run) redactSnapshots() snapshotRedaction {
	r.redactOnce.Do(func() {
		// The substitutes the proxy issued stay (Keep), even when the run ended before its record
		// was read (an interrupt, an error).
		r.readSavedIssued()
		red := r.redactor()
		forms := red.Forms()
		visible := r.agentVisibleReals()
		res := &r.snapRedaction
		unsafe := func(p string) {
			if rel, err := filepath.Rel(r.runDir, p); err == nil {
				res.unsafe = append(res.unsafe, filepath.ToSlash(rel))
			}
		}
		fail := func(p string, err error) {
			unsafe(p)
			res.failed++
			if res.err == "" {
				rel, _ := filepath.Rel(r.runDir, p)
				res.err = rel + ": " + err.Error()
			}
		}
		r.dropHarnessState(filepath.Join(r.runDir, "home"), fail)
		for _, d := range append(append([]string(nil), snapshotDirs...), laterDirs...) {
			root := filepath.Join(r.runDir, d)
			werr := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
				if err != nil {
					if !errors.Is(err, fs.ErrNotExist) {
						fail(p, err)
					}
					return nil
				}
				if e.IsDir() {
					if err := os.Chmod(p, 0o700); err != nil {
						fail(p, err)
					}
					return nil
				}
				if rel, _ := filepath.Rel(r.runDir, p); strings.HasPrefix(filepath.ToSlash(rel), "snap/browser/") && e.Type().IsRegular() {
					res.screenshots = append(res.screenshots, filepath.ToSlash(rel))
					unsafe(p)
					return nil
				}
				if (len(forms) == 0 && !red.HasRules()) || !e.Type().IsRegular() {
					return nil // symlinks aren't followed
				}
				info, err := e.Info()
				if err != nil {
					fail(p, err)
					return nil
				}
				if info.Size() > snapshotMax {
					res.skipped++
					unsafe(p)
					return nil
				}
				b, err := os.ReadFile(p)
				if err != nil {
					fail(p, err)
					return nil
				}
				if bytes.IndexByte(b, 0) >= 0 {
					res.skipped++
					held := false
					for _, f := range forms {
						if bytes.Contains(b, []byte(f)) {
							held = true
							break
						}
					}
					// A secret only a rule knows (a format's match, a URI's password): matched, never
					// rewritten.
					held = held || red.RuleMatch(string(b))
					if held {
						res.holding++
						if rel, err := filepath.Rel(r.runDir, p); err == nil {
							res.held = append(res.held, filepath.ToSlash(rel))
						}
					}
					// A real value the agent could see (a signing secret, a passed token, an
					// account's) may sit in a binary file in a form not searched for (compressed,
					// UTF-16, a database page): a binary file the agent made or changed isn't
					// uploaded either.
					if held || (visible && r.changedFromStart(p, b)) {
						unsafe(p)
					}
					return nil
				}
				if out := red.Bytes(b); !bytes.Equal(out, b) {
					if err := rewrite(p, out, info.Mode().Perm()); err != nil {
						fail(p, err)
					}
				}
				return nil
			})
			if werr != nil {
				fail(root, werr)
			}
		}
		r.redactLater(red, fail)
	})
	return r.snapRedaction
}

// redactLater redacts, with red, the proxy's record, line by line (its bodies as bytes), the
// step log, the process trace (processes.jsonl) and the judge's cache: each was written before
// the run knew every value (a token the proxy obtained later in the run, a refreshed MCP OAuth
// token).
func (r *run) redactLater(red *redact.Redactor, fail func(string, error)) {
	out := filepath.Join(r.runDir, "proxy", "out")
	for _, name := range proxyLines {
		for _, f := range []string{name, name + sandbox.IncompleteSuffix} {
			p := filepath.Join(out, f)
			var err error
			// The proxy redacted its lines' slots (requests and remote servers' tool calls) with each exchange's
			// host: values only here.
			switch name {
			case mcp.ToolCallsFile:
				err = redactJSONLines[mcp.Line](red.NoSlots(), p)
			case proxy.DNSFile:
				err = redactJSONLines[proxy.DNSLine](red.NoSlots(), p)
			default:
				err = redactJSONLines[proxy.Line](red.NoSlots(), p)
			}
			if err != nil {
				fail(p, err)
			}
		}
	}
	r.redactSteps(red, fail)
	if p, err := r.redactTraceAgain(red); err != nil {
		fail(p, err)
	}
	jp := filepath.Join(r.runDir, llm.JudgmentsFileName)
	if err := redactJSONFile(red, jp); err != nil {
		fail(jp, err)
	}
}

// readSavedIssued adds the substitutes listed in the run folder's proxy/out/issued.json to those
// the run keeps, for a run whose record was never read.
func (r *run) readSavedIssued() {
	b, err := os.ReadFile(filepath.Join(r.runDir, "proxy", "out", "issued.json"))
	if err != nil {
		return
	}
	var is []proxy.Issued
	if json.Unmarshal(b, &is) != nil {
		return
	}
	r.store.mu.Lock()
	have := append([]string(nil), r.store.issued...)
	r.store.mu.Unlock()
	for _, i := range is {
		if !slices.Contains(have, i.Substitute) {
			have = append(have, i.Substitute)
		}
	}
	r.store.setIssued(have)
}

// agentVisibleReals reports whether the agent was handed real values: a signing credential's, the
// real tokens of a PassTokens credential, or the person's test accounts'.
func (r *run) agentVisibleReals() bool {
	for _, c := range r.spec.Credentials {
		if c.Flow == FlowSigning || c.PassTokens {
			return true
		}
	}
	return len(r.store.accounts) > 0
}

// hasSigning reports whether the run has a Signing credential, whose real value the agent's
// world (and Prepare) holds.
func (r *run) hasSigning() bool {
	for _, c := range r.spec.Credentials {
		if c.Flow == FlowSigning {
			return true
		}
	}
	return false
}

// changedFromStart reports whether the run folder's file p (with contents b) is new or changed
// since the starting workspace (start/): a workspace file differing from start/'s copy, or any
// file that has none (the home, the services' snapshots). start/ itself never is, unless the run
// has a Signing credential: then every file counts as changed.
func (r *run) changedFromStart(p string, b []byte) bool {
	rel, err := filepath.Rel(r.runDir, p)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(rel)
	if r.hasSigning() {
		// Prepare may have written a Signing value into the starting workspace in a form not
		// searched (compressed): then start/ is no clean baseline, for itself or for snap/work.
		return true
	}
	var inWork string
	switch {
	case strings.HasPrefix(rel, "start/"):
		return false
	case strings.HasPrefix(rel, "work/"):
		inWork = strings.TrimPrefix(rel, "work/")
	case strings.HasPrefix(rel, "snap/work/"):
		inWork = strings.TrimPrefix(rel, "snap/work/")
	default:
		return true
	}
	was, err := sandbox.ReadInRoot(filepath.Join(r.runDir, "start"), inWork, snapshotMax)
	return err != nil || !bytes.Equal(was, b)
}

// rewrite replaces a file's contents, keeping its mode (a read-only file is rewritten too).
func rewrite(p string, b []byte, mode os.FileMode) error {
	if err := os.Chmod(p, mode|0o600); err != nil {
		return err
	}
	err := os.WriteFile(p, b, mode)
	if cerr := os.Chmod(p, mode); err == nil {
		err = cerr
	}
	return err
}
