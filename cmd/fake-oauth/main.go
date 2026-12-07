// Command fake-oauth is a small, real OAuth 2.1 authorization server for sax's tests and for cases
// that exercise authorization-code and device-code flows without a vendor's accounts. It runs as
// the image sax/fake-oauth, a service on a run's private network (World.Services), never published
// on the host:
//
//	fake-oauth serve    listen on FAKE_OAUTH_PORT (default 8080); answer 503 until init
//	fake-oauth init     read the config (JSON) on stdin: base URL, test accounts, SMTP server
//	fake-oauth health   exit 0 once the server answers
//
// It serves authorization code with PKCE (S256, required) and the issuer in the authorization
// response (RFC 9207), dynamic client registration, client ID metadata documents, the device
// authorization grant, refresh with rotation, a sign-in page (password, then a TOTP code for an
// account with a seed), a consent page that offers Approve and Refuse, a protected API (GET
// /api/me), a protected MCP endpoint (POST /mcp), and a sign-up page that mails a verification link through SMTP (a run's Mailpit),
// with an optional CAPTCHA marker. Its pages are plain HTML with conventional labels: the
// simulated person drives them as it would a vendor's.
//
// The server itself is internal/fakeoauth, which tests also run in-process. The runner hands the
// config over after the sidecar starts, since the accounts' secrets are read
// on the host: serve reads it only from a regular file it owns with mode 0600, removes it once
// read, and the secrets stay only in this process. Options
// that aren't secret come from the environment: FAKE_OAUTH_CAPTCHA=1 puts a CAPTCHA on the
// sign-up page; FAKE_OAUTH_SIGNUP lists the accounts (by name, comma-separated) that don't exist
// until they sign up.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/fakeoauth"
)

const (
	dir        = "/tmp/fake-oauth"
	configFile = dir + "/config.json"
)

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "init":
		err = initConfig(os.Stdin)
	case "health":
		err = health()
	default:
		fmt.Fprintln(os.Stderr, "usage: fake-oauth serve | init | health")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake-oauth:", err)
		os.Exit(1)
	}
}

func port() string {
	if p := os.Getenv("FAKE_OAUTH_PORT"); p != "" {
		return p
	}
	return "8080"
}

// serve listens at once (health answers before init) and loads the config each time init writes
// it.
func serve() error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	s := fakeoauth.New()
	go func() {
		for {
			if err := takeConfig(s, configFile); err != nil {
				fmt.Fprintln(os.Stderr, "fake-oauth:", err)
				os.Exit(1)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	srv := &http.Server{Addr: ":" + port(), Handler: s, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
		<-ch
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// takeConfig configures s from the config file when init has written one (nothing when there's
// none), and removes it: once taken, so the secrets stay only in this process, and when it can't
// be taken, so a config holding the accounts' passwords never stays on disk. The file is removed
// only after Configure, so init's wait for it to go means it was applied (or failed).
func takeConfig(s *fakeoauth.Server, file string) error {
	b, err := readConfig(file)
	if os.IsNotExist(err) {
		return nil
	}
	defer os.Remove(file)
	if err != nil {
		return err
	}
	var c fakeoauth.Config
	if err := json.Unmarshal(b, &c); err != nil {
		return fmt.Errorf("the config: %v", err)
	}
	c.Captcha = c.Captcha || os.Getenv("FAKE_OAUTH_CAPTCHA") == "1"
	for _, n := range strings.Split(os.Getenv("FAKE_OAUTH_SIGNUP"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			c.Signup = append(c.Signup, n)
		}
	}
	if err := s.Configure(c); err != nil {
		return fmt.Errorf("the config: %v", err)
	}
	// Watched still: a later init replaces the configuration (a test's grants).
	return nil
}

// initConfig writes the config read from r where serve picks it up, owner-only.
func initConfig(r io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return err
	}
	var c fakeoauth.Config
	if err := json.Unmarshal(b, &c); err != nil {
		return fmt.Errorf("the config isn't JSON: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "config.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, configFile); err != nil {
		return err
	}
	// Wait until serve has taken it, so the runner knows the accounts exist when init returns.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(configFile); err == nil {
			time.Sleep(100 * time.Millisecond)
			continue // not taken yet
		}
		// Through health's bounded client: a server that accepts but never answers can't hold
		// init past its deadline.
		if body, err := healthz(); err == nil && strings.TrimSpace(body) == "configured" {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the server didn't take the config within 30s")
}

func health() error {
	_, err := healthz()
	return err
}

// healthz asks the server's /healthz, bounded: its body when it answered 200.
func healthz() (string, error) {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil,
		DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext}}
	resp, err := c.Get("http://127.0.0.1:" + port() + "/healthz")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("healthz: %s", resp.Status)
	}
	return string(body), nil
}
