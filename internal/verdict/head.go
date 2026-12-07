package verdict

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// CheckFile checks a run folder's JSON file b (at path, for the error) before it's decoded: a
// file that is JSON null is an error (decoding it would leave an empty value, which reads as a
// passed run), and so is a versioned file's (every run-folder file SchemaVersion lists)
// schema_version newer than SchemaVersion or an explicit null. So is one without a
// schema_version or with one below 2: a sax before schema version 2 wrote it, under names this
// one doesn't read.
func CheckFile(path string, b []byte, versioned bool) error {
	if string(bytes.TrimSpace(b)) == "null" {
		return fmt.Errorf("%s: the document is null", path)
	}
	if !versioned {
		return nil
	}
	var head struct {
		SchemaVersion json.RawMessage `json:"schema_version"` // a raw value tells an explicit null from absent
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if head.SchemaVersion == nil {
		return fmt.Errorf("%s: written by a sax before schema version 2 (it has no schema_version): read it with that sax", path)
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
	case v < 2:
		return fmt.Errorf("%s: written by a sax before schema version 2 (schema_version %d): read it with that sax", path, v)
	}
	return nil
}
