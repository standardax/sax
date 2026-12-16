package proxy

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/standardax/sax/internal/rec"
)

// SwapTransport is the credential swap outside the proxy, for code on the host (Reset, Grade and
// Cleanup's clients, sax's Setup.Client and Grader.Client): on a request in a credential's scope
// (or its token URL), the credential's placeholders and substitutes become the real values only
// where the proxy would swap them, its parts' placements (a shield_only credential's never), the
// URL's userinfo read as the Basic components; and the markers {{.part}} become the real values in
// any header and in the userinfo, the host code's explicit choice, but nowhere else (data the
// grader took from the agent may carry them). As in the proxy, a body over 32 MiB or with a
// Content-Encoding the proxy can't decode is sent unswapped; a compressed one it decodes (gzip,
// deflate, br, zstd) is swapped in its decoding and, when a value was swapped, sent decoded. The userinfo is sent as Basic auth when the request carries
// no Authorization. Requests elsewhere pass unchanged.
// Nothing is recorded: this traffic isn't the agent's. Errors are redacted, and the
// response's Request is the caller's, so no real value comes back through either.
type SwapTransport struct {
	// Creds gives the credentials as they are now (Reset may issue new values).
	Creds func() []Credential
	// Base sends the swapped request (nil: http.DefaultTransport).
	Base http.RoundTripper
	// Meter, if set, counts the declared charges as the proxy does (Grader.Client's requests are
	// the run's vendor spend too): a request past its cap gets the proxy's 402, never sent.
	Meter *Meter
}

// RoundTrip swaps and sends req.
func (t *SwapTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	sec := newSecrets(t.Creds())
	scheme := strings.ToLower(req.URL.Scheme)
	host := normHost(scheme, req.URL.Host)
	path := req.URL.Path
	if path == "" {
		path = "/"
	}
	var settle settleFunc
	streamed := false // the body goes on past what the meter read
	defer func() {
		if settle != nil {
			settle(nil, false) // returned before it was sent: nothing charged, its reservation and turn given back
		}
	}()
	if t.Meter != nil {
		var refused *http.Response
		var err error
		if settle, streamed, refused, err = t.meter(req, scheme, host, path); err != nil {
			closeBody(req)
			return nil, redactedError{msg: sec.redact(err.Error())}
		} else if refused != nil {
			closeBody(req) // never sent: a RoundTripper closes the body all the same
			return refused, nil
		}
	}
	out := req.Clone(req.Context())
	// Real values only travel encrypted: over plain HTTP the placeholders go as they are (loopback
	// excepted, for local stand-ins).
	secure := scheme == "https" || isLoopback(req.URL.Hostname())
	if scoped := sec.scoped(scheme, host, path, req.URL.Query(), hostSource); secure && len(scoped) > 0 {
		ps := newPlacedSwap(sec.swapItems(scoped, scheme, host, path, req.URL.Query()))
		markers := markerPairs(scoped)
		ps.headers(out.Header)
		swapHeader(out.Header, markers)
		u := *out.URL
		if u.User != nil {
			// Credentials in the URL are swapped as Basic components are (and the markers), and, as
			// http.Client does, sent as Basic auth when the request has no Authorization of its own
			// (a Transport ignores the URL's).
			r := rawReplacer(markers)
			user := r.Replace(ps.userinfo("user", u.User.Username()))
			if pass, ok := u.User.Password(); ok {
				u.User = url.UserPassword(user, r.Replace(ps.userinfo("password", pass)))
			} else {
				u.User = url.User(user)
			}
			if out.Header.Get("Authorization") == "" {
				pass, _ := u.User.Password()
				out.SetBasicAuth(u.User.Username(), pass)
			}
		}
		ps.query(&u)
		out.URL = &u
		plain := unencoded(out.Header)
		if req.Body != nil && req.Body != http.NoBody && (plain || encodedSwappableHeader(out.Header)) {
			head, rest, err := readHead(req.Body, swapLimit)
			if err != nil {
				req.Body.Close()
				return nil, redactedError{msg: sec.redact(err.Error())}
			}
			if rest == nil {
				req.Body.Close() // read whole: the swapped copy goes in its place
				b := head
				if plain {
					b = ps.body(out.Header, head)
				} else {
					// As the proxy does: swapped, the body goes decoded, without its Content-Encoding;
					// unchanged, or one that doesn't decode, as it came. One that can't be decoded now
					// (every decode slot taken) is an error, never sent with its placeholders.
					enc, _ := requestEncoding(out.Header)
					dec, err := decodeRequestBody(enc, head, swapLimit, false, nil)
					switch {
					case errors.Is(err, errBusy):
						return nil, redactedError{msg: "the request's compressed body couldn't be decoded now (busy): not sent"}
					case err == nil:
						h := out.Header.Clone()
						if swapped := ps.body(h, dec); !bytes.Equal(swapped, dec) {
							out.Header = h
							for _, k := range swappedDigests {
								out.Header.Del(k)
							}
							b = swapped
						}
					}
				}
				out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
				out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
			} else {
				out.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(head), rest), req.Body}
			}
			out.Header.Del("Content-Length")
		}
	}
	// Whether the vendor had the whole request: one it had and never answered is charged (settleFunc).
	var sent atomic.Bool
	if settle != nil {
		out = out.WithContext(httptrace.WithClientTrace(out.Context(), wroteTrace(&sent, streamed)))
	}
	resp, err := base.RoundTrip(out)
	if err != nil {
		if settle != nil {
			settle(nil, sent.Load())
			settle = nil
		}
		var ne net.Error
		return nil, redactedError{msg: sec.redact(err.Error()), timeout: errors.As(err, &ne) && ne.Timeout()}
	}
	if settle != nil {
		settle(resp, true)
		settle = nil
	}
	resp.Request = req
	return resp, nil
}

