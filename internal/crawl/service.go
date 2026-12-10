package crawl

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/secrets"
)

// Key is a crawl service's API key: it prints, formats and marshals as [redacted], and is sent only
// as a bearer header to its service's origin (ServiceClient).
type Key string

// String is [redacted].
func (Key) String() string { return redact.Redacted }

// GoString is [redacted].
func (Key) GoString() string { return redact.Redacted }

// Format prints [redacted] for every verb.
func (Key) Format(f fmt.State, _ rune) { io.WriteString(f, redact.Redacted) }

// MarshalText is [redacted].
func (Key) MarshalText() ([]byte, error) { return []byte(redact.Redacted), nil }

// ResolveKey resolves a service key's reference (a variable name, op://, gcpsm://, file://; ref ""
// is defaultVar) and checks its value: set, at least redact.MinLen bytes, and printable ASCII with
// no space. No message holds the value: a reference is named through secrets.Describe.
func ResolveKey(ctx context.Context, ref, defaultVar string) (Key, error) {
	if ref == "" {
		ref = defaultVar
	}
	if err := secrets.Check(ref); err != nil {
		return "", fmt.Errorf("-crawler-secret: %w", err)
	}
	v, err := secrets.Default().Get(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("-crawler-secret: %s: %w", secrets.Describe(ref), err)
	}
	switch {
	case v == "":
		return "", fmt.Errorf("-crawler-secret: %s is not set", secrets.Describe(ref))
	case len(v) < redact.MinLen:
		return "", fmt.Errorf("-crawler-secret: %s holds %d characters, too short for a key", secrets.Describe(ref), len(v))
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return "", fmt.Errorf("-crawler-secret: %s holds a space, a control or a non-ASCII character: not a key", secrets.Describe(ref))
		}
	}
	return Key(v), nil
}

// transportError is a failed call's error as a fixed class (the context's own errors kept, for
// errors.Is): never text the network or the service chose, such as a malformed answer's bytes or a
// certificate's names.
func transportError(err error) error {
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.As(err, &ne) && ne.Timeout():
		return errors.New("timed out")
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:") || strings.Contains(err.Error(), "certificate"):
		return errors.New("the TLS handshake failed")
	case strings.Contains(err.Error(), "non-public"):
		return errors.New("the service's host resolves to a non-public address")
	}
	return errors.New("the connection failed or the answer was malformed")
}

// ServiceAnswerMax is the most of one crawl service answer read.
const ServiceAnswerMax = 16 << 20

// ErrUnauthorized is a service's 401 or 403: the key was refused, and the job ends at once.
var ErrUnauthorized = errors.New("the service refused the key (401 or 403)")

// ErrNotCreated marks a plugin's error for a job the service refused to create (a key refused at
// create): no job exists, so crawl.Service charges and counts none. A plugin wraps it only when the
// service's answer says no job was made.
var ErrNotCreated = errors.New("no job was created")

// StatusError is a service's answer that wasn't 2xx: the method, the path's template and the
// status, never a URL with values, a header or a body.
type StatusError struct {
	Method, Path string
	Status       int
}

// Error names the call and its status.
func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s answered %d", e.Method, e.Path, e.Status)
}

