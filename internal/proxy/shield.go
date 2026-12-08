package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// errUnreadableResponse is a response in a credential's scope whose body the proxy can't read to
// keep real values out of it: the agent gets a 502 instead.
var errUnreadableResponse = errors.New("response not readable")

// errUpstreamBody marks an upstream's body that broke while the proxy read it: the proxy still
// answers 502, but the failure is the upstream's (the network's), not sax's refusal.
var errUpstreamBody = errors.New("the upstream's body broke")

// refusedResponse is the Refused kind of a request whose upstream exchange ended in err, or ""
// when err isn't sax's refusal: a dial the egress filter refused, or a response the proxy refused
// (respRefused: one it couldn't read in a credential's scope or a partial one, a token response it
// couldn't substitute, an upgrade to another protocol). An upstream that couldn't be reached, or
// whose body broke while the proxy read it (errUpstreamBody), is the network's failure.
func refusedResponse(err error, respRefused bool) string {
	switch {
	case errors.Is(err, errDialRefused):
		return rec.RefusedAddress
	case !respRefused || errors.Is(err, errUpstreamBody):
		return ""
	case errors.Is(err, errTokenSub):
		return rec.RefusedTokenResponse
	case errors.Is(err, errUpgrade):
		return rec.RefusedUpgrade
	case errors.Is(err, errUnreadableResponse):
		return rec.RefusedResponse
	}
	return ""
}

// scanLimit is the largest body of known length the proxy reads whole (and, decoded, holds) to keep
// real values out of it; a larger one, one that inflates past it, or one of unknown length (a
// stream), is redacted as it streams.
const scanLimit = 16 << 20

// shield keeps every real value the agent must never get (agentRedactor: credentials' parts,
// substituted tokens) out of a response before it goes back, from any host: in its headers and
// trailers, and in its body, decoded first when it's gzip or deflate. A body of known length up
// to scanLimit is read whole: with no real value in it, it goes back byte for byte, compressed
// as it came; with one, decoded and redacted, with its new length. A larger body, or one of
// unknown length (server-sent events, a chunked stream), is decoded and redacted as it streams,
// so a value split across chunks is still replaced and nothing is too large. A body it can't
// read (several Content-Encodings, or one it can't decode: br, zstd, or a corrupt gzip) is
// refused with errUnreadableResponse when the request is in a credential's scope (inScope),
// where an echo of a real value could be; elsewhere, and for the harness's own traffic, it
// passes as it came.
//
// What it reads whole is counted against the proxy's budget of bodies held (heldBytes), given back
// once when the body it returns is closed, or at once when it fails. Past the budget a body it
// would hold for the escape check is a 502; any other streams, its textual forms redacted.
func (p *Proxy) shield(resp *http.Response, method string, inScope, harness bool) error {
	var taken int64
	err := p.shieldBody(resp, method, inScope, harness, &taken)
	if taken > 0 {
		release := sync.OnceFunc(func() { p.heldBytes.Add(-taken) })
		if err != nil || resp.Body == nil {
			release()
		} else {
			resp.Body = &releasingBody{ReadCloser: resp.Body, release: release}
		}
	}
	return err
}

// releasingBody gives back what shield held when it's closed.
type releasingBody struct {
	io.ReadCloser
	release func()
}

func (b *releasingBody) Close() error {
	defer b.release()
	return b.ReadCloser.Close()
}

