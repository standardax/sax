package verdict

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// errPreRelease is the refusal of a file older than SchemaVersion.
var errPreRelease = errors.New("written by a build from before sax's first release, which this sax doesn't read")

// CheckFile checks a run folder's JSON file b (every run-folder file SchemaVersion lists; at path,
// for the error) before it's decoded: a file that is JSON null is an error (decoding it would
// leave an empty value, which reads as a passed run), and so is a schema_version newer than
// SchemaVersion or an explicit null. So is one without a schema_version or with one below
// SchemaVersion: a build from before sax's first release wrote it.
func CheckFile(path string, b []byte) error {
	if string(bytes.TrimSpace(b)) == "null" {
		return fmt.Errorf("%s: the document is null", path)
	}
	var head struct {
		SchemaVersion json.RawMessage `json:"schema_version"` // a raw value tells an explicit null from absent
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if head.SchemaVersion == nil {
		return fmt.Errorf("%s: %w", path, errPreRelease)
	}
	if string(head.SchemaVersion) == "null" {
		return fmt.Errorf("%s: schema_version is null", path)
	}
	var v int
	if err := json.Unmarshal(head.SchemaVersion, &v); err != nil {
		return fmt.Errorf("%s: schema_version: %w", path, err)
	}
	switch {
	case v > SchemaVersion:
		return fmt.Errorf("%s: schema_version %d is newer than this sax reads (%d): read it with a newer sax", path, v, SchemaVersion)
	case v < 0:
		return fmt.Errorf("%s: schema_version %d isn't a version", path, v)
	case v < SchemaVersion:
		return fmt.Errorf("%s: schema_version %d: %w", path, v, errPreRelease)
	}
	return nil
}
