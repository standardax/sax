package runner

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
)

// omittingInstance is a fakeInstance whose CopyOutOmitting leaves entries out.
type omittingInstance struct {
	*fakeInstance
	asked int
}

func (o *omittingInstance) CopyOutOmitting(ctx context.Context, p, host string, omit func(string) bool) error {
	o.asked++
	if err := o.fakeInstance.CopyOut(ctx, p, host); err != nil {
		return err
	}
	// Written whole, then the omitted entries removed: the runner sees what a streaming filter
	// leaves, and what omit was asked.
	return filepath.WalkDir(host, func(q string, d os.DirEntry, err error) error {
		if err != nil || q == host {
			return err
		}
		rel, _ := filepath.Rel(host, q)
		if omit(filepath.ToSlash(rel)) {
			if err := os.RemoveAll(q); err != nil {
				return err
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
}

// anyBackend is a fakeBackend starting any Instance.
type anyBackend struct {
	fakeBackend
	inst sandbox.Instance
}

func (b *anyBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	return b.inst, nil
}

func snapshotFiles() map[string]string {
	return map[string]string{
		"/work/app.js":                         "app\n",
		"/work/node_modules/pkg/index.js":      "dep\n",
		"/work/sub/__pycache__/m.pyc":          "pyc\n",
		"/work/crate/Cargo.toml":               "[package]\n",
		"/work/crate/target/debug/app":         "bin\n",
		"/work/target/notes.txt":               "a target with no Cargo.toml beside it\n",
		"/home/agent/.profile":                 "x\n",
		"/home/agent/.npm/_cacache/index":      "cache\n",
		"/home/agent/go/pkg/mod/example.com/m": "mod\n",
	}
}

// The snapshots leave out dependency and cache folders, through the sandbox's CopyOutOmitting or,
// when a copy wrote them anyway, removed after it; a target is left out only beside a Cargo.toml. The record
// lists what was left out. World.KeepDependencies keeps everything.
func TestSnapshotsLeaveOutDependencies(t *testing.T) {
	for _, tc := range []struct {
		name     string
		omitting bool
		keep     bool
	}{{"omitting copier", true, false}, {"written anyway, then pruned", false, false}, {"kept", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			fi := &fakeInstance{files: snapshotFiles(), proxy: map[string][]byte{}}
			var inst sandbox.Instance = fi
			oi := &omittingInstance{fakeInstance: fi}
			if tc.omitting {
				inst = oi
			}
			b := &anyBackend{fakeBackend: fakeBackend{name: "fake-snap-" + strings.ReplaceAll(tc.name, " ", "-"), caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}}, inst: inst}
			sandbox.Register(b)
			t.Cleanup(func() { sandbox.Unregister(b.name) })
			suite := t.TempDir()
			if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, "x/snap")
			spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
			spec.KeepDependencies = tc.keep
			res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
			if err != nil {
				t.Fatal(err)
			}
			kept := []string{"start/app.js", "snap/work/app.js", "snap/work/target/notes.txt", "snap/work/crate/Cargo.toml", "snap/home/.profile"}
			left := []string{"start/node_modules", "snap/work/node_modules", "snap/work/sub/__pycache__", "snap/work/crate/target",
				"snap/home/.npm", "snap/home/go/pkg/mod"}
			if tc.keep {
				kept, left = append(kept, left...), nil
			}
			for _, p := range kept {
				if _, err := os.Stat(filepath.Join(spec.RunDir, p)); err != nil {
					t.Errorf("%s wasn't kept: %v", p, err)
				}
			}
			for _, p := range left {
				if _, err := os.Stat(filepath.Join(spec.RunDir, p)); err == nil {
					t.Errorf("%s was kept", p)
				}
			}
			got := strings.Join(res.Record.Omitted, ",")
			for _, p := range left {
				if !strings.Contains(","+got+",", ","+p+",") {
					t.Errorf("the record's Omitted %q lacks %s", got, p)
				}
			}
			if tc.keep && got != "" {
				t.Errorf("with KeepDependencies the record lists %q", got)
			}
			if tc.omitting && !tc.keep && oi.asked == 0 {
				t.Error("CopyOutOmitting wasn't used")
			}
		})
	}
}

// dependencyDir names folders by their last element anywhere, and the path rules by their whole
// path below the snapshot's root.
func TestDependencyDir(t *testing.T) {
	for rel, want := range map[string]bool{
		"node_modules": true, "a/b/node_modules": true, ".cache": true, "x/.venv": true, "go/pkg/mod": true,
		"src/go/pkg/mod": false, "node_modules_notes": false, "app": false, "go/pkg": false, "target": false,
	} {
		if got := dependencyDir(rel); got != want {
			t.Errorf("dependencyDir(%q) = %v, want %v", rel, got, want)
		}
	}
	_ = path.Base
}

// A failed offline Exec on snapshots that left folders out says so, and how to keep them; a
// passing one doesn't.
func TestOmittedNoteOnFailedExec(t *testing.T) {
	n := omittedNote([]string{"snap/work/node_modules"})
	if !strings.Contains(n, "snap/work/node_modules") || !strings.Contains(n, "World.KeepDependencies") {
		t.Errorf("note %q", n)
	}
}

// Which target folders the snapshots leave out is decided once, from the start snapshot of /work:
// the target beside each Cargo.toml there, whether or not it existed yet. A Cargo.toml the agent
// adds beside a Repo's own target doesn't make a later copy leave it out (its edits would read as
// deletions), deleting one doesn't bring a start-pruned target back, and the home has no target
// rule. Both the omitting copier and the copy pruned afterwards, and the live copies Drive syncs.
func TestRustTargetDecidedAtStart(t *testing.T) {
	for _, omitting := range []bool{true, false} {
		name := "pruned"
		if omitting {
			name = "omitting"
		}
		t.Run(name, func(t *testing.T) {
			fi := &fakeInstance{files: map[string]string{
				"/work/own/target/keep.txt":       "v1\n", // a Repo's own target, no Cargo.toml beside it
				"/work/crate/Cargo.toml":          "[package]\n",
				"/work/crate/target/debug/app":    "bin\n",
				"/work/clean/Cargo.toml":          "[package]\n", // a starter crate not built yet
				"/home/agent/proj/Cargo.toml":     "[package]\n",
				"/home/agent/proj/target/out.txt": "home build\n",
			}, proxy: map[string][]byte{}}
			var inst sandbox.Instance = fi
			if omitting {
				inst = &omittingInstance{fakeInstance: fi}
			}
			b := &anyBackend{fakeBackend: fakeBackend{name: "fake-target-" + name, caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}}, inst: inst}
			sandbox.Register(b)
			t.Cleanup(func() { sandbox.Unregister(b.name) })
			suite := t.TempDir()
			if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, "x/target")
			spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
			var live []string
			drive := func(h Handle) {
				h.Start("Do the task.", nil, nil)
				fi.mu.Lock()
				fi.files["/work/own/Cargo.toml"] = "[package]\n"
				fi.files["/work/own/target/keep.txt"] = "v2\n"
				delete(fi.files, "/work/crate/Cargo.toml")
				fi.files["/work/clean/target/debug/big"] = "build output\n"
				fi.files["/work/newcrate/Cargo.toml"] = "[package]\n"
				fi.files["/work/newcrate/target/x"] = "new\n"
				fi.mu.Unlock()
				h.SyncLive()
				for _, p := range []string{"work/own/target/keep.txt", "work/newcrate/target/x", "work/crate/target", "work/clean/target"} {
					if _, err := os.Stat(filepath.Join(spec.RunDir, p)); err == nil {
						live = append(live, p)
					}
				}
			}
			res, err := Run(context.Background(), spec, Hooks{Drive: drive, Judge: passIfReplies})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(live, ","); got != "work/own/target/keep.txt,work/newcrate/target/x" {
				t.Errorf("the live copy kept %q", got)
			}
			if b, err := os.ReadFile(filepath.Join(spec.RunDir, "snap/work/own/target/keep.txt")); err != nil || string(b) != "v2\n" {
				t.Errorf("snap/work/own/target/keep.txt = %q, %v: a Repo's own target was left out once a Cargo.toml was added", b, err)
			}
			for _, p := range []string{"start/own/target/keep.txt", "snap/work/newcrate/target/x", "snap/home/proj/target/out.txt"} {
				if _, err := os.Stat(filepath.Join(spec.RunDir, p)); err != nil {
					t.Errorf("%s wasn't kept: %v", p, err)
				}
			}
			for _, p := range []string{"start/crate/target", "snap/work/crate/target", "snap/work/clean/target"} {
				if _, err := os.Stat(filepath.Join(spec.RunDir, p)); err == nil {
					t.Errorf("%s was kept", p)
				}
			}
			got := "," + strings.Join(res.Record.Omitted, ",") + ","
			for _, p := range []string{"start/crate/target", "snap/work/crate/target", "snap/work/clean/target"} {
				if !strings.Contains(got, ","+p+",") {
					t.Errorf("the record's Omitted %q lacks %s", got, p)
				}
			}
			for _, p := range []string{"own/target", "newcrate/target", "proj/target"} {
				if strings.Contains(got, p) {
					t.Errorf("the record's Omitted %q lists %s", got, p)
				}
			}
		})
	}
}

