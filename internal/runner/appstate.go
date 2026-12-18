package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/appfile"
	"github.com/standardax/sax/internal/conffmt"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// maxAppStateFile is the most of a file app_state reads.
const maxAppStateFile = 1 << 20

// appStateScript reads one file under a folder for app_state, as the agent's user (whose folder it is; root here may
// not read it): "$1" the folder, "$2" the file's relative
// path. Each part of the path is checked not to be a symbolic link before the next is looked at; then the file must
// be a regular file; at most $3 bytes and one more are read (the caller tells a file over the cap). It prints one word
// (ABSENT, UNREADABLE, LINK, NOTFILE) or FILE and the file in base64. The app is stopped or frozen whenever it runs, so nothing changes the path in between.
const appStateScript = `set -uf
cur=$1
old_ifs=$IFS; IFS=/
for seg in $2; do
  IFS=$old_ifs
  cur="$cur/$seg"
  if [ -L "$cur" ]; then echo LINK; exit 0; fi
  if [ ! -e "$cur" ]; then
    if [ -x "$(dirname "$cur")" ]; then echo ABSENT; else echo UNREADABLE; fi
    exit 0
  fi
  IFS=/
done
IFS=$old_ifs
if [ ! -f "$cur" ]; then echo NOTFILE; exit 0; fi
echo FILE
head -c $(( $3 + 1 )) < "$cur" | base64`

// readAppState reads each of the exercise's app_state files and records it as the verify step "app_state:<path>"
// in phase (PhaseBefore, PhaseAfter): status 200 and the file's content as JSON, 404 when it isn't there, 422 with why
// when the app's side made it unreadable (a link on its path, not a regular file, over maxAppStateFile, a format sax
// can't read: the fact then fails), and 0 when sax's own read failed (the run isn't graded on it). Every file shares
// one budget, so the reads after never eat the app's stop.
func (r *run) readAppState(ctx context.Context, agent execFn, phase string) {
	spec := r.spec.Exercise
	if spec == nil || len(spec.AppState) == 0 || agent == nil {
		return
	}
	dir := AgentDir(r.spec.RepoGit)
	rctx, cancel := context.WithTimeout(ctx, exerciseFileRead)
	defer cancel()
	for _, p := range spec.AppState {
		q := rec.Request{Event: rec.Event{Phase: phase}, Method: "GET", URL: "file://" + dir + "/" + p}
		if why := appfile.Check(p); why != "" {
			q.Status, q.Error = 422, why // validated before the run: never reached
			setupHandle{r: r}.Observe("app_state:"+p, q)
			continue
		}
		res, err := agent(rctx, []string{"/bin/sh", "-c", appStateScript, "sh", dir, p, strconv.Itoa(maxAppStateFile)},
			sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
		word, rest, _ := strings.Cut(string(res.Stdout), "\n")
		bad := func(why string) { q.Status, q.Error = 422, why }
		switch {
		case err != nil || res.ExitCode != 0:
			q.Error = "sax couldn't read the file"
		case word == "ABSENT":
			q.Status = 404
		case word == "UNREADABLE":
			bad("a folder on its path can't be searched")
		case word == "LINK":
			bad("a symbolic link is on its path: never followed")
		case word == "NOTFILE":
			bad("it isn't a regular file")
		case word == "FILE":
			b, derr := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(rest), ""))
			if derr != nil {
				q.Error = "sax couldn't read the file"
				break
			}
			if len(b) > maxAppStateFile {
				bad("it's over 1 MiB")
				break
			}
			v, ok := conffmt.ParseFile(p, b)
			if !ok {
				bad("it isn't a JSON, YAML, TOML or .env file sax can read")
				break
			}
			body, jerr := json.Marshal(v)
			if jerr != nil {
				bad("its content can't be read as JSON")
				break
			}
			q.Status, q.RespBody = 200, body
		default:
			q.Error = "sax couldn't read the file"
		}
		setupHandle{r: r}.Observe("app_state:"+p, q)
	}
}
