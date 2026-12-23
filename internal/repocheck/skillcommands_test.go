package repocheck

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
		"with jq":    {"sh", "cat", "rm", "python3", "jq"},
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
// short leaves no token behind.
func TestSkillStartCommand(t *testing.T) {
	chdirRoot(t)
	log := filepath.Join(t.TempDir(), "curl.log")
	const body = `{"goal": "it's $HOME and $(date)"}`
	const answer = `{"test_id":"t1","token":"made-up-read","write_token":"made-up-write","report_url":"https://share.example/r/made-up-link","key_upload_url":"https://share.example/k/made-up-link","stored":{"task_count":3}}`
	for name, path := range skillTools(t, log) {
		for _, c := range []struct {
			name   string
			status int
			cut    bool
		}{{"started", 201, false}, {"refused", 400, false}, {"cut short", 201, true}} {
			t.Run(name+", "+c.name, func(t *testing.T) {
				var sent string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					sent = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(b))
					if c.cut {
						w.Header().Set("Content-Length", "9999")
					}
					w.WriteHeader(c.status)
					if c.status == 201 {
						_, _ = io.WriteString(w, answer)
					} else {
						_, _ = io.WriteString(w, `{"error":{"field":"goal"}}`)
					}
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
				case c.status != 201:
					if err != nil || !strings.Contains(out, "HTTP 400") || !strings.Contains(out, "goal") || file("read.h") != "" {
						t.Errorf("a refusal printed %q (%v)", out, err)
					}
				default:
					if err != nil || !strings.Contains(out, "HTTP 201") || !strings.Contains(out, "task_count") {
						t.Errorf("it printed %q (%v), want the answer without its tokens", out, err)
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
				}
			})
		}
	}
}

// TestSkillPostCommand runs results.md's post command against a stand-in for the service: once the findings are
// accepted, the same command removes the temp folder that holds the test's tokens; a refusal keeps it, for the retry.
func TestSkillPostCommand(t *testing.T) {
	chdirRoot(t)
	log := filepath.Join(t.TempDir(), "curl.log")
	for name, path := range skillTools(t, log) {
		for _, status := range []int{200, 422} {
			t.Run(name+", HTTP "+http.StatusText(status), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPut || r.URL.Path != "/v1/tests/t1/findings" || r.Header.Get("Authorization") != "Bearer made-up-write" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"findings":["a long list"],"summary":{"brief":"in short"},"problems":["a count"]}`)
				}))
				defer srv.Close()
				project, dir := t.TempDir(), filepath.Join(t.TempDir(), "a folder")
				for f, text := range map[string]string{
					filepath.Join(project, "sax", "findings.json"): "{}",
					filepath.Join(dir, "write.h"):                  "Authorization: Bearer made-up-write\n",
					filepath.Join(dir, "url"):                      srv.URL + "/v1/tests/t1\n",
					filepath.Join(dir, "src", "pack"):              "a clone's read-only file",
				} {
					if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(f, []byte(text), 0o400); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.Command("sh", "-c", skillCommand(t, "T=", "<your temp folder>", dir))
				cmd.Dir, cmd.Env = project, []string{"PATH=" + path, "HOME=" + project}
				b, _ := cmd.CombinedOutput()
				out := string(b)
				if !strings.Contains(out, "in short") || !strings.Contains(out, "a count") || strings.Contains(out, "a long list") {
					t.Errorf("it printed %q, want the answer without the findings", out)
				}
				if args, _ := os.ReadFile(log); strings.Contains(string(args), "made-up") {
					t.Errorf("the write token shows in curl's arguments:\n%s", args)
				}
				if _, err := os.Stat(dir); os.IsNotExist(err) != (status == 200) {
					t.Errorf("after HTTP %d the temp folder's state is %v", status, err)
				}
			})
		}
	}
}

// TestSkillAsksForFewApprovals: each approval has its own reason, local reads need none, and no command of the skill's
// main path forces a removal, which Codex asks about every time, inside its sandbox too.
func TestSkillAsksForFewApprovals(t *testing.T) {
	chdirRoot(t)
	skill := skillText(t, "skills/sax/SKILL.md")
	for _, want := range []string{
		"Ask for approval only when a command needs it,",
		"never an earlier command's",
		`run ` + "`sh \"$TMP/wait.sh\" all`" + ` once`,
		"so save no draft",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("the sax skill doesn't say %q", want)
		}
	}
	for _, f := range []string{"SKILL.md", "plan.md", "run.md", "results.md"} {
		if strings.Contains(skillText(t, "skills/sax/"+f), "rm -rf") {
			t.Errorf("skills/sax/%s forces a removal: use rm -r with </dev/null", f)
		}
	}
}
