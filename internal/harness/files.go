package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/sandbox"
)

// Reference is the name a reference run's record gives its harness: the case's Reference scripts
// play its turns (Spec.Reference), not an agent.
const Reference = "reference"

// Files are where a harness writes its configuration before the sandbox starts: Home is the run's
// copy of the agent's home (mounted as it), Private a folder of the run's whose files the harness
// mounts read-only (removed when the run stops). Model is the run's model as sax names it
// (provider/model for OpenCode and Pi), and ProviderURL a compatible provider's base URL
// (-provider-url), for a harness whose configuration names its model's provider.
type Files struct{ Home, Private, Model, ProviderURL string }

// HomePath is rel (slash-separated) under the home; an error for a path that leaves it.
func (f Files) HomePath(rel string) (string, error) { return under(f.Home, rel) }

// PrivatePath is rel (slash-separated) under the private folder; an error for a path that leaves
// it.
func (f Files) PrivatePath(rel string) (string, error) { return under(f.Private, rel) }

// under is rel under root, cleaned, refused when it's absolute or leaves root. The check is on the
// path, not the filesystem: the writers run before the sandbox starts, in the run's own fresh
// folders, which hold no link the agent could have made.
func under(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(filepath.FromSlash(rel)) {
		return "", fmt.Errorf("%q isn't a path inside the run's folder", rel)
	}
	p, base := filepath.Join(root, filepath.FromSlash(rel)), filepath.Clean(root)
	if p == base || !strings.HasPrefix(p, base+string(filepath.Separator)) {
		return "", fmt.Errorf("%q isn't a path inside the run's folder", rel)
	}
	return p, nil
}

// ReadJSON reads a JSON object from rel under the home, or an empty one when there's no file.
func (f Files) ReadJSON(rel string) (map[string]any, error) {
	path, err := f.HomePath(rel)
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %v", filepath.Base(path), err)
	}
	if cfg == nil { // the file is null
		return nil, fmt.Errorf("%s: not a JSON object", filepath.Base(path))
	}
	return cfg, nil
}

// WriteJSON writes v, indented, to rel under the home, making its folders.
func (f Files) WriteJSON(rel string, v any) error {
	path, err := f.HomePath(rel)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// WriteSecret writes data to rel under the home, readable by its owner alone (0600, its folders
// 0700 when made): a file that holds the harness's key (WriteKey). A file already there, written
// by WriteHome or WriteJSON, is made 0600 too.
func (f Files) WriteSecret(rel string, data []byte) error {
	path, err := f.HomePath(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Only a regular file is written over: never through a link, out of the home.
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("%s in the run's home isn't a regular file", rel)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// WriteSecretJSON writes v, indented, to rel under the home as WriteSecret does.
func (f Files) WriteSecretJSON(rel string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return f.WriteSecret(rel, append(b, '\n'))
}

// Object is cfg[key] as an object, made if it's missing.
func Object(cfg map[string]any, key string) (map[string]any, error) {
	switch v := cfg[key].(type) {
	case nil:
		m := map[string]any{}
		cfg[key] = m
		return m, nil
	case map[string]any:
		return v, nil
	}
	return nil, fmt.Errorf("%q isn't an object", key)
}

// MergeMCP adds entries, in order, to servers, a harness's mcpServers object: a local server as
// {"command", "args"}, a remote one as {urlKey, "headers"} (headers only when it has any). A name
// servers already holds is refused (who's file, in the message), as is an SSE server for a harness
// that doesn't speak it (!sse). On an error, servers may hold the entries before it: the caller
// writes nothing.
func MergeMCP(servers map[string]any, entries []MCPServer, who, file, urlKey string, sse bool) error {
	for _, e := range entries {
		if _, dup := servers[e.Name]; dup {
			return fmt.Errorf("%s's %s already names an MCP server %s", who, file, e.Name)
		}
		switch {
		case e.URL == "":
			servers[e.Name] = map[string]any{"command": e.Command, "args": e.Args}
		case e.SSE && !sse:
			return fmt.Errorf("MCP server %s: %s speaks stdio and streamable HTTP, not SSE", e.Name, who)
		default:
			s := map[string]any{urlKey: e.URL}
			if len(e.Header) > 0 {
				s["headers"] = e.Header
			}
			servers[e.Name] = s
		}
	}
	return nil
}

// MCPServer is one of the world's MCP servers as a harness's configuration names it: a remote URL
// (SSE when it speaks the older transport), its headers rendered with the credential's
// placeholders, or the tap's command line wrapping a local server.
type MCPServer struct {
	Name    string
	URL     string
	SSE     bool
	Header  map[string]string
	Command string
	Args    []string
}

// SessionEnv is what a harness's session is made with.
type SessionEnv struct {
	Sandbox     sandbox.Instance       // where its turns run
	Model, Name string                 // its CLI's model (Def.CLIModel) and sax's name for it
	WorkDir     string                 // the agent's working folder in the sandbox
	Prices      map[string]price.Price // the run's price table
	MCP         []MCPServer            // the world's servers, as WriteMCP was given them
	NoWebSearch bool                   // its own web search off, where it can be
	// Key is the run's harness key (its placeholder) for a harness that takes it on its own
	// command line (Def.KeyOnCommandLine); "" otherwise.
	Key string
	// ToolModel is a model provider's tool model, its key resolved on the host (the chat
	// harness's).
	ToolModel func(provider, model string) (llm.ToolModel, error)
	// ProviderRefused reads the proxy's record now: 429 or 529 when the last of the harness's
	// model calls since since (the host's clock) was refused so by its model provider, else 0. A
	// harness whose CLI retries a refused call on its own may end the turn on it. Nil without a
	// proxy.
	ProviderRefused func(ctx context.Context, since time.Time) int
	// ProviderWait is how long, in wall-clock time, the proxy has held the harness's model calls
	// since since (the host's clock) because their provider refused them (429 or 503): waits still
	// going are counted to their planned end. Nil without a proxy.
	ProviderWait func(ctx context.Context, since time.Time) time.Duration
	// Deadline is the run's time limit as it stands now: the turn's context's deadline is the most
	// it can be extended to (for the provider's waits), this the limit itself. A harness that sets
	// its own time limit for a turn reads it here. Nil, or false, when there's none.
	Deadline func(ctx context.Context) (time.Time, bool)
}

// Failed is a session that couldn't be made: every turn fails with err.
func Failed(err error) Session { return failed{err} }

type failed struct{ err error }

func (f failed) Turn(context.Context, string, string) (TurnResult, error) { return TurnResult{}, f.err }
func (failed) Close()                                                     {}