// shieldBody is shield, *taken set to what it counted against heldBytes.
func (p *Proxy) shieldBody(resp *http.Response, method string, inScope, harness bool, taken *int64) error {
	// Even with nothing to keep out yet (a public client before its first grant), the body is read
	// as below: a token learned while it comes is kept out of it.
	red := p.sec.agentRedactor()
	// Headers first: a bodiless response (a redirect, a HEAD, a 204, a WebSocket's 101) is all
	// headers.
	if err := shieldHeaders(resp.Header, red, harness); err != nil {
		return err
	}
	if bodiless(resp, method) {
		return nil
	}
	refuse := func(why string) error {
		// With nothing to keep out yet, a body it can't read passes as it came, as it always has:
		// there's no value to find in it.
		if inScope && !harness && !p.sec.agentRedactor().Empty() {
			return fmt.Errorf("%w: %s", errUnreadableResponse, why)
		}
		return nil // passes as it came
	}
	enc, ok := contentEncoding(resp.Header)
	if !ok {
		return refuse(fmt.Sprintf("Content-Encoding %q", resp.Header.Values("Content-Encoding")))
	}
	encoded := enc != "" && enc != "identity"
	// In a credential's scope a document of unknown length (chunked, HTTP/2), or one whose type is
	// ambiguous, is held to its end too, up to scanLimit, so the escape check below sees it whole:
	// an echo spelled with escapes isn't caught as it streams (heldType). A stream, and anything
	// past scanLimit, is redacted as it streams.
	held := resp.ContentLength < 0 && inScope && !harness && heldType(resp.Header.Values("Content-Type"))
	var failErr error // the body's read failed partway with it (below): it streams, ending in it
	if (resp.ContentLength >= 0 && resp.ContentLength <= scanLimit) || held {
		br := &budgetReader{r: resp.Body, used: &p.heldBytes, max: p.headBudget}
		raw, err := io.ReadAll(io.LimitReader(br, scanLimit+1))
		br.done = true
		*taken = br.taken
		busy := errors.Is(err, errBusy)
		failed := err != nil && !busy
		if failed {
			failErr = err
			// The body broke off: what was read, then the same error, never a second read of a
			// body that already failed (which could read as its end). Where that isn't refused,
			// it streams below through the redaction, never raw.
			resp.Body = failedBody(raw, err, resp.Body)
			if rerr := refuse("reading: " + err.Error()); rerr != nil {
				return fmt.Errorf("%w (%w)", rerr, errUpstreamBody)
			}
		}
		if !failed && busy && (held || inScope) && !harness && !p.sec.agentRedactor().Empty() {
			// Past the budget of bodies held: one in scope can't be checked whole.
			resp.Body = restoredBody(raw, resp.Body)
			return fmt.Errorf("%w: too many bodies held at once", errUnreadableResponse)
		}
		if failed {
			// streams, below: resp.Body is failedBody's
		} else if busy {
			resp.Body = restoredBody(raw, resp.Body) // streams, below
		} else if len(raw) <= scanLimit {
			// Read to its end: the trailers (HTTP/2's, announced or not) have arrived. The values
			// are read again now: one learned while the body came is kept out too.
			red = p.sec.agentRedactor()
			if err := shieldHeaders(resp.Header, red, harness); err != nil {
				resp.Body = io.NopCloser(bytes.NewReader(raw))
				return err
			}
			if err := shieldHeaders(resp.Trailer, red, harness); err != nil {
				resp.Body = io.NopCloser(bytes.NewReader(raw))
				return err
			}
			resp.Body.Close()
			dec, whole := raw, true
			if encoded {
				// decodeBody refuses bytes after a deflate stream (raw, or a second stream), which
				// a decoder stops before: passed byte for byte, they'd reach the agent unread.
				d, err := decodeBody(enc, raw, scanLimit, false)
				switch {
				case errors.Is(err, errTooLong):
					// One that inflates past scanLimit is never held decoded: it streams, below.
					whole = false
				case err != nil:
					resp.Body = io.NopCloser(bytes.NewReader(raw))
					return refuse(enc + ": " + err.Error())
				default:
					dec = d
				}
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			if whole {
				out, _ := io.ReadAll(red.Reader(bytes.NewReader(dec)))
				if inScope && !harness && escapedHoldsValue(out, red) {
					// A real value spelled with escapes (JSON or JavaScript, HTML references,
					// percent-escapes), which no textual form catches.
					return refuse("a real value in escapes the proxy can't replace")
				}
				// A held body with trailers stays chunked: trailers only follow a chunked body.
				keepChunked := held && len(resp.Trailer) > 0
				if bytes.Equal(out, dec) && !gzipMetadata(enc, raw) {
					if held && !keepChunked {
						resp.ContentLength = int64(len(raw))
						resp.Header.Set("Content-Length", strconv.Itoa(len(raw)))
					}
					return nil // byte for byte, as it came
				}
				resp.Body = io.NopCloser(bytes.NewReader(out))
				if extra := int64(len(out) - len(raw)); extra > 0 {
					// Decoded, it's larger than it came: the budget counts what's held.
					p.heldBytes.Add(extra)
					*taken += extra
				}
				if keepChunked {
					resp.ContentLength = -1
					resp.Header.Del("Content-Length")
				} else {
					resp.ContentLength = int64(len(out))
					resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
				}
				resp.Header.Del("Content-Encoding")
				resp.Header.Del("Content-MD5")
				return nil
			}
		} else {
			resp.Body = restoredBody(raw, resp.Body) // longer than it said: stream it
		}
	}
	return p.streamShielded(resp, enc, failErr, harness, refuse)
}

// streamShielded is shieldBody's streaming end: the body decoded (enc, when encoded) and redacted
// as it streams with the values current at each read (redact.LiveReader), its trailers checked
// at its end. failErr is the error its read already failed with partway (a failedBody), if it did.
func (p *Proxy) streamShielded(resp *http.Response, enc string, failErr error, harness bool, refuse func(string) error) error {
	encoded := enc != "" && enc != "identity"
	body := io.Reader(resp.Body)
	closer := io.Closer(resp.Body)
	orig := resp.Body
	if encoded {
		head := &headRecorder{r: resp.Body}
		dec, err := decoder(enc, head)
		if err != nil {
			if failErr != nil {
				// The body broke off before its encoding's header ended: those few bytes (a gzip
				// name or comment could hold the start of a value) go nowhere, only the error.
				resp.Body = failedBody(nil, failErr, resp.Body)
				return refuse(enc + ": " + err.Error())
			}
			resp.Body = restoredBody(head.buf, resp.Body)
			return refuse(enc + ": " + err.Error())
		}
		head.buf, head.done = nil, true
		body, closer = dec, closers{dec, resp.Body}
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("Content-MD5")
	}
	// The values may change while it streams (LiveReader), and with them the body's length.
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	// resp.Trailer is read at the end: a transport may only allocate it then (unannounced
	// trailers), after this returns.
	resp.Body = &shieldBody{Reader: redact.LiveReader(body, p.sec.agentRedactor), c: closer,
		eof: func() error {
			var err error
			if encoded {
				// A decoder can end before the body it reads does (deflate's end), and the
				// trailers arrive only at the body's own end: read to it first, however far, so
				// none can arrive after they're checked. A source that fails on the way ends the
				// body with its error, not a clean end.
				_, err = io.Copy(io.Discard, orig)
			}
			p.dropUnsafeTrailers(resp.Trailer, harness)
			return err
		}}
	return nil
}

// errUnsafeHeader is a response header or trailer that still holds a real value once its escapes
// are decoded, which the proxy can't replace: the agent gets a 502.
var errUnsafeHeader = fmt.Errorf("%w: a header holds a real value in escapes the proxy can't replace", errUnreadableResponse)

// shieldHeaders keeps real values out of h (a response's headers or trailers). Every value has
// each real value's textual forms replaced (redact.MapBasic: Basic credentials decoded too). One
// that still holds a real value once its escapes are decoded (escapedHoldsValue: a percent-escape
// of a letter, which a URL-encoder leaves unescaped; a JavaScript escape; an HTML reference) is
// mended when it can be: its percent-escapes of unreserved characters decoded
// (redact.UnreservedUnescape, which a URL reads alike) and replaced again. One that can't be
// mended, or a name holding a real value under any case (net/http canonicalizes names), is
// errUnsafeHeader, except on the harness's own traffic, which keeps the textual replacement
// only, as its body does.
func shieldHeaders(h http.Header, red *redact.Redactor, harness bool) error {
	if bad := unsafeHeaders(h, red); len(bad) > 0 && !harness {
		return errUnsafeHeader
	}
	return nil
}

// dropUnsafeTrailers shields trailers that arrive after the body has gone to the agent, when a
// 502 is too late: one that can't be mended is dropped (the harness's own traffic aside).
func (p *Proxy) dropUnsafeTrailers(h http.Header, harness bool) {
	for _, k := range unsafeHeaders(h, p.sec.agentRedactor()) {
		if !harness {
			p.logf("a trailer holding a real value in escapes the proxy can't replace: dropped")
			delete(h, k)
		}
	}
}

// unsafeHeaders replaces real values in h's values as shieldHeaders says, and returns the names
// whose name or a value still holds one.
func unsafeHeaders(h http.Header, red *redact.Redactor) []string {
	if red.Empty() {
		return nil
	}
	var bad []string
	for k, vs := range h {
		unsafe := nameHoldsValue(k, red)
		for i, v := range vs {
			v = redact.MapBasic(v, red.String)
			if escapedHoldsValue([]byte(v), red) {
				if m := redact.MapBasic(redact.UnreservedUnescape(v), red.String); red.String(m) == m && !escapedHoldsValue([]byte(m), red) {
					v = m
				} else {
					unsafe = true
				}
			}
			vs[i] = v
		}
		h[k] = vs
		if unsafe {
			bad = append(bad, k)
		}
	}
	return bad
}

// nameHoldsValue reports whether a header name holds a real value under any case, as it is or
// once its escapes are decoded: net/http canonicalizes names (X-Realkey-…), so the value's own
// case is lost.
func nameHoldsValue(name string, red *redact.Redactor) bool {
	readings := []string{strings.ToLower(name)}
	redact.EachUnescaped(name, func(s string) bool {
		readings = append(readings, strings.ToLower(s))
		return true
	})
	for _, f := range red.Forms() {
		f = strings.ToLower(f)
		for _, r := range readings {
			if strings.Contains(r, f) {
				return true
			}
		}
	}
	return false
}

// stripRanges drops a request's Range and If-Range on a host a credential's scope or token URL
// names (credHost): a 206 of a stored echo is a slice of a real value shorter than any form the
// shield knows, and slices joined are the value. RFC 9110 lets a server ignore Range, so a client
// copes with the whole body. Elsewhere ranges pass (an object an in-scope API hands out from
// another host, a presigned URL, can be read in slices: docs/guarantees.md, "Not covered").
func stripRanges(h http.Header) {
	h.Del("Range")
	h.Del("If-Range")
}

// refusePartial refuses a partial response (partialContent) unless exempt (the harness's, or one
// from a host no credential names), asked for or not: a part of a body isn't passed on, shimmed or
// recorded, since its slices could spell a real value no form of it matches.
func refusePartial(resp *http.Response, exempt bool) error {
	if !exempt && partialContent(resp) {
		return fmt.Errorf("%w: a partial response (206 or multipart/byteranges)", errUnreadableResponse)
	}
	return nil
}

// partialContent reports whether a response is part of a body: a 206, or byte ranges in a 200
// (multipart/byteranges). Content-Range on a 200 (a page of a list) is not.
func partialContent(resp *http.Response) bool {
	if resp.StatusCode == http.StatusPartialContent {
		return true
	}
	for _, ct := range resp.Header.Values("Content-Type") {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			// One that doesn't parse is read by its type alone, as a lenient client would.
			mt, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(ct)), ";")
			mt = strings.TrimSpace(mt)
		}
		if mt == "multipart/byteranges" {
			return true
		}
	}
	return false
}

