// Package saxlock is sax.lock: what a suite's runs are pinned to (harness images, versions and
// models, the judge, the sandbox backend, the inbox provider) and the runs people accepted as
// references; reading and writing it, validate's findings about it, how a run differs from it,
// sax pin, and sax accept's checks and file updates. The case's hash and judging a run again are
// the caller's (package sax's), given as callbacks. It never imports sax.
package saxlock

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"

	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/harness"
	_ "github.com/standardax/sax/internal/harness/builtin" // the harnesses its lookups answer about
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/srcscan"

	"github.com/standardax/sax/internal/optin"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// Name is the lock file, in the suite's directory.
const Name = "sax.lock"

// File is sax.lock: what a suite's runs are pinned to, and the runs people accepted as
// references. It never holds a secret.
type File struct {
	// Harnesses by name ("claude-code", "codex", "agy", "opencode", "pi", "cursor", "chat"): the image, the version the image reports and
	// the model.
	Harnesses map[string]Harness `json:"harnesses"`
	Judge     Judge              `json:"judge"`
	// Classifier is the pick study's classifier, if pinned (hand-written: sax pin leaves it as it
	// is). Without it the classifier is llm.DefaultClassifierModel, never the judge's.
	Classifier *Classifier `json:"classifier,omitempty"`
	// MCP is reserved for MCP servers' pinned tool lists, by server name: pin writes none yet, so
	// it stays empty.
	MCP map[string]json.RawMessage `json:"mcp"`
	// Sandbox is the sandbox backend runs use; "" for docker.
	Sandbox string `json:"sandbox,omitempty"`
	// Inbox is the inbox provider spec runs use (name[?settings], never a secret); "" for mailpit.
	Inbox string `json:"inbox,omitempty"`
	// Accepted are reviewed runs that stand in for a Reference, one per case.
	Accepted []Accepted `json:"accepted,omitempty"`
}

// Harness is a pinned harness: its image, the version the image reports and the model.
type Harness struct {
	Image   string `json:"image"`
	Version string `json:"version,omitempty"` // what `<cli> --version` printed in the image
	Model   string `json:"model,omitempty"`   // "" for the harness's own default
}

// Judge is the pinned judge.
type Judge struct {
	Model string `json:"model"`
	// Provider is the judge's model provider; "" for anthropic, so locks that never chose one
	// don't change.
	Provider string `json:"provider,omitempty"`
	// Escalate is a fast judge in front of it (EscalateJudge), if any.
	Escalate *Escalate `json:"escalate,omitempty"`
}

