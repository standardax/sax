package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The relay's first act is to turn off goroutine dumps: the agent can SIGQUIT it.
func TestTracebackOff(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "main" {
			call, ok := fd.Body.List[0].(*ast.ExprStmt)
			if ok {
				if c, ok := call.X.(*ast.CallExpr); ok && len(c.Args) == 1 {
					if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "SetTraceback" {
						if l, ok := c.Args[0].(*ast.BasicLit); ok && l.Value == `"none"` {
							return
						}
					}
				}
			}
		}
	}
	t.Error(`main doesn't start with debug.SetTraceback("none")`)
}

// The relay never runs a server in the agent's container: a configuration that gives the server
// no sidecar address (an older runner's, with its environment and guards) is refused, and the
// command it was given never starts.
func TestRelayOnlyToASidecar(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "relay.json")
	marker := filepath.Join(dir, "started")
	for _, c := range []string{
		`{"servers":{"notes":{"env":{"NOTES_KEY":"x"},"proxy_user":"mcp-notes","proxy_password":"pw","guards":[]}}}`,
		`{"servers":{"notes":{"addr":""}}}`,
		`{"servers":{}}`,
	} {
		if err := os.WriteFile(cfg, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
		code, err := run("notes", cfg, []string{"/bin/sh", "-c", "touch " + marker})
		if code == 0 || err == nil || !strings.Contains(err.Error(), `no MCP server "notes"`) {
			t.Errorf("%s: %d %v", c, code, err)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s: the server's command ran in the agent's container", c)
		}
	}
}