// bodiless reports whether a response carries no body to read: to a HEAD, a 1xx, 204 or 304.
func bodiless(resp *http.Response, method string) bool {
	return resp.Body == nil || resp.Body == http.NoBody || method == http.MethodHead ||
		resp.StatusCode/100 == 1 || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified
}

// decoder reads a gzip or deflate body (raw deflate too) as it streams. The first bytes are
// peeked for deflate's zlib header, and gzip's header is read up front: a body that doesn't start
// as its encoding says is an error.
func decoder(enc string, body io.Reader) (io.ReadCloser, error) {
	switch enc {
	case "gzip", "x-gzip":
		return gzip.NewReader(body)
	case "deflate":
		var head [2]byte
		n, err := io.ReadFull(body, head[:])
		if err != nil && n == 0 {
			return nil, err
		}
		rest := io.MultiReader(bytes.NewReader(head[:n]), body)
		// zlib's header: a check over both bytes, method 8 (deflate) and a window of at most
		// 32 KiB (CINFO 7); anything else is raw deflate.
		if n == 2 && (uint16(head[0])<<8|uint16(head[1]))%31 == 0 && head[0]&0x0f == 8 && head[0]>>4 <= 7 {
			return zlib.NewReader(rest)
		}
		return flate.NewReader(rest), nil
	}
	return nil, errEncoding
}

