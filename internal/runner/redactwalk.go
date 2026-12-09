package runner

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// redactValue is a deep copy of v with red applied to every string (map keys too) as String does
// and every []byte as Bytes does, wherever they fall: a struct's exported fields, slices, maps,
// pointers and interfaces. A []byte is redacted as bytes, never as the base64 JSON writes it, so a
// rule (a KeyPattern) can't cut into an encoding; a field's name and a time are never touched.
// Unexported fields are copied as they are.
func redactValue[T any](red *redact.Redactor, v T) T {
	out := redactReflect(red, reflect.ValueOf(&v).Elem(), nil, "")
	return out.Interface().(T)
}

var (
	timeType = reflect.TypeOf(time.Time{})
	// requestType is a request the proxy recorded: its slots were redacted there, with the exchange's host, which a
	// later pass can't know, so a later pass adds only values (redact.Redactor.NoSlots).
	requestType = reflect.TypeOf(rec.Request{})
)

// walkedBytes is what a walk wrote that redactedJSON's backstop must treat apart, each string by
// the SHA-256 of how JSON writes it (between its quotes): the redacted []byte values (their
// standard base64), which it never cuts into, and the names and URLs (sax:"name", sax:"url"
// fields), which it redacts with Structural only, so a learned value doesn't rewrite them there.
type walkedBytes map[[sha256.Size]byte]walkedKind

type walkedKind int

const (
	walkedBase64 walkedKind = iota + 1
	walkedStructural
)

func (w walkedBytes) add(b []byte) {
	if w != nil && len(b) > 0 {
		w[sha256.Sum256([]byte(base64.StdEncoding.EncodeToString(b)))] = walkedBase64
	}
}

// addString notes a name's or URL's redacted string s, as json.Marshal writes it.
func (w walkedBytes) addString(s string) {
	if w == nil || s == "" {
		return
	}
	q, err := json.Marshal(s)
	if err != nil || len(q) < 2 {
		return
	}
	k := sha256.Sum256(q[1 : len(q)-1])
	if w[k] == 0 {
		w[k] = walkedStructural
	}
}

func (w walkedBytes) has(s []byte) bool { return w.kind(s) == walkedBase64 }

func (w walkedBytes) kind(s []byte) walkedKind {
	if len(w) == 0 || len(s) == 0 {
		return 0
	}
	return w[sha256.Sum256(s)]
}

// redactReflect is redactValue's walk. tag is the sax tag of the field v is (or is an element of):
// "name" and "url" are redacted so a learned value never rewrites them (redact.Redactor.Structural,
// URL), "json" as JSON (redact.Redactor.JSON: a key pattern never breaks a tool call's arguments).
func redactReflect(red *redact.Redactor, v reflect.Value, walked walkedBytes, tag string) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.String:
		var s string
		switch tag {
		case "name":
			s = red.Structural().String(v.String())
			walked.addString(s)
		case "url":
			s = red.URL(v.String())
			walked.addString(s)
		case "key":
			s = red.Structural().String(v.String())
		default:
			s = red.String(v.String())
		}
		return reflect.ValueOf(s).Convert(t)
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		if t.Elem().Kind() == reflect.Uint8 {
			var b []byte
			if tag == "json" {
				b = append([]byte(nil), red.JSON(v.Bytes())...)
			} else {
				b = append([]byte(nil), red.Bytes(v.Bytes())...)
			}
			walked.add(b)
			return reflect.ValueOf(b).Convert(t)
		}
		out := reflect.MakeSlice(t, v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(redactReflect(red, v.Index(i), walked, tag))
		}
		return out
	case reflect.Array:
		out := reflect.New(t).Elem()
		for i := range v.Len() {
			out.Index(i).Set(redactReflect(red, v.Index(i), walked, tag))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(t, v.Len())
		// A map in sax's own types has names for keys (a header's, a variable's, a placeholder's
		// credential): a learned value never renames one. A map in data (a JSON file the run keeps,
		// read as any) has its keys redacted with every value.
		keyTag := "key"
		if tag == "data" {
			keyTag = ""
		}
		valTag := ""
		if tag == "data" {
			valTag = "data"
		}
		keys := v.MapKeys()
		if t.Key().Kind() == reflect.String {
			sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() }) // numbered in order
		}
		for _, key := range keys {
			k := redactReflect(red, key, walked, keyTag)
			if out.MapIndex(k).IsValid() && k.Kind() == reflect.String {
				// Two keys redacted alike (two header names a key pattern matches): both are kept,
				// the later one numbered, so no value is lost.
				for n := 2; ; n++ {
					if c := reflect.ValueOf(k.String() + "#" + strconv.Itoa(n)).Convert(k.Type()); !out.MapIndex(c).IsValid() {
						k = c
						break
					}
				}
			}
			out.SetMapIndex(k, redactReflect(red, v.MapIndex(key), walked, valTag))
		}
		if out.Len() != v.Len() {
			panic("two of a map's keys became one when redacted")
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(t.Elem())
		out.Elem().Set(redactReflect(red, v.Elem(), walked, tag))
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(t).Elem()
		inner := ""
		if tag == "data" {
			inner = "data"
		}
		out.Set(redactReflect(red, v.Elem(), walked, inner))
		return out
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		if t == timeType {
			return out
		}
		if t == requestType {
			red = red.NoSlots()
		}
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() {
				out.Field(i).Set(redactReflect(red, v.Field(i), walked, f.Tag.Get("sax")))
			}
		}
		return out
	}
	return v
}

