// Command sax-proxy is the forward proxy an agent's sandbox sends all its traffic through: it
// terminates TLS with a per-run CA, records requests, swaps credentials and enforces guards.
//
//	sax-proxy -config-env
//	sax-proxy -config proxy.json
//
// The sandbox passes the config, which holds every credential's real value, in the proxy
// container's environment (-config-env, internal/proxyenv), never in a file in the run folder;
// the proxy unsets the variables once it has read them. -config reads a file instead (tools and
// tests).
//
// It writes its output files (sandbox.ProxyFiles: ca.pem, requests.jsonl, issued.json and the
// rest) to the config's out_dir, logs errors (never secrets) to stderr, and exits cleanly on
// SIGTERM or SIGINT.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/proxyenv"
)

func main() {
	cfgPath := flag.String("config", "", "path to the proxy's JSON config")
	cfgEnv := flag.Bool("config-env", false, "read the config from the environment (internal/proxyenv)")
	flag.Parse()
	if (*cfgPath == "") == !*cfgEnv {
		fmt.Fprintln(os.Stderr, "usage: sax-proxy -config path | -config-env")
		os.Exit(2)
	}
	if err := run(*cfgPath, *cfgEnv); err != nil {
		fmt.Fprintln(os.Stderr, "sax-proxy:", err)
		os.Exit(1)
	}
}

func run(path string, fromEnv bool) error {
	cfg, err := loadConfig(path, fromEnv)
	if err != nil {
		return err
	}
	p, err := proxy.New(cfg)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- p.Serve(ln) }()
	select {
	case err := <-errc:
		p.Shutdown(context.Background())
		return err
	case <-ctx.Done():
	}
	// Long enough for an MCP OAuth refresh under way to finish and be listed.
	sctx, cancel := context.WithTimeout(context.Background(), proxy.ShutdownGrace)
	defer cancel()
	return p.Shutdown(sctx)
}

// loadConfig reads the config from path or, with fromEnv, from the environment, unsetting its
// variables. Its errors never quote a secret.
func loadConfig(path string, fromEnv bool) (proxy.Config, error) {
	if !fromEnv {
		return proxy.LoadConfig(path)
	}
	b, err := proxyenv.Take()
	if err != nil {
		return proxy.Config{}, err
	}
	return proxy.ParseConfig(b)
}
