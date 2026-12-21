package saxcmd

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/secrets"
)

// sax key upload sends a test key to a hosted free test's one-time upload link, from this machine's environment, so
// the agent that started the test never sees the key: it names the variable, sax reads it. Test keys only: a key
// shaped like a live one is refused here, before anything is sent, and the service refuses it again.

const keyUsage = `sax key upload --test <test id> --env <VARIABLE> --url <key_upload_url> [--via-proxy]

  Sends the test key in $VARIABLE to a hosted free test's one-time upload link (the start's key_upload_url),
  sealed on arrival. The key is read from this machine's environment and never printed; the agent that started the
  test only names the variable. Test keys only: a key shaped like a live (production) one is refused.

  The key goes straight to the share host, never through a proxy this shell names (HTTPS_PROXY): a proxy that
  inspects TLS, with a certificate this machine trusts, could read it. --via-proxy sends it through that proxy
  anyway (TLS to the share host is still verified), for a shell that reaches the internet only through one.`

// keyUploadMin is the shortest key sent: the service's own floor.
const keyUploadMin = 12

// keyUploadMax bounds a key's bytes.
const keyUploadMax = 4096

var (
	keyEnvRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	testIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// uploadTokenRE is the link's last segment: the service's one-time token.
	uploadTokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	// shownHostRE is a host name the answer lists, printed only when it's one.
	shownHostRE = regexp.MustCompile(`^[a-z0-9.-]{1,253}$`)
	// liveKeyRE is a key shaped like a live one: a live or prod segment in its first 32 characters (sk_live_…,
	// live_…, …-prod-…), case-insensitive.
	liveKeyRE = regexp.MustCompile(`(?i)(^|[_.-])(live|prod|production)([_.-]|$)`)
)

// keyShapedEnv reports an --env that looks like a key rather than a variable's name (S3-SA3-2): a key's known
// shape (sax's redaction pattern, a known format), a part between underscores over 16 characters, or one of 12 or more
// mixing letters and digits. Such a value is refused without being printed.
func keyShapedEnv(env string) bool {
	if redact.KeyShapedRE.MatchString(env) || len(detect.Builtin().Detect(env, detect.Position{Where: detect.Text})) > 0 {
		return true
	}
	for _, part := range strings.Split(env, "_") {
		digits := strings.ContainsFunc(part, unicode.IsDigit)
		letters := strings.ContainsFunc(part, unicode.IsLetter)
		if len(part) > 16 || (len(part) >= 12 && digits && letters) {
			return true
		}
	}
	return false
}

// shownEnv is how a message names --env: "$NAME" for a variable's name as people write one (secrets.Shown keeps it),
// else only its length, so a pasted key that passes keyShapedEnv is never printed either.
func shownEnv(env string) string {
	if secrets.Shown(env) == env {
		return "$" + env
	}
	return fmt.Sprintf("--env (%d characters, not shown)", len(env))
}

// keySubRE is a command name sax key prints back when it isn't one: a short lower-case word.
var keySubRE = regexp.MustCompile(`^[a-z]{1,12}$`)

// parseFlagErrRE are the flag errors printed as they are: a known flag without its value, or an unknown flag whose
// name is short lower-case words. Any other (a value in a bool flag, a flag that's a key) is described, never printed.
var parseFlagErrRE = regexp.MustCompile(`^(flag needs an argument: -(test|env|url|class|via-proxy)|flag provided but not defined: -[a-z][a-z-]{0,20})$`)

// parseError is fs.Parse's error as key upload prints it: its text when parseFlagErrRE allows it, else a fixed line.
func parseError(err error) string {
	if parseFlagErrRE.MatchString(err.Error()) {
		return err.Error()
	}
	return "a flag sax doesn't know, a flag without its value or a value a flag doesn't take (not shown: it could hold the key)"
}

// liveShaped reports a key shaped like a live (production) key.
func liveShaped(v string) bool {
	if len(v) > 32 {
		v = v[:32]
	}
	return liveKeyRE.MatchString(v)
}

// keyUploadHosts are the hosts a key goes to: the hosted service's share hosts, where its upload links are. A link to
// any other host is refused, so a link an agent passes can't send the key elsewhere.
var keyUploadHosts = []string{"share.standardax.com", "share.staging.standardax.com"}

