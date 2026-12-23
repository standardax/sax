package repocheck

import (
	"cmp"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// skillCommand is the sax skill's one sh block that starts as given, with its placeholders filled in pairs.
func skillCommand(t *testing.T, start string, fill ...string) string {
	t.Helper()
	m := regexp.MustCompile("(?s)```sh\n("+regexp.QuoteMeta(start)+".*?)```").FindAllStringSubmatch(skillRaw(t, "skills/sax/SKILL.md"), -1)
	if len(m) != 1 {
		t.Fatalf("the sax skill has %d commands starting %q, want 1", len(m), start)
	}
	cmd := strings.NewReplacer(fill...).Replace(m[0][1])
	if left := regexp.MustCompile(`"<[^>]*>"`).FindString(cmd); left != "" {
		t.Fatalf("the command keeps a placeholder: %s", left)
	}
	return cmd
}

// skillTools are PATHs to run the skill's commands with: every tool, and python3 without jq. curl's arguments go to log.
func skillTools(t *testing.T, log string) map[string]string {
	t.Helper()
	paths := map[string]string{}
	for name, tools := range map[string][]string{
		"with jq":    {"sh", "cat", "rm", "tee", "python3", "jq"},
		"without jq": {"sh", "cat", "rm", "python3"},
	} {
		dir, ok := t.TempDir(), true
		for _, tool := range tools {
			p, err := exec.LookPath(tool)
			if ok = err == nil; !ok {
				break
			}
			if err := os.Symlink(p, filepath.Join(dir, tool)); err != nil {
				t.Fatal(err)
			}
		}
		curl, err := exec.LookPath("curl")
		if !ok || err != nil {
			continue
		}
		wrapper := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\nexec '" + curl + "' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(wrapper), 0o700); err != nil {
			t.Fatal(err)
		}
		paths[name] = dir
	}
	if len(paths) == 0 {
		t.Skip("curl or python3 isn't installed")
	}
	return paths
}

