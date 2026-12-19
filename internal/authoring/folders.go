package authoring

import (
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// ExamplesDir is where the worked examples' folders live in sax's repository, beside the skill.
const ExamplesDir = "skills/sax-author/examples"

// File is one file of a worked example's folder: its path under ExamplesDir, its text and its mode.
type File struct {
	Path string
	Body string
	Mode fs.FileMode
}

// worked are the worked examples, one of each shape: the folder, the example's name and its reference.
var worked = []struct{ dir, example, ref, repo, what string }{
	{"read", "read-pass", "did-it-bounce", "", "a read-only question, proved by what the vendor answered the agent's own read"},
	{"write", "write-state", "cancel-reminder", "", "a write, proved by the state change sax reads before and after"},
	{"build", "build-pass", "verify-signup", "taskly", "a build into a starter app, proved by the app's own call under `exercise: run`"},
	{"client-credentials", "client-credentials", "print-quote", "", "an API whose key is OAuth client credentials, a client ID and secret traded for a token (`sax help config`)"},
}

// ExampleFolders are the worked examples as complete config folders, from the same sources `sax help examples`
// prints: each folder's sax.yaml (the shared product and the one case), its reference, and the build's starter app,
// plus a README listing them. TestSkillExamples keeps the repository's copy the same, and the sax command's tests
// check that each folder passes config check.
func ExampleFolders() ([]File, error) {
	base, err := Example("base")
	if err != nil {
		return nil, err
	}
	var out []File
	var readme strings.Builder
	readme.WriteString("# Worked examples\n\n" +
		"Each folder is a complete sax config that passes `sax config check`: copy the shape of the case you're writing,\n" +
		"never its values. They are generated from the guidance `sax help examples` prints (`internal/authoring`); don't\n" +
		"edit them here.\n\n")
	for _, w := range worked {
		ex, err := Example(w.example)
		if err != nil {
			return nil, err
		}
		var cases strings.Builder
		for _, l := range strings.Split(strings.TrimRight(ex, "\n"), "\n") {
			if l == "" {
				cases.WriteString("\n")
				continue
			}
			cases.WriteString("  " + l + "\n")
		}
		body := base + "cases:\n" + cases.String()
		if WholeConfig(ex) {
			body = ex
		}
		out = append(out, File{Path: w.dir + "/sax.yaml", Body: body, Mode: 0o644})
		refs := 0
		for _, p := range References() {
			if dir, _, _ := strings.Cut(p, "/"); dir != w.ref {
				continue
			}
			b, err := Reference(p)
			if err != nil {
				return nil, err
			}
			mode := fs.FileMode(0o644)
			if strings.HasSuffix(p, ".sh") {
				mode = 0o755
			}
			out = append(out, File{Path: w.dir + "/reference/" + p, Body: b, Mode: mode})
			refs++
		}
		if refs == 0 {
			return nil, fmt.Errorf("the %s example has no reference %s", w.dir, w.ref)
		}
		if w.repo != "" {
			if !strings.Contains(ex, "repo: "+w.repo+"\n") {
				return nil, fmt.Errorf("the %s example doesn't name its starter %s", w.dir, w.repo)
			}
			err := fs.WalkDir(files, "examples/repo/"+w.repo, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				b, err := files.ReadFile(p)
				if err != nil {
					return err
				}
				out = append(out, File{Path: w.dir + "/" + strings.TrimPrefix(p, "examples/"), Body: string(b), Mode: 0o644})
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		fmt.Fprintf(&readme, "- [`%s/`](%s/sax.yaml): %s (`reference/%s/`).\n", w.dir, w.dir, w.what, w.ref)
	}
	readme.WriteString("\nEach case's reference does the task the documented way; `sax config record` runs it, after a person approves.\n" +
		"`sax help examples` prints the first three, and what `config check` refuses; `sax help config` the last.\n")
	out = append(out, File{Path: "README.md", Body: readme.String(), Mode: 0o644})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	for _, f := range out {
		if path.Clean(f.Path) != f.Path || strings.HasPrefix(f.Path, "../") {
			return nil, fmt.Errorf("an example file outside its folder: %s", f.Path)
		}
	}
	return out, nil
}
