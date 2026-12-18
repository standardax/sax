package configv2

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every include tried counts against the file budget, read or not: a list of missing files
// can't make the reader try more than MaxFiles.
func TestIncludeAttemptsCount(t *testing.T) {
	var inc []string
	for i := range MaxFiles + 5 {
		inc = append(inc, fmt.Sprintf("missing%d.yaml", i))
	}
	_, ds := readOne(t, "sax.yaml", "version: 2\nproduct: x\ninclude: ["+strings.Join(inc, ", ")+"]\n")
	if !strings.Contains(codes(ds), "V-LIMIT") {
		t.Errorf("%v", ds)
	}
	if n := strings.Count(codes(ds), "V-INCLUDE"); n != MaxFiles-1 {
		t.Errorf("%d includes tried, not %d", n, MaxFiles-1)
	}
}

// An include is read only up to what's left of the total: one past it is refused as over the
// total before it's read whole.
func TestIncludeBytesBudget(t *testing.T) {
	big := "guards: []\n# " + strings.Repeat("x", MaxFileBytes-20) + "\n"
	files := map[string]string{"sax.yaml": "version: 2\nproduct: x\ninclude: [a.yaml, b.yaml, c.yaml]\n# " + strings.Repeat("y", MaxFileBytes-80) + "\n",
		"a.yaml": big, "b.yaml": "tests: []\n# " + strings.Repeat("x", MaxFileBytes-20) + "\n", "c.yaml": "keys: []\n"}
	dir := write(t, files)
	_, ds := Read(filepath.Join(dir, "sax.yaml"))
	if !strings.Contains(codes(ds), "V-LIMIT") || !strings.Contains(ds.Error(), "over 512 KiB") {
		t.Errorf("%v", ds)
	}
}

// The root file is among the files read: an include naming it under another spelling (another
// case, on a folder that ignores it; a hard link) is the root itself.
func TestIncludeOfTheRootUnderAnotherName(t *testing.T) {
	dir := write(t, map[string]string{"sax.yaml": "version: 2\nproduct: x\ninclude: [again.yaml]\n"})
	if err := os.Link(filepath.Join(dir, "sax.yaml"), filepath.Join(dir, "again.yaml")); err != nil {
		t.Skip(err)
	}
	_, ds := Read(filepath.Join(dir, "sax.yaml"))
	if !strings.Contains(ds.Error(), "the root file itself") {
		t.Errorf("%v", ds)
	}
}

// Columns are characters, in JSON as in YAML, and a long line isn't scanned per value.
func TestJSONColumnsInCharacters(t *testing.T) {
	src, ds := readOne(t, "sax.json", `{"version": 2, "product": "héllo wörld", "domains": ["x"]}`)
	if src == nil {
		t.Fatal(ds)
	}
	// "domains" is at byte 44 and character 42 (two characters are two bytes each).
	if p := src.Root.KeyPos["domains"]; p.Col != 42 {
		t.Errorf("domains at %v", p)
	}
	_, ds = readOne(t, "sax.json", `{"version": 2, "product": "é", "domains": [1,]}`)
	if len(ds) == 0 || ds[0].Col != strings.Index(`{"version": 2, "product": "é", "domains": [1,]}`, "]")-1+1 {
		t.Errorf("%v", ds)
	}
}

func TestLongLineColumns(t *testing.T) {
	// One line of many values, with non-ASCII text: reading it is linear, not a scan per value.
	var b strings.Builder
	b.WriteString(`{"version": 2, "product": "ü", "x": [`)
	for i := range 20000 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"é"`)
	}
	b.WriteString("]}")
	start := time.Now()
	src, ds := readOne(t, "sax.json", b.String())
	if src == nil {
		t.Fatal(ds)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("read in %s", d)
	}
	if p := src.Root.Get("x").Items[1].Pos; p.Col != len([]rune(`{"version": 2, "product": "ü", "x": ["é",`))+1 {
		t.Errorf("x[1] at %v", p)
	}
}

// A config with more cases than an expansion could hold is refused before any is lowered.
func TestTooManyCases(t *testing.T) {
	var b strings.Builder
	b.WriteString(base + "cases:\n")
	for i := range MaxCases + 1 {
		fmt.Fprintf(&b, "  - {id: c%d, task: t}\n", i)
	}
	cfg := b.String()
	exp, ds := load(t, cfg)
	if exp != nil || !strings.Contains(ds.Error(), "cases, more than") {
		t.Fatalf("%.300v", ds)
	}
}

// One load's findings are capped together: the reader's, the expander's and resolve's.
func TestFindingsCappedAcrossTheLoad(t *testing.T) {
	var b strings.Builder
	b.WriteString(base + "cases:\n")
	for i := range 300 {
		fmt.Fprintf(&b, "  - id: ops/c%d\n    task: t\n", i)
	}
	_, ds := load(t, b.String())
	if len(ds) > maxDiagnostics+1 || ds[len(ds)-1].Code != "V-TOO-MANY" {
		t.Errorf("%d findings, last %v", len(ds), ds[len(ds)-1])
	}
}

// A flattened scalar holding a carriage return is quoted: plain, a YAML reader would fold it.
func TestSafePlainCarriageReturn(t *testing.T) {
	if safePlain("a\rb") {
		t.Error("a CR is plain")
	}
}

// A node's path is worked out only when a diagnostic asks for it: a long key over many values
// costs nothing to read.
func TestPathsAreLazy(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"version": 2, "product": "x", "` + strings.Repeat("k", MaxScalarBytes-1) + `": [1`)
	for range 20000 {
		b.WriteString(", 1")
	}
	b.WriteString("]}")
	start := time.Now()
	src, ds := readOne(t, "sax.json", b.String())
	if src == nil {
		t.Fatal(ds)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("read in %s", d)
	}
	key := strings.Repeat("k", MaxScalarBytes-1)
	if p := src.Root.Get(key).Items[3].Path(); p != key+"[3]" {
		t.Errorf("path %.40q", p)
	}
}

// Before its version is known, a config file is read only up to its format's cap.
func TestReadFileBounded(t *testing.T) {
	dir := t.TempDir()
	y := filepath.Join(dir, "big.yaml")
	os.WriteFile(y, []byte(strings.Repeat("#", MaxTotalBytes+1)), 0o644)
	if _, err := ReadFile(y); err == nil || !strings.Contains(err.Error(), "512 KiB") {
		t.Errorf("a YAML file over 512 KiB: %v", err)
	}
	os.WriteFile(y, []byte(strings.Repeat("#", MaxTotalBytes)), 0o644)
	if _, err := ReadFile(y); err != nil {
		t.Errorf("a YAML file of 512 KiB: %v", err)
	}
	j := filepath.Join(dir, "vendor.json")
	os.WriteFile(j, []byte(strings.Repeat(" ", 4<<20+1)), 0o644)
	if _, err := ReadFile(j); err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Errorf("a JSON file over 4 MiB: %v", err)
	}
	os.WriteFile(j, []byte(`{"product": "x"}`+strings.Repeat(" ", 300<<10)), 0o644)
	if _, err := ReadFile(j); err != nil {
		t.Errorf("a v1 vendor.json over 256 KiB: %v", err)
	}
}