// Classifier is the pinned pick classifier: a text model's provider ("" for anthropic) and model
// ("" for the provider's default classifier, llm.DefaultClassifier).
type Classifier struct {
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// Escalate is a pinned fast judge in front of the judge (sax.EscalateJudge).
type Escalate struct {
	Provider  string  `json:"provider"`
	Model     string  `json:"model,omitempty"`
	Threshold float64 `json:"threshold"`
	OnFail    bool    `json:"on_fail,omitempty"`
}

// Accepted is a reviewed run accepted as a case's reference (sax accept).
type Accepted struct {
	Case  string `json:"case"`
	RunID string `json:"run_id"`
	// SourceHash is the case's hash when the run was accepted (caseHash); a different hash now
	// means the case changed since.
	SourceHash string `json:"source_hash"`
	// Basis is what the hash covers: "manifest", plus "source" when the case's literal was found
	// in the suite's source, plus "files" for its Repo, Grading, SetupFiles and skill directories.
	Basis string `json:"basis"`
	Date  string `json:"date"` // YYYY-MM-DD, UTC
}

// Path is sax.lock's path in the suite's directory ("" for the working directory).
func Path(suiteDir string) string {
	if suiteDir == "" {
		suiteDir = "."
	}
	return filepath.Join(suiteDir, Name)
}

// Read reads the suite's sax.lock; nil (and no error) when there is none.
func Read(suiteDir string) (*File, error) {
	b, err := os.ReadFile(Path(suiteDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l File
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return nil, fmt.Errorf("%s: %w (written by a newer sax? update sax, or sax pin again)", Name, err)
		}
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	return &l, nil
}

// secretShaped matches values that look like keys: a lock must never hold one.
var secretShaped = redact.KeyShapedRE

// Write writes sax.lock (0644: it's meant to be committed), refusing anything shaped like a
// secret.
func Write(suiteDir string, l *File) error {
	if l.Harnesses == nil {
		l.Harnesses = map[string]Harness{}
	}
	if l.MCP == nil {
		l.MCP = map[string]json.RawMessage{}
	}
	sort.Slice(l.Accepted, func(i, j int) bool { return l.Accepted[i].Case < l.Accepted[j].Case })
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	if secretShaped.Match(b) {
		return errors.New("refusing to write sax.lock: a value looks like a secret")
	}
	if fi, err := os.Stat(Path(suiteDir)); err == nil && fi.Mode().Perm()&0o200 == 0 {
		return fmt.Errorf("%s is read-only", Path(suiteDir)) // a rename would replace it anyway
	}
	// A temporary file renamed over it: an interrupted write never leaves half a lock.
	tmp, err := os.CreateTemp(filepath.Dir(Path(suiteDir)), ".sax.lock-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone once renamed
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), Path(suiteDir))
}

// AcceptedRun is the lock's accepted run for a case, if any.
func (l *File) AcceptedRun(caseID string) (Accepted, bool) {
	if l == nil {
		return Accepted{}, false
	}
	for _, a := range l.Accepted {
		if a.Case == caseID {
			return a, true
		}
	}
	return Accepted{}, false
}

var semverRE = regexp.MustCompile(`\d+\.\d+\.\d+[0-9A-Za-z.+-]*`)

// sameVersion compares two version strings by their first x.y.z ("2.1.336 (Claude Code)" and
// "2.1.336" are the same).
func sameVersion(a, b string) bool {
	va, vb := semverRE.FindString(a), semverRE.FindString(b)
	if va == "" || vb == "" {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return va == vb
}

// sameModel compares a pinned model with the one a run reports, which may carry a date suffix
// ("claude-sonnet-5-20261101" for "claude-sonnet-5"); another model that starts with the pinned
// name ("claude-sonnet-5-5") isn't the same.
func sameModel(pinned, got string) bool {
	if pinned == got {
		return true
	}
	return dateSuffixRE.MatchString(strings.TrimPrefix(got, pinned)) && strings.HasPrefix(got, pinned) ||
		dateSuffixRE.MatchString(strings.TrimPrefix(pinned, got)) && strings.HasPrefix(pinned, got)
}

// dateSuffixRE is a model name's date suffix.
var dateSuffixRE = regexp.MustCompile(`^-\d{8}$`)

// JudgeInUse is the judge a run used, as Notes compares it with the lock's: its provider and
// model, and an escalation's fast judge, threshold and whether failures escalate.
type JudgeInUse struct {
	Provider, Model, Fast, FastModel string
	Threshold                        float64
	OnFail                           bool
}

// escalation names the judge's escalation, as EscalationText does.
func (j JudgeInUse) escalation() string {
	if j.Fast == "" {
		return "none"
	}
	return EscalationText(&Escalate{Provider: j.Fast, Model: j.FastModel, Threshold: j.Threshold, OnFail: j.OnFail})
}

// Notes says how a finished run differs from sax.lock: its image, the harness version and model
// it reported, and the judge (nil when the run judged nothing). None when there is no lock.
func Notes(l *File, r *rec.Record, judge *JudgeInUse, reference bool) []string {
	if l == nil {
		return nil
	}
	var out []string
	if !reference {
		h, ok := l.Harnesses[r.Harness.Name]
		if !ok {
			out = append(out, fmt.Sprintf("differs from sax.lock: it doesn't pin %s (sax pin)", r.Harness.Name))
		} else {
			if h.Image != "" && r.Image != "" && r.Image != h.Image {
				out = append(out, fmt.Sprintf("differs from sax.lock: image %s, pinned %s", r.Image, h.Image))
			}
			if h.Version != "" && r.Harness.Version != "" && !sameVersion(h.Version, r.Harness.Version) {
				out = append(out, fmt.Sprintf("differs from sax.lock: %s %s, pinned %s", r.Harness.Name, r.Harness.Version, strings.TrimSpace(h.Version)))
			}
			if h.Model != "" && r.Harness.Model != "" && !sameModel(h.Model, r.Harness.Model) {
				out = append(out, fmt.Sprintf("differs from sax.lock: model %s, pinned %s", r.Harness.Model, h.Model))
			}
		}
	}
	if judge != nil {
		if lp := cmp.Or(l.Judge.Provider, llm.Anthropic); judge.Provider != lp {
			out = append(out, fmt.Sprintf("differs from sax.lock: judge provider %s, pinned %s", judge.Provider, lp))
		} else if l.Judge.Model != "" && judge.Model != "" && judge.Model != l.Judge.Model {
			out = append(out, fmt.Sprintf("differs from sax.lock: judge model %s, pinned %s", judge.Model, l.Judge.Model))
		}
		if e := l.Judge.Escalate; e != nil && (judge.Fast != e.Provider || judge.FastModel != cmp.Or(e.Model, llm.DefaultModel(e.Provider)) || judge.Threshold != e.Threshold || judge.OnFail != e.OnFail) {
			out = append(out, fmt.Sprintf("differs from sax.lock: judge escalation %s, pinned %s", judge.escalation(), EscalationText(e)))
		} else if e == nil && judge.Fast != "" {
			out = append(out, fmt.Sprintf("differs from sax.lock: judge escalation %s, pinned none", judge.escalation()))
		}
	}
	return out
}

// imageTag is an image reference without its digest ("sax/codex:0.9-r7" for
// "sax/codex:0.9-r7@sha256:…"), as a locally built image is known; false when the digest isn't
// sha256 and 64 hex digits.
func imageTag(image string) (string, bool) {
	if strings.HasPrefix(image, "-") {
		return image, false // the docker CLI would read it as a flag
	}
	name, digest, found := strings.Cut(image, "@")
	if !found {
		return image, true
	}
	return name, digestRE.MatchString(digest)
}

// digestRE is an image digest as sax.lock pins it.
var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// imageCheckTimeout bounds one docker image inspect in validate.
const imageCheckTimeout = 20 * time.Second

// ImagePresent reports whether an image is present locally (docker image inspect). Tests replace
// it.
var ImagePresent = func(ctx context.Context, image string) (bool, error) {
	cmd := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", "--", image)
	cmd.Env = minimalEnv() // the docker CLI gets no keys
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && strings.Contains(strings.ToLower(string(out)), "no such image") {
		return false, nil
	}
	return false, fmt.Errorf("docker image inspect: %v", err)
}

// Findings are validate's findings about sax.lock: it doesn't parse, a harness has no image, or
// it accepts a run for a case the suite doesn't have. Warnings: on the docker backend, an image
// that isn't present locally (CI may validate without building them) or docker couldn't be asked;
// and stale acceptances. Other backends pull their images, so none is looked for locally. state
// says of an accepted run whether the suite has its case and, if so, why the acceptance no longer
// stands ("" when it does: AcceptanceState).
func Findings(suiteDir, backend string, state func(a Accepted) (known bool, stale string)) (findings, warnings []string) {
	l, err := Read(suiteDir)
	if err != nil {
		return []string{err.Error()}, nil
	}
	if l == nil {
		return nil, nil
	}
	names := make([]string, 0, len(l.Harnesses))
	for n := range l.Harnesses {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		h := l.Harnesses[n]
		if h.Image == "" {
			findings = append(findings, fmt.Sprintf("sax.lock: harness %s has no image", n))
			continue
		}
		local, ok := imageTag(h.Image)
		if !ok {
			why := "has a digest that isn't sha256:<64 hex digits>"
			if strings.HasPrefix(h.Image, "-") {
				why = "starts with \"-\", which the docker CLI reads as a flag"
			}
			findings = append(findings, fmt.Sprintf("sax.lock: %s's image %s %s", n, h.Image, why))
			continue
		}
		if backend != sandbox.DefaultBackend {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), imageCheckTimeout)
		ok, err := ImagePresent(ctx, local)
		cancel()
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("sax.lock: can't check that %s's image %s is present: %v", n, h.Image, err))
		case !ok:
			warnings = append(warnings, fmt.Sprintf("sax.lock: %s's image %s isn't present locally (build it: make -C images, or sax pin another); a run on docker needs it", n, h.Image))
		}
	}
	if p := l.Judge.Provider; p != "" && !slices.Contains(llm.Providers(), p) {
		findings = append(findings, "sax.lock: "+providerProblem("judge.provider", p))
	}
	if c := l.Classifier; c != nil && c.Provider != "" {
		switch {
		case !slices.Contains(llm.Providers(), c.Provider):
			findings = append(findings, "sax.lock: "+providerProblem("classifier.provider", c.Provider))
		case llm.DecisionOnly(c.Provider):
			findings = append(findings, fmt.Sprintf("sax.lock: classifier.provider %s only decides; the pick classifier writes text", c.Provider))
		}
	}
	if e := l.Judge.Escalate; e != nil {
		if !slices.Contains(llm.Providers(), e.Provider) {
			findings = append(findings, "sax.lock: "+providerProblem("judge.escalate.provider", e.Provider))
		}
		if why := ThresholdProblem(e.Threshold); why != "" {
			findings = append(findings, "sax.lock: judge.escalate: "+why)
		}
	}
	for _, a := range l.Accepted {
		known, st := state(a)
		if !known {
			findings = append(findings, fmt.Sprintf("sax.lock: accepts run %s for case %s, which the suite doesn't have", a.RunID, a.Case))
			continue
		}
		if st != "" {
			warnings = append(warnings, fmt.Sprintf("%s: %s", a.Case, st))
		}
	}
	return findings, warnings
}