// TestSkillStartCommand runs run.md's start command against a stand-in for the service: one command sends the plan as
// written, leaves each token in its own private file, and shows none of them, on a command line either. An answer cut
// short leaves no token behind. The report's address shows only in the next command, which saves it: the agent gives it to
// the person as soon as the test has started, so someone who leaves early still has it.
func TestSkillStartCommand(t *testing.T) {
	chdirRoot(t)
	log := filepath.Join(t.TempDir(), "curl.log")
	const body = `{"goal": "it's $HOME and $(date)"}`
	const answer = `{"test_id":"t1","token":"made-up-read","write_token":"made-up-write","report_url":"https://share.example/r/made-up-link","key_page_url":"https://share.example/keys/page-1","key_upload_url":"https://share.example/k/made-up-link","key_upload_command":"sax key upload --url https://share.example/k/made-up-link","key_upload_expires_seconds":3600,"stored":{"task_count":3}}`
	for name, path := range skillTools(t, log) {
		for _, c := range []struct {
			name   string
			status int
			cut    bool
			answer string
		}{
			{"started", 201, false, answer},
			{"refused", 400, false, `{"error":{"field":"goal"}}`},
			{"cut short", 201, true, answer},
			{"no write token", 201, false, `{"test_id":"t1","token":"made-up-read","write_token":null}`},
			{"an empty write token", 201, false, `{"test_id":"t1","token":"made-up-read","write_token":""}`},
		} {
			t.Run(name+", "+c.name, func(t *testing.T) {
				var sent string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					sent = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(b))
					if c.cut {
						w.Header().Set("Content-Length", "9999")
					}
					w.WriteHeader(c.status)
					_, _ = io.WriteString(w, c.answer)
				}))
				defer srv.Close()
				dir := filepath.Join(t.TempDir(), "a folder")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("sh", "-c", skillCommand(t, "(cd ", "<your temp folder>", dir, "<the request body, as JSON>", body, "<base URL>", srv.URL))
				cmd.Env = []string{"PATH=" + path, "HOME=" + dir}
				b, err := cmd.CombinedOutput()
				out := string(b)
				if want := "POST /v1/tests " + body; sent != want {
					t.Errorf("it sent %q, want %q", sent, want)
				}
				args, _ := os.ReadFile(log)
				if strings.Contains(out, "made-up") || strings.Contains(string(args), "made-up") {
					t.Errorf("a token or a private link shows in the output or curl's arguments:\n%s\n%s", out, args)
				}
				file := func(name string) string {
					b, _ := os.ReadFile(filepath.Join(dir, name))
					return string(b)
				}
				switch {
				case c.cut:
					if _, statErr := os.Stat(filepath.Join(dir, "start.json")); err == nil || !os.IsNotExist(statErr) || !strings.Contains(out, "no whole answer: curl exit 18") {
						t.Errorf("after half an answer it printed %q (%v) and start.json is there (%v)", out, err, statErr)
					}
				case c.answer != answer && c.status == 201:
					if err == nil || !strings.Contains(out, "incomplete answer") || file("read.h")+file("write.h")+file("start.json") != "" {
						t.Errorf("an answer without a token printed %q (%v)", out, err)
					}
				case c.status != 201:
					if err != nil || !strings.Contains(out, "HTTP 400") || !strings.Contains(out, "goal") || file("read.h") != "" {
						t.Errorf("a refusal printed %q (%v)", out, err)
					}
				default:
					if err != nil || !strings.Contains(out, "HTTP 201") || !strings.Contains(out, "task_count") || !strings.Contains(out, "https://share.example/keys/page-1") {
						t.Errorf("it printed %q (%v), want the answer without its tokens, and the sign that a key is awaited", out, err)
					}
					for f, want := range map[string]string{
						"read.h": "Authorization: Bearer made-up-read\n", "write.h": "Authorization: Bearer made-up-write\n",
						"url": srv.URL + "/v1/tests/t1\n", "start.json": answer,
					} {
						if got := file(f); got != want {
							t.Errorf("%s holds %q, want %q", f, got, want)
						}
						if info, err := os.Stat(filepath.Join(dir, f)); err != nil || info.Mode().Perm() != 0o600 {
							t.Errorf("%s isn't private to its owner: %v (%v)", f, info, err)
						}
					}
					if name != "with jq" {
						return
					}
					project, save := t.TempDir(), regexp.MustCompile("`(\\(umask 077 && jq -er \\.report_url [^`]*)`").FindStringSubmatch(skillRaw(t, "skills/sax/SKILL.md"))
					if save == nil {
						t.Fatal("run.md has no command that saves the report's address")
					}
					if err := os.Mkdir(filepath.Join(project, "sax"), 0o700); err != nil {
						t.Fatal(err)
					}
					cmd := exec.Command("sh", "-c", save[1])
					cmd.Dir, cmd.Env = project, []string{"PATH=" + path, "TMP=" + dir}
					printed, err := cmd.CombinedOutput()
					saved, _ := os.ReadFile(filepath.Join(project, "sax", "report-link.txt"))
					if want := "https://share.example/r/made-up-link\n"; err != nil || string(printed) != want || string(saved) != want {
						t.Errorf("saving the report's address printed %q and saved %q (%v), want %q in both", printed, saved, err, want)
					}
					if info, err := os.Stat(filepath.Join(project, "sax", "report-link.txt")); err != nil || info.Mode().Perm() != 0o600 {
						t.Errorf("the report's address isn't in a file for its owner alone: %v (%v)", info, err)
					}
				}
			})
		}
	}
}

