package saxconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax"
)

// withWorld is base with a world (and, in extra, more top-level keys) on its case.
func withWorld(world, extra string) []byte {
	s := strings.Replace(base, "CHECKS", `[{"require": {"as": "made", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}]`, 1)
	s = strings.Replace(s, `"id": "use/note",`, `"id": "use/note", "world": `+world+`,`, 1)
	return []byte(strings.Replace(s, `"cases"`, extra+`"cases"`, 1))
}

// Paths a config names are inside its folder: no absolute path, no "..", so a config can't copy
// the host's files into the agent's container.
func TestPathsStayInTheConfigFolder(t *testing.T) {
	for _, bad := range []struct{ world, extra, path string }{
		{`{"repo": "/etc"}`, "", "/cases/0/world/repo"},
		{`{"repo": "../outside"}`, "", "/cases/0/world/repo"},
		{`{"setup_files": "a/../../b"}`, "", "/cases/0/world/setup_files"},
		{`{"skills": [{"name": "x", "dir": "/root/.ssh"}]}`, "", "/cases/0/world/skills/0/dir"},
		{`{}`, `"reference_lib": "../../etc", `, "/reference_lib"},
	} {
		_, err := Parse(withWorld(bad.world, bad.extra), "/suite/vendor.json", nil)
		if err == nil || !strings.Contains(err.Error(), bad.path) || !strings.Contains(err.Error(), "inside") {
			t.Errorf("%s %s: %v", bad.world, bad.extra, err)
		}
	}
	if _, err := Parse(withWorld(`{"repo": "repos/app", "skills": [{"name": "x", "dir": "skills/x"}]}`, `"reference_lib": "lib", `), "/suite/vendor.json", nil); err != nil {
		t.Errorf("paths inside: %v", err)
	}
}

// A path inside the folder that is a symlink out of it is refused, when the config is opened
// from its folder.
func TestPathSymlinkOut(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "repo")); err != nil {
		t.Skip(err)
	}
	p := filepath.Join(dir, "vendor.json")
	if err := os.WriteFile(p, withWorld(`{"repo": "repo"}`, ""), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, nil); err == nil || !strings.Contains(err.Error(), "/cases/0/world/repo") {
		t.Errorf("a symlink out: %v", err)
	}
	// Refused the same when the link's target doesn't exist: the answer says nothing of the host.
	dir = t.TempDir()
	if err := os.Symlink(filepath.Join(t.TempDir(), "no-such-folder"), filepath.Join(dir, "repo")); err != nil {
		t.Skip(err)
	}
	p = filepath.Join(dir, "vendor.json")
	if err := os.WriteFile(p, withWorld(`{"repo": "repo"}`, ""), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, nil); err == nil || !strings.Contains(err.Error(), "/cases/0/world/repo") {
		t.Errorf("a symlink out to nothing: %v", err)
	}
	// And when the link is relative.
	dir = t.TempDir()
	if err := os.Symlink("../no-such-folder", filepath.Join(dir, "repo")); err != nil {
		t.Skip(err)
	}
	p = filepath.Join(dir, "vendor.json")
	if err := os.WriteFile(p, withWorld(`{"repo": "repo"}`, ""), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, nil); err == nil || !strings.Contains(err.Error(), "/cases/0/world/repo") {
		t.Errorf("a relative symlink out to nothing: %v", err)
	}
}

// A git repository is cloned over https only, with no user or password in its URL.
func TestRepoGitHTTPSOnly(t *testing.T) {
	const ref = "0123456789abcdef0123456789abcdef01234567"
	for _, u := range []string{"file:///etc", "/srv/repo", "ssh://git@github.com/a/b", "http://github.com/a/b", "https://user:pw@github.com/a/b"} {
		if _, err := Parse(withWorld(`{"repo_git": {"url": "`+u+`", "ref": "`+ref+`"}}`, ""), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), "repo_git") {
			t.Errorf("%s: %v", u, err)
		}
	}
	if _, err := Parse(withWorld(`{"repo_git": {"url": "https://github.com/a/b", "ref": "`+ref+`"}}`, ""), "/suite/vendor.json", nil); err != nil {
		t.Errorf("https: %v", err)
	}
}

// A remote MCP server is https; a credential an MCP server names isn't given to the agent by
// default (world.credentials names it to give it), so a local server's key stays the server's.
func TestMCPServers(t *testing.T) {
	const creds = `"credentials": [
    {"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"}, "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]},
    {"name": "acme-mcp", "secrets": {"key": "ACME_MCP_KEY"}, "agent_env": {"key": "ACME_MCP_KEY"}}],`
	b := []byte(strings.Replace(string(withWorld(`{"mcp": [{"name": "notes", "cmd": ["notes-mcp"], "credential": "acme-mcp"}]}`, "")),
		`"credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],`, creds, 1))
	c, err := Parse(b, "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	for _, cr := range cs.World.Credentials {
		if cr.Name == "acme-mcp" {
			t.Errorf("the MCP server's credential is given to the agent by default: %v", cs.World.Credentials)
		}
	}
	if _, err := Parse(withWorld(`{"mcp": [{"name": "notes", "url": "http://mcp.notes.example/mcp"}]}`, ""), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("http MCP: %v", err)
	}
}

// Drive follow-ups ask, hand over credentials and wait; grading takes fresh placeholders; a judge
// takes examples from the config's tests.
func TestDriveGradeJudgeForms(t *testing.T) {
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"as": "made", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}},
      {"require": {"judge": "The reply names the note.", "examples": {"pass": ["one note"], "fail": ["nothing"]}, "role": "advise"}}]`, 1)
	cfg = strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note",
    "drive": {"start": {"give": []}, "then": [
      {"if": {"asked": "last"}, "handover": ["acme"], "wait_seconds": 5, "ask": "Which notebook?", "name": "which"}]},
    "grade": [{"name": "check", "command": ["true"], "credentials": ["acme"], "fresh_placeholders": true}],`, 1)
	cfg = strings.Replace(cfg, `"cases"`, `"tests": [
    {"name": "one note", "case": "use/note", "record": {"requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201}]}, "judge": "pass", "expect": {"passed": true}},
    {"name": "nothing", "case": "use/note", "record": {}, "expect": {"passed": false}}],
  "cases"`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Case("use/note"); !ok {
		t.Fatal("no case")
	}
	if _, err := Parse([]byte(strings.Replace(cfg, `"fail": ["nothing"]`, `"fail": ["no such test"]`, 1)), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), "no such test") {
		t.Errorf("an example naming no test: %v", err)
	}
	_ = sax.Proof(nil)
}

// A guard test can be a tool call, for a tool guard.
func TestToolGuardTests(t *testing.T) {
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"as": "made", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}]`, 1)
	cfg = strings.Replace(cfg, `"cases"`, `"guards": [{"name": "no forced deletes", "tool": {"server": "notes", "tools": ["delete_note"], "when_arg": {"force": {"eq": true}}}}],
  "guard_tests": [
    {"name": "a forced delete is blocked", "guard": "no forced deletes", "tool_call": {"server": "notes", "tool": "delete_note", "args": "{\"force\": true}"}, "blocks": true},
    {"name": "a plain delete isn't", "guard": "no forced deletes", "tool_call": {"server": "notes", "tool": "delete_note", "args": "{}"}, "blocks": false}],
  "cases"`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res := c.RunGuardTests()
	if len(res) != 2 {
		t.Fatalf("%d results", len(res))
	}
	for _, r := range res {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %v", r.Name, r.Failures)
		}
	}
}