// closeBody closes req's body, if it has one.
func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

// meter prices req against the meter's charges before it's swapped and sent (its body read and
// put back): how to settle it, whether the body streams on past what it read (wroteTrace counts
// such a request sent once its headers are written), or the proxy's 402 when it's refused at the
// cap.
func (t *SwapTransport) meter(req *http.Request, scheme, host, path string) (settleFunc, bool, *http.Response, error) {
	head, rest, err := readHead(req.Body, swapLimit)
	if err != nil {
		return nil, false, nil, err
	}
	if req.Body != nil && req.Body != http.NoBody {
		body := io.Reader(bytes.NewReader(head))
		if rest != nil {
			body = io.MultiReader(body, rest)
		}
		req.Body = struct {
			io.Reader
			io.Closer
		}{body, req.Body}
	}
	u := &url.URL{Scheme: scheme, Host: host, Path: path, RawQuery: req.URL.RawQuery}
	gr := guardReq{method: req.Method, host: host, u: u, q: u.Query(), header: req.Header, body: head, bodyOK: rest == nil, ctx: req.Context()}
	if rest == nil {
		if dec, ok := readBody(req.Header, head); !ok || len(dec) > swapLimit {
			gr.body, gr.bodyOK, gr.undecodable = nil, false, !ok
		} else {
			gr.body = dec
			gr.alt, gr.altFramed, gr.bodyOK = altBody(req.Header, head, dec)
			gr.undecodable = !gr.bodyOK
		}
	}
	settle, ok := t.Meter.s.charge(gr)
	if ok {
		return settle, rest != nil, nil, nil
	}
	b := []byte(rec.SpendCapBody)
	return nil, false, &http.Response{StatusCode: http.StatusPaymentRequired, Status: "402 Payment Required", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(len(b))}},
		Body:          io.NopCloser(bytes.NewReader(b)),
		ContentLength: int64(len(b)), Request: req}, nil
}

// redactedError is an error whose text had every real value replaced; it keeps whether it was a
// timeout (net.Error), and nothing else of the original.
type redactedError struct {
	msg     string
	timeout bool
}

func (e redactedError) Error() string   { return e.msg }
func (e redactedError) Timeout() bool   { return e.timeout }
func (e redactedError) Temporary() bool { return false }

// isLoopback reports whether host is this machine.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// markerPairs are the markers {{.part}} of cs's parts and their real values; a signing secret is
// never sent and an mcp_oauth token goes in its server's header alone, so neither has markers.
func markerPairs(cs []*cred) [][2]string {
	var pairs [][2]string
	for _, c := range cs {
		if c.Flow == FlowSigning || c.Flow == FlowMCPOAuth {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
			pairs = append(pairs, [2]string{"{{." + name + "}}", c.Parts[name].Real})
		}
	}
	return pairs
}

// encodedSwappableHeader reports whether a body under h is compressed in one coding the proxy
// decodes (requestEncoding) without S3's streaming framing, so a swap may read it decoded.
func encodedSwappableHeader(h http.Header) bool {
	enc, ok := requestEncoding(h)
	return ok && enc != "" && enc != "identity" && !strings.HasPrefix(strings.ToUpper(h.Get("X-Amz-Content-Sha256")), "STREAMING-")
}
