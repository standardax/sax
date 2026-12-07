package redact

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
)

// splitReader returns its data in the chunks given.
type splitReader struct{ chunks [][]byte }

func (s *splitReader) Read(p []byte) (int, error) {
	if len(s.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.chunks[0])
	if s.chunks[0] = s.chunks[0][n:]; len(s.chunks[0]) == 0 {
		s.chunks = s.chunks[1:]
	}
	return n, nil
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Reader redacts as String does however the stream is cut: in every form, a value split across
// reads, Basic pairs and a value beside an unknown user.
func TestReaderMatchesString(t *testing.T) {
	const key, secret = "sk_test_madeUpRealValue0001", "cs/madeup+real=secret"
	r := New([]Set{{{Value: key, To: "sk_test_placeholderValue001"}, {Value: secret, To: "cs/placeholder+abc=secret"}}}, Options{Encoded: true})
	text := strings.Join([]string{
		`{"key":"` + key + `","echo":"` + jsonEscape(secret, true) + `"}`,
		"q=" + url.QueryEscape(secret) + "&p=" + url.PathEscape(secret),
		"b64 " + base64.StdEncoding.EncodeToString([]byte(key)) + " " + base64.RawURLEncoding.EncodeToString([]byte(secret)),
		"Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(key+":"+secret)),
		"Authorization: basic\t" + base64.StdEncoding.EncodeToString([]byte("someone:"+key)) + "\n",
		"basic words and a Basic", "tail " + key[:10],
	}, "\n")
	want := r.String(text)
	if strings.Contains(want, key) || strings.Contains(want, "madeup") {
		t.Fatalf("String left a value: %s", want)
	}
	if got := readAll(t, r.Reader(iotest.OneByteReader(strings.NewReader(text)))); got != want {
		t.Errorf("one byte at a time:\n%s\nwant\n%s", got, want)
	}
	for cut := 1; cut < len(text); cut++ {
		got := readAll(t, r.Reader(&splitReader{chunks: [][]byte{[]byte(text[:cut]), []byte(text[cut:])}}))
		if got != want {
			t.Fatalf("cut at %d:\n%s\nwant\n%s", cut, got, want)
		}
	}
}

// What can't start a form passes as it comes, without waiting for more: a server-sent event ends
// in a blank line, which no form starts with.
func TestReaderDoesntHoldWhatCantStartAForm(t *testing.T) {
	r := New([]Set{{{Value: "sk_test_madeUpRealValue0001", To: "sk_test_placeholderValue001"}}}, Options{Encoded: true})
	pr, pw := io.Pipe()
	rd := r.Reader(pr)
	go pw.Write([]byte("data: {\"n\":1}\n\n"))
	buf := make([]byte, 64)
	n, err := rd.Read(buf)
	if err != nil || string(buf[:n]) != "data: {\"n\":1}\n\n" {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
	go func() {
		pw.Write([]byte("data: sk_te"))
		pw.Write([]byte("st_madeUpRealValue0001\n\n"))
		pw.Close()
	}()
	if got := readAll(t, rd); got != "data: sk_test_placeholderValue001\n\n" {
		t.Fatalf("split event: %q", got)
	}
}

// With nothing to redact, Reader is its source; a secret-free stream comes through byte for byte.
func TestReaderPassesSecretFreeBytes(t *testing.T) {
	src := strings.NewReader("x")
	if New(nil, Options{}).Reader(src) != io.Reader(src) {
		t.Error("an empty redactor wrapped its source")
	}
	r := New([]Set{{{Value: "sk_test_madeUpRealValue0001", To: "sk_test_placeholderValue001"}}}, Options{Encoded: true})
	body := bytes.Repeat([]byte("sk_test_ s basic Basic \x00\xff\n"), 5000)
	if got := readAll(t, r.Reader(bytes.NewReader(body))); got != string(body) {
		t.Error("a secret-free body changed")
	}
}