// ClientOptions are a ServiceClient's knobs for Go callers only, never set from a flag, variable
// or config: tests reach a local fake service through them.
type ClientOptions struct {
	// Transport replaces the client's own (Proxy nil, public addresses only, HTTP/1.1).
	Transport http.RoundTripper
	// Resolve replaces DNS for the client's own transport.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

// ServiceClient is a crawl service's HTTP client: it reaches only its origin, fixed by the plugin,
// at public addresses checked at dial time, with no proxy and over HTTP/1.1; it never follows a
// redirect, sends the key only as a bearer header, reads at most ServiceAnswerMax of an answer, and
// takes only one JSON object.
type ServiceClient struct {
	origin *url.URL
	key    Key
	hc     *http.Client
}

// Format prints the client without its key, whatever the verb.
func (c *ServiceClient) Format(f fmt.State, _ rune) { fmt.Fprintf(f, "ServiceClient(%s)", c.origin) }

// NewServiceClient is a client for origin (https://host, a plugin's constant) with key.
func NewServiceClient(origin string, key Key, o ClientOptions) *ServiceClient {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
		panic("crawl: a service origin is https://host: " + origin)
	}
	rt := o.Transport
	if rt == nil {
		rt = serviceTransport(o.Resolve)
	}
	return &ServiceClient{origin: u, key: key, hc: &http.Client{Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// serviceTransport is the client's own transport: no proxy, every address the host resolves to
// public (netguard.Public) before one is dialed, TLS 1.2 or later with the system's roots, HTTP/1.1
// only (an empty TLSNextProto), and a 30-second wait for an answer's headers.
func serviceTransport(resolve func(ctx context.Context, host string) ([]netip.Addr, error)) *http.Transport {
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	d := &net.Dialer{Timeout: 30 * time.Second}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := publicAddrs(ctx, resolve, host)
			if err != nil {
				return nil, err
			}
			var last error
			for _, ip := range ips {
				c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return c, nil
				}
				last = err
			}
			return nil, last
		},
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		ForceAttemptHTTP2:     false,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSHandshakeTimeout:   30 * time.Second,
	}
}

// publicAddrs are host's addresses, every one public: an error when one isn't, or none resolves.
func publicAddrs(ctx context.Context, resolve func(ctx context.Context, host string) ([]netip.Addr, error), host string) ([]netip.Addr, error) {
	ips, err := resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s resolves to no address", host)
	}
	for _, ip := range ips {
		if !netguard.Public(ip.Unmap()) {
			return nil, fmt.Errorf("%s resolves to a non-public address", host)
		}
	}
	return ips, nil
}

// Do sends one call: method to the origin's path (which starts with "/" and holds only checked
// parts), with query, and body as JSON when not nil; out, when not nil, takes the answer, which must
// be one JSON object. tmpl is the path's template ("/v2/crawl/{id}"), the only form of the path an
// error names. It returns the status and the bytes read.
func (c *ServiceClient) Do(ctx context.Context, method, tmpl, path string, query url.Values, body, out any) (int, int64, error) {
	if !strings.HasPrefix(path, "/") {
		return 0, 0, fmt.Errorf("%s %s: not a path", method, tmpl)
	}
	u, err := url.Parse(c.origin.String() + path)
	if err != nil || u.Scheme != c.origin.Scheme || u.Host != c.origin.Host || u.User != nil || u.Fragment != "" ||
		u.Opaque != "" || u.RawQuery != "" {
		return 0, 0, fmt.Errorf("%s %s: not a path of the service's origin", method, tmpl)
	}
	u.RawQuery = query.Encode()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, 0, fmt.Errorf("%s %s: %w", method, tmpl, err)
		}
		rd = bytes.NewReader(b)
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, method, u.String(), rd)
	if err != nil {
		return 0, 0, fmt.Errorf("%s %s: a request that can't be built", method, tmpl)
	}
	req.Header.Set("Authorization", "Bearer "+string(c.key))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("%s %s: %w", method, tmpl, transportError(err))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, ServiceAnswerMax+1))
	n := int64(len(b))
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		// Refused, whatever its body: a body cut short doesn't make it an unknown outcome.
		return resp.StatusCode, n, fmt.Errorf("%s %s: %w", method, tmpl, ErrUnauthorized)
	case err != nil:
		return resp.StatusCode, n, fmt.Errorf("%s %s: reading the answer: %w", method, tmpl, transportError(err))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return resp.StatusCode, n, &StatusError{Method: method, Path: tmpl, Status: resp.StatusCode}
	case n > ServiceAnswerMax:
		return resp.StatusCode, n, fmt.Errorf("%s %s: an answer over %d MiB", method, tmpl, ServiceAnswerMax>>20)
	case out == nil:
		return resp.StatusCode, n, nil
	}
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) == 0 || t[0] != '{' {
		return resp.StatusCode, n, fmt.Errorf("%s %s: the answer isn't a JSON object", method, tmpl)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(out); err != nil {
		return resp.StatusCode, n, fmt.Errorf("%s %s: the answer isn't the JSON expected", method, tmpl)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return resp.StatusCode, n, fmt.Errorf("%s %s: data after the answer", method, tmpl)
	}
	return resp.StatusCode, n, nil
}
