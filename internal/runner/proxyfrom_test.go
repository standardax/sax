package runner

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// growingInstance is a sandbox whose requests.jsonl grows, read from an offset
// (sandbox.ProxyFileFrom): it counts the bytes each read hands over.
type growingInstance struct {
	*fakeInstance
	file          string
	whole, fromed int // bytes handed by whole reads and by offset reads
	failFrom      bool
}

func (g *growingInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	if name != "requests.jsonl" {
		return nil, fs.ErrNotExist
	}
	g.whole += len(g.file)
	return []byte(g.file), nil
}

func (g *growingInstance) ReadProxyFileFrom(_ context.Context, name string, off int64) ([]byte, error) {
	if g.failFrom {
		return nil, errors.New("proxy gone")
	}
	if off >= int64(len(g.file)) {
		return nil, nil
	}
	g.fromed += len(g.file) - int(off)
	return []byte(g.file[off:]), nil
}

// The proxy's requests are read as requests.jsonl grows: each read takes only what's past the last
// whole line (a line still being written waits for the next), and a read from the offset that
// fails reads it whole again, with no line counted twice.
func TestProxyLinesReadOnlyWhatsNew(t *testing.T) {
	line := func(n string) string {
		return `{"t":"2026-12-06T10:00:0` + n + `Z","request":{"method":"GET","url":"https://api.x.test/` + n + `"}}` + "\n"
	}
	g := &growingInstance{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, file: line("1") + line("2")}
	r := &run{ctx: context.Background(), sb: g, rec: &rec.Record{}}
	if ls, err := r.proxyLines(context.Background()); err != nil || len(ls) != 2 {
		t.Fatalf("first read: %d %v", len(ls), err)
	}
	first := g.whole
	g.file += line("3") + `{"t":"2026-12-06T10:00:04Z","request":{"met` // the fourth still being written
	if ls, err := r.proxyLines(context.Background()); err != nil || len(ls) != 3 {
		t.Fatalf("second read: %d %v", len(ls), err)
	}
	if g.whole != first || g.fromed != len(line("3"))+len(`{"t":"2026-12-06T10:00:04Z","request":{"met`) {
		t.Errorf("read whole %d (first %d), from the offset %d: the file was read again", g.whole, first, g.fromed)
	}
	g.file += `hod":"GET","url":"https://api.x.test/4"}}` + "\n"
	if ls, _ := r.proxyLines(context.Background()); len(ls) != 4 || ls[3].Request.URL != "https://api.x.test/4" {
		t.Fatalf("the line finished since: %d lines", len(ls))
	}
	g.failFrom = true
	g.file += line("5")
	ls, err := r.proxyLines(context.Background())
	if err != nil || len(ls) != 5 {
		t.Fatalf("after a failed offset read: %d %v", len(ls), err)
	}
	if r.rec.Incomplete != "" || len(r.notes) != 0 {
		t.Errorf("incomplete %q notes %q", r.rec.Incomplete, r.notes)
	}
}
