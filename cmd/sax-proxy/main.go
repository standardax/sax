// Command sax-proxy is the forward proxy an agent's sandbox sends all its traffic through: it
// terminates TLS with a per-run CA, records requests, swaps credentials and enforces guards.
//
//	sax-proxy -config-env
//	sax-proxy -config proxy.json
//	sax-proxy -selftest ip:port...
//
// The sandbox passes the config, which holds every credential's real value, in the proxy
// container's environment (-config-env, internal/proxyenv), never in a file in the run folder;
// the proxy unsets the variables once it has read them. -config reads a file instead (tools and
// tests).
//
// -selftest reads no config: it tries a TCP connection to each address given, at once, and exits 1
// naming those it reached (connected, or refused, which proves a route), 0 when none was: the
// sandbox's start self-test runs it in the proxy's container (SAX_DOCKER_SELFTEST) to check the
// host keeps the cloud's metadata server and private networks out of its reach.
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
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/hostnet"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/proxyenv"
)

func main() {
	cfgPath := flag.String("config", "", "path to the proxy's JSON config")
	cfgEnv := flag.Bool("config-env", false, "read the config from the environment (internal/proxyenv)")
	selfTest := flag.Bool("selftest", false, "check that none of the ip:port arguments can be reached, and exit")
	flag.Parse()
	if *selfTest {
		os.Exit(runSelfTest(flag.Args()))
	}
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

// runSelfTest is -selftest: 0 when every target is blocked, 1 naming those reached or that
// couldn't be tested, 2 for no target or one that isn't an ip:port. It reads no config, and drops
// the environment (which holds the proxy's) before anything else.
func runSelfTest(args []string) int {
	os.Clearenv()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "sax-proxy: -selftest: no ip:port to try")
		return 2
	}
	var targets []netip.AddrPort
	for _, a := range args {
		ap, err := netip.ParseAddrPort(a)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sax-proxy: -selftest: %q isn't an ip:port\n", a)
			return 2
		}
		targets = append(targets, ap)
	}
	reached, untested := hostnet.Reached(context.Background(), targets, 3*time.Second)
	if len(reached)+len(untested) == 0 {
		return 0
	}
	if len(reached) > 0 {
		fmt.Println("reached " + strings.Join(reached, ", "))
	}
	if len(untested) > 0 {
		fmt.Println("couldn't test " + strings.Join(untested, ", "))
	}
	return 1
}
