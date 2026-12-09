package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/secrets"
)

// The flows a credential may have (proxy.Config's).
const (
	FlowStatic            = proxy.FlowStatic
	FlowClientCredentials = proxy.FlowClientCredentials
	FlowSigning           = proxy.FlowSigning
)

// CredentialSpec is a credential of the world, as plain data (sax's Credential).
type CredentialSpec struct {
	Name string
	// Flow is FlowStatic, FlowClientCredentials or FlowSigning; anything else is refused when the
	// sandbox starts.
	Flow       string
	TokenURL   *pattern.Spec // client_credentials only
	PassTokens bool          // client_credentials only: the agent gets the real tokens
	Scope      []pattern.Spec
	// Secrets name, per part, the environment variable holding its real value.
	Secrets map[string]string
	// AgentEnv names, per part, the agent's variable holding its placeholder (a Signing
	// credential's real value).
	AgentEnv map[string]string
	// AgentTemplate builds further agent variables from parts, for values the agent gets whole:
	// "DATABASE_URL": "postgresql://app:{{.password}}@db.example.com/app". Each {{.part}} becomes
	// the part's placeholder (a Signing credential's real value); the rest is as written.
	AgentTemplate map[string]string
	// PlaceholderLike gives, per part, an example a placeholder is shaped like, in place of the
	// real value, keeping the example's whole type prefix (standin.For).
	PlaceholderLike map[string]string
	// Account is the test account the person signs in with for an auth_code or device_code flow;
	// Scopes, for auth_code, are the scopes it approves (none: whatever is asked).
	Account *AccountSpec
	Scopes  []string
	// OnlyFrom, when set, are the only sources the proxy swaps the real values for ("mcp:<name>":
	// a local MCP server's credential the agent itself is never given).
	OnlyFrom []string
	// Placement names, per part, where the proxy swaps its placeholder ("header:Authorization",
	// "basic:user", "query:api_key", "body:api_key"), and nowhere else (proxy.Part.Placement).
	Placement map[string][]string
}

// shieldOnly reports whether a static credential gives the agent nothing and declares no
// placement: its parts (set by Setup.Issue) are only redacted and shielded, never swapped.
func (c CredentialSpec) shieldOnly() bool {
	return (c.Flow == "" || c.Flow == FlowStatic) && len(c.Secrets) == 0 && len(c.AgentEnv) == 0 &&
		len(c.AgentTemplate) == 0 && len(c.Placement) == 0
}

// harnessPlacement is where the harness's key goes: the headers model APIs read a key from
// (Authorization's bearer: OpenAI, compatible APIs, Cursor's exchange; X-Api-Key: Anthropic;
// X-Goog-Api-Key: Gemini).
var harnessPlacement = []string{"header:Authorization", "header:X-Api-Key", "header:X-Goog-Api-Key"}

// credRun is a credential in a run: its real values and placeholders, by part.
type credRun struct {
	c        CredentialSpec
	real, ph map[string]string
	// oauth is an MCP OAuth credential's bundle (mcpoauth.go), and hidden its secrets beyond the
	// part (the refresh token, the client secret), redacted like the parts.
	oauth   *mcpauth.Bundle
	hidden  map[string]string
	headers []string // the headers an MCP OAuth token goes in (the servers' configured keys)
}

// secretStore is every real value a run knows: credentials' parts, the harness's key, and the
// real tokens the proxy handed the agent (PassTokens), read from its passed-tokens file. Each
// redactor and Workspace.Secrets' needles come from it.
type secretStore struct {
	creds   map[string]*credRun
	harness *credRun
	// accounts are the person's test accounts' real values, by account and part.
	accounts map[string]map[string]string

	// formats are the suite's registered secret formats and not_secrets. builtins redacts the
	// built-in formats too (URIs' passwords among them): a run's and a saved run's redaction, not a
	// manifest's.
	formats  detect.Config
	builtins bool

	mu        sync.Mutex
	passed    []proxy.Passed
	passedErr string   // why the passed-tokens list couldn't be read, if it couldn't
	issued    []string // the substitutes the proxy issued, which the record keeps
	keep      []string // further placeholders a saved run's record names (SavedRedactor)
}