// AcceptanceState is "" when an accepted run still stands for its case, else why not: hash and
// basis are the case's now (CaseHash), err why they couldn't be computed.
func AcceptanceState(a Accepted, h, basis string, err error) string {
	switch {
	case err != nil:
		return fmt.Sprintf("can't check the acceptance of run %s: %v", a.RunID, err)
	case basis != a.Basis && basisCovers(basis, a.Basis):
		// The case reads more now (a new import, a new Repo): what it was accepted over changed.
		return fmt.Sprintf("stale acceptance: the case changed since run %s was accepted on %s (it now covers %s, not only %s); review a new run and sax accept it", a.RunID, a.Date, basis, a.Basis)
	case basis != a.Basis:
		return fmt.Sprintf("can't check the acceptance of run %s: it was hashed over %s, and only %s can be read now (is -suite-dir the suite's package?)", a.RunID, a.Basis, basis)
	case h != a.SourceHash:
		return fmt.Sprintf("stale acceptance: the case changed since run %s was accepted on %s; review a new run and sax accept it", a.RunID, a.Date)
	}
	return ""
}

// basisCovers reports whether basis has every part of old ("manifest+source+imports").
func basisCovers(basis, old string) bool {
	parts := strings.Split(basis, "+")
	for _, p := range strings.Split(old, "+") {
		if !slices.Contains(parts, p) {
			return false
		}
	}
	return true
}