// closers closes each of its closers in order, returning the first error.
type closers []io.Closer

func (cs closers) Close() error {
	var first error
	for _, c := range cs {
		if err := c.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// headRecorder keeps what's read through it until done, so a body whose decoder failed on its
// first bytes can still pass as it came.
type headRecorder struct {
	r    io.Reader
	buf  []byte
	done bool
}

func (h *headRecorder) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if !h.done {
		h.buf = append(h.buf, p[:n]...)
	}
	return n, err
}

// shieldBody is a shielded body: reads go through the redactor, Close closes the decoder and the
// original, and at the end of the body the trailers (which arrive with it) are redacted too.
type shieldBody struct {
	io.Reader
	c      io.Closer
	eof    func() error // at the decoded end: an error there ends the body in place of io.EOF
	once   bool
	endErr error
}

func (b *shieldBody) Read(p []byte) (int, error) {
	if b.endErr != nil {
		return 0, b.endErr
	}
	n, err := b.Reader.Read(p)
	if err == io.EOF && !b.once {
		b.once = true
		if e := b.eof(); e != nil && e != io.EOF {
			b.endErr = e
			return n, e
		}
	}
	return n, err
}

func (b *shieldBody) Close() error { return b.c.Close() }

// escapedHoldsValue reports whether a real value can be read from body once its escapes are
// decoded (redact.EachUnescaped: JavaScript and JSON escapes, HTML references, percent-escapes,
// nested), wherever they stand: in JSON, JSONP, a script or HTML holding JSON.
func escapedHoldsValue(body []byte, red *redact.Redactor) bool {
	return redact.EachUnescaped(string(body), func(s string) bool { return red.String(s) == s })
}

// gzipMetadata reports whether a gzip body's members carry a name, a comment or extra fields: bytes
// the decoded text doesn't hold, so the body can't go on as it came unread (it goes decoded).
func gzipMetadata(enc string, raw []byte) bool {
	if enc != "gzip" && enc != "x-gzip" {
		return false
	}
	src := bytes.NewReader(raw)
	zr, err := gzip.NewReader(src)
	if err != nil {
		return true
	}
	zr.Multistream(false)
	for {
		if zr.Name != "" || zr.Comment != "" || len(zr.Extra) > 0 {
			return true
		}
		if _, err := io.Copy(io.Discard, zr); err != nil {
			return true
		}
		if src.Len() == 0 {
			return false
		}
		if zr.Reset(src) != nil {
			return true
		}
		zr.Multistream(false)
	}
}

// heldType reports whether a response of unknown length in scope is held whole for the escape
// check: a document (JSON, text but an event stream, JavaScript, XML, a form), or a type a client
// might read as one because it's ambiguous: none, several, one with a comma, or one that doesn't
// parse. Any other single type is a stream (server-sent events, JSON lines, an event stream's
// binary frames, multipart, gRPC, octet-stream) and goes as it comes, its textual forms redacted:
// holding it would hold back its headers and, for one that never ends, everything.
func heldType(cts []string) bool {
	if len(cts) != 1 || strings.Contains(cts[0], ",") {
		return true
	}
	mt, _, err := mime.ParseMediaType(cts[0])
	if err != nil {
		return true
	}
	switch mt {
	case "text/event-stream", "application/x-ndjson", "application/jsonl", "application/json-seq",
		"application/stream+json", "application/x-json-stream":
		return false
	case "application/x-www-form-urlencoded", "application/xml", "application/ecmascript":
		return true
	}
	return jsonType(cts[0]) || strings.HasPrefix(mt, "text/") || strings.HasSuffix(mt, "javascript") || strings.HasSuffix(mt, "+xml")
}

// failedBody is a body whose read failed with err after read: read, then err on every later
// read, closing rest (the body that failed) on Close.
func failedBody(read []byte, err error, rest io.ReadCloser) io.ReadCloser {
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), &errReader{err: err}), rest}
}

// errReader returns err on every read.
type errReader struct{ err error }

func (r *errReader) Read([]byte) (int, error) { return 0, r.err }