// redactor replaces every real value the run knows (credentials' parts, the harness's key, the
// real tokens a PassTokens credential handed the agent, and the secrets the agent obtained itself
// that the proxy learned, listed with them), in every form internal/redact knows, with a marker
// naming the credential and part ("[redacted obtained/password]" for an obtained one). The agent
// may legitimately hold a Signing credential's real value, a passed token or what it obtained, so
// they can appear in transcripts, command output, replies and the workspace; the run folder must
// not keep them. With builtins it also replaces a secret slot's value ("[redacted slot/<name>]": detect.Slots, with
// the credentials' placements as slots). It also replaces matches of the built-in secret formats (with builtins) and the
// suite's registered ones ("[redacted format/<name>]"), placeholders and substitutes left alone.
func (s *secretStore) redactor() *redact.Redactor {
	var sets []redact.Set
	add := func(name string, cr *credRun) {
		var set redact.Set
		for _, part := range sortedKeys(cr.real) {
			set = append(set, redact.Secret{Value: cr.real[part], To: redact.Marker(name, part)})
		}
		sets = append(sets, set)
		for _, part := range sortedKeys(cr.hidden) {
			sets = append(sets, redact.Set{{Value: cr.hidden[part], To: redact.Marker(name, part)}})
		}
	}
	for _, name := range sortedKeys(s.creds) {
		add(name, s.creds[name])
	}
	if s.harness != nil {
		add("harness", s.harness)
	}
	for _, name := range sortedKeys(s.accounts) {
		var set redact.Set
		for _, part := range sortedKeys(s.accounts[name]) {
			set = append(set, redact.Secret{Value: s.accounts[name][part], To: redact.Marker(accountMarker(name), part)})
		}
		sets = append(sets, set)
	}
	s.mu.Lock()
	for _, p := range s.passed {
		// A secret the agent obtained is the agent's to choose: it never rewrites a URL's scheme,
		// host or path, nor a name (redact.Secret.Learned).
		sets = append(sets, redact.Set{{Value: p.Real, To: redact.Marker(p.Credential, p.Field), Learned: p.Credential == proxy.ObtainedCredential}})
	}
	keep := append(append([]string(nil), s.issued...), s.keep...)
	s.mu.Unlock()
	for _, cr := range s.creds {
		for _, ph := range cr.ph {
			keep = append(keep, ph)
		}
	}
	if s.harness != nil {
		for _, ph := range s.harness.ph {
			keep = append(keep, ph)
		}
	}
	var slots *detect.Slots
	if s.builtins {
		slots = s.formats.Slots(s.placements())
	}
	return redact.New(sets, redact.Options{Formats: s.builtins, Registered: s.formats.Detector(),
		NotSecrets: s.formats.NotSecretPatterns(), Slots: slots, Keep: keep})
}

// placements are where the run's credentials and the harness's key go ("header:X-Api-Key", "query:key"): secret
// slots whatever their names.
func (s *secretStore) placements() []string {
	var out []string
	for _, name := range sortedKeys(s.creds) {
		for _, part := range sortedKeys(s.creds[name].c.Placement) {
			out = append(out, s.creds[name].c.Placement[part]...)
		}
	}
	if s.harness != nil {
		for _, part := range sortedKeys(s.harness.c.Placement) {
			out = append(out, s.harness.c.Placement[part]...)
		}
	}
	return out
}

// obtained reports whether the proxy listed secrets the agent obtained itself.
func (s *secretStore) obtained() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.passed {
		if p.Credential == proxy.ObtainedCredential {
			return true
		}
	}
	return false
}