// HashInput is what a case's hash covers, as the caller collects it.
type HashInput struct {
	// Manifest is the manifest's view of the case as JSON (fields, assertions, Drive's turns on
	// empty replies, Grade's commands; no file positions: manifest.Case.StripLocations).
	Manifest []byte
	CaseID   string
	// Src is the suite's source, nil when it can't be read.
	Src      *srcscan.Pkg
	SuiteDir string
	// Dirs are the case's Repo, Grading, SetupFiles and skill directories ("" ones are skipped),
	// and Sources its Case.Sources, relative to SuiteDir.
	Dirs, Sources []string
	// V2 is what a case from a v2 config's expansion adds (configv2.Expansion.CaseIdentity: the
	// defaults it was expanded with, the digests of the folders it copies in); "" for any other
	// case, whose hash is as it always was.
	V2 string
}

// caseHashVersion is CaseHash's own version, hashed first: a change to what the hash covers or
// how makes every acceptance stale once, never fresh by accident.
const caseHashVersion = 2

// CaseHash hashes a case as sax collects it: the manifest's view of it, the source of its literal
// and every declaration it reaches when the suite's source can be read (or, for a case with no
// literal of its own, the code that builds the suite's cases: source(suite)), the packages of
// the suite's module it imports and the files it embeds (imports, DepsHash), the module versions
// go.mod names (modules), the files of its directories, and its Sources. A suite package with
// files only some platforms build is hashed whole in place of the case's source
// (source(files)), so the hash is the same on every platform. basis says which of these it
// covers.
func CaseHash(in HashInput) (hash, basis string, err error) {
	h := sha256.New()
	b, src, suiteDir := in.Manifest, in.Src, in.SuiteDir
	fmt.Fprintf(h, "hash %d\n", caseHashVersion)
	fmt.Fprintf(h, "manifest\n%d\n", len(b))
	h.Write(b)
	parts := []string{"manifest"}
	if src != nil {
		if src.Constrained() {
			// Some of the suite's Go files only some platforms build: every file whole, so the
			// hash is the same on each (which declarations a case reaches depends on the build).
			fmt.Fprintf(h, "source(files)\n%s\n", src.FilesHash())
			parts = append(parts, "source(files)")
		} else if cs := src.CaseByID(in.CaseID); cs != nil {
			fmt.Fprintf(h, "source\n%s\n", src.SourceHash(cs))
			parts = append(parts, "source")
		} else if sh := src.SuiteSourceHash(); sh != "" {
			// A case built from config has no literal of its own: the code that builds the
			// suite's cases stands for it.
			fmt.Fprintf(h, "source(suite)\n%s\n", sh)
			parts = append(parts, "source(suite)")
		}
		dh, err := src.DepsHash()
		if err != nil {
			return "", "", err
		}
		if dh != "" {
			fmt.Fprintf(h, "imports\n%s\n", dh)
			parts = append(parts, "imports")
		}
		mods, err := srcscan.ModuleVersions(suiteDir)
		if err != nil {
			return "", "", err
		}
		if len(mods) > 0 {
			// The modules it builds with, sax among them: an upgrade can change how a check
			// judges, so it makes the acceptance stale.
			fmt.Fprintf(h, "modules\n%s\n", strings.Join(mods, "\n"))
			parts = append(parts, "modules")
		}
	}
	hashedFiles := false
	for _, d := range in.Dirs {
		if d == "" {
			continue
		}
		if err := srcscan.HashDir(h, suiteDir, d); err != nil {
			return "", "", err
		}
		hashedFiles = true
	}
	if hashedFiles {
		parts = append(parts, "files")
	}
	if len(in.Sources) > 0 {
		fmt.Fprintf(h, "sources\n")
		for _, src := range in.Sources {
			if err := srcscan.HashDir(h, suiteDir, src); err != nil {
				return "", "", err
			}
		}
		parts = append(parts, "sources")
	}
	if in.V2 != "" {
		fmt.Fprintf(h, "v2\n%d\n%s", len(in.V2), in.V2)
		parts = append(parts, "v2")
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), strings.Join(parts, "+"), nil
}

