// mcp-auth: OAuth to a real MCP server, once, in the operator's browser, stored through a secret source.

package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/secrets"
)

// McpAuthDeps are what mcp-auth reaches outside itself; tests replace them.
type McpAuthDeps struct {
	Open     func(url string) error // the system browser; nil for openBrowser
	Http     *http.Client           // nil for mcpauth's default
	Resolver *secrets.Resolver      // nil for secrets.Default
	Local    func(host string) bool // plain-HTTP hosts allowed: only tests set it
	Getenv   func(string) string    // nil for os.Getenv
}

// McpAuthMain is `<suite> mcp-auth [flags] <server-url>`: it authorizes sax with an MCP server in
// the operator's browser and stores the token bundle at -out. It runs only on the operator's
// machine, by hand: never inside a run (a run that needs a new token stops and says to run this).
// It returns the exit code: 0 stored (or -h, its flags to w), 1 the authorization or the store
// failed, 2 a usage error or a refusal before the browser opens.
func McpAuthMain(ctx context.Context, w, ew io.Writer, args []string, d McpAuthDeps) int {
	fs := flag.NewFlagSet("mcp-auth", flag.ContinueOnError)
	fs.SetOutput(ew)
	out := fs.String("out", "", "where to store the token (required): op://vault/item/field, gcpsm://project/name, or a file outside every git repository (an absolute path or file:///path, written 0600)")
	scope := fs.String("scope", "", "the OAuth scope to ask for (default: the scopes the server's metadata lists)")
	clientID := fs.String("client-id", "", "a client the server knows: its ID, or the https URL of a client ID metadata document you host (redirect_uris http://127.0.0.1/callback); default: register one (dynamic client registration)")
	secretRef := fs.String("client-secret-env", "", "with -client-id, the registered client's secret: a variable or a secret reference, never the value")
	noBrowser := fs.Bool("no-browser", false, "print the authorization URL without opening the browser")
	timeout := fs.Duration("timeout", mcpauth.DefaultTimeout, "how long to wait for the browser to come back")
	if code, ok := parseFlagsTo(fs, args, w, ew); !ok {
		return code // 0 after -h (to w), 2 for a flag it doesn't take (why, to ew)
	}
	rest := fs.Args()
	// Flags after the URL are read too, unless "--" ended the flags: then everything after it is
	// an argument.
	if len(rest) > 0 && !endedByDashes(args, rest) {
		server := rest[0]
		if code, ok := parseFlagsTo(fs, rest[1:], w, ew); !ok {
			return code
		}
		rest = append([]string{server}, fs.Args()...)
	}
	getenv := d.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if getenv("SAX_RUN_ID") != "" {
		fmt.Fprintln(ew, "sax: mcp-auth runs on your machine, by hand, never inside a run")
		return 2
	}
	if len(rest) != 1 || *out == "" {
		fmt.Fprintln(ew, "sax: usage: mcp-auth -out <reference> [flags] <mcp-server-url>")
		return 2
	}
	ref, err := OutRef(*out, runtime.GOOS)
	if err != nil {
		fmt.Fprintf(ew, "sax: -out: %v\n", err)
		return 2
	}
	res := d.Resolver
	if res == nil {
		res = secrets.Default()
	}
	// Everything the store would refuse (a file's folder, a missing 1Password field or Secret
	// Manager secret, no sign-in) is refused now, before the browser opens, not after.
	if err := res.Preflight(ctx, ref); err != nil {
		fmt.Fprintf(ew, "sax: -out: %v\n", err)
		return 2
	}
	var secret string
	if *secretRef != "" {
		if *clientID == "" {
			fmt.Fprintln(ew, "sax: -client-secret-env needs -client-id")
			return 2
		}
		v, err := res.Get(ctx, *secretRef)
		if err == nil && v == "" {
			err = fmt.Errorf("%s is not set", secrets.Describe(*secretRef))
		}
		if err != nil {
			fmt.Fprintf(ew, "sax: -client-secret-env: %v\n", err)
			return 2
		}
		secret = v
	}
	open := d.Open
	if open == nil {
		open = openBrowser
	}
	b, err := mcpauth.Authorize(ctx, mcpauth.Options{
		Server: rest[0], Scope: *scope, ClientID: *clientID, ClientSecret: secret, Timeout: *timeout, HTTP: d.Http, Local: d.Local,
		Logf: func(f string, a ...any) { fmt.Fprintf(ew, "sax: "+f+"\n", a...) },
		Open: func(u string) error {
			fmt.Fprintf(ew, "sax: open this page to authorize sax (it waits %s):\n\n  %s\n\n", *timeout, u)
			if *noBrowser {
				return nil
			}
			if err := open(u); err != nil {
				fmt.Fprintf(ew, "sax: couldn't open the browser (%v): open the page yourself\n", err)
			}
			return nil
		},
	})
	if err != nil {
		fmt.Fprintf(ew, "sax: mcp-auth: %v\n", err)
		return 1
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := res.Write(wctx, ref, b.Marshal()); err != nil {
		fmt.Fprintf(ew, "sax: mcp-auth: storing the token: %v\n", err)
		return 1
	}
	exp := "no expiry"
	if !b.ExpiresAt.IsZero() {
		exp = "the access token expires " + b.ExpiresAt.Local().Format(time.RFC3339)
	}
	refresh := "with a refresh token: runs refresh it"
	if b.RefreshToken == "" {
		refresh = "without a refresh token: run mcp-auth again when it expires"
	}
	fmt.Fprintf(w, "Stored the token for %s in %s (%s; %s).\nDeclare it as the server's credential:\n\n", b.Resource, ref, exp, refresh)
	fmt.Fprintf(w, "\tcred := sax.Credential{Name: %q, Flow: sax.MCPOAuth{}, Secrets: map[string]string{\"token\": %q}}\n", CredName(b.Resource), ref)
	fmt.Fprintf(w, "\tsax.MCPServer{Name: %q, URL: %q, Credential: &cred,\n\t\tHeader: map[string]string{\"Authorization\": \"Bearer {{.token}}\"}}\n", CredName(b.Resource), b.Resource)
	return 0
}

// endedByDashes reports whether the flags in args ended at a "--", leaving rest after it.
func endedByDashes(args, rest []string) bool {
	i := len(args) - len(rest) - 1
	return i >= 0 && args[i] == "--"
}

// OutRef is -out as a secret reference: an absolute path becomes a file reference. File references
// are Unix only, so on Windows a path is refused saying so, not as a malformed reference.
func OutRef(out, goos string) (string, error) {
	if goos == "windows" && (len(out) >= 3 && out[1] == ':' && (out[2] == '\\' || out[2] == '/') || strings.HasPrefix(out, `\\`)) {
		return "", fmt.Errorf("%s: file references are Unix only; store the token in 1Password (op://) or Secret Manager (gcpsm://)", out)
	}
	if filepath.IsAbs(out) {
		return "file://" + filepath.Clean(out), nil
	}
	if !strings.Contains(out, "://") && strings.ContainsAny(out, `/.\`) {
		// A relative path: neither a variable name nor a reference.
		return "", fmt.Errorf("-out %s: give a file as an absolute path, or a variable name or secret reference", out)
	}
	return out, nil
}

// secondLevel are labels that, below a country's code, belong to the public suffix (co.uk,
// com.au), not to the name.
var secondLevel = map[string]bool{"co": true, "com": true, "net": true, "org": true, "gov": true, "edu": true, "ac": true, "or": true, "ne": true, "go": true}

// CredName is a name for a server's credential: its host's name, the label before the public
// suffix (trackwell in mcp.trackwell.example, example in mcp.example.co.uk), or a one-label host.
func CredName(resource string) string {
	h := resource
	if i := strings.Index(h, "://"); i >= 0 {
		h = h[i+3:]
	}
	h, _, _ = strings.Cut(h, "/")
	h, _, _ = strings.Cut(h, ":")
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return labels[0]
	}
	labels = labels[:len(labels)-1] // the top-level domain
	if len(labels) > 1 && len(labels[len(labels)-1]) <= 3 && secondLevel[labels[len(labels)-1]] {
		labels = labels[:len(labels)-1]
	}
	return labels[len(labels)-1]
}

// openBrowser opens a URL in the system browser.
func openBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reaped when it exits, not left a zombie until mcp-auth does
	return nil
}
