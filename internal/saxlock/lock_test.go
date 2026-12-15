package saxlock

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
)

func TestLockReadWrite(t *testing.T) {
	dir := t.TempDir()
	if l, err := Read(dir); l != nil || err != nil {
		t.Fatalf("no lock: %v %v", l, err)
	}
	l := &File{Harnesses: map[string]Harness{"claude-code": {Image: "sax/claude-code:2.1.336-r7", Version: "2.1.336 (Claude Code)", Model: "claude-sonnet-5-5"}},
		Judge: Judge{Model: "claude-opus-5-5"}}
	if err := Write(dir, l); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "sax.lock"))
	if !strings.Contains(string(b), `"mcp": {}`) {
		t.Errorf("the lock should have an empty mcp section:\n%s", b)
	}
	got, err := Read(dir)
	if err != nil || got.Harnesses["claude-code"].Version != "2.1.336 (Claude Code)" || got.Judge.Model != "claude-opus-5-5" {
		t.Fatalf("read back %+v, %v", got, err)
	}

	// A value shaped like a key is refused; unknown fields are an error.
	bad := &File{Harnesses: map[string]Harness{"claude-code": {Image: "x", Model: "sk-ant-api03-" + strings.Repeat("a", 30)}}}
	if err := Write(t.TempDir(), bad); err == nil {
		t.Error("a secret-shaped value should be refused")
	}
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"harnesses": {}, "keys": {}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil {
		t.Error("an unknown field should be refused")
	}
}

func stubVersions(t *testing.T, versions map[string]string) *[]string {
	var ran []string
	old := ImageVersion
	ImageVersion = func(ctx context.Context, image, cli string) (string, error) {
		ran = append(ran, image+" "+cli)
		v, ok := versions[image]
		if !ok {
			return "", errors.New("no such image")
		}
		return v, nil
	}
	t.Cleanup(func() { ImageVersion = old })
	return &ran
}

