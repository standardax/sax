package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// fixFile is a fix's own report, in its run folder; fixPartialFile what fix saved as its runs
// finished, until it wrote fixFile.
const (
	fixFile        = "fix.json"
	fixPartialFile = "fix.partial.json"
)

// fixFolderReport is a fix folder report reads: fix.json (or fix.partial.json) as it is, and
// decoded.
type fixFolderReport struct {
	dir string
	raw []byte
	out FixOutput
}

// fixFolder is the fix report's input when report's one folder holds fix.json, or else
// fix.partial.json (a fix still running, or stopped before it wrote fix.json: marked Partial), nil
// when no folder given holds a fix. A fix folder given with others, inside one given, or holding a
// fix's runs with neither file (a fix from before fix.partial.json, or one stopped before its
// first run ended) is refused, saying what to run instead: its arms (and its recording run) pooled
// in one checklist would read as one set of runs. -v and a -group other than case are refused on a
// fix folder (its report is fix's).
func fixFolder(ctx context.Context, st store.Store, dirs []string, o ReportOptions) (*fixFolderReport, error) {
	for _, d := range dirs {
		name := fixFile
		b, err := st.ReadFile(ctx, d, name)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			name = fixPartialFile
			b, err = st.ReadFile(ctx, d, name)
		}
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return nil, fmt.Errorf("%s: %w", path.Join(d, name), err)
		}
		if len(dirs) > 1 {
			return nil, fmt.Errorf("%s is a fix folder: report it alone (report %s), or compare its arms (report -compare %s/baseline %s/candidate)", d, d, d, d)
		}
		if o.Verbose || (o.GroupBy != "" && o.GroupBy != "case") {
			return nil, fmt.Errorf("%s is a fix folder: report prints fix's report for it; for an arm's runs in detail: report -v %s/baseline (or %s/candidate)", d, d, d)
		}
		if err := verdict.CheckFile(path.Join(d, name), b); err != nil {
			return nil, err
		}
		f := &fixFolderReport{dir: d, raw: b}
		if err := json.Unmarshal(b, &f.out); err != nil {
			return nil, fmt.Errorf("%s: %w", path.Join(d, name), err)
		}
		// Read from its name, whatever the file says: fix.json is a finished fix's.
		f.out.Partial = name == fixPartialFile
		fixFolderReach(&f.out, func(arm string, i int) *rec.Record {
			rb, err := st.ReadFile(ctx, path.Join(d, arm, strconv.Itoa(i)), "record.json")
			var r rec.Record
			if err != nil || json.Unmarshal(rb, &r) != nil {
				return nil
			}
			return &r
		})
		return f, nil
	}
	for _, d := range dirs {
		files, err := st.RunFiles(ctx, d)
		if err != nil {
			continue // loadRunsFrom already read them; nothing more to say here
		}
		if fix := fixLayout(files); fix != "" {
			if fix == path.Clean(filepath.ToSlash(d)) {
				return nil, fmt.Errorf("%s holds a fix's arms but no fix.json (the fix is running, or was stopped): report %s/baseline or %s/candidate, or report -compare %s/baseline %s/candidate", d, fix, fix, fix, fix)
			}
			return nil, fmt.Errorf("%s holds a fix folder, %s: report it alone (report %s), or its arms (report %s/baseline)", d, fix, fix, fix)
		}
		if rec := fixRecordLayout(d, files); rec != "" {
			if rec == path.Clean(filepath.ToSlash(d)) {
				return nil, fmt.Errorf("%s holds a fix's recording run but no fix.json or fix.partial.json (the fix is running its recording run, was stopped during it, or is from a sax before fix.partial.json): report %s/record for the recording run", d, rec)
			}
			return nil, fmt.Errorf("%s holds a fix folder, %s: report it alone (report %s)", d, rec, rec)
		}
	}
	return nil, nil
}