// redactedJSON is v redacted (redactValue) and marshalled, indented when indent is set; the
// values' forms are replaced once more in the JSON (no rules, so nothing that only looks like a
// key, a field name or a timestamp, is touched): a backstop for what the walk can't reach (what a
// MarshalJSON writes from unexported fields). Inside the base64 string of a []byte the walk
// redacted, the backstop never cuts a marker into the encoding (the JSON wouldn't decode): a form
// found there (a value's form inside a longer base64 doesn't cover its edge bits, so a near-copy
// such as "Password" for a learned "password" matches) has the bytes under it replaced instead
// (scrubBase64). A result the backstop changed must read back as v's own type.
func redactedJSON(red *redact.Redactor, v any, indent bool) (_ []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			// A value the walk can't copy: nothing is written rather than something unredacted.
			err = fmt.Errorf("redacting: %v", p)
		}
	}()
	if v == nil {
		return nil, errors.New("redacting: nothing to write")
	}
	walked := walkedBytes{}
	// Inside sax's own types (a struct), a map's keys are names; a value that isn't one (a JSON
	// file the run keeps, read as any) is data throughout.
	top := "data"
	if t := reflect.TypeOf(v); t.Kind() == reflect.Struct || (t.Kind() == reflect.Pointer && t.Elem().Kind() == reflect.Struct) {
		top = ""
	}
	v = redactReflect(red, reflect.ValueOf(&v).Elem(), walked, top).Interface()
	var b []byte
	if indent {
		b, err = json.MarshalIndent(v, "", "  ")
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return nil, err
	}
	vals := red.ValuesOnly()
	out := backstopJSON(vals, b, walked)
	// A form the pieces missed (a configured value's across a string's quotes, a learned value's
	// outside a name or URL): nothing is written.
	if !bytes.Equal(vals.Structural().Bytes(out), out) || !bytes.Equal(backstopJSON(vals, out, walked), out) {
		return nil, errors.New("the redacted JSON still holds a form of a value")
	}
	if !json.Valid(out) {
		return nil, errors.New("the redacted JSON doesn't read back")
	}
	// Its keys and structure are v's own: a key renamed, added or missing (a field the read-back
	// would silently leave empty) means nothing is written.
	if !bytes.Equal(out, b) && !redact.SameShape(b, out) {
		return nil, errors.New("the redacted JSON's keys or structure changed")
	}
	if !bytes.Equal(out, b) {
		back := reflect.New(reflect.TypeOf(v))
		if err := json.Unmarshal(out, back.Interface()); err != nil {
			return nil, fmt.Errorf("the redacted JSON doesn't read back: %w", err)
		}
	}
	return out, nil
}

