package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// sax key upload sends a test key to a hosted free test's one-time upload link, from this machine's environment, so
// the agent that started the test never sees the key: it names the variable, sax reads it. Test keys only: a key
// shaped like a live one is refused here, before anything is sent, and the service refuses it again.

const keyUsage = `sax key upload --test <test id> --env <VARIABLE> --url <key_upload_url>

  Sends the test key in $VARIABLE to a hosted free test's one-time upload link (the start's key_upload_url),
  sealed on arrival. The key is read from this machine's environment and never printed; the agent that started the
  test only names the variable. Test keys only: a key shaped like a live (production) one is refused.`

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

// keyUploadClient sends the key: a 30-second timeout and no redirects (the key would go with one).
var keyUploadClient = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func runKeyCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || helpToken(args[:1]) {
		fmt.Fprintln(stdout, keyUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	if args[0] != "upload" {
		fmt.Fprintf(stderr, "key %s: no such command\n%s\n", shownName(args[0]), keyUsage)
		return 2
	}
	fs := flag.NewFlagSet("key upload", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	test := fs.String("test", "", "the free test's ID")
	env := fs.String("env", "", "the variable the test key is in")
	rawURL := fs.String("url", "", "the start's key_upload_url")
	class := fs.String("class", "test", "the key's class: only test")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, keyUsage)
			return 0
		}
		fmt.Fprintf(stderr, "key upload: %v\n%s\n", err, keyUsage)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "key upload takes no arguments, only flags (never the key itself)\n%s\n", keyUsage)
		return 2
	}
	return keyUpload(ctx, *test, *env, *rawURL, *class, os.Getenv, stdout, stderr)
}

// keyUpload checks everything it can before sending: the test's ID, the variable's name, the link (https, its path
// naming the test, no user name), the class, and the key itself (set, the service's length bounds, text without
// control characters or edge spaces, not live-shaped). Nothing it prints ever holds the key.
func keyUpload(ctx context.Context, test, env, rawURL, class string, getenv func(string) string, stdout, stderr io.Writer) int {
	switch {
	case !testIDRE.MatchString(test):
		fmt.Fprintln(stderr, "key upload: --test is the free test's ID (the start's test_id)")
		return 2
	case !keyEnvRE.MatchString(env):
		fmt.Fprintln(stderr, "key upload: --env is the name of the variable the key is in (letters, digits and underscores), never the key")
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
	value := getenv(env)
	switch {
	case value == "":
		fmt.Fprintf(stderr, "key upload: $%s is empty or unset in this shell\n", env)
		return 2
	case len(value) < keyUploadMin || len(value) > keyUploadMax:
		fmt.Fprintf(stderr, "key upload: $%s isn't a key's length (%d to %d bytes)\n", env, keyUploadMin, keyUploadMax)
		return 2
	case !utf8.ValidString(value) || strings.TrimSpace(value) != value ||
		strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }):
		fmt.Fprintf(stderr, "key upload: $%s holds spaces at its ends, a control character or bytes that aren't text\n", env)
		return 2
	case liveShaped(value):
		fmt.Fprintf(stderr, "key upload: $%s looks like a live (production) key; free tests take only test keys\n", env)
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
	resp, err := keyUploadClient.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "key upload: %s didn't answer; try again\n", u.Host)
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
		fmt.Fprintf(stdout, "sealed: the test key from $%s for test %s; it goes only to %s\n", env, test, strings.Join(hosts, ", "))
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