// ---- sax pin ----

// PinOptions configures Pin. Harnesses default to the ones the lock already pins, else
// claude-code; images, models and the judge model default to the lock's, else the built-in
// defaults.
type PinOptions struct {
	SuiteDir  string
	Harnesses []string
	Images    map[string]string // harness -> image
	Models    map[string]string // harness -> model
	// Versions are harness -> its CLI's version as pinned, read from no image: pin then needs no
	// Docker for that harness.
	Versions   map[string]string
	JudgeModel string

	// Judge is -judge-provider and the escalation's flags: pinned when given (its Model is
	// JudgeModel's, unused here).
	Judge JudgeInUse
	// ClearEscalate is -judge-escalate none: the lock's escalation is removed.
	ClearEscalate bool
	// Sandbox and Inbox are -sandbox and -inbox: pinned when given.
	Sandbox, Inbox string
}

// DefaultThreshold is an escalation's threshold when none is given.
const DefaultThreshold = 0.9

// ThresholdProblem is why an escalation's threshold can't be used, "" when it can: above 0 and at
// most 1, or 0 for the default (DefaultThreshold). NaN, a negative value or one above 1 would
// let every fast answer stand or none.
func ThresholdProblem(t float64) string {
	if t == 0 || (t > 0 && t <= 1) {
		return ""
	}
	return fmt.Sprintf("the escalation's threshold %v isn't above 0 and at most 1", t)
}

// ImageVersion runs `<cli> --version` in an image, with no network. Tests replace it.
var ImageVersion = func(ctx context.Context, image, cli string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rt, err := sandbox.RuntimeArgs(ctx)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "docker", append(append([]string{"run", "--rm"}, rt...), "--network", "none", image, cli, "--version")...)
	cmd.Env = minimalEnv() // the docker CLI gets no keys
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("docker run %s %s --version: %v: %s", image, cli, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("docker run %s %s --version: %v", image, cli, err)
	}
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	return line, nil
}

