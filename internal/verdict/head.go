package verdict

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// errPreRelease is the refusal of a file older than SchemaVersion.
var errPreRelease = errors.New("written by a build from before sax's first release, which this sax doesn't read")

// ErrNewerSchema is the refusal of a file whose schema_version is newer than SchemaVersion: a
// newer sax wrote it, and this one would misread it. CheckFile's, CheckBytes' and
// CheckOptional's errors wrap it (errors.Is).
var ErrNewerSchema = errors.New("schema_version is newer than this sax reads")

// newerError is a newer file's refusal: its message names both versions, and it is ErrNewerSchema.
type newerError struct{ v int }

func (e newerError) Error() string {
	return fmt.Sprintf("schema_version %d is newer than this sax reads (%d): read it with a newer sax", e.v, SchemaVersion)
}

func (newerError) Unwrap() error { return ErrNewerSchema }

// MinReadVersion is the oldest schema version this sax reads.
const MinReadVersion = 4

// CheckFile checks a run folder's JSON file b (every run-folder file SchemaVersion lists; at path,
// for the error) before it's decoded, as CheckBytes does, its error prefixed with path.
func CheckFile(path string, b []byte) error {
	if err := CheckBytes(b); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// CheckBytes checks a run folder's JSON file b before it's decoded: a file that is JSON null is an
// error (decoding it would leave an empty value, which reads as a passed run), and so is a
// schema_version newer than SchemaVersion (ErrNewerSchema) or an explicit null. So is one without
// a schema_version or with one below MinReadVersion: a build from before sax's first release wrote
// it. Version 4 still reads: only verdict.json's meaning changed in 5 (a version-4 verdict settles
// by the old rule, Settle), so sax judge and report work on folders an older sax wrote.
func CheckBytes(b []byte) error {
	v, present, err := version(b)
	switch {
	case err != nil:
		return err
	case !present:
		return errPreRelease
	case v < 0:
		return fmt.Errorf("schema_version %d isn't a version", v)
	case v < MinReadVersion:
		return fmt.Errorf("schema_version %d: %w", v, errPreRelease)
	}
	return nil
}

// CheckOptional checks a file versioned only since SchemaVersion 4 (report.json, probe.json)
// before it's decoded: JSON null, an explicit null, a version that isn't a whole number above 0,
// and a newer one (ErrNewerSchema) are refused; a file without one was written before it was
// versioned, and reads (its fields have only ever been added to).
func CheckOptional(b []byte) error {
	v, present, err := version(b)
	switch {
	case err != nil:
		return err
	case present && v <= 0:
		return fmt.Errorf("schema_version %d isn't a version", v)
	}
	return nil
}

// version reads b's schema_version: whether it's there, and an error for JSON null, an explicit
// null, a value that isn't a whole number, or one newer than SchemaVersion.
func version(b []byte) (int, bool, error) {
	if string(bytes.TrimSpace(b)) == "null" {
		return 0, false, errors.New("the document is null")
	}
	var head struct {
		SchemaVersion json.RawMessage `json:"schema_version"` // a raw value tells an explicit null from absent
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return 0, false, err
	}
	if head.SchemaVersion == nil {
		return 0, false, nil
	}
	if string(head.SchemaVersion) == "null" {
		return 0, false, errors.New("schema_version is null")
	}
	var v int
	if err := json.Unmarshal(head.SchemaVersion, &v); err != nil {
		return 0, false, fmt.Errorf("schema_version: %w", err)
	}
	if v > SchemaVersion {
		return v, true, newerError{v}
	}
	return v, true, nil
}
