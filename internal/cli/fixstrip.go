package cli

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runner"
)

// The strip corpus's caps: a candidate file over fixStripFileMax, and anything past
// fixStripTotalMax in all, isn't read.
const (
	fixStripFileMax  = 1 << 20
	fixStripTotalMax = 16 << 20
)

// fixStrip is what a fix removes from a deliverable judge's evidence in both arms (bundle.Strip):
// the words of the candidate's pages (HTML as text), skills, -files (a file or a folder) and
// shims' response bodies and headers. A -pages-url preview and a registry package aren't read
// (they're fetched in the run), nor a package's archive. Nil when they hold no words.
func fixStrip(pages []runner.Page, skills []runner.Skill, files []runner.File, shims []proxy.Shim) (*bundle.Strip, error) {
	var texts []string
	var html []bool
	total := 0
	add := func(t string, isHTML bool) {
		if total+len(t) > fixStripTotalMax {
			return
		}
		total += len(t)
		texts, html = append(texts, t), append(html, isHTML)
	}
	walk := func(root string) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			b, err := io.ReadAll(io.LimitReader(f, fixStripFileMax+1)) // bounded: the file may have grown
			f.Close()
			if err != nil {
				return err
			}
			if len(b) > fixStripFileMax {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			add(string(b), ext == ".html" || ext == ".htm")
			return nil
		})
	}
	for _, p := range pages {
		if err := walk(p.Dir); err != nil {
			return nil, err
		}
	}
	for _, s := range skills {
		if err := walk(s.Dir); err != nil {
			return nil, err
		}
	}
	for _, f := range files {
		if err := walk(f.Host); err != nil {
			return nil, err
		}
	}
	for _, s := range shims {
		r := s.Respond
		for _, t := range []*string{r.Body, r.BodyTemplate} {
			if t != nil {
				add(*t, false)
			}
		}
		if len(r.BodyJSON) > 0 {
			add(string(r.BodyJSON), false)
		}
		for _, v := range r.Headers {
			add(v, false)
		}
	}
	return bundle.NewStrip(texts, html), nil
}