// keyUploadTransport is the transport a key goes over, made for each upload: no proxy (unless --via-proxy names the
// environment's), the system's roots, TLS 1.2 or later, 10 seconds to connect. Tests replace it.
var keyUploadTransport = func() *http.Transport {
	return &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, TLSHandshakeTimeout: 10 * time.Second}
}

// keyUploadClient sends the key over tr: a 30-second timeout and no redirects (the key would go with one).
func keyUploadClient(tr *http.Transport) *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// envProxy is the proxy this shell names for u, read as Go's http.ProxyFromEnvironment reads it (HTTPS_PROXY, else
// https_proxy; NO_PROXY, else no_proxy; ALL_PROXY isn't read; a loopback host takes none), through getenv: name is the
// variable it came from ("" when none is set); excluded when NO_PROXY covers u's host; bad when the value isn't an
// http, https or socks5 proxy URL. Nothing here prints the value, which may hold a user name and password.
func envProxy(getenv func(string) string, u *url.URL) (proxy *url.URL, name string, excluded, bad bool) {
	for _, n := range []string{"HTTPS_PROXY", "https_proxy"} {
		if v := strings.TrimSpace(getenv(n)); v != "" {
			name = n
			break
		}
	}
	if name == "" {
		return nil, "", false, false
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = "443"
	}
	if noProxy(getenv, host, port) {
		return nil, name, true, false
	}
	v := strings.TrimSpace(getenv(name))
	if !strings.Contains(v, "://") {
		v = "http://" + v
	}
	p, err := url.Parse(v)
	if err != nil || p.Host == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, p.Scheme) {
		return nil, name, false, true
	}
	return p, name, false, false
}

// noProxy reports whether NO_PROXY (else no_proxy) covers host:port: "*"; an IP or CIDR range; a domain, which covers
// itself and its subdomains, or with a leading "." (or "*.") its subdomains only; any of them with ":port". A loopback
// host is always covered.
func noProxy(getenv func(string) string, host, port string) bool {
	ip := net.ParseIP(host)
	if host == "localhost" || ip != nil && ip.IsLoopback() {
		return true
	}
	np := getenv("NO_PROXY")
	if np == "" {
		np = getenv("no_proxy")
	}
	for _, p := range strings.Split(np, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if p == "*" {
			return true
		}
		if _, n, err := net.ParseCIDR(p); err == nil {
			if ip != nil && n.Contains(ip) {
				return true
			}
			continue
		}
		if h, pp, err := net.SplitHostPort(p); err == nil {
			if pp != port {
				continue
			}
			p = h
		}
		if pip := net.ParseIP(p); pip != nil {
			if ip != nil && pip.Equal(ip) {
				return true
			}
			continue
		}
		if sub, ok := strings.CutPrefix(strings.TrimPrefix(p, "*"), "."); ok {
			if strings.HasSuffix(host, "."+sub) {
				return true
			}
			continue
		}
		if host == p || strings.HasSuffix(host, "."+p) {
			return true
		}
	}
	return false
}

// tlsFailed reports a failure to verify the share host's certificate: an intercepting proxy's, with --via-proxy.
func tlsFailed(err error) bool {
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var alert tls.AlertError
	return errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &verify) || errors.As(err, &alert)
}

func runKeyCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || helpToken(args[:1]) {
		fmt.Fprintln(stdout, keyUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	if args[0] != "upload" {
		// Only a short word is printed: anything else could be a key pasted in the command's place.
		sub := fmt.Sprintf("an entry (%d characters, not shown)", len(args[0]))
		if keySubRE.MatchString(args[0]) {
			sub = strconv.Quote(args[0])
		}
		fmt.Fprintf(stderr, "key %s: no such command\n%s\n", sub, keyUsage)
		return 2
	}
	fs := flag.NewFlagSet("key upload", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	test := fs.String("test", "", "the free test's ID")
	env := fs.String("env", "", "the variable the test key is in")
	rawURL := fs.String("url", "", "the start's key_upload_url")
	class := fs.String("class", "test", "the key's class: only test")
	viaProxy := fs.Bool("via-proxy", false, "send the key through the proxy this shell names (HTTPS_PROXY)")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, keyUsage)
			return 0
		}
		fmt.Fprintf(stderr, "key upload: %s\n%s\n", parseError(err), keyUsage)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "key upload takes no arguments, only flags (never the key itself)\n%s\n", keyUsage)
		return 2
	}
	return keyUpload(ctx, *test, *env, *rawURL, *class, *viaProxy, os.Getenv, stdout, stderr)
}

