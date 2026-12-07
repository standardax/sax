package codex

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/conffmt"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
)

// writeMCP adds the servers to Codex's own config ($CODEX_HOME/config.toml in the run's home) as
// [mcp_servers.<name>] tables.
func writeMCP(f harness.Files, entries []harness.MCPServer) ([]sandbox.Mount, error) {
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "\n[mcp_servers.%s]\n", tomlKey(e.Name))
		if e.URL == "" {
			fmt.Fprintf(&b, "command = %s\nargs = %s\n", tomlString(e.Command), tomlArray(e.Args))
			continue
		}
		fmt.Fprintf(&b, "url = %s\n", tomlString(e.URL))
		if len(e.Header) > 0 {
			var kv []string
			for _, k := range slices.Sorted(maps.Keys(e.Header)) {
				kv = append(kv, tomlString(k)+" = "+tomlString(e.Header[k]))
			}
			fmt.Fprintf(&b, "http_headers = { %s }\n", strings.Join(kv, ", "))
		}
	}
	dir, err := f.HomePath(".codex")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if old, err := os.ReadFile(filepath.Join(dir, "config.toml")); err == nil {
		v, ok := conffmt.ParseFile("config.toml", old)
		if !ok {
			return nil, fmt.Errorf("Codex's config.toml in the run's home doesn't parse")
		}
		have, _ := v.(map[string]any)["mcp_servers"].(map[string]any)
		for _, e := range entries {
			if _, dup := have[e.Name]; dup {
				return nil, fmt.Errorf("Codex's config already names an MCP server %s", e.Name)
			}
		}
	}
	cf, err := os.OpenFile(filepath.Join(dir, "config.toml"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := cf.WriteString(b.String()); err != nil {
		cf.Close()
		return nil, err
	}
	return nil, cf.Close()
}

// tomlString is s as a TOML basic string (JSON's escapes are TOML's).
func tomlString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func tomlArray(ss []string) string {
	var q []string
	for _, s := range ss {
		q = append(q, tomlString(s))
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// tomlBare is a TOML bare key.
var tomlBare = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// tomlKey is name as a TOML key: bare when it may be, else quoted, so any name stays one key
// (never a dotted path or the end of a table header).
func tomlKey(name string) string {
	if tomlBare.MatchString(name) {
		return name
	}
	return tomlString(name)
}

// newSession is Codex's session for a run. Its rollout (its web reads, its model) is copied out of
// the sandbox after each turn, read confined and removed.
func newSession(env harness.SessionEnv) harness.Session {
	var noSearch Option
	if env.NoWebSearch {
		noSearch = NoWebSearch()
	}
	return New(env.Sandbox, env.Model, WorkDir(env.WorkDir), Prices(env.Prices),
		Rollouts(env.Sandbox.CopyOut, sandbox.AgentHome), noSearch)
}
