package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
)

// agy's mcp_config.json keeps what's already in it, a top-level key that isn't an object
// included; an mcpServers that isn't an object is refused, not overwritten.
func TestWriteMCPKeepsTheFile(t *testing.T) {
	dir := t.TempDir()
	f := harness.Files{Home: filepath.Join(dir, "home"), Private: filepath.Join(dir, "mcp")}
	path := filepath.Join(f.Home, mcpConfig)
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(`{"version": 2, "mcpServers": {"old": {"command": "x"}}}`), 0o600)
	if _, err := writeMCP(f, []harness.MCPServer{{Name: "notes", Command: "notes"}}); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &got)
	servers, _ := got["mcpServers"].(map[string]any)
	if got["version"] != 2.0 || servers["old"] == nil || servers["notes"] == nil {
		t.Errorf("%s", b)
	}
	os.WriteFile(path, []byte(`{"mcpServers": ["x"]}`), 0o600)
	if _, err := writeMCP(f, []harness.MCPServer{{Name: "notes", Command: "notes"}}); err == nil || !strings.Contains(err.Error(), "isn't a JSON object") {
		t.Errorf("an mcpServers array: %v", err)
	}
}