// TestSkillStartAndWaitInOneCommand runs run.md's start command with its lines that wait for the test, as an agent that
// can read a running command sends them, so the person approves one command: it starts the test, goes on when the copy of
// the code fails, waits to the end, and saves each file the results cite once, before the results that name it. The token goes to the service alone, never to
// the host of a download link, and shows nowhere. A refused start waits for nothing.
func TestSkillStartAndWaitInOneCommand(t *testing.T) {
	chdirRoot(t)
	script, err := os.ReadFile("skills/sax/wait.sh")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "curl.log")
	for name, path := range skillTools(t, log) {
		for _, tool := range []string{"date", "dirname", "mv", "grep", "wc", "sleep", "sed", "mkdir"} {
			p, err := exec.LookPath(tool)
			if err != nil {
				t.Skipf("%s isn't installed", tool)
			}
			if err := os.Symlink(p, filepath.Join(path, tool)); err != nil {
				t.Fatal(err)
			}
		}
		for _, status := range []int{http.StatusCreated, http.StatusServiceUnavailable} {
			t.Run(name+", HTTP "+strconv.Itoa(status), func(t *testing.T) {
				downloads := map[string]int{}
				files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") != "" || r.URL.Query().Get("sig") != "made-up&x[1]" {
						t.Errorf("a download asked for %s with %v", r.URL, r.Header)
					}
					downloads[r.URL.Path]++
					_, _ = io.WriteString(w, "the file "+r.URL.Path)
				}))
				defer files.Close()
				ca := filepath.Join(t.TempDir(), "ca.pem")
				if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: files.Certificate().Raw}), 0o600); err != nil {
					t.Fatal(err)
				}
				plain := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					t.Errorf("it followed a link that isn't https: %s", r.URL)
				}))
				defer plain.Close()
				parent := t.TempDir()
				dir, reads := filepath.Join(parent, "a folder"), 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						w.WriteHeader(status)
						_, _ = io.WriteString(w, `{"test_id":"t1","token":"made-up-read","write_token":"made-up-write","report_url":"https://share.example/r/made-up-link"}`)
						return
					}
					if r.Header.Get("Authorization") != "Bearer made-up-read" {
						t.Errorf("%s came without the token", r.URL.Path)
					}
					if r.URL.Path == "/v1/tests/t1/files" {
						switch f := r.URL.Query().Get("name"); f {
						case "find/withheld.json":
							w.WriteHeader(http.StatusForbidden)
							_, _ = io.WriteString(w, `{"error":{"code":"withheld"}}`)
						case "find/plain.json":
							_, _ = io.WriteString(w, `{"url":"`+plain.URL+`/plain.json"}`)
						default:
							_, _ = io.WriteString(w, `{"url":"`+files.URL+"/"+url.PathEscape(f)+`?sig=made-up%26x%5B1%5D"}`)
						}
						return
					}
					reads++
					state, pick, more := "running", "running", `,{"evidence":[{"transcript":"pick/early/record.json"}]}`
					if reads > 1 {
						if _, err := os.Stat(filepath.Join(dir, "cited", "pick_early_record.json")); err != nil {
							t.Errorf("the results named a file of a part still running before it was saved: %v", err)
						}
						state, pick, more = "done", "done", more+`,{"evidence":[{"transcript":"pick/pick_Acme Send/$(id)/record.json"},{"transcript":"pick/../../../out.json"}]}`
					}
					_, _ = io.WriteString(w, `{"data":{"version":`+strconv.Itoa(reads)+`,"state":"`+state+`","status":{"find":"done","pick":"`+pick+`","use":"`+pick+`"},"cases":[`+
						`{"evidence":[{"file":"find/probe.json#tls"},{"file":"find/probe.json#dns"},{"file":"find/withheld.json"},{"file":"find/plain.json"},{"request":"GET https://acme.example"}]},{}`+more+`]}}`)
				}))
				defer srv.Close()
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "wait.sh"), script, 0o600); err != nil {
					t.Fatal(err)
				}
				start := skillCommand(t, "(cd ", "<your temp folder>", dir, "<the request body, as JSON>", "{}", "<base URL>", srv.URL)
				wait := skillCommand(t, "T=\"<your temp folder>\"\nif", "<your temp folder>", dir, "<repository>", "https://code.invalid/acme")
				cmd := exec.Command("sh", "-c", start+wait)
				cmd.Dir, cmd.Env = t.TempDir(), []string{"PATH=" + path, "HOME=" + dir, "CURL_CA_BUNDLE=" + ca}
				b, err := cmd.CombinedOutput()
				out := string(b)
				if args, _ := os.ReadFile(log); strings.Contains(out, "made-up") || strings.Contains(string(args), "made-up") {
					t.Errorf("a token or a private link shows in the output or curl's arguments:\n%s\n%s", out, args)
				}
				if status != http.StatusCreated {
					if reads != 0 || !strings.Contains(out, "HTTP 503") || strings.Contains(out, "can't read") {
						t.Errorf("after a refused start it read the test %d times and printed %q", reads, out)
					}
					return
				}
				if err != nil || !regexp.MustCompile(`(?s)HTTP 201\n.*a part finished: .*\nthe test ended: `).MatchString(out) {
					t.Errorf("it printed %q (%v), want the start, a part, then the test's end", out, err)
				}
				saved, _ := filepath.Glob(filepath.Join(dir, "cited", "*"))
				var got []string
				for _, f := range saved {
					got = append(got, filepath.Base(f))
				}
				if want := "find_probe.json pick_.._.._.._out.json pick_early_record.json pick_pick_Acme_Send___id__record.json"; strings.Join(got, " ") != want {
					t.Errorf("it saved %q, want %q", got, want)
				}
				if b, _ := os.ReadFile(filepath.Join(dir, "cited", "find_probe.json")); string(b) != "the file /find/probe.json" {
					t.Errorf("a cited file holds %q", b)
				}
				for f, n := range downloads {
					if n != 1 {
						t.Errorf("it downloaded %s %d times", f, n)
					}
				}
				if left, _ := filepath.Glob(filepath.Join(dir, "next.*")); len(left) > 0 {
					t.Errorf("it left %q", left)
				}
				if beside, _ := os.ReadDir(parent); len(beside) != 1 {
					t.Errorf("it wrote outside its folder: %v", beside)
				}
			})
		}
	}
}