// fixLayout is the first folder among run files laid out as a fix's (<dir>/baseline/<n>/ and
// <dir>/candidate/<n>/), "" for none.
func fixLayout(files []string) string {
	arms := map[string]map[string]bool{}
	for _, f := range files {
		parts := strings.Split(path.Clean(filepath.ToSlash(f)), "/")
		for i := 0; i+2 < len(parts); i++ { // from 0: report . in a fix folder lists baseline/0/record.json
			if a := parts[i]; a == "baseline" || a == "candidate" {
				dir := path.Clean(strings.Join(parts[:i], "/")) // "" (the folder given) is "."
				if arms[dir] == nil {
					arms[dir] = map[string]bool{}
				}
				arms[dir][a] = true
			}
		}
	}
	var dirs []string
	for d, a := range arms {
		if a["baseline"] && a["candidate"] {
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		return ""
	}
	return dirs[0]
}

// fixRecordLayout is the first folder, the one given (d) or one inside it, among d's run files
// that holds a fix's recording run (<dir>/record/0/), "" for none: with neither fix.json nor
// fix.partial.json beside it, a fix stopped during its recording run, or from before
// fix.partial.json, whose runs pooled would read as one set. Folders above d aren't looked at, so
// report <fix>/record reads the recording run.
func fixRecordLayout(d string, files []string) string {
	base := path.Clean(filepath.ToSlash(d))
	var dirs []string
	for _, f := range files {
		rel := path.Clean(filepath.ToSlash(f))
		if base != "." {
			r, ok := strings.CutPrefix(rel, base+"/")
			if !ok { // a store's names drop the folder's leading slash
				r, ok = strings.CutPrefix(rel, strings.TrimPrefix(base, "/")+"/")
			}
			if !ok {
				continue
			}
			rel = r
		}
		parts := strings.Split(rel, "/")
		for i := 0; i+2 < len(parts); i++ {
			if parts[i] == "record" && parts[i+1] == "0" {
				dirs = append(dirs, path.Join(base, strings.Join(parts[:i], "/")))
			}
		}
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		return ""
	}
	return dirs[0]
}

// printFixFolder prints a fix folder's report: fix's (printFixReport), or with -json fix.json as
// fix wrote it.
func printFixFolder(w io.Writer, f *fixFolderReport, o ReportOptions) error {
	if o.JSON {
		b := f.raw
		if len(b) == 0 || b[len(b)-1] != '\n' {
			b = append(b, '\n')
		}
		_, err := w.Write(b)
		return err
	}
	var b bytes.Buffer
	printFixReport(&b, f.out, o.ASCII)
	_, err := w.Write(bytes.TrimPrefix(b.Bytes(), []byte("\n"))) // fix's blank line after its runs' lines
	return err
}

// noteCheckFolders says, on o.Err, which folders given are sax-check's (they hold probe.json):
// sax-check -report prints their report; report reads only their runs.
func noteCheckFolders(ctx context.Context, st store.Store, dirs []string, o ReportOptions) {
	ew := o.Err
	if ew == nil {
		ew = os.Stderr
	}
	for _, d := range dirs {
		if _, err := st.ReadFile(ctx, d, "probe.json"); err == nil {
			fmt.Fprintf(ew, "note: %s is a sax-check folder; sax-check -report -run-dir %s prints its report\n", d, d)
		}
	}
}

// ReadFixFolder reads the fix in the local folder dir as report does: fix.json, else
// fix.partial.json (marked Partial), its candidate pages' reach filled when the file was written
// before fix read it. nil, nil when dir holds neither file and no fix's runs; an error, saying what
// to run instead, when it holds a fix's runs with neither file.
func ReadFixFolder(ctx context.Context, dir string) (*FixOutput, error) {
	f, err := fixFolder(ctx, store.Local{}, []string{dir}, ReportOptions{})
	if err != nil || f == nil {
		return nil, err
	}
	return &f.out, nil
}