// minimalEnv is the environment for docker commands that need nothing of the caller's: no keys.
func minimalEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CONTEXT", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "TMPDIR", "XDG_RUNTIME_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Pin writes sax.lock: each harness's image, the version inside it and the model, and the judge
// model. It keeps the lock's accepted runs, MCP tool lists and other harnesses.
func Pin(ctx context.Context, w io.Writer, o PinOptions) error {
	if o.SuiteDir == "" {
		o.SuiteDir = "."
	}
	l, err := Read(o.SuiteDir)
	if err != nil {
		return err
	}
	if l == nil {
		l = &File{}
	}
	if l.Harnesses == nil {
		l.Harnesses = map[string]Harness{}
	}
	hs := o.Harnesses
	if len(hs) == 0 {
		for n := range l.Harnesses {
			hs = append(hs, n)
		}
		sort.Strings(hs)
	}
	if len(hs) == 0 {
		hs = []string{harness.Default}
	}
	for name, v := range o.Versions {
		switch {
		case !slices.Contains(hs, name):
			return fmt.Errorf("-version for %s, which this pin doesn't pin (add it to -harness)", name)
		case strings.TrimSpace(v) == "" || strings.ContainsFunc(v, unicode.IsControl):
			return fmt.Errorf("%s: -version wants the version as the harness's CLI prints it, on one line", name)
		}
	}
	for _, name := range hs {
		cli, ok := harness.CLI(name)
		if !ok {
			return fmt.Errorf("unknown harness %q: %s", name, harness.AgentList())
		}
		prev := l.Harnesses[name]
		def := harness.DefaultsOf(name)
		image := cmp.Or(o.Images[name], prev.Image, def.Image)
		if strings.HasPrefix(image, "-") {
			return fmt.Errorf("%s: the image %q starts with \"-\", which the docker CLI reads as a flag", name, image)
		}
		model := cmp.Or(o.Models[name], prev.Model, def.Model)
		version := "" // a harness with no CLI in its image (chat) pins its image and model only
		given, ok := o.Versions[name]
		switch {
		case ok && cli == "":
			return fmt.Errorf("%s: -version: it has no CLI in its image, so no version to pin", name)
		case ok:
			version = strings.TrimSpace(given)
		case cli != "" && o.Images[name] == "" && image == prev.Image && prev.Version != "":
			// The image the lock already pins: its version is the one read then (-image reads it again).
			version = prev.Version
		case cli != "":
			if version, err = ImageVersion(ctx, image, cli); err != nil {
				return fmt.Errorf("%s: %w (or give its version with -version, which needs no Docker)", name, err)
			}
		}
		l.Harnesses[name] = Harness{Image: image, Version: version, Model: model}
		m := model
		if m == "" {
			m = "(the harness's default)"
		}
		fmt.Fprintf(w, "%-12s %s  %s  model %s\n", name, image, version, m)
	}
	if p := o.Judge.Provider; p != "" && !slices.Contains(llm.Providers(), p) {
		return errors.New(providerProblem("-judge-provider", p))
	}
	if o.Judge.Provider != "" && o.Judge.Provider != cmp.Or(l.Judge.Provider, llm.Anthropic) {
		// A new provider: the old provider's model doesn't carry over.
		l.Judge.Model = ""
	}
	if o.Judge.Provider != "" {
		l.Judge.Provider = o.Judge.Provider
	}
	if l.Judge.Provider == llm.Anthropic {
		l.Judge.Provider = ""
	}
	def := llm.DefaultJudgeModel
	if l.Judge.Provider != "" {
		def = llm.DefaultModel(l.Judge.Provider)
	}
	l.Judge.Model = cmp.Or(o.JudgeModel, l.Judge.Model, def)
	if l.Judge.Model == "" {
		return fmt.Errorf("the judge provider %s needs a model (-judge-model)", l.Judge.Provider)
	}
	if o.ClearEscalate {
		l.Judge.Escalate = nil
	}
	if o.Judge.Fast != "" {
		th := o.Judge.Threshold
		if th == 0 {
			th = DefaultThreshold
		}
		l.Judge.Escalate = &Escalate{Provider: o.Judge.Fast, Model: cmp.Or(o.Judge.FastModel, llm.DefaultModel(o.Judge.Fast)),
			Threshold: th, OnFail: o.Judge.OnFail}
	}
	if o.Sandbox != "" {
		if _, err := sandbox.Lookup(o.Sandbox); err != nil {
			return err
		}
		l.Sandbox = o.Sandbox
		if l.Sandbox == "docker" {
			l.Sandbox = ""
		}
	}
	if o.Inbox != "" {
		if err := PinInbox(l, o.Inbox); err != nil {
			return err
		}
	}
	judgeLine := l.Judge.Model
	if l.Judge.Provider != "" {
		judgeLine = l.Judge.Provider + "/" + l.Judge.Model
	}
	if e := l.Judge.Escalate; e != nil {
		judgeLine = EscalationText(e) + " → " + judgeLine
	}
	fmt.Fprintf(w, "%-12s %s\n", "judge", judgeLine)
	if l.Sandbox != "" {
		fmt.Fprintf(w, "%-12s %s\n", "sandbox", l.Sandbox)
	}
	if l.Inbox != "" {
		fmt.Fprintf(w, "%-12s %s\n", "inbox", l.Inbox)
	}
	if err := Write(o.SuiteDir, l); err != nil {
		return err
	}
	fmt.Fprintf(w, "wrote %s\n", Path(o.SuiteDir))
	return nil
}

