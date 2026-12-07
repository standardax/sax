package lineio

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
)

// Lines come whole however the writes split them; one past MaxLine comes cut, ended with a
// newline (the next line isn't glued to it in a transcript), its rest dropped, and the lines after
// it are whole again.
func TestWriter(t *testing.T) {
	var got []string
	w := NewWriter(func(l []byte) { got = append(got, string(l)) })
	long := strings.Repeat("x", MaxLine+10)
	input := "a\nbb\n" + long + "\nc\n" + strings.Repeat("y", MaxLine+3) + "tail-dropped\nd\nlast"
	for _, chunk := range splitEvery(input, 7<<20) {
		w.Write([]byte(chunk))
	}
	w.Flush()
	want := []string{"a\n", "bb\n", long[:MaxLine] + "\n", "c\n", strings.Repeat("y", MaxLine) + "\n", "d\n", "last"}
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d: %d bytes %q…, want %d bytes", i, len(got[i]), got[i][:min(10, len(got[i]))], len(want[i]))
		}
	}
	if w.Cut() != 2 {
		t.Errorf("cut %d", w.Cut())
	}
	// A cut line with no newline yet isn't given again by Flush.
	got = nil
	w = NewWriter(func(l []byte) { got = append(got, string(l)) })
	w.Write([]byte(strings.Repeat("z", MaxLine+1)))
	w.Flush()
	if len(got) != 1 || len(got[0]) != MaxLine+1 {
		t.Errorf("unended long line: %d lines", len(got))
	}
}

// A transcript keeps at most MaxTranscript bytes, and says what was cut: lines over MaxLine, and
// the transcript itself.
func TestTranscript(t *testing.T) {
	var tr Transcript
	w := NewWriter(tr.Add)
	w.Write([]byte("ok\n"))
	if tr.Note(w) != "" || string(tr.Bytes()) != "ok\n" {
		t.Fatalf("%q %q", tr.Note(w), tr.Bytes())
	}
	line := []byte(strings.Repeat("x", 1<<20) + "\n")
	for range MaxTranscript>>20 + 2 {
		w.Write(line)
	}
	w.Write([]byte(strings.Repeat("y", MaxLine+1) + "\n"))
	if len(tr.Bytes()) != MaxTranscript {
		t.Errorf("kept %d", len(tr.Bytes()))
	}
	if n := tr.Note(w); !strings.Contains(n, "1 line(s) of its output passed 32 MiB") || !strings.Contains(n, "transcript passed 64 MiB") {
		t.Errorf("note %q", n)
	}
}

func splitEvery(s string, n int) []string {
	var out []string
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	return append(out, s)
}

func TestRead(t *testing.T) {
	br := bufio.NewReaderSize(strings.NewReader("short\n"+strings.Repeat("x", 100)+"\n"+strings.Repeat("y", 50)+"\nend"), 16)
	for _, want := range []struct {
		line string
		cut  bool
		err  error
	}{{"short\n", false, nil}, {strings.Repeat("x", 50), true, nil}, {strings.Repeat("y", 50), true, nil}, {"end", false, io.EOF}} {
		line, cut, err := Read(br, 50)
		if !bytes.Equal(line, []byte(want.line)) || cut != want.cut || err != want.err {
			t.Errorf("%q %v %v, want %q %v %v", line, cut, err, want.line, want.cut, want.err)
		}
	}
}

// A line of exactly MaxLine bytes, its newline aside, comes whole and isn't counted as cut, however
// the writes split it.
func TestExactMaxLineIsntCut(t *testing.T) {
	exact := strings.Repeat("e", MaxLine) + "\n"
	for _, split := range []int{0, MaxLine, MaxLine / 2} {
		var got []string
		w := NewWriter(func(l []byte) { got = append(got, string(l)) })
		if split == 0 {
			w.Write([]byte(exact))
		} else {
			w.Write([]byte(exact[:split]))
			w.Write([]byte(exact[split:]))
		}
		w.Flush()
		if len(got) != 1 || got[0] != exact || w.Cut() != 0 {
			t.Errorf("split at %d: %d lines, cut %d", split, len(got), w.Cut())
		}
	}
}
