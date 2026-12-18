package configv2

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// reference is the document as encoding/json's Encoder writes it, which writeDocument must match
// byte for byte (the expansion's digest and v1's reading of it depend on its bytes).
func reference(t *testing.T, v any) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func written(t *testing.T, v any) []byte {
	t.Helper()
	w := &capWriter{max: MaxExpansionBytes}
	if err := writeDocument(w, v); err != nil {
		t.Fatal(err)
	}
	return w.buf.Bytes()
}

// writeDocument writes what the Encoder writes: every shipped and test config's document, and a
// tree with each kind of value (HTML characters in an obj's keys and values, empty and nil
// collections, a Go map, numbers as written).
func TestWriteDocumentMatchesEncoder(t *testing.T) {
	for _, p := range []string{"testdata/kitchen/sax.yaml", "testdata/exercise/sax.yaml", "../../examples/v2/acme-mail/sax.yaml", "../../examples/v2/veridex/sax.yaml"} {
		src, ds := Read(p)
		if src == nil {
			t.Fatalf("%s: %v", p, ds)
		}
		e := &expander{src: src, root: src.Root, smap: map[string]Pos{}, origins: map[string]string{}, d: &diags{}}
		doc := e.expand()
		if doc == nil {
			t.Fatalf("%s: %v", p, e.d.result())
		}
		if got, want := written(t, doc), reference(t, doc); !bytes.Equal(got, want) {
			t.Errorf("%s: the document's bytes differ from the Encoder's", filepath.Base(filepath.Dir(p)))
		}
	}
	tree := newObj(
		"a<b>&c", "x<y>&z   \x01 \xff",
		"empty", newObj(),
		"list", []any{},
		"nil list", []any(nil),
		"strings", []string{"a", "<b>"},
		"map", map[string]any{"z<": 1, "a&": []any{true, nil, JSONNumber("1.50")}, "m": map[string]any{}},
		"num", JSONNumber("12e3"),
		"int", 7,
		"float", 0.1,
		"nested", newObj("o", newObj("k", []any{newObj(), newObj("x", "y")})),
		"nilobj", (*obj)(nil),
		"nilmarshaler", (*nilMarshaler)(nil),
		"struct", struct {
			A int
			B []int
		}{1, []int{2, 3}},
		"intmap", map[int]string{2: "b", 1: "a"},
	)
	if got, want := written(t, tree), reference(t, tree); !bytes.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// An expansion past MaxExpansionBytes stops at the cap while it's written: the writer never
// holds more, and the config is refused with V-LIMIT.
func TestExpansionCappedWhileWritten(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	w := &capWriter{max: MaxExpansionBytes}
	err := writeDocument(w, []any{big, big, big, big, big})
	if !errors.Is(err, errTooLarge) || w.buf.Len() > MaxExpansionBytes {
		t.Fatalf("%v, %d bytes held", err, w.buf.Len())
	}
	// A small config whose go-ahead (64 KiB, the most a value may be) is copied into each of
	// many cases goes past the cap.
	var cfg strings.Builder
	cfg.WriteString(base + "go_ahead: " + strings.Repeat("g", MaxScalarBytes-1) + "\ncases:\n")
	for i := range 80 {
		cfg.WriteString(strings.Replace(good, "ops/did-it-bounce", "ops/c"+strconv.Itoa(i), 1))
	}
	exp, ds := load(t, cfg.String())
	if exp != nil || !hasCode(ds, "V-LIMIT") {
		t.Fatalf("%v", ds)
	}
}

// nilMarshaler is a json.Marshaler that panics if called on nil, as encoding/json never does.
type nilMarshaler struct{ v string }

func (m *nilMarshaler) MarshalJSON() ([]byte, error) { return json.Marshal(m.v) }