// A config whose cases each copy a long go-ahead stops being lowered once their bytes pass what
// an expansion may be: what's held stays near the cap, never every case's copy.
func TestLoweringStopsAtTheCap(t *testing.T) {
	files := map[string]string{"sax.yaml": base + "go_ahead: " + strings.Repeat("g", MaxScalarBytes-1) + "\ninclude: [a.yaml, b.yaml]\n"}
	for f, name := range []string{"a.yaml", "b.yaml"} {
		var b strings.Builder
		b.WriteString("cases:\n")
		for i := range MaxCases / 2 {
			fmt.Fprintf(&b, "  - {id: c%d-%d, task: t, verify: [{reads: 'GET /e', body: {a: b}}, {reply_mentions: [b]}]}\n", f, i)
		}
		files[name] = b.String()
	}
	dir := write(t, files)
	start := time.Now()
	exp, ds := Load(filepath.Join(dir, "sax.yaml"))
	if exp != nil || !strings.Contains(ds.Error(), "(by case /cases/") {
		t.Fatalf("%.400v", ds)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("refused in %s", d)
	}
}

// A refused include's bytes count toward the total: files over the per-file cap can't each be
// read in full without spending it, and a file already read under another name isn't read again.
func TestRefusedIncludesSpendTheTotal(t *testing.T) {
	over := "# " + strings.Repeat("x", MaxFileBytes+10) + "\n"
	dir := write(t, map[string]string{"sax.yaml": "version: 2\nproduct: x\ninclude: [a.yaml, b.yaml, c.yaml]\n", "a.yaml": over, "b.yaml": over, "c.yaml": over})
	_, ds := Read(filepath.Join(dir, "sax.yaml"))
	if !strings.Contains(ds.Error(), "over 512 KiB") {
		t.Errorf("three oversized includes: %v", ds)
	}
}

// V-READ names the limit a file is held to: a flattened file's is the total's. A file past the
// per-file limit loads only as a flattened config whose map beside it records it exactly.
func TestLimitNamesTheRealLimit(t *testing.T) {
	header := flatPrefix + "sax.yaml and its includes, " + flatMark + ": edit those, not this.\n"
	flat := header + "version: 2\n# " + strings.Repeat("x", MaxTotalBytes+10) + "\n"
	dir := write(t, map[string]string{"flat.yaml": flat, "big.yaml": "version: 2\n# " + strings.Repeat("x", MaxTotalBytes+10) + "\n"})
	if _, ds := Read(filepath.Join(dir, "flat.yaml")); !strings.Contains(ds.Error(), fmt.Sprintf("larger than %d KiB", MaxTotalBytes>>10)) {
		t.Errorf("a flattened file over the total: %v", ds)
	}
	if _, ds := Read(filepath.Join(dir, "big.yaml")); !strings.Contains(ds.Error(), fmt.Sprintf("larger than %d KiB", MaxFileBytes>>10)) {
		t.Errorf("a plain file over the total: %v", ds)
	}
	// Between the limits: the header alone isn't enough; the map recording the file is.
	mid := header + "version: 2\n# " + strings.Repeat("x", MaxFileBytes+10) + "\n"
	m, _ := json.Marshal(FlatMap{File: "mid.yaml", Digest: "d", FileSHA256: FlatFileDigest([]byte(mid)), Lines: map[int]string{1: "sax.yaml:1:1"}})
	dir = write(t, map[string]string{"mid.yaml": mid})
	if _, ds := Read(filepath.Join(dir, "mid.yaml")); !strings.Contains(ds.Error(), fmt.Sprintf("larger than %d KiB", MaxFileBytes>>10)) {
		t.Errorf("a header with no map: %v", ds)
	}
	if err := os.WriteFile(filepath.Join(dir, FlatMapName("mid.yaml")), m, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ds := Read(filepath.Join(dir, "mid.yaml")); strings.Contains(ds.Error(), "larger than") {
		t.Errorf("a flattened file with its map: %v", ds)
	}
	if err := os.WriteFile(filepath.Join(dir, "mid.yaml"), []byte(mid+"# edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ds := Read(filepath.Join(dir, "mid.yaml")); !strings.Contains(ds.Error(), fmt.Sprintf("larger than %d KiB", MaxFileBytes>>10)) {
		t.Errorf("an edited flattened file: %v", ds)
	}
}
