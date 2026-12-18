package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Each answer of the read script becomes a status: the file as JSON (200), absent (404), what the app's side made
// unreadable (422, so the fact fails), and sax's own failure (0, so the run isn't graded on it).
func TestReadAppStateStatuses(t *testing.T) {
	big := strings.Repeat("x", maxAppStateFile+1)
	outs := map[string]struct {
		out  string
		err  error
		exit int
	}{
		"ok.yaml":     {out: "FILE\n" + base64.StdEncoding.EncodeToString([]byte("users:\n  - email: a@b.c\n"))},
		"absent.json": {out: "ABSENT\n"},
		"link.json":   {out: "LINK\n"},
		"dir.json":    {out: "NOTFILE\n"},
		"locked.json": {out: "UNREADABLE\n"},
		"big.json":    {out: "FILE\n" + base64.StdEncoding.EncodeToString([]byte(big))},
		"bad.json":    {out: "FILE\n" + base64.StdEncoding.EncodeToString([]byte("{not json"))},
		"exec.json":   {err: errors.New("sandbox gone")},
		"exit.json":   {exit: 1},
	}
	var files []string
	for f := range outs {
		files = append(files, f)
	}
	files = append(files, ".env") // refused before any read
	r := &run{ctx: context.Background(), rec: &rec.Record{Started: time.Now()}, spec: Spec{Exercise: &ExerciseSpec{AppState: files}}}
	agent := func(_ context.Context, argv []string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		o := outs[argv[len(argv)-2]]
		return sandbox.ExecResult{Stdout: []byte(o.out), ExitCode: o.exit}, o.err
	}
	r.readAppState(context.Background(), agent, PhaseAfter)
	want := map[string]int{"ok.yaml": 200, "absent.json": 404, "link.json": 422, "dir.json": 422, "locked.json": 422, "big.json": 422,
		"bad.json": 422, "exec.json": 0, "exit.json": 0, ".env": 422}
	for f, status := range want {
		reads := r.rec.Verify["app_state:"+f]
		if len(reads) != 1 || reads[0].Status != status || reads[0].Phase != PhaseAfter {
			t.Errorf("%s: reads %+v, want status %d", f, reads, status)
		}
	}
	if b := string(r.rec.Verify["app_state:ok.yaml"][0].RespBody); b != `{"users":[{"email":"a@b.c"}]}` {
		t.Errorf("the YAML as JSON: %s", b)
	}
}