// setIssued notes the substitutes the proxy issued so far, which redaction leaves alone.
func (s *secretStore) setIssued(issued []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issued = append([]string(nil), issued...)
}

// values are the real values, for Workspace.Secrets and the judge's bundle; never printed.
func (s *secretStore) values() []string {
	var out []string
	for _, cr := range s.creds {
		for _, v := range cr.real {
			out = append(out, v)
		}
		for _, v := range cr.hidden {
			out = append(out, v)
		}
	}
	if s.harness != nil {
		for _, v := range s.harness.real {
			out = append(out, v)
		}
	}
	for _, parts := range s.accounts {
		for _, v := range parts {
			out = append(out, v)
		}
	}
	s.mu.Lock()
	for _, p := range s.passed {
		out = append(out, p.Real)
	}
	s.mu.Unlock()
	return out
}

// redactBytes is b redacted, in a new slice (nil stays nil).
func redactBytes(red *redact.Redactor, b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte(nil), red.Bytes(b)...)
}

// passedPath is where the proxy lists the real tokens it handed the agent (PassTokens).
func passedPath(runDir string) string {
	return filepath.Join(runDir, "proxy", "out", proxy.PassedFile)
}

// readPassed adds the real tokens the proxy has handed the agent so far to what the run redacts,
// from the run folder (a saved run, or a test's stand-in).
func (s *secretStore) readPassed(runDir string) {
	s.addPassed(os.ReadFile(passedPath(runDir)))
}

// addPassed adds the tokens of a passed-tokens list read with err (fs.ErrNotExist: none yet).
func (s *secretStore) addPassed(b []byte, err error) {
	if errors.Is(err, fs.ErrNotExist) {
		return // no PassTokens credential has been handed a token
	}
	var ps []proxy.Passed
	if err == nil {
		err = json.Unmarshal(b, &ps)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		// The proxy writes it atomically, so this shouldn't happen; if it does, a token the agent
		// was given may go unredacted, and the run says so.
		if s.passedErr == "" {
			s.passedErr = err.Error()
		}
		return
	}
	for _, p := range ps {
		known := false
		for _, q := range s.passed {
			known = known || q.Real == p.Real
		}
		if !known && p.Real != "" {
			s.passed = append(s.passed, p)
		}
	}
}