// TestSkillPostCommand runs results.md's post command against a stand-in for the service: once the findings are
// accepted, the same command removes the temp folder that holds the test's tokens. A refusal, an answer cut short or not JSON, a
// link and a folder not named as the skill names its own all keep it.
func TestSkillPostCommand(t *testing.T) {
	chdirRoot(t)
	log := filepath.Join(t.TempDir(), "curl.log")
	for name, path := range skillTools(t, log) {
		for _, c := range []struct {
			name, folder string
			status       int
			cut, link    bool
			removed      bool
			body         string
		}{
			{name: "accepted", folder: "sax-test.Ab3dE9", status: 200, removed: true},
			{name: "refused", folder: "sax-test.Ab3dE9", status: 422},
			{name: "cut short", folder: "sax-test.Ab3dE9", status: 200, cut: true},
			{name: "not JSON", folder: "sax-test.Ab3dE9", status: 200, body: "<html>Sign in</html>"},
			{name: "empty", folder: "sax-test.Ab3dE9", status: 200, body: " "},
			{name: "another folder", folder: "project", status: 200},
			{name: "a longer name", folder: "sax-test.Ab3dE9-notes", status: 200},
			{name: "a trailing slash", folder: "sax-test.Ab3dE9/", status: 200},
			{name: "a link", folder: "sax-test.Ab3dE9", status: 200, link: true},
		} {
			t.Run(name+", "+c.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPut || r.URL.Path != "/v1/tests/t1/findings" || r.Header.Get("Authorization") != "Bearer made-up-write" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if c.cut {
						w.Header().Set("Content-Length", "9999")
					}
					w.WriteHeader(c.status)
					_, _ = io.WriteString(w, cmp.Or(c.body, `{"findings":["a long list"],"summary":{"brief":"in short"},"problems":["a count"]}`))
				}))
				defer srv.Close()
				project, dir := t.TempDir(), t.TempDir()+"/"+c.folder
				real := dir
				if c.link {
					real = filepath.Join(t.TempDir(), "elsewhere")
				}
				for f, text := range map[string]string{
					filepath.Join(project, "sax", "findings.json"): "{}",
					filepath.Join(real, "write.h"):                 "Authorization: Bearer made-up-write\n",
					filepath.Join(real, "url"):                     srv.URL + "/v1/tests/t1\n",
					filepath.Join(real, "src", "pack"):             "a clone's read-only file",
				} {
					if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(f, []byte(text), 0o400); err != nil {
						t.Fatal(err)
					}
				}
				if c.link {
					if err := os.Symlink(real, dir); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.Command("sh", "-c", skillCommand(t, "T=\"<your temp folder>\"\ncode=", "<your temp folder>", dir))
				cmd.Dir, cmd.Env = project, []string{"PATH=" + path, "HOME=" + project}
				b, _ := cmd.CombinedOutput()
				out := string(b)
				if !strings.Contains(out, "HTTP "+strconv.Itoa(c.status)) || c.body == "" && (!strings.Contains(out, "in short") || !strings.Contains(out, "a count")) || strings.Contains(out, "a long list") {
					t.Errorf("it printed %q, want the answer without the findings", out)
				}
				if args, _ := os.ReadFile(log); strings.Contains(string(args), "made-up") {
					t.Errorf("the write token shows in curl's arguments:\n%s", args)
				}
				if _, err := os.Stat(filepath.Join(real, "write.h")); os.IsNotExist(err) != c.removed {
					t.Errorf("the temp folder's token file: %v, want it removed: %v", err, c.removed)
				}
				if kept := !c.removed && c.status == 200 && !c.cut && c.body == ""; strings.Contains(out, "temp folder not removed: "+dir) != kept {
					t.Errorf("it printed %q, want it to say the folder was kept: %v", out, kept)
				}
			})
		}
	}
}