// backstopJSON is red applied to the JSON b (valid, as json.Marshal writes it), except that an
// object's key gets red.Structural() only (a learned value never renames a field: a verdict's
// "assertions" renamed would read back as none), a string walked holds as the base64 of a []byte
// the walk redacted is scrubbed (scrubBase64), never cut into, and one it holds as a name or a URL
// gets red.Structural() only.
func backstopJSON(red *redact.Redactor, b []byte, walked walkedBytes) []byte {
	var out []byte
	from := 0 // the start of the text not yet redacted
	for i := 0; i < len(b); i++ {
		if b[i] != '"' {
			continue
		}
		end := i + 1 // the closing quote
		for end < len(b) && b[end] != '"' {
			if b[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(b) {
			break
		}
		k := end + 1
		for k < len(b) && (b[k] == ' ' || b[k] == '\n' || b[k] == '\t' || b[k] == '\r') {
			k++
		}
		kind := walked.kind(b[i+1 : end])
		if k < len(b) && b[k] == ':' {
			kind = walkedStructural // a key
		}
		switch kind {
		case walkedBase64:
			out = append(out, red.Bytes(b[from:i+1])...)
			out = append(out, scrubBase64(red, string(b[i+1:end]))...)
			from = end
		case walkedStructural:
			out = append(out, red.Bytes(b[from:i+1])...)
			out = append(out, red.Structural().Bytes(b[i+1:end])...)
			from = end
		}
		i = end
	}
	return append(out, red.Bytes(b[from:])...)
}

// scrubMarker replaces the bytes under a form found in a []byte's base64 (scrubBase64).
const scrubMarker = redact.Redacted

// scrubBase64 is the standard base64 enc with no form of red's values in it: each span where one
// lies (redact.Spans) has the bytes it encodes replaced with scrubMarker, and the bytes encoded
// again, until none is left (after a few rounds, the whole is scrubMarker's). The marker is padded
// with spaces to the covered bytes' length modulo 3, so every byte after it keeps its place in
// base64's 3-byte groups: the encoding after it is unchanged and no new near-copy lines up there
// (a body with hundreds of near-copies is scrubbed in one round, not cut to the marker). enc is
// the base64 of bytes the walk redacted, so what a span covers holds no real value, only a
// near-copy; the encoding stays whole, and the record still reads back.
func scrubBase64(red *redact.Redactor, enc string) string {
	for range 4 {
		spans := red.Spans(enc)
		if len(spans) == 0 {
			return enc
		}
		raw, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			break
		}
		cover := make([]bool, len(raw))
		for _, sp := range spans {
			// Character c holds bits 6c to 6c+5: bytes 6c/8 through (6c+5)/8.
			for j := sp[0] * 6 / 8; j <= (sp[1]*6-1)/8 && j < len(raw); j++ {
				cover[j] = true
			}
		}
		var out []byte
		for j := 0; j < len(raw); j++ {
			if !cover[j] {
				out = append(out, raw[j])
				continue
			}
			for j+1 < len(raw) && cover[j+1] {
				j++
			}
			// raw[:j+1] became out: keep len(out) ≡ j+1 (mod 3), the alignment of what follows.
			out = append(out, scrubMarker...)
			for len(out)%3 != (j+1)%3 {
				out = append(out, ' ')
			}
		}
		enc = base64.StdEncoding.EncodeToString(out)
	}
	return base64.StdEncoding.EncodeToString([]byte(scrubMarker))
}

// redactJSONLines rewrites a JSON Lines file (the proxy's requests.jsonl, tool-calls.jsonl) with
// red: each line that reads as a T is redacted as a value (redactValue: its bodies as bytes), one
// that doesn't (a file cut short) as text, and a line that changes nothing stays byte for byte.
// A line that reads but can't be redacted as a value is redacted as text, and the first such is
// the error, returned once the file is rewritten (the caller marks it unsafe).
// The file is streamed, whatever its size, to a temporary file renamed over it.
func redactJSONLines[T any](red *redact.Redactor, path string) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	w := bufio.NewWriter(tmp)
	rd := bufio.NewReaderSize(f, 1<<20)
	changed := false
	var lineErr error // the first line redacted only as text though it read as a value
	n := 0
	for {
		line, rerr := rd.ReadBytes('\n')
		if len(line) > 0 {
			n++
			out, err := redactLine[T](red, line)
			if err != nil && lineErr == nil {
				lineErr = fmt.Errorf("line %d redacted as text: %w", n, err)
			}
			changed = changed || !bytes.Equal(out, line)
			if _, err := w.Write(out); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if !changed {
		return lineErr
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	done = true
	return lineErr
}

// redactLine is one line of a JSON Lines file redacted (redactJSONLines), its newline kept. A
// line that doesn't read as a T (cut short) is redacted as text. So is one that reads but can't be
// redacted as a value (redactedJSON's error, returned): a real value never stays, though its
// encodings may not read back.
func redactLine[T any](red *redact.Redactor, line []byte) ([]byte, error) {
	body, nl := bytes.CutSuffix(line, []byte("\n"))
	var v T
	if json.Unmarshal(body, &v) != nil {
		return red.Bytes(line), nil
	}
	before, err := json.Marshal(v)
	if err != nil {
		return red.Bytes(line), err
	}
	after, err := redactedJSON(red, v, false)
	if err != nil {
		if text := red.Bytes(line); !bytes.Equal(text, line) {
			return text, err
		}
		// Nothing to redact as text, but the value held something (inside a base64 string, or
		// spelled with JSON escapes): the error stands, so the file is marked unsafe.
		return line, err
	}
	// Unchanged, and the line as written holds no form either (a key T doesn't have, a repeated
	// one): kept byte for byte. Otherwise the redacted value.
	if bytes.Equal(before, after) && (bytes.Equal(before, body) || bytes.Equal(red.Bytes(body), body)) {
		return line, nil
	}
	if nl {
		after = append(after, '\n')
	}
	return after, nil
}

// redactJSONFile rewrites a JSON file read as any (numbers kept as written) with red's values alone
// (ValuesOnly: a hash a key pattern would match, a cache's key, stays), when that changes it.
func redactJSONFile(red *redact.Redactor, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	vals := red.ValuesOnly()
	if bytes.Equal(vals.Bytes(b), b) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		info, serr := os.Stat(path)
		if serr != nil {
			return serr
		}
		return rewrite(path, vals.Bytes(b), info.Mode().Perm())
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	out, err := redactedJSON(vals, v, true)
	if err != nil {
		// A value that was a JSON number, say: the text is redacted, read back or not.
		return rewrite(path, vals.Bytes(b), info.Mode().Perm())
	}
	return rewrite(path, append(out, '\n'), info.Mode().Perm())
}