// keyUpload checks everything it can before sending: the test's ID, the variable's name, the link (https, its path
// naming the test, no user name), the class, and the key itself (set, the service's length bounds, text without
// control characters or edge spaces, not live-shaped). Nothing it prints ever holds the key.
//
// The key goes straight to the share host: with viaProxy, through the proxy the environment names for it, which must
// be one (refused before the key is read otherwise). A failure says whether the key was sent; a direct one that failed
// before sending, in a shell that names a proxy, says why sax didn't use it and how to.
func keyUpload(ctx context.Context, test, env, rawURL, class string, viaProxy bool, getenv func(string) string, stdout, stderr io.Writer) int {
	switch {
	case !testIDRE.MatchString(test):
		fmt.Fprintln(stderr, "key upload: --test is the free test's ID (the start's test_id)")
		return 2
	case !keyEnvRE.MatchString(env):
		fmt.Fprintln(stderr, "key upload: --env is the name of the variable the key is in (letters, digits and underscores), never the key")
		return 2
	case keyShapedEnv(env):
		fmt.Fprintf(stderr, "key upload: --env looks like a key, not a variable's name (%d characters, not shown): pass the name of the variable the key is in\n", len(env))
		return 2
	case class != "test":
		fmt.Fprintln(stderr, "key upload: free tests take only test keys (--class test)")
		return 2
	}
	u, err := url.Parse(rawURL)
	token, ok := "", false
	if err == nil {
		token, ok = strings.CutPrefix(u.EscapedPath(), "/keys/"+test+"/")
	}
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery ||
		!ok || !uploadTokenRE.MatchString(token) || u.Path != u.EscapedPath() {
		fmt.Fprintln(stderr, "key upload: --url is the start's key_upload_url (https, naming this test)")
		return 2
	}
	if !slices.Contains(keyUploadHosts, strings.ToLower(u.Host)) {
		fmt.Fprintf(stderr, "key upload: --url isn't on the hosted service's share host (%s): the key goes nowhere else\n", strings.Join(keyUploadHosts, ", "))
		return 2
	}
	proxy, proxyVar, excluded, badProxy := envProxy(getenv, u)
	if viaProxy {
		switch {
		case proxyVar == "":
			fmt.Fprintln(stderr, "key upload: --via-proxy: this shell names no proxy (HTTPS_PROXY is unset); run it without --via-proxy")
			return 2
		case excluded:
			fmt.Fprintf(stderr, "key upload: --via-proxy: NO_PROXY covers %s, so no proxy would be used; run it without --via-proxy\n", u.Host)
			return 2
		case badProxy:
			fmt.Fprintf(stderr, "key upload: --via-proxy: $%s isn't a proxy URL sax can use (http, https or socks5)\n", proxyVar)
			return 2
		}
	}
	value := getenv(env)
	switch {
	case value == "":
		fmt.Fprintf(stderr, "key upload: %s is empty or unset in this shell\n", shownEnv(env))
		return 2
	case len(value) < keyUploadMin || len(value) > keyUploadMax:
		fmt.Fprintf(stderr, "key upload: %s isn't a key's length (%d to %d bytes)\n", shownEnv(env), keyUploadMin, keyUploadMax)
		return 2
	case !utf8.ValidString(value) || strings.TrimSpace(value) != value ||
		strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }):
		fmt.Fprintf(stderr, "key upload: %s holds spaces at its ends, a control character or bytes that aren't text\n", shownEnv(env))
		return 2
	case liveShaped(value):
		fmt.Fprintf(stderr, "key upload: %s looks like a live (production) key; free tests take only test keys\n", shownEnv(env))
		return 2
	}
	body, err := json.Marshal(map[string]string{"class": class, "value": value})
	if err != nil {
		fmt.Fprintln(stderr, "key upload: the request couldn't be written")
		return 1
	}
	defer clear(body) // after the request has read it
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(stderr, "key upload: the request couldn't be made")
		return 1
	}
	req.Header.Set("Content-Type", "application/json")
	// sent: the request (with the key) began going over the share host's verified TLS connection.
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteHeaders: func() { sent.Store(true) }}))
	tr := keyUploadTransport()
	if viaProxy {
		tr.Proxy = http.ProxyURL(proxy)
	}
	defer tr.CloseIdleConnections()
	resp, err := keyUploadClient(tr).Do(req)
	if err != nil {
		// Never err's text: a proxy's error carries its URL, user name and password.
		fmt.Fprintln(stderr, keyUploadFailure(ctx, err, sent.Load(), u.Host, viaProxy, proxyVar, excluded, badProxy))
		return 1
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	// The service never answers the key; should anything echo it, nothing of the answer is printed.
	if bytes.Contains(raw, []byte(value)) {
		fmt.Fprintf(stderr, "key upload: HTTP %d (the answer isn't shown)\n", resp.StatusCode)
		return 1
	}
	var out struct {
		TestID string   `json:"test_id"`
		Sealed bool     `json:"sealed"`
		Hosts  []string `json:"hosts"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode/100 == 2 && out.Sealed && out.TestID == test {
		var hosts []string
		for _, h := range out.Hosts {
			if shownHostRE.MatchString(h) && !holdsPart(h, value) {
				hosts = append(hosts, h)
			}
		}
		fmt.Fprintf(stdout, "sealed: the test key from %s for test %s; it goes only to %s\n", shownEnv(env), test, strings.Join(hosts, ", "))
		return 0
	}
	if out.Error != nil && !holdsPart(out.Error.Code+" "+out.Error.Message, value) {
		fmt.Fprintf(stderr, "key upload: HTTP %d %s: %s\n", resp.StatusCode, keyLine(out.Error.Code, 64), keyLine(out.Error.Message, 300))
	} else if out.Error != nil {
		fmt.Fprintf(stderr, "key upload: HTTP %d (the answer isn't shown)\n", resp.StatusCode)
	} else {
		fmt.Fprintf(stderr, "key upload: HTTP %d\n", resp.StatusCode)
	}
	return 1
}

// keyUploadFailure is the one line a failed upload prints: whether the key was sent, and why it failed when that's
// known. One line: in agent mode the last line of stderr is the error's message.
func keyUploadFailure(ctx context.Context, err error, sent bool, host string, viaProxy bool, proxyVar string, excluded, badProxy bool) string {
	switch {
	case sent:
		return fmt.Sprintf("key upload: %s didn't answer after the upload began (the key may have arrived); read the test (data.key.state says whether it was sealed) before trying again", host)
	case ctx.Err() != nil:
		return "key upload: stopped before the key was sent"
	case tlsFailed(err) && viaProxy:
		return fmt.Sprintf("key upload: a certificate didn't verify through the proxy ($%s): an https proxy's own, or %s's as a proxy that inspects TLS shows it; the key wasn't sent", proxyVar, host)
	case tlsFailed(err):
		return fmt.Sprintf("key upload: %s's certificate didn't verify; the key wasn't sent", host)
	case viaProxy:
		return fmt.Sprintf("key upload: the proxy ($%s) refused or didn't answer, or %s didn't answer through it; the key wasn't sent", proxyVar, host)
	case proxyVar != "" && !excluded && badProxy:
		return fmt.Sprintf("key upload: %s didn't answer a direct connection, and this shell's $%s isn't a proxy URL sax can use; sax sends a key through a proxy only with --via-proxy; the key wasn't sent", host, proxyVar)
	case proxyVar != "" && !excluded:
		return fmt.Sprintf("key upload: %s didn't answer a direct connection, and this shell sends web traffic through a proxy ($%s). "+
			"sax sends a key through a proxy only when told to: a proxy that inspects TLS, with a certificate this machine trusts, could read it. "+
			"The key wasn't sent. Run it from a shell with direct internet access, or add --via-proxy to send it through the proxy (TLS to %s is still verified).", host, proxyVar, host)
	}
	return fmt.Sprintf("key upload: %s didn't answer; the key wasn't sent; try again", host)
}

// keyLine is s as one printable line, cut to n bytes.
func keyLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// holdsPart reports whether text holds any 8 bytes in a row of the key: the service never answers any of it.
func holdsPart(text, key string) bool {
	for i := 0; i+8 <= len(key); i++ {
		if strings.Contains(text, key[i:i+8]) {
			return true
		}
	}
	return false
}
