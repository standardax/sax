package measure

import (
	"bytes"
	"context"
	"github.com/standardax/sax/internal/detect"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// report -failures also redacts matches of the suite's registered secret formats (a vendor key with no generic
// shape that the run never learned), the record's own placeholders left as they are; an
// incomplete run's reason too.
func TestFailuresRedactKeyPatterns(t *testing.T) {
	dir := t.TempDir()
	const key, ph = "vk_live0123456789ab", "vk_ph000000000000ab"
	writeFailRun(t, filepath.Join(dir, "inc"), rec.Record{Case: "use/inc", Incomplete: "lost " + key}, &verdict.Run{})
	writeFailRun(t, filepath.Join(dir, "ev"), rec.Record{Case: "use/ev", Placeholders: map[string]string{"VENDOR_KEY": ph},
		Commands: []rec.Command{{Line: "curl -H 'key: " + key + "' -H 'ph: " + ph + "'", ExitCode: 1}},
	}, &verdict.Run{Assertions: []verdict.Assertion{{Kind: "never", Description: "d", Applied: true, Reason: "saw " + key,
		Matched: []verdict.Event{{Kind: "command", Index: 0}}}}})
	for _, asJSON := range []bool{false, true} {
		var b bytes.Buffer
		if err := RunFailures(context.Background(), &b, Suite{Formats: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `vk_[a-z0-9]{16}`}}}}, store.Local{}, []string{dir}, ReportOptions{JSON: asJSON}); err != nil {
			t.Fatal(err)
		}
		out := b.String()
		if strings.Contains(out, key) || !strings.Contains(out, ph) || !strings.Contains(out, "[redacted format/key-1]") {
			t.Errorf("json %v:\n%s", asJSON, out)
		}
	}
}
