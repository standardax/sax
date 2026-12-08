package runfiles

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The rule every reader finds runs by: a folder with a marker, a proxy CA or a claim is a run's,
// nothing below it is a run, and only one with a marker and no claim is committed.
func TestCommittedRuns(t *testing.T) {
	for _, c := range []struct {
		name  string
		files []string
		want  string
	}{
		{"a case run", []string{"a/record.json"}, "a/record.json"},
		{"an agent pick run", []string{"a/record.json", "a/classification.json"}, "a/classification.json,a/record.json"},
		{"a memory pick run", []string{"a/classification.json"}, "a/classification.json"},
		{"a run at the folder itself", []string{"record.json", "snap/work/record.json"}, "record.json"},
		{"a snapshot's record.json", []string{"a/record.json", "a/snap/work/record.json"}, "a/record.json"},
		{"a crashed run's agent files", []string{"a/proxy/out/ca.pem", "a/work/record.json", "a/snap/work/record.json"}, ""},
		{"a crashed run at the folder itself", []string{"proxy/out/ca.pem", "snap/work/record.json"}, ""},
		{"an upload going on", []string{"a/.sax-upload", "a/record.json", "a/snap/work/record.json"}, ""},
		{"an upload that died before its markers", []string{"a/.sax-upload", "a/proxy/out/ca.pem", "a/snap/work/record.json"}, ""},
		{"a pick run half stored", []string{"a/.sax-upload", "a/record.json"}, ""},
		{"an agent's claim inside a run", []string{"a/record.json", "a/snap/work/.sax-upload"}, "a/record.json"},
		{"an agent's CA inside a run", []string{"a/record.json", "a/snap/w/proxy/out/ca.pem", "a/snap/w/record.json"}, "a/record.json"},
		{"another ca.pem", []string{"a/ca.pem", "a/out/ca.pem", "a/xproxy/out/ca.pem", "a/b/record.json"}, "a/b/record.json"},
		{"sorted, beside an unfinished one", []string{"runs/b/record.json", "runs/a-b/record.json", "runs/a/proxy/out/ca.pem", "runs/a/0/record.json"}, "runs/a-b/record.json,runs/b/record.json"},
		{"absolute paths", []string{"/x/runs/a/record.json", "/x/runs/a/snap/record.json"}, "/x/runs/a/record.json"},
		{"nothing else", []string{"a/verdict.json", "a/notes.txt"}, ""},
	} {
		if got := strings.Join(CommittedRuns(c.files), ","); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The local disk's discovery: a run that crashed before its record.json, with the agent's
// record.json in its live workspace and its snapshot, lists nothing; finished runs, a run refused
// before its sandbox started (record.json alone) and a memory pick run list; nothing is followed
// through a symlink; a file where a folder is expected doesn't stop the walk.
func TestLocalRunFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("runs/crashed/proxy/out/ca.pem", "ca")
	write("runs/crashed/work/record.json", "{}")
	write("runs/crashed/snap/work/record.json", "{}")
	write("runs/done/record.json", "{}")
	write("runs/done/proxy/out/ca.pem", "ca")
	write("runs/done/snap/work/record.json", "{}")
	write("runs/refused/record.json", "{}")
	write("runs/memory/classification.json", "{}")
	write("runs/proxyfile/proxy", "a file, not a folder")
	write("runs/proxyfile/0/record.json", "{}")
	write("elsewhere/proxy/out/ca.pem", "ca")
	if err := os.MkdirAll(filepath.Join(root, "runs", "linkedproxy", "0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere", "proxy"), filepath.Join(root, "runs", "linkedproxy", "proxy")); err != nil {
		t.Fatal(err)
	}
	write("runs/linkedproxy/0/record.json", "{}")
	write("runs/linkedmarker/target.json", "{}")
	if err := os.Symlink("target.json", filepath.Join(root, "runs", "linkedmarker", "record.json")); err != nil {
		t.Fatal(err)
	}
	got, err := LocalRunFiles(filepath.Join(root, "runs"))
	if err != nil {
		t.Fatal(err)
	}
	var rel []string
	for _, f := range got {
		r, _ := filepath.Rel(root, filepath.FromSlash(f))
		rel = append(rel, filepath.ToSlash(r))
	}
	want := "runs/done/record.json,runs/linkedproxy/0/record.json,runs/memory/classification.json,runs/proxyfile/0/record.json,runs/refused/record.json"
	if strings.Join(rel, ",") != want {
		t.Errorf("listed %v\nwant %s", rel, want)
	}
	// Started at a crashed run's own folder: still nothing.
	if got, err := LocalRunFiles(filepath.Join(root, "runs", "crashed")); err != nil || len(got) != 0 {
		t.Errorf("from the crashed run's folder: %v %v", got, err)
	}
}

// ReadRegular reads a regular file only: a symlink at its name and a FIFO are refused, never
// followed or waited on.
func TestReadRegular(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadRegular(dir, "a.json"); err != nil || string(b) != "a" {
		t.Fatalf("%q %v", b, err)
	}
	if err := os.Symlink("a.json", filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(dir, "link.json"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a symlink: %v", err)
	}
	if _, err := ReadRegular(dir, "absent.json"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("absent: %v", err)
	}
}