func TestPin(t *testing.T) {
	dir := t.TempDir()
	ran := stubVersions(t, map[string]string{"sax/claude-code:2.1.336-r7": "2.1.336 (Claude Code)", "sax/codex:0.173.0-r7": "codex-cli 0.173.0", "sax/claude-code:3.0.0": "3.0.0 (Claude Code)"})
	// An accepted run already in the lock survives pinning.
	if err := Write(dir, &File{Accepted: []Accepted{{Case: "use/x", RunID: "r1", SourceHash: "sha256:00", Basis: "manifest", Date: "2026-12-01"}}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Pin(context.Background(), &out, PinOptions{SuiteDir: dir, Harnesses: []string{"claude-code", "codex"}}); err != nil {
		t.Fatal(err)
	}
	l, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h := l.Harnesses["claude-code"]; h.Image != "sax/claude-code:2.1.336-r7" || h.Version != "2.1.336 (Claude Code)" || h.Model != "claude-sonnet-5-5" {
		t.Errorf("claude-code: %+v", h)
	}
	if h := l.Harnesses["codex"]; h.Image != "sax/codex:0.173.0-r7" || h.Version != "codex-cli 0.173.0" || h.Model != "gpt-6.2-sol" {
		t.Errorf("codex: %+v", h)
	}
	if l.Judge.Model != llm.DefaultJudgeModel || len(l.Accepted) != 1 {
		t.Errorf("judge %q, accepted %v", l.Judge.Model, l.Accepted)
	}
	if strings.Join(*ran, ";") != "sax/claude-code:2.1.336-r7 claude;sax/codex:0.173.0-r7 codex" {
		t.Errorf("ran %v", *ran)
	}

	// Pinning again, with no harnesses named, re-pins the lock's; flags override its values.
	if err := Pin(context.Background(), &out, PinOptions{SuiteDir: dir, Harnesses: []string{"claude-code"},
		Images: map[string]string{"claude-code": "sax/claude-code:3.0.0"}, Models: map[string]string{"claude-code": "claude-haiku-5"}, JudgeModel: "claude-sonnet-5-5"}); err != nil {
		t.Fatal(err)
	}
	l, _ = Read(dir)
	if h := l.Harnesses["claude-code"]; h.Image != "sax/claude-code:3.0.0" || h.Version != "3.0.0 (Claude Code)" || h.Model != "claude-haiku-5" {
		t.Errorf("re-pinned: %+v", h)
	}
	if _, ok := l.Harnesses["codex"]; !ok || l.Judge.Model != "claude-sonnet-5-5" {
		t.Errorf("codex kept, judge changed: %+v %q", l.Harnesses, l.Judge.Model)
	}
	if err := Pin(context.Background(), &out, PinOptions{SuiteDir: dir, Harnesses: []string{"claude-code"}, Images: map[string]string{"claude-code": "sax/missing:1"}}); err == nil {
		t.Error("an image whose version can't be read should fail the pin")
	}
}

func TestSameModel(t *testing.T) {
	for _, tc := range []struct {
		pinned, got string
		same        bool
	}{
		{"claude-sonnet-5", "claude-sonnet-5", true},
		{"claude-sonnet-5", "claude-sonnet-5-20261101", true},
		{"claude-sonnet-5-20261101", "claude-sonnet-5", true},
		{"claude-sonnet-5", "claude-sonnet-5-5", false},
		{"claude-sonnet-5-5", "claude-sonnet-5", false},
		{"gpt-6", "gpt-6.1", false},
	} {
		if got := sameModel(tc.pinned, tc.got); got != tc.same {
			t.Errorf("sameModel(%q, %q) = %v, want %v", tc.pinned, tc.got, got, tc.same)
		}
	}
}

// A digest-pinned image (Modal's locks carry one) is looked for locally by its name and tag; a
// malformed digest is a finding.
func TestLockFindingsDigestImages(t *testing.T) {
	dir := t.TempDir()
	digest := "sha256:" + strings.Repeat("ab", 32)
	if err := Write(dir, &File{Harnesses: map[string]Harness{
		"claude-code": {Image: "sax/claude-code:2.1.336-r7@" + digest}, "codex": {Image: "sax/codex:0.9-r7@sha256:short"},
	}}); err != nil {
		t.Fatal(err)
	}
	old := ImagePresent
	t.Cleanup(func() { ImagePresent = old })
	var asked []string
	ImagePresent = func(ctx context.Context, image string) (bool, error) { asked = append(asked, image); return true, nil }
	f, w := Findings(dir, "docker", func(Accepted) (bool, string) { return true, "" })
	if len(f) != 1 || !strings.Contains(f[0], "codex's image sax/codex:0.9-r7@sha256:short has a digest that isn't") || len(w) != 0 {
		t.Errorf("findings %q warnings %q", f, w)
	}
	if len(asked) != 1 || asked[0] != "sax/claude-code:2.1.336-r7" {
		t.Errorf("looked for %q, want the tag without its digest", asked)
	}
}

func TestImageRefusesAFlag(t *testing.T) {
	if _, ok := imageTag("--privileged"); ok {
		t.Error("imageTag took a flag")
	}
	if _, ok := imageTag("sax/claude-code:1"); !ok {
		t.Error("imageTag refused a plain image")
	}
	err := Pin(context.Background(), io.Discard, PinOptions{SuiteDir: t.TempDir(), Images: map[string]string{"claude-code": "-v"}})
	if err == nil || !strings.Contains(err.Error(), "flag") {
		t.Errorf("pin: %v", err)
	}
}

func TestLockUnknownFieldHintAndCleanWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Name), []byte(`{"from_the_future": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "newer sax") {
		t.Errorf("Read: %v", err)
	}
	if err := Write(dir, &File{}); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("files after Write: %v", ents)
	}
	if _, err := Read(dir); err != nil {
		t.Errorf("read back: %v", err)
	}
}

// pin -judge-escalate none removes the lock's escalation; an unknown -judge-provider is refused;
// validate reports a hand-written threshold out of range and an unknown provider.
func TestPinClearsEscalationAndChecksJudge(t *testing.T) {
	dir := t.TempDir()
	stubVersions(t, map[string]string{"sax/claude-code:2.1.336-r7": "2.1.336 (Claude Code)"})
	pin := func(o PinOptions) error {
		o.SuiteDir, o.Harnesses = dir, []string{"claude-code"}
		return Pin(context.Background(), io.Discard, o)
	}
	if err := pin(PinOptions{Judge: JudgeInUse{Fast: "openai-decisions"}}); err != nil {
		t.Fatal(err)
	}
	if l, _ := Read(dir); l.Judge.Escalate == nil || l.Judge.Escalate.Threshold != DefaultThreshold {
		t.Fatalf("escalation %+v", l.Judge.Escalate)
	}
	if err := pin(PinOptions{ClearEscalate: true}); err != nil {
		t.Fatal(err)
	}
	if l, _ := Read(dir); l.Judge.Escalate != nil {
		t.Fatalf("escalation kept: %+v", l.Judge.Escalate)
	}
	if err := pin(PinOptions{Judge: JudgeInUse{Provider: "nope"}, JudgeModel: "m"}); err == nil {
		t.Error("an unknown judge provider was pinned")
	}
	Write(dir, &File{Judge: Judge{Provider: "nope", Escalate: &Escalate{Provider: "openai-decisions", Threshold: 1.5}}})
	f, _ := Findings(dir, "modal", func(Accepted) (bool, string) { return true, "" })
	if got := strings.Join(f, "\n"); !strings.Contains(got, `judge.provider "nope"`) || !strings.Contains(got, "threshold 1.5") {
		t.Errorf("findings:\n%s", got)
	}
}

// sax.lock's classifier is checked as the judge's provider is, and a provider that only decides
// can't classify; pin keeps a hand-written classifier entry, and writes none of its own.
func TestClassifierEntry(t *testing.T) {
	dir := t.TempDir()
	for p, want := range map[string]string{"nope": `classifier.provider "nope"`, "openai-decisions": "only decides"} {
		Write(dir, &File{Classifier: &Classifier{Provider: p}})
		f, _ := Findings(dir, "modal", func(Accepted) (bool, string) { return true, "" })
		if got := strings.Join(f, "\n"); !strings.Contains(got, want) {
			t.Errorf("%s: findings:\n%s", p, got)
		}
	}
	Write(dir, &File{Classifier: &Classifier{Provider: "openai", Model: "gpt-6.2-sol"}})
	if f, _ := Findings(dir, "modal", func(Accepted) (bool, string) { return true, "" }); len(f) != 0 {
		t.Errorf("a good classifier: %q", f)
	}
	b, _ := os.ReadFile(filepath.Join(dir, Name))
	if !strings.Contains(string(b), `"classifier": {`) {
		t.Errorf("written:\n%s", b)
	}
	Write(dir, &File{})
	if b, _ := os.ReadFile(filepath.Join(dir, Name)); strings.Contains(string(b), "classifier") {
		t.Errorf("an empty lock names a classifier:\n%s", b)
	}
}

// pin writes sax.lock without Docker when it needn't read a version from an image: one given with
// -version, or the lock's own for an image it already pins (the judge, the model or the sandbox
// changing). -image reads the image again; -version on a harness with no CLI (chat) is refused, as
// is a version that would break the lock's lines.
func TestPinWithoutDocker(t *testing.T) {
	dir := t.TempDir()
	ran := stubVersions(t, map[string]string{})
	var out bytes.Buffer
	if err := Pin(context.Background(), &out, PinOptions{SuiteDir: dir, Harnesses: []string{"claude-code", "codex"},
		Versions: map[string]string{"claude-code": "2.1.336 (Claude Code)", "codex": "codex-cli 0.173.0"}}); err != nil {
		t.Fatal(err)
	}
	l, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h := l.Harnesses["claude-code"]; h.Image != "sax/claude-code:2.1.336-r7" || h.Version != "2.1.336 (Claude Code)" {
		t.Errorf("claude-code: %+v", h)
	}
	if h := l.Harnesses["codex"]; h.Version != "codex-cli 0.173.0" {
		t.Errorf("codex: %+v", h)
	}
	// The judge's model changes; the images don't: nothing runs.
	if err := Pin(context.Background(), &out, PinOptions{SuiteDir: dir, JudgeModel: "claude-sonnet-5-5"}); err != nil {
		t.Fatal(err)
	}
	if l, _ = Read(dir); l.Judge.Model != "claude-sonnet-5-5" || l.Harnesses["codex"].Version != "codex-cli 0.173.0" {
		t.Errorf("re-pinned: %+v", l)
	}
	if len(*ran) > 0 {
		t.Errorf("ran %v", *ran)
	}
	// -image reads the image's version again.
	if err := Pin(context.Background(), &out, PinOptions{SuiteDir: dir, Harnesses: []string{"codex"}, Images: map[string]string{"codex": "sax/codex:0.173.0-r7"}}); err == nil || len(*ran) != 1 {
		t.Errorf("-image: %v, ran %v", err, *ran)
	}
	for name, o := range map[string]PinOptions{
		"chat":       {SuiteDir: dir, Harnesses: []string{"chat"}, Versions: map[string]string{"chat": "1.0"}},
		"a newline":  {SuiteDir: dir, Harnesses: []string{"codex"}, Versions: map[string]string{"codex": "1.0\nx"}},
		"blank":      {SuiteDir: dir, Harnesses: []string{"codex"}, Versions: map[string]string{"codex": "  "}},
		"unselected": {SuiteDir: dir, Harnesses: []string{"codex"}, Versions: map[string]string{"claude-code": "2.1.336"}},
	} {
		if err := Pin(context.Background(), &out, o); err == nil {
			t.Errorf("%s: pinned", name)
		}
	}
}
