package bundle

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// Long command output keeps its head and its tail, where a build's verdict is.
func TestClipMiddle(t *testing.T) {
	out := "HEAD-LINE\n" + strings.Repeat("compiling module é\n", 500) + "TAIL: build succeeded\n"
	got := clipMiddle(out, bundleItemMax)
	if len(got) > bundleItemMax+60 || !strings.HasPrefix(got, "HEAD-LINE\n") || !strings.HasSuffix(got, "TAIL: build succeeded\n") {
		t.Fatalf("clipMiddle: %d bytes:\n%s", len(got), got)
	}
	if !strings.Contains(got, "[… ") || strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("clipMiddle cut a character or left no marker:\n%s", got)
	}
	if clipMiddle("short", 10) != "short" {
		t.Fatal("clipMiddle changed a short text")
	}
}

func TestRubricPaths(t *testing.T) {
	rubric := "{folder}/src/main.tsx wraps the app; `src/pages/login.js` calls identify. It POSTs to /capture/ or /i/v0/e/ " +
		"(see https://beaconly.example/docs/api/capture.md), and package.json lists beaconly-js (or .js). Calls beaconly.reset(). " +
		"See [hello.txt](file:///work/hello.txt), e.g. the .env file."
	got := strings.Join(rubricPaths(rubric), " ")
	want := "src/main.tsx src/pages/login.js i/v0/e package.json .js beaconly.reset hello.txt e.g .env"
	if got != want {
		t.Fatalf("paths:\n got %s\nwant %s", got, want)
	}
}

func TestUnifiedDiff(t *testing.T) {
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n"
	after := "a\nb\nC\nd\ne\nf\ng\nh\ni\nj\nk\n"
	d := unifiedDiff("x.txt", before, after, true, true)
	want := "--- a/x.txt\n+++ b/x.txt\n@@ -1,6 +1,6 @@\n a\n b\n-c\n+C\n d\n e\n f\n@@ -8,3 +8,4 @@\n h\n i\n j\n+k\n"
	if d != want {
		t.Fatalf("got\n%s\nwant\n%s", d, want)
	}
	d = unifiedDiff("new.txt", "", "one\ntwo", false, true)
	if d != "--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,2 @@\n+one\n+two\n\\ No newline at end of file\n" {
		t.Fatalf("%q", d)
	}
}

// unifiedDiff renders one file's diff with three lines of context.
func unifiedDiff(path, before, after string, inStart, inEnd bool) string {
	return unifiedDiffOps(path, diffLines(splitLines(before), splitLines(after)), inStart, inEnd)
}

// mapFS is a workspace snapshot in memory.
type mapFS map[string]string

func (m mapFS) List() []string {
	var out []string
	for p := range m {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}
func (m mapFS) Read(p string) ([]byte, bool) { s, ok := m[p]; return []byte(s), ok }
func (m mapFS) ReadMax(p string, max int64) ([]byte, error) {
	s, ok := m[p]
	switch {
	case !ok:
		return nil, errors.New("no such file")
	case int64(len(s)) > max:
		return nil, ErrTooLarge
	}
	return []byte(s), nil
}

// A bundle needs no sax: a plain record and workspace give the shared bundle (redacted, with the
// big file's diff cut) and a rubric's files; with no workspace, no files.
func TestNewFromPlainValues(t *testing.T) {
	secret := "sk_live_PLAINVALUE0123456789abcdef"
	r := &rec.Record{Case: "c", Wording: "w", Turns: []rec.Turn{{Name: "start", Kind: "start", Reply: "Done with " + secret + "."}},
		Commands: []rec.Command{{Event: rec.Event{Turn: "start"}, Line: "make", Output: "ok\n"}}}
	in := Input{Rec: r, Secrets: []string{secret},
		Start:   mapFS{"a.txt": "old\n", "big.log": "x"},
		End:     mapFS{"a.txt": "new\n", "big.log": strings.Repeat("x", FileReadMax+1), "skip/b.txt": "hidden\n"},
		Ignored: func(p string) bool { return strings.HasPrefix(p, "skip/") }}
	b := New(in)
	s := b.Shared()
	for _, want := range []string{"# Run\ncase c, wording w", "[command 0] turn start, exit 0:", "Done with [redacted].", "a.txt (changed, +1 -1)", "  -old\n  +new\n", "skip/b.txt (added, git-ignored"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if cuts := b.Cuts(); strings.Contains(s, secret) || len(cuts) != 1 || cuts[0].Key != "workspace" {
		t.Errorf("a secret or a cut: %v\n%s", b.Cuts(), s)
	}
	files, cut := b.RubricFiles("a.txt is new; big.log has no errors.")
	if !strings.Contains(files, `<file path="a.txt"`) || cut != "big.log too large to show" {
		t.Errorf("files (cut %q):\n%s", cut, files)
	}
	if files, cut := New(Input{Rec: r}).RubricFiles("a.txt is new."); files != "" || cut != "" {
		t.Errorf("no workspace: files %q, cut %q", files, cut)
	}
}