// ---- sax accept ----

// AcceptInput is what Accept needs of the caller: the case, the run (its record.json read by the
// caller) and the suite's directory, the date, and the parts package sax computes: the case's
// hash now (CaseHash's), judging the run again with the current Check (its verdict.json
// rewritten), and the suite's manifest now.
type AcceptInput struct {
	CaseID, RunDir, SuiteDir string
	Record                   rec.Record
	Now                      time.Time
	Hash                     func() (hash, basis string, err error)
	JudgeAgain               func() (verdict.Run, error)
	Manifest                 func() (manifest.Manifest, error)
}

// Accept records a reviewed run as a case's accepted reference in sax.lock, with the case's hash
// now, so validate -live counts the case verified until the case changes. The run must be the
// case's, complete and passing, made with the case as it is now (when the run recorded its
// case_hash, it must match the hash now), and pass the current Check: the run is judged again, so
// a Check tightened since can't be marked verified on a run that never passed it.
func Accept(w io.Writer, in AcceptInput) error {
	caseID, runDir, suiteDir, r := in.CaseID, in.RunDir, in.SuiteDir, in.Record
	if r.Case != caseID {
		return fmt.Errorf("the run in %s is of case %q, not %q", runDir, r.Case, caseID)
	}
	if r.RunID == "" {
		return fmt.Errorf("the run in %s has no run ID", runDir)
	}
	if r.Incomplete != "" {
		return fmt.Errorf("run %s is incomplete (%s): accept a complete run", r.RunID, r.Incomplete)
	}
	if len(r.Candidates) > 0 {
		var cs []string
		for _, c := range r.Candidates {
			cs = append(cs, c.Flag+" "+c.Value)
		}
		return fmt.Errorf("run %s was made with candidate inputs (%s), not the live surface: accept a run made without them", r.RunID, strings.Join(cs, ", "))
	}
	vb, err := os.ReadFile(filepath.Join(runDir, "verdict.json"))
	if err != nil {
		return fmt.Errorf("run %s has no verdict: %w", r.RunID, err)
	}
	if err := verdict.CheckFile("verdict.json", vb); err != nil {
		return err
	}
	var v verdict.Run
	if err := json.Unmarshal(vb, &v); err != nil {
		return fmt.Errorf("verdict.json: %w", err)
	}
	if v.State == "" {
		verdict.Settle(&v, runfiles.Facts(&r))
	}
	if !v.MayBeReference() { // judged again below, where ReferencePass decides
		return fmt.Errorf("run %s didn't pass (%s): a reference must pass (fix the case or review another run)", r.RunID, cmp.Or(v.StateWhy, v.State))
	}
	hash, basis, err := in.Hash()
	if err != nil {
		return err
	}
	if r.SuiteRev != nil && r.SuiteRev.CaseHash != "" && r.SuiteRev.CaseHash != hash {
		return fmt.Errorf("run %s was made with an earlier version of case %s (its suite_rev.case_hash differs from the case's now): review a run of the case as it is now", r.RunID, caseID)
	}
	v2, err := in.JudgeAgain()
	if err != nil {
		return fmt.Errorf("judging run %s again with the current Check: %w", r.RunID, err)
	}
	if v2.State == "" {
		verdict.Settle(&v2, runfiles.Facts(&r))
	}
	if !v2.ReferencePass() {
		return fmt.Errorf("run %s doesn't pass the current Check (judged again: %s; see its verdict.json): a reference must pass", r.RunID, cmp.Or(v2.StateWhy, v2.State))
	}
	fmt.Fprintf(w, "judged run %s again with the current Check: it passes\n", r.RunID)
	l, err := Read(suiteDir)
	if err != nil {
		return err
	}
	if l == nil {
		l = &File{}
	}
	// What changed since the last acceptance, printed before this one is recorded.
	cur, err := in.Manifest()
	if err != nil {
		return err
	}
	prev, err := manifest.ReadSnapshot(suiteDir)
	if err != nil {
		return err
	}
	if prev != nil {
		manifest.PrintDiff(w, manifest.Compare(*prev, cur), cur.Suite, "accepted "+cmp.Or(prev.SuiteRev, "version")+" ("+manifest.SnapshotName+")", false)
	} else {
		fmt.Fprintf(w, "no earlier acceptance to compare with: this one writes %s\n", manifest.SnapshotPath(suiteDir))
	}
	entry := Accepted{Case: caseID, RunID: r.RunID, SourceHash: hash, Basis: basis, Date: in.Now.UTC().Format("2006-01-02")}
	// Encoded (and checked) before anything is written, so a refusal leaves the lock as it was.
	snap, err := manifest.EncodeSnapshot(manifest.AcceptedSnapshot(prev, cur, caseID, r.RunID, entry.Date))
	if err != nil {
		return err
	}
	kept := l.Accepted[:0]
	for _, a := range l.Accepted {
		if a.Case != caseID {
			kept = append(kept, a)
		}
	}
	l.Accepted = append(kept, entry)
	// The snapshot first, then the lock; a lock that can't be written puts the snapshot back, so
	// the two never disagree.
	before, readErr := os.ReadFile(manifest.SnapshotPath(suiteDir))
	if err := os.WriteFile(manifest.SnapshotPath(suiteDir), snap, 0o644); err != nil {
		return err
	}
	if err := Write(suiteDir, l); err != nil {
		if readErr == nil {
			_ = os.WriteFile(manifest.SnapshotPath(suiteDir), before, 0o644)
		} else {
			_ = os.Remove(manifest.SnapshotPath(suiteDir))
		}
		return err
	}
	fmt.Fprintf(w, "accepted run %s for %s (%s over %s); wrote %s and %s\n", r.RunID, caseID, hash[:19], basis, Path(suiteDir), manifest.SnapshotPath(suiteDir))
	if strings.Contains(basis, "source(suite)") {
		fmt.Fprintf(w, "note: the case has no literal of its own in %s's source, so the hash covers the code that builds the suite's cases: any edit to it makes this acceptance stale\n", suiteDir)
	}
	if !strings.Contains(basis, "source") {
		fmt.Fprintf(w, "note: the case's literal wasn't found in %s's source, so the hash covers what sax collects of it, not its code\n", suiteDir)
	}
	return nil
}

// EscalationText names a pinned escalation: provider/model above threshold (on fail).
func EscalationText(e *Escalate) string {
	s := fmt.Sprintf("%s/%s at %g", e.Provider, cmp.Or(e.Model, llm.DefaultModel(e.Provider)), e.Threshold)
	if e.OnFail {
		s += ", escalating failures"
	}
	return s
}

// providerProblem is why the judge provider p, given as what, can't be used: the integration that
// provides it, with its import line, or the providers there are.
func providerProblem(what, p string) string {
	if err := llm.CheckProvider(p); errors.Is(err, optin.ErrUnlinked) {
		return what + ": " + err.Error()
	}
	return fmt.Sprintf("%s %q isn't one of %s", what, p, strings.Join(llm.Providers(), ", "))
}

// PinInbox records an inbox provider in sax.lock ("" for the default).
func PinInbox(l *File, spec string) error {
	if _, _, err := inbox.Lookup(spec); err != nil {
		return err
	}
	l.Inbox = spec
	if name, cfg, _ := inbox.Parse(spec); name == inbox.Default && len(cfg) == 0 {
		l.Inbox = ""
	}
	return nil
}