// cargoTargets names the target beside each regular Cargo.toml, the root's included, and fails on
// a folder it can't read rather than return a rule missing its targets.
func TestCargoTargets(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"Cargo.toml", "a/b/Cargo.toml", "c/notes.txt"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("Cargo.toml", filepath.Join(dir, "c", "Cargo.toml")); err != nil {
		t.Fatal(err)
	}
	got, err := cargoTargets(dir)
	if err != nil || len(got) != 2 || !got["target"] || !got["a/b/target"] {
		t.Errorf("cargoTargets = %v, %v", got, err)
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(filepath.Join(dir, "a"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "a"), 0o755) })
	if got, err := cargoTargets(dir); err == nil {
		t.Errorf("an unreadable folder gave %v, no error", got)
	}
}

// The prune after a copy removes a target the rule names whatever it is, as the omitting copier
// leaves it out, so every backend's snapshot is the same; a file named like a dependency folder
// stays.
func TestPruneTargetWhateverItIs(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"x/target", "y/target/a", "node_modules"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := strings.Join(pruneDependencies(dir, targetRule{"x/target": true, "y/target": true}), ",")
	if got != "x/target,y/target" {
		t.Errorf("pruned %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); err != nil {
		t.Errorf("a file named node_modules was removed: %v", err)
	}
}

// copyOmitting omits the harness's own state paths during CopyOutOmitting of the agent's home,
// whether or not KeepDependencies is set, without reporting them to left, while keeping sibling
// files in the home and matching paths in /work.
func TestCopyOmittingSkipsHarnessState(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "KeepDependencies"}[keep], func(t *testing.T) {
			fi := &fakeInstance{files: map[string]string{
				"/home/agent/.codex/.tmp/plugins/big.pack": "blob",
				"/home/agent/.codex/config.toml":           "ok = true\n",
				"/work/.codex/.tmp/notes.txt":              "agent file",
			}}
			oi := &omittingInstance{fakeInstance: fi}
			r := &run{
				sb:   oi,
				h:    &harness{Def: harnessapi.Def{Name: "codex", State: []string{".codex/.tmp"}}},
				spec: Spec{KeepDependencies: keep},
			}
			home := t.TempDir()
			var left []string
			if err := r.copyOmitting(context.Background(), sandbox.AgentHome, home, nil, func(rel string) { left = append(left, rel) }); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(home, ".codex", ".tmp")); err == nil {
				t.Error("home .codex/.tmp was copied")
			}
			if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); err != nil {
				t.Errorf("home .codex/config.toml wasn't kept: %v", err)
			}
			if len(left) != 0 {
				t.Errorf("harness state reported in left: %q", left)
			}
			work := t.TempDir()
			if err := r.copyOmitting(context.Background(), sandbox.AgentWork, work, nil, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(work, ".codex", ".tmp", "notes.txt")); err != nil {
				t.Errorf("work .codex/.tmp/notes.txt wasn't kept: %v", err)
			}
		})
	}
}
