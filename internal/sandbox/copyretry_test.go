package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// homeTar is docker cp's tar of /home/agent holding files (name to contents), in order.
func homeTar(t *testing.T, files ...[2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "agent/", Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "agent/" + f[0], Mode: 0o644, Size: int64(len(f[1]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// cutDocker is a fake docker whose cp of /home/agent serves, on call n (from 1), tars[n-1] (the
// last one again past the end), cut to cuts[n-1] bytes when that's above 0, with stderr[n-1]
// and exit status 1 when that's set. It returns the file counting the calls.
func cutDocker(t *testing.T, tars [][]byte, cuts []int, stderr []string) string {
	t.Helper()
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	script := `n=$(( $(cat "` + count + `" 2>/dev/null || echo 0) + 1 )); echo $n > "` + count + `"
case "$1:$2" in
cp:*:/home/agent) ;;
cp:*) echo "Error response from daemon: Could not find the file $2" >&2; exit 1 ;;
*) exit 0 ;;
esac
`
	for i, tb := range tars {
		f := filepath.Join(dir, "tar"+string(rune('0'+i)))
		if i < len(cuts) && cuts[i] > 0 {
			tb = tb[:cuts[i]]
		}
		if err := os.WriteFile(f, tb, 0o644); err != nil {
			t.Fatal(err)
		}
		cond := `[ $n -eq ` + string(rune('1'+i)) + ` ]`
		if i == len(tars)-1 {
			cond = `[ $n -ge ` + string(rune('1'+i)) + ` ]`
		}
		tail := ""
		if i < len(stderr) && stderr[i] != "" {
			tail = `; echo "` + stderr[i] + `" >&2; exit 1`
		}
		script += `if ` + cond + `; then cat "` + f + `"` + tail + `; exit 0; fi
`
	}
	scriptDocker(t, script)
	return count
}

func calls(t *testing.T, count string) int {
	t.Helper()
	b, err := os.ReadFile(count)
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range strings.TrimSpace(string(b)) {
		n = n*10 + int(c-'0')
	}
	return n
}

func noBackoff(t *testing.T) {
	was := copyBackoff
	copyBackoff = []time.Duration{0}
	t.Cleanup(func() { copyBackoff = was })
}

// A copy of the home whose stream is cut short is copied again from the start: the snapshot is the
// whole second copy, holding nothing only the cut one held.
func TestCopyOutRetriesACutStream(t *testing.T) {
	noBackoff(t)
	first := homeTar(t, [2]string{"only-first.txt", "from the cut copy"}, [2]string{"big.txt", strings.Repeat("a", 4096)})
	whole := homeTar(t, [2]string{"big.txt", strings.Repeat("b", 4096)}, [2]string{"notes.md", "made-up notes"})
	count := cutDocker(t, [][]byte{first, whole}, []int{len(first) - 3000}, nil)
	host := filepath.Join(t.TempDir(), "snap", "home")
	s := &Sandbox{agent: "agentc"}
	if err := s.CopyOutOmitting(context.Background(), "/home/agent", host, func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if n := calls(t, count); n != 2 {
		t.Errorf("docker cp ran %d times, want 2", n)
	}
	if _, err := os.Lstat(filepath.Join(host, "only-first.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the cut copy's file stayed: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(host, "big.txt")); string(b) != strings.Repeat("b", 4096) {
		t.Errorf("big.txt isn't the whole copy's: %.20q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(host, "notes.md")); string(b) != "made-up notes" {
		t.Errorf("notes.md: %q", b)
	}
}

// docker cp naming a broken connection is a cut stream too, even when the tar it sent before
// breaking read whole.
func TestCopyOutRetriesABrokenConnection(t *testing.T) {
	noBackoff(t)
	whole := homeTar(t, [2]string{"notes.md", "made-up notes"})
	count := cutDocker(t, [][]byte{whole, whole}, nil, []string{"error during connect: Get \"http://docker/v1.47/containers/agentc/archive\": EOF"})
	host := filepath.Join(t.TempDir(), "home")
	if err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", host); err != nil {
		t.Fatal(err)
	}
	if n := calls(t, count); n != 2 {
		t.Errorf("docker cp ran %d times, want 2", n)
	}
}

// When every try is cut short, the error says so, wraps the cut, the tries stop at copyTries, and
// nothing of the last cut copy is left.
func TestCopyOutGivesUpAfterTries(t *testing.T) {
	noBackoff(t)
	whole := homeTar(t, [2]string{"big.txt", strings.Repeat("a", 4096)})
	count := cutDocker(t, [][]byte{whole}, []int{len(whole) - 3000}, nil)
	host := filepath.Join(t.TempDir(), "home")
	err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", host)
	if _, serr := os.Lstat(host); !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("the last cut copy stayed: %v", serr)
	}
	if err == nil || !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "3 tries, each cut short") ||
		!strings.Contains(err.Error(), "copying /home/agent out") {
		t.Fatalf("error: %v", err)
	}
	if n := calls(t, count); n != copyTries {
		t.Errorf("docker cp ran %d times, want %d", n, copyTries)
	}
}

// A missing path, a copy into a folder already holding files, and a canceled context are tried once.
func TestCopyOutNoRetry(t *testing.T) {
	noBackoff(t)
	whole := homeTar(t, [2]string{"big.txt", strings.Repeat("a", 4096)})
	t.Run("missing path", func(t *testing.T) {
		count := cutDocker(t, [][]byte{whole}, nil, nil)
		err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/other", filepath.Join(t.TempDir(), "x"))
		if err == nil || calls(t, count) != 1 {
			t.Fatalf("%v, %d calls", err, calls(t, count))
		}
	})
	t.Run("existing folder", func(t *testing.T) {
		count := cutDocker(t, [][]byte{whole}, []int{len(whole) - 3000}, nil)
		host := t.TempDir()
		if err := os.WriteFile(filepath.Join(host, "kept.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", host)
		if !errors.Is(err, io.ErrUnexpectedEOF) || calls(t, count) != 1 {
			t.Fatalf("%v, %d calls", err, calls(t, count))
		}
		if _, err := os.Stat(filepath.Join(host, "kept.txt")); err != nil {
			t.Errorf("a file the folder held went: %v", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		noBackoff(t)
		copyBackoff = []time.Duration{time.Hour}
		count := cutDocker(t, [][]byte{whole}, []int{len(whole) - 3000}, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := (&Sandbox{agent: "agentc"}).CopyOut(ctx, "/home/agent", filepath.Join(t.TempDir(), "home"))
		if !errors.Is(err, io.ErrUnexpectedEOF) || calls(t, count) != 1 || !strings.Contains(err.Error(), "not tried again") {
			t.Fatalf("%v, %d calls", err, calls(t, count))
		}
	})
}

// More cases: an empty stream with a broken connection is retried; a single file cut after its
// entry is retried and whole; a gone container, a docker failure that isn't a broken connection
// and a copy past the bounds are tried once.
func TestCopyOutMoreCases(t *testing.T) {
	noBackoff(t)
	whole := homeTar(t, [2]string{"notes.md", "made-up notes"})
	t.Run("empty stream, EOF", func(t *testing.T) {
		count := cutDocker(t, [][]byte{{}, whole}, nil, []string{"error during connect: EOF"})
		host := filepath.Join(t.TempDir(), "home")
		if err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", host); err != nil || calls(t, count) != 2 {
			t.Fatalf("%v, %d calls", err, calls(t, count))
		}
	})
	t.Run("one file cut after its entry", func(t *testing.T) {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "agent", Mode: 0o644, Size: 5})
		tw.Write([]byte("hello"))
		tw.Close()
		one := b.Bytes()
		count := cutDocker(t, [][]byte{one, one}, []int{512 + 512 + 100}, nil)
		host := filepath.Join(t.TempDir(), "agent.txt")
		err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", host)
		if got, _ := os.ReadFile(host); err != nil || calls(t, count) != 2 || string(got) != "hello" {
			t.Fatalf("%v, %d calls, %q", err, calls(t, count), got)
		}
	})
	for name, stderr := range map[string]string{
		"container gone":  "Error response from daemon: No such container: agentc",
		"another failure": "Error response from daemon: permission denied",
	} {
		t.Run(name, func(t *testing.T) {
			count := cutDocker(t, [][]byte{whole}, nil, []string{stderr})
			err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", filepath.Join(t.TempDir(), "home"))
			if err == nil || calls(t, count) != 1 {
				t.Fatalf("%v, %d calls", err, calls(t, count))
			}
		})
	}
	t.Run("stall", func(t *testing.T) {
		was := copyIdle
		copyIdle = 300 * time.Millisecond
		t.Cleanup(func() { copyIdle = was })
		dir := t.TempDir()
		count := filepath.Join(dir, "count")
		scriptDocker(t, `n=$(( $(cat "`+count+`" 2>/dev/null || echo 0) + 1 )); echo $n > "`+count+`"; exec sleep 5`)
		err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", filepath.Join(t.TempDir(), "home"))
		// The fake may stall before it counts its call: a retry would say which try failed.
		if !errors.Is(err, errStalled) || calls(t, count) > 1 || strings.Contains(err.Error(), "try") {
			t.Fatalf("%v, %d calls", err, calls(t, count))
		}
	})
	t.Run("too big", func(t *testing.T) {
		was := ExtractMaxEntries
		ExtractMaxEntries = 0
		t.Cleanup(func() { ExtractMaxEntries = was })
		count := cutDocker(t, [][]byte{whole}, nil, nil)
		err := (&Sandbox{agent: "agentc"}).CopyOut(context.Background(), "/home/agent", filepath.Join(t.TempDir(), "home"))
		if !errors.Is(err, ErrTooBig) || calls(t, count) != 1 {
			t.Fatalf("%v, %d calls", err, calls(t, count))
		}
	})
}
