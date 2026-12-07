package runner

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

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
