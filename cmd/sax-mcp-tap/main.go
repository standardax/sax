// Command sax-mcp-tap is a local MCP server's relay in the agent's container. The agent's MCP
// client starts it in place of the server (the runner writes each harness's MCP configuration
// that way):
//
//	sax-mcp-tap --server <name> [--config /etc/mcp-relay/relay.json] -- <cmd> <args>...
//
// The server runs in a sidecar of its own (mcp-<name>:7300, as the configuration names it), not
// here: the relay only carries the stdio session to mcp-host there over the relay's framed
// protocol (internal/mcp's Relay). mcp-host runs, guards and records the server; nothing of the
// server (its environment, proxy user, guards or record) is in the agent's container. A server
// the configuration gives no sidecar address is refused: nothing runs here.
//
// The chat harness, whose client runs on the host, also reaches remote servers through it:
//
//	sax-mcp-tap --server <name> --remote <url> [--header 'Name: value']...
//
// relays the stdio session to the server's URL (internal/mcp's Bridge) from inside the container,
// so the request goes through the run's proxy, which records and guards it as any client's; the
// relay records nothing for a remote server.
//
// In the sidecar the same binary is mcp-host:
//
//	mcp-host serve      wait on the control socket for init, then take the relay's connections
//	mcp-host init       read the server's configuration, the CA and the workspace (a tar) on stdin
//	mcp-host records    print the sessions' records (internal/mcp's WriteHostRecords)
//	mcp-host stop       end every server, after which the records are complete
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/mcp"
)

// progName is what the tap calls itself in its messages, which the agent may see: the name it
// has in the agent's container (sandbox.MCPTapPath), not sax's.
const progName = "mcp-relay"

func main() {
	// It runs as the agent's user, who can SIGQUIT it: a goroutine dump would name sax's packages.
	debug.SetTraceback("none")
	if len(os.Args) == 2 {
		if code, ok := hostMode(os.Args[1]); ok {
			os.Exit(code)
		}
	}
	fs := flag.NewFlagSet(progName, flag.ContinueOnError)
	server := fs.String("server", "", "the server's name in the world")
	cfgPath := fs.String("config", mcp.TapConfigPath, "the tap's configuration")
	remote := fs.String("remote", "", "a remote server's URL: relay the stdio session to it through the proxy")
	var headers headerFlags
	fs.Var(&headers, "header", "with --remote: a request header, 'Name: value' (repeatable)")
	err := fs.Parse(os.Args[1:])
	if err == nil && *server != "" && *remote != "" && fs.NArg() == 0 {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		b := &mcp.Bridge{URL: *remote, Header: map[string]string(headers), Stdin: os.Stdin, Stdout: os.Stdout}
		if err := b.Run(ctx); err != nil && !errors.Is(err, context.Canceled) { // a signal ends it cleanly
			fmt.Fprintln(os.Stderr, progName+":", err)
			os.Exit(1)
		}
		return
	}
	if err != nil || *server == "" || *remote != "" || fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: "+progName+" --server <name> -- <cmd> <args>...\n       "+progName+" --server <name> --remote <url> [--header 'Name: value']...")
		os.Exit(2)
	}
	code, err := run(*server, *cfgPath, fs.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, progName+":", err)
	}
	os.Exit(code)
}

func run(server, cfgPath string, argv []string) (int, error) {
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		return 1, err
	}
	var cfg mcp.TapConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return 1, fmt.Errorf("%s: %v", cfgPath, err)
	}
	sc, ok := cfg.Servers[server]
	if !ok || sc.Addr == "" {
		return 1, fmt.Errorf("no MCP server %q in %s", server, cfgPath)
	}
	// The server runs in its own sidecar: relay the session there.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	conn, err := (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, "tcp", sc.Addr)
	if err != nil {
		return 1, fmt.Errorf("connecting to the server %s: %w", server, err)
	}
	return mcp.Relay(ctx, conn, server, argv, os.Stdin, os.Stdout)
}

// hostName is what mcp-host calls itself in its messages.
const hostName = "mcp-host"

// hostMode runs mcp-host's command arg (serve, init, records, stop), its exit code; ok is false
// for any other argument.
func hostMode(arg string) (code int, ok bool) {
	var err error
	switch arg {
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		err = (&mcp.Host{}).Serve(ctx)
	case "init":
		err = mcp.HostInit(os.Stdin, mcp.HostCtl)
	case "records":
		err = mcp.WriteHostRecords(os.Stdout, mcp.HostRecordDir, mcp.MaxHostRecords)
	case "stop":
		err = mcp.HostStop(mcp.HostCtl)
	default:
		return 0, false
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, hostName+":", err)
		return 1, true
	}
	return 0, true
}

// headerFlags are --header's values, by name.
type headerFlags map[string]string

func (h *headerFlags) String() string { return "" }

func (h *headerFlags) Set(v string) error {
	k, val, ok := strings.Cut(v, ":")
	if !ok || strings.TrimSpace(k) == "" {
		return fmt.Errorf("a header is 'Name: value', not %q", v)
	}
	if *h == nil {
		*h = map[string]string{}
	}
	(*h)[strings.TrimSpace(k)] = strings.TrimSpace(val)
	return nil
}
