package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/conffmt"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// maxAppStateFile is the most of a file app_state reads.
const maxAppStateFile = 1 << 20

// appStateScript reads one file under a folder for app_state, as the agent's user (whose folder it is; root here may
// not read it): "$1" the folder, "$2" the file's relative
// path. Each part of the path is checked not to be a symbolic link before the next is looked at; then the file must
// be a regular file of at most $3 bytes. It prints one word (ABSENT, LINK, NOTFILE, BIG) or FILE and the file in
// base64. The app is stopped or frozen whenever it runs, so nothing changes the path in between.
const appStateScript = `set -u
cur=$1
old_ifs=$IFS; IFS=/
for seg in $2; do
  IFS=$old_ifs
  cur="$cur/$seg"
  if [ -L "$cur" ]; then echo LINK; exit 0; fi
  if [ ! -e "$cur" ]; then echo ABSENT; exit 0; fi
  IFS=/
done
IFS=$old_ifs
if [ ! -f "$cur" ]; then echo NOTFILE; exit 0; fi
n=$(wc -c < "$cur")
if [ "$n" -gt "$3" ]; then echo BIG; exit 0; fi
echo FILE
base64 < "$cur"`

// readAppState reads each of the exercise's app_state files and records it as the verify step "app_state:<path>"
// in phase (PhaseBefore, PhaseAfter): status 200 and the file's content as JSON, 404 when it isn't there, 0 with why
// when it can't be read (a link on its path, not a regular file, over maxAppStateFile, a format sax can't read).
func (r *run) readAppState(ctx context.Context, agent execFn, phase string) {
	spec := r.spec.Exercise
	if spec == nil || len(spec.AppState) == 0 || agent == nil {
		return
	}
	dir := AgentDir(r.spec.RepoGit)
	for _, p := range spec.AppState {
		q := rec.Request{Event: rec.Event{Phase: phase}, Method: "GET", URL: "file://" + dir + "/" + p}
		rctx, cancel := context.WithTimeout(ctx, exerciseFileRead)
		res, err := agent(rctx, []string{"/bin/sh", "-c", appStateScript, "sh", dir, p, strconv.Itoa(maxAppStateFile)},
			sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
		cancel()
		out := string(res.Stdout)
		word, rest, _ := strings.Cut(out, "\n")
		switch {
		case err != nil || res.ExitCode != 0:
			q.Error = "the file couldn't be read"
		case word == "ABSENT":
			q.Status = 404
		case word == "LINK":
			q.Error = "a symbolic link is on its path: never followed"
		case word == "NOTFILE":
			q.Error = "it isn't a regular file"
		case word == "BIG":
			q.Error = "it's over 1 MiB"
		case word == "FILE":
			b, derr := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(rest), ""))
			v, ok := conffmt.ParseFile(p, b)
			if derr != nil || !ok {
				q.Error = "it isn't a JSON, YAML, TOML or .env file sax can read"
				break
			}
			body, jerr := json.Marshal(v)
			if jerr != nil {
				q.Error = "its content can't be read as JSON"
				break
			}
			q.Status, q.RespBody = 200, body
		default:
			q.Error = "the file couldn't be read"
		}
		setupHandle{r: r}.Observe("app_state:"+p, q)
	}
}