// SavedRedactor is what a saved run's later steps (sax judge) redact (with the suite's
// registered secret formats, the built-in ones when it has a run folder, and the placeholders and substitutes its
// record.json names left alone), and the values
// Workspace.Secrets looks for: the credentials' values (their Secrets, resolved through res; nil
// reads the environment only and asks no secret manager), the person's test accounts' (World.Person's
// and the credentials' flow accounts; person may be nil), the values of keyRefs (the judge's keys),
// and the real tokens in the proxy's passed-tokens list if it survived in runDir ("" for none). A
// source that couldn't be asked is an error, with the redactor of what could be resolved.
func SavedRedactor(ctx context.Context, creds []CredentialSpec, person *PersonSpec, runDir string, res *secrets.Resolver, formats detect.Config, keyRefs ...string) (*redact.Redactor, []string, error) {
	if res == nil {
		res = secrets.EnvOnly()
	}
	var refs []string
	for _, c := range creds {
		for _, part := range sortedKeys(c.Secrets) {
			refs = append(refs, c.Secrets[part])
		}
	}
	accounts, aerr := (&run{spec: Spec{Credentials: creds, Person: person}}).accountSpecs()
	for _, a := range accounts {
		for _, part := range sortedKeys(a.Secrets) {
			refs = append(refs, a.Secrets[part])
		}
	}
	refs = append(refs, keyRefs...)
	vals, err := res.Resolve(ctx, refs)
	if err != nil {
		// Redact what the environment has, at least.
		vals, _ = secrets.EnvOnly().Resolve(ctx, refs)
		err = fmt.Errorf("reading the case's secrets to redact them: %w", err)
	}
	s := &secretStore{creds: map[string]*credRun{}, formats: formats, builtins: runDir != ""}
	if runDir != "" {
		// The placeholders and substitutes the saved record names stay, as in the run.
		var saved struct {
			Placeholders map[string]string `json:"placeholders"`
			Issued       []string          `json:"issued"`
		}
		if b, err := os.ReadFile(filepath.Join(runDir, "record.json")); err == nil && json.Unmarshal(b, &saved) == nil {
			for _, ph := range saved.Placeholders {
				s.keep = append(s.keep, ph)
			}
			s.keep = append(s.keep, saved.Issued...)
		}
	}
	for _, c := range creds {
		run := &credRun{c: c, real: map[string]string{}}
		for part, ref := range c.Secrets {
			if v := vals[ref]; v != "" {
				run.real[part] = v
			}
		}
		if c.Flow == FlowMCPOAuth {
			// The bundle's tokens and client secret, each redacted on its own (as stored now: what
			// the run rotated is in its own redaction already).
			bundle := run.real[MCPOAuthPart]
			run.real = map[string]string{}
			if b, err := mcpauth.ParseBundle(bundle, func(string) bool { return true }); err == nil {
				run.real[MCPOAuthPart] = b.AccessToken
				run.hidden = map[string]string{"refresh_token": b.RefreshToken, "client_secret": b.ClientSecret}
				for k, v := range run.hidden {
					if v == "" {
						delete(run.hidden, k)
					}
				}
			} else if bundle != "" {
				run.hidden = map[string]string{"bundle": bundle}
			}
		}
		s.creds[c.Name] = run
	}
	keys := map[string]string{}
	for i, ref := range keyRefs {
		if v := vals[ref]; v != "" {
			keys[fmt.Sprintf("key%d", i)] = v
		}
	}
	if len(keys) == 1 {
		keys = map[string]string{"key": keys["key0"]}
	}
	if len(keys) > 0 {
		s.harness = &credRun{real: keys}
	}
	for _, a := range accounts {
		for part, ref := range a.Secrets {
			if v := vals[ref]; v != "" {
				if s.accounts == nil {
					s.accounts = map[string]map[string]string{}
				}
				if s.accounts[a.Name] == nil {
					s.accounts[a.Name] = map[string]string{}
				}
				s.accounts[a.Name][part] = v
			}
		}
	}
	if runDir != "" {
		s.readPassed(runDir)
	}
	if err == nil && aerr != nil {
		err = fmt.Errorf("reading the person's accounts to redact them: %w", aerr)
	}
	return s.redactor(), s.values(), err
}

// WriteRedactedJSON writes v as indented JSON, redacted, readable only by the owner, and reads
// the redacted JSON back into out (when not nil). v is redacted as a value (redactValue): every
// string field as text and every []byte (a record's bodies, arguments and results, base64 in the
// JSON) as bytes, so a rule (a KeyPattern) never cuts into an encoding, a field's name or a time;
// the values' forms are then replaced once more in the JSON itself. The file is replaced whole: written
// to a temporary file in the same folder, then renamed into place (a read-only file or a symlink at
// path is replaced, never written through), so on an error the file at path is left as it was and
// out too.
func WriteRedactedJSON[T any](red *redact.Redactor, path string, v any, out *T) error {
	b, err := redactedJSON(red, v, true)
	if err != nil {
		return err
	}
	var x T
	if out != nil {
		if err := json.Unmarshal(b, &x); err != nil {
			return err
		}
	}
	if err := replaceFile(path, b); err != nil {
		return err
	}
	if out != nil {
		*out = x // only what was saved is returned as saved
	}
	return nil
}

// replaceFile replaces path with b, readable only by the owner, through a temporary file in the
// same folder renamed into place; on an error the temporary file is removed and path is untouched.
func replaceFile(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