// TestSkillRemovesOnlyItsFolder runs run.md's removal command on a folder made by the skill's own mktemp line, and on
// one with another name.
func TestSkillRemovesOnlyItsFolder(t *testing.T) {
	chdirRoot(t)
	const mk = `mktemp -d "${TMPDIR:-/tmp}/sax-test.XXXXXX"`
	if !strings.Contains(skillRaw(t, "skills/sax/SKILL.md"), "`"+mk+"`") {
		t.Fatalf("SKILL.md doesn't make its temp folder with %s", mk)
	}
	tmp := t.TempDir()
	cmd := exec.Command("sh", "-c", mk)
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(tmp, "project")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, removed := range map[string]bool{strings.TrimSpace(string(b)): true, other: false} {
		out, _ := exec.Command("sh", "-c", skillCommand(t, "T=\"<your temp folder>\"\ncase", "<your temp folder>", dir)).CombinedOutput()
		if want := map[bool]string{false: "temp folder not removed: " + dir + "\n"}[removed]; string(out) != want {
			t.Errorf("%s: it printed %q, want %q", dir, out, want)
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) != removed {
			t.Errorf("%s: %v, want it removed: %v", dir, err, removed)
		}
	}
}

// TestSkillAsksForFewApprovals: each approval has its own reason, which names all the command does, local reads need
// none, and no file of the skill forces a removal, which Codex asks about every time, inside its sandbox too.
func TestSkillAsksForFewApprovals(t *testing.T) {
	chdirRoot(t)
	skill := skillText(t, "skills/sax/SKILL.md")
	for _, want := range []string{
		"Ask for approval only when a command needs it:",
		"never an earlier command's",
		"Post the findings to Standard AX and delete this test's temporary folder",
		"run `sh \"$TMP/wait.sh\" all` once",
		"**Start and wait in one command** when your shell tool hands back a command that's still running", // with a key too
		"**Start and wait in one command**",
		"wait for the results and download the files they cite, transcripts included\" (without the copy when there's none)",
		"`wait.sh` saved them in `$TMP/cited/`",
		"to this command, so the person approves one",
		"ask Standard AX whether <domain> can have a free test, and read its home page and llms.txt",
		"never the skill's own address",
		"Read none of the product's pages before the results are in",
		"so save no draft",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the sax skill doesn't say %q", want)
		}
	}
	files, err := filepath.Glob("skills/sax/*.md")
	if err != nil || len(files) < 9 {
		t.Fatalf("found %d skill files (%v)", len(files), err)
	}
	forced := regexp.MustCompile(`\brm\s+(-\S+\s+)*(-[a-zA-Z]*f|--force)`)
	for _, f := range files {
		if m := forced.FindString(skillText(t, f)); m != "" {
			t.Errorf("%s forces a removal (%q): use plain rm, or rm -r with </dev/null", f, m)
		}
	}
}
