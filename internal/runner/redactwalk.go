package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/standardax/sax/internal/redact"
)

// redactValue is a deep copy of v with red applied to every string (map keys too) as String does
// and every []byte as Bytes does, wherever they fall: a struct's exported fields, slices, maps,
// pointers and interfaces. A []byte is redacted as bytes, never as the base64 JSON writes it, so a
// rule (a KeyPattern) can't cut into an encoding; a field's name and a time are never touched.
// Unexported fields are copied as they are.
func redactValue[T any](red *redact.Redactor, v T) T {
	out := redactReflect(red, reflect.ValueOf(&v).Elem())
	return out.Interface().(T)
}

var timeType = reflect.TypeOf(time.Time{})

func redactReflect(red *redact.Redactor, v reflect.Value) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.String:
		return reflect.ValueOf(red.String(v.String())).Convert(t)
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		if t.Elem().Kind() == reflect.Uint8 {
			b := append([]byte(nil), red.Bytes(v.Bytes())...)
			return reflect.ValueOf(b).Convert(t)
		}
		out := reflect.MakeSlice(t, v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(redactReflect(red, v.Index(i)))
		}
		return out
	case reflect.Array:
		out := reflect.New(t).Elem()
		for i := range v.Len() {
			out.Index(i).Set(redactReflect(red, v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(t, v.Len())
		it := v.MapRange()
		for it.Next() {
			out.SetMapIndex(redactReflect(red, it.Key()), redactReflect(red, it.Value()))
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(t.Elem())
		out.Elem().Set(redactReflect(red, v.Elem()))
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(t).Elem()
		out.Set(redactReflect(red, v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		if t == timeType {
			return out
		}
		for i := range t.NumField() {
			if t.Field(i).IsExported() {
				out.Field(i).Set(redactReflect(red, v.Field(i)))
			}
		}
		return out
	}
	return v
}

// redactedJSON is v redacted (redactValue) and marshalled, indented when indent is set; the
// values' textual forms are replaced once more in the JSON (no rules, so nothing that only looks
// like a key, a field name or a timestamp, is touched), and it's checked to read back.
func redactedJSON(red *redact.Redactor, v any, indent bool) (_ []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			// A value the walk can't copy: nothing is written rather than something unredacted.
			err = fmt.Errorf("redacting: %v", p)
		}
	}()
	v = redactValue(red, v)
	var b []byte
	if indent {
		b, err = json.MarshalIndent(v, "", "  ")
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return nil, err
	}
	b = red.ValuesOnly().Bytes(b)
	if !json.Valid(b) {
		return nil, errors.New("the redacted JSON doesn't read back")
	}
	return b, nil
}

// redactJSONLines rewrites a JSON Lines file (the proxy's requests.jsonl, tool-calls.jsonl) with
// red: each line that reads as a T is redacted as a value (redactValue: its bodies as bytes), one
// that doesn't (a file cut short) as text, and a line that changes nothing stays byte for byte.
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
	for {
		line, rerr := rd.ReadBytes('\n')
		if len(line) > 0 {
			out := redactLine[T](red, line)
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
		return nil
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
	return nil
}

// redactLine is one line of a JSON Lines file redacted (redactJSONLines), its newline kept.
func redactLine[T any](red *redact.Redactor, line []byte) []byte {
	body, nl := bytes.CutSuffix(line, []byte("\n"))
	var v T
	if json.Unmarshal(body, &v) == nil {
		before, err1 := json.Marshal(v)
		after, err2 := redactedJSON(red, v, false)
		if err1 == nil && err2 == nil {
			if bytes.Equal(before, after) {
				return line
			}
			if nl {
				after = append(after, '\n')
			}
			return after
		}
	}
	return red.Bytes(line)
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
