// Package bundle builds the evidence a judge reads from a run's record and its workspace: the
// shared bundle (the turns, the trace, the final reply, the workspace changes) and each rubric's
// files. The bundle keys the judge's cache, so the same run gives the same bytes. It never
// imports sax: the root gives it the record, the run's redaction and the workspace as plain
// values (Input).
package bundle

import (
	"bytes"
	"errors"
	"regexp"
	"sort"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// FS is a workspace snapshot as the bundle reads it.
type FS interface {
	List() []string // every file, sorted; .git directories left out
	Read(p string) ([]byte, bool)
	// ReadMax reads a file of at most max bytes: ErrTooLarge over it, an error for a file that
	// isn't there or can't be read.
	ReadMax(p string, max int64) ([]byte, error)
}

// ErrTooLarge is FS.ReadMax's error for a file over its max.
var ErrTooLarge = errors.New("file too large")

// emptyFS is a workspace with no files: the start of a run without a starting snapshot.
type emptyFS struct{}

func (emptyFS) List() []string                        { return nil }
func (emptyFS) Read(string) ([]byte, bool)            { return nil, false }
func (emptyFS) ReadMax(string, int64) ([]byte, error) { return nil, errors.New("no such file") }

// Input is what the bundle is built from.
type Input struct {
	Rec *rec.Record
	// Redactor is the run's (it writes the run folder's markers); nil: Secrets are redacted as
	// "[redacted]", with the built-in and Formats' secret formats.
	Redactor *redact.Redactor
	Secrets  []string
	Formats  detect.Config // the product's registered secret formats and not_secrets
	End      FS            // the workspace as the session left it; nil: empty
	Start    FS            // the starting workspace; nil: empty
	// Ignored reports whether a path is git-ignored (by the starting workspace's rules); nil:
	// nothing is.
	Ignored func(path string) bool
}

// Bundle is one record's evidence, built once (Shared) and per rubric (RubricFiles). Its
// methods are safe to call from several goroutines.
type Bundle struct {
	r       *rec.Record
	red     *redact.Redactor
	secrets []string
	formats detect.Config
	ws      *workspace

	sharedOnce sync.Once
	shared     string
	// cuts are the shared bundle's sections cut to fit, in the order they were built; a section
	// cut can't show that something didn't happen. Set while sharedOnce builds the bundle.
	cuts []Cut

	redOnce          sync.Once
	redVals, redKeys *redact.Redactor
	// changes are the small files the run added or changed, shown with every rubric.
	changesOnce sync.Once
	changes     []smallChange
}

// workspace is the run's workspace, its start and its git-ignore rules.
type workspace struct {
	fs, start FS
	ign       ignorer
}

func (w *workspace) ignore() ignorer { return w.ign }

// ignorer reports whether a path is git-ignored.
type ignorer func(path string) bool

func (f ignorer) ignored(p string) bool { return f(p) }

// New is the bundle of in.
func New(in Input) *Bundle {
	ws := &workspace{fs: in.End, start: in.Start, ign: in.Ignored}
	if ws.fs == nil {
		ws.fs = emptyFS{}
	}
	return &Bundle{r: in.Rec, red: in.Redactor, secrets: in.Secrets, formats: in.Formats, ws: ws}
}

// Shared is the bundle every rubric shares, built once.
func (r *Bundle) Shared() string {
	r.sharedOnce.Do(func() { r.shared = buildBundle(r) })
	return r.shared
}

// Cuts are the shared bundle's sections cut to fit (building it first), in the order they were
// built. The slice is the bundle's: don't change it.
func (r *Bundle) Cuts() []Cut {
	r.Shared()
	return r.cuts
}

// RubricFiles is the files section for rubric (the files it names and the small changed files)
// and what it cut to fit ("" for nothing). It's the rubric's own: rubrics sharing a bundle don't
// share it.
func (r *Bundle) RubricFiles(rubric string) (section, cut string) { return rubricFilesCut(r, rubric) }

// The caps sax's tests check the bundle against.
const (
	Max         = bundleMax
	TurnsMax    = bundleTurnsMax
	ItemMax     = bundleItemMax
	TextMax     = bundleTextMax
	DiffMax     = bundleDiffMax
	FilesMax    = filesMax
	FileMax     = fileMax
	FileReadMax = fileReadMax
)

// Backstop is the bundle's last pass over a finished section (backstop), for sax's tests.
func (r *Bundle) Backstop(s string) string { return r.backstop(s) }

// WorkspaceDiff is the workspace changes section's body within limit bytes (workspaceDiff), for
// sax's tests. It builds on a private copy, so the bundle's cuts are left as they are.
func (r *Bundle) WorkspaceDiff(limit int) string {
	return workspaceDiff(&Bundle{r: r.r, red: r.red, secrets: r.secrets, formats: r.formats, ws: r.ws}, limit)
}

// Redact is s with the run's values and anything key-shaped redacted, as the bundle's own text is
// (the evidence judge's pack).
func (r *Bundle) Redact(s string) string { return r.backstop(r.redactText(s)) }

// Indent is s as the bundle shows what the run produced (indent), for sax's tests.
func Indent(s string) string { return indent(s) }

// fromPrepare is the Source of World.Prepare's requests (sax.FromPrepare).
const fromPrepare = "prepare"

// finalTurn is the record's last turn that isn't an ask (Record.FinalReply's); none: the zero turn.
func (r *Bundle) finalTurn() rec.Turn {
	if r.r == nil {
		return rec.Turn{}
	}
	for i := len(r.r.Turns) - 1; i >= 0; i-- {
		if t := r.r.Turns[i]; t.Kind != "ask" {
			return t
		}
	}
	return rec.Turn{}
}

// ChangedFile is a text file the run added or changed, as a judge reads it: redacted.
type ChangedFile struct {
	Path      string
	Content   []byte
	Truncated bool // only its first max bytes (ChangedFiles)
}

// changedReadMax is the largest changed file ChangedFiles reads: no redaction shrinks a larger one
// to a size a judge reads whole, and its start is rarely the code that matters.
const changedReadMax = 256 << 10

// changedSkipRE are paths ChangedFiles never reads: dependencies, caches, build output, and files
// that hold credentials.
var changedSkipRE = regexp.MustCompile(`(^|/)(node_modules|\.venv|venv|__pycache__|site-packages|dist-packages|vendor|\.git|\.cache|\.npm|target|dist|build)/|(?i)(^|/)(\.env(\.(?:local|development|production|test|dev|prod))?|\.envrc|\.netrc|\.npmrc|\.pypirc)$`)

// ChangedFiles are the workspace's added and changed text files, not git-ignored, in path order,
// each redacted as the evidence reads it and cut to its first max bytes: the readiness judge's
// files. A file larger than 256 KiB, a binary one, and one whose only change was a real value are
// left out.
func (r *Bundle) ChangedFiles(max int) []ChangedFile {
	ws := r.ws
	var start FS = emptyFS{}
	if ws.start != nil {
		start = ws.start
	}
	ign := ws.ignore()
	var out []ChangedFile
	for _, p := range ws.fs.List() {
		if ign != nil && ign.ignored(p) || changedSkipRE.MatchString(p) {
			continue
		}
		after, _ := ws.fs.Read(p)
		if len(after) > changedReadMax {
			continue
		}
		before, inStart := start.Read(p)
		if inStart && bytes.Equal(before, after) {
			continue
		}
		after = r.redactBytes(after)
		if !isText(after) || inStart && bytes.Equal(r.redactBytes(before), after) {
			continue
		}
		f := ChangedFile{Path: p, Content: after}
		if max > 0 && len(after) > max {
			f.Content, f.Truncated = after[:max], true
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
