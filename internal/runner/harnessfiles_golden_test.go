package runner

import (
	"fmt"
	harnessapi "github.com/standardax/sax/internal/harness"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/sandbox"
)

// goldenEntries are the MCP servers the file goldens configure: a local one (the tap's command
// line), a streamable HTTP one and an SSE one, both with headers.
var goldenEntries = map[string]harnessapi.MCPServer{
	"stdio": {Name: "local", Command: sandbox.MCPTapPath, Args: []string{"--server", "local", "--", "python3", "/work/s.py"}},
	"http": {Name: "remote", URL: "https://mcp.example.test/mcp",
		Header: map[string]string{"Authorization": "Bearer PLACEHOLDER", "X-Plain": "yes"}},
	"sse": {Name: "events", URL: "https://mcp.example.test/sse", SSE: true, Header: map[string]string{"Authorization": "Bearer PLACEHOLDER"}},
}

// listTree is every directory and file under root, with its mode, and each file's content.
func listTree(t *testing.T, b *strings.Builder, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			fmt.Fprintf(b, "dir %s %04o\n", filepath.ToSlash(rel), info.Mode().Perm())
			return nil
		}
		c, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(b, "file %s %04o\n%s", filepath.ToSlash(rel), info.Mode().Perm(), c)
		if len(c) > 0 && c[len(c)-1] != '\n' {
			b.WriteString("\n(no newline at the end)\n")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// writeAll writes content at each of rels under root, as a run's home would hold it already.
func writeAll(t *testing.T, root string, rels []string, content func(rel string) string) {
	t.Helper()
	for _, rel := range rels {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content(rel)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// filesUnder are the files under root, slash-separated and relative to it.
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	return out
}

// What a run's home may already hold where a harness writes its configuration: another server and
// another setting (kept), the same server's name (refused), or a file that doesn't parse.
func otherServer(rel string) string {
	if strings.HasSuffix(rel, ".toml") {
		return "kept = true\n\n[mcp_servers.other]\ncommand = \"x\"\n"
	}
	return `{"kept": true, "mcpServers": {"other": {"command": "x"}}, "mcp": {"other": {"type": "local", "command": ["x"]}}, "skills": ["~/mine"], "network": {"other": 1}}` + "\n"
}

// otherObjects is otherServer with only objects at its top level, which agy's file must have.
func otherObjects(rel string) string {
	if strings.HasSuffix(rel, ".toml") {
		return otherServer(rel)
	}
	return `{"kept": {"a": 1}, "mcpServers": {"other": {"command": "x"}}, "mcp": {"other": {"type": "local", "command": ["x"]}}}` + "\n"
}

func sameServer(rel string) string {
	if strings.HasSuffix(rel, ".toml") {
		return "[mcp_servers.local]\ncommand = \"x\"\n"
	}
	return `{"mcpServers": {"local": {"command": "x"}}, "mcp": {"local": {"type": "local", "command": ["x"]}}}` + "\n"
}

func unparsable(rel string) string {
	if strings.HasSuffix(rel, ".toml") {
		return "[mcp_servers\n"
	}
	return "not json\n"
}

// TestHarnessFilesGolden: each harness's home and MCP writers write these files, with these modes,
// and give these mounts: for one stdio, one HTTP and one SSE server, fresh, beside what's there,
// twice, and refusing a name that's taken or a file that doesn't parse. A harness with no MCP
// writer refuses a run with servers.
func TestHarnessFilesGolden(t *testing.T) {
	var b strings.Builder
	for _, d := range harnessapi.All() {
		h := &harness{d}
		if h.WriteHome != nil {
			home := func(name string, before func(home string)) {
				dir := t.TempDir()
				if before != nil {
					before(dir)
				}
				fmt.Fprintf(&b, "== %s home %s\n", h.Name, name)
				if err := h.WriteHome(harnessapi.Files{Home: dir}); err != nil {
					fmt.Fprintf(&b, "error: %v\n", err)
				}
				listTree(t, &b, dir)
			}
			fresh := t.TempDir()
			if err := h.WriteHome(harnessapi.Files{Home: fresh}); err != nil {
				t.Fatalf("%s: %v", h.Name, err)
			}
			written := filesUnder(t, fresh)
			home("fresh", nil)
			home("twice", func(dir string) {
				if err := h.WriteHome(harnessapi.Files{Home: dir}); err != nil {
					t.Fatal(err)
				}
			})
			home("beside other settings", func(dir string) { writeAll(t, dir, written, otherServer) })
			home("over a file that doesn't parse", func(dir string) { writeAll(t, dir, written, unparsable) })
		}
		if h.WriteMCP == nil {
			r := &run{h: h, runDir: t.TempDir(), spec: Spec{Harness: h.Name, MCP: []MCPServerSpec{{Name: "local", Cmd: []string{"x"}}}}}
			_, err := r.setupMCP()
			fmt.Fprintf(&b, "== %s mcp\nerror: %v\n", h.Name, err)
			continue
		}
		mcpRun := func(name string, entries []string, before func(runDir string)) {
			dir := t.TempDir()
			// setupMCP makes the run folder's mcp/etc before the harness writes its configuration.
			if err := os.MkdirAll(filepath.Join(dir, "mcp", "etc"), 0o700); err != nil {
				t.Fatal(err)
			}
			if before != nil {
				before(dir)
			}
			var es []harnessapi.MCPServer
			for _, e := range entries {
				es = append(es, goldenEntries[e])
			}
			fmt.Fprintf(&b, "== %s mcp %s: %s\n", h.Name, name, strings.Join(entries, "+"))
			mounts, err := h.WriteMCP((&run{runDir: dir}).files(), es)
			if err != nil {
				fmt.Fprintf(&b, "error: %v\n", err)
			}
			for _, m := range mounts {
				rel, _ := filepath.Rel(dir, m.Host)
				fmt.Fprintf(&b, "mount %s -> %s read-only %v\n", filepath.ToSlash(rel), m.Container, m.ReadOnly)
			}
			listTree(t, &b, dir)
		}
		fresh := t.TempDir()
		if err := os.MkdirAll(filepath.Join(fresh, "mcp", "etc"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := h.WriteMCP((&run{runDir: fresh}).files(), []harnessapi.MCPServer{goldenEntries["stdio"], goldenEntries["http"]}); err != nil {
			t.Fatalf("%s: %v", h.Name, err)
		}
		var written []string // the harness's files in the run's home
		for _, f := range filesUnder(t, fresh) {
			if strings.HasPrefix(f, "home/") {
				written = append(written, f)
			}
		}
		mcpRun("fresh", []string{"stdio", "http"}, nil)
		mcpRun("fresh", []string{"sse"}, nil)
		mcpRun("beside another server", []string{"stdio", "http"}, func(dir string) { writeAll(t, dir, written, otherServer) })
		mcpRun("beside another server, objects only", []string{"stdio", "http"}, func(dir string) { writeAll(t, dir, written, otherObjects) })
		mcpRun("naming a server that's there", []string{"stdio", "http"}, func(dir string) { writeAll(t, dir, written, sameServer) })
		mcpRun("over a file that doesn't parse", []string{"stdio"}, func(dir string) { writeAll(t, dir, written, unparsable) })
	}
	checkGolden(t, "files.txt", []byte(b.String()))
}
