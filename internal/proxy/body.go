package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/standardax/sax/internal/redact"
)

// The swappers rewrite one part of a request: pairs are placeholder (or substitute) → real.

func rawReplacer(pairs [][2]string) *strings.Replacer { return replacer(clone(pairs)) }

func clone(p [][2]string) [][2]string { return append([][2]string(nil), p...) }

// queryReplacer swaps in a query string or form body: the escaped and raw placeholder both
// become the escaped real value.
func queryReplacer(pairs [][2]string) *strings.Replacer {
	var out [][2]string
	for _, p := range pairs {
		out = append(out, [2]string{url.QueryEscape(p[0]), url.QueryEscape(p[1])}, [2]string{url.PathEscape(p[0]), url.QueryEscape(p[1])}, [2]string{p[0], url.QueryEscape(p[1])})
	}
	return replacer(out)
}

// swapHeader swaps in every header value, decoding Basic credentials.
func swapHeader(h http.Header, pairs [][2]string) {
	r := rawReplacer(pairs)
	for k, vs := range h {
		for i, v := range vs {
			vs[i] = mapBasic(v, r.Replace)
		}
		h[k] = vs
	}
}

// errEncoding is a Content-Encoding the proxy can't decode.
var errEncoding = errors.New("unsupported content encoding")

// contentEncoding is a header's Content-Encoding, lowercase ("" for none). ok is false when it
// names several (in one value or in several headers: a server may apply them all, and the proxy
// decodes one) or one decodeBody can't read.
func contentEncoding(h http.Header) (enc string, ok bool) {
	var encs []string
	for _, v := range h.Values("Content-Encoding") {
		for _, e := range strings.Split(v, ",") {
			if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
				encs = append(encs, e)
			}
		}
	}
	switch len(encs) {
	case 0:
		return "", true
	case 1:
		switch encs[0] {
		case "identity", "gzip", "x-gzip", "deflate":
			return encs[0], true
		}
	}
	return "", false
}

// requestEncoding is contentEncoding for a request's body: it also reads br and zstd, which an
// agent's client may compress a request with. Responses stay on contentEncoding's codings
// (acceptEncoding asks upstreams for them): a zstd skippable frame or a brotli metadata block
// carries bytes the decoded text doesn't hold, which a response forwarded as it came (shieldBody)
// would pass unread.
func requestEncoding(h http.Header) (enc string, ok bool) {
	if enc, ok = contentEncoding(h); ok {
		return enc, true
	}
	var encs []string
	for _, v := range h.Values("Content-Encoding") {
		for _, e := range strings.Split(v, ",") {
			if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
				encs = append(encs, e)
			}
		}
	}
	if len(encs) == 1 && (encs[0] == "br" || encs[0] == "zstd") {
		return encs[0], true
	}
	return "", false
}

// decodeRequestHeld is decodeHeaderHeld for a request's body: its Content-Encoding read by
// requestEncoding (br and zstd too).
func decodeRequestHeld(h http.Header, b []byte, limit int64, hold *bodyHold) ([]byte, bool) {
	enc, ok := requestEncoding(h)
	if !ok {
		return nil, false
	}
	out, err := decodeRequestBody(enc, b, limit, false, hold)
	return out, err == nil
}

// decodeRequest is decodeRequestHeld with nothing counted.
func decodeRequest(h http.Header, b []byte, limit int64) ([]byte, bool) {
	return decodeRequestHeld(h, b, limit, nil)
}

// decodeRequestPartial is decodeHeaderPartial for a request's body (requestEncoding).
func decodeRequestPartial(h http.Header, b []byte, limit int64) ([]byte, bool) {
	enc, ok := requestEncoding(h)
	if !ok {
		return nil, false
	}
	out, err := decodeRequestBody(enc, b, limit, true, nil)
	return out, err == nil
}

// swappedDigests are the headers a compressed request body sent decoded after a swap loses beside
// its Content-Encoding: digests of the bytes the agent sent, which the body no longer is.
var swappedDigests = []string{"Content-Encoding", "Content-Md5", "Content-Digest", "Digest", "Repr-Digest"}

// zstdMaxWindow is the largest zstd window a request body may use: RFC 8878's recommended decoder
// support (8 MiB). A frame asking for more doesn't decode, and the body is unreadable.
const zstdMaxWindow = 8 << 20

// windowedDecodes bounds the br and zstd decodes running at once: each holds its window (up to
// 16 MiB for brotli, zstdMaxWindow for zstd) beside the bytes it decodes, which the held-bytes
// budget counts as they're read but the window isn't, so at most this many windows are held. A
// decode waits at most windowWait for a slot, then fails busy (errBusy: the request gets the
// proxy's 503, as past the budget), so a handler never waits on others indefinitely.
var windowedDecodes = make(chan struct{}, 4)

// windowWait is how long a br or zstd decode waits for a slot (windowedDecodes).
var windowWait = 5 * time.Second

// decodeRequestBody is decodeBodyHeld for a request's body, br and zstd included. The decoded
// bytes count against hold and limit as gzip's do; a stream that doesn't end cleanly where the
// body does (corrupt, cut short, bytes after it) fails it strictly; a window past the format's
// standard (brotli's large window) or zstdMaxWindow fails it.
func decodeRequestBody(enc string, b []byte, limit int64, partial bool, hold *bodyHold) ([]byte, error) {
	enc = strings.ToLower(strings.TrimSpace(enc))
	if enc != "br" && enc != "zstd" {
		return decodeBodyHeld(enc, b, limit, partial, hold)
	}
	select {
	case windowedDecodes <- struct{}{}:
	default:
		t := time.NewTimer(windowWait)
		select {
		case windowedDecodes <- struct{}{}:
			t.Stop()
		case <-t.C:
			if hold != nil {
				hold.busy = true
			}
			return nil, errBusy
		}
	}
	defer func() { <-windowedDecodes }()
	var r io.Reader
	switch enc {
	case "br":
		r = brotli.NewReader(bytes.NewReader(b)) // standard windows only: a large-window stream fails
	case "zstd":
		if end, ok := zstdFrameEnd(b); !partial && (!ok || end != len(b)) {
			// One frame, starting at the body's first byte and ending at its last: a skippable
			// frame or a second frame (which klauspost's reader would skip or decode) could hold
			// bytes a server reading the body some other way sees.
			return nil, errors.New("zstd: not exactly one frame")
		}
		zr, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(zstdMaxWindow))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		r = zr
	}
	return readDecoded(hold.reader(r), limit, partial, hold)
}

// zstdMagic starts a zstd frame (RFC 8878 3.1.1).
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// zstdFrameEnd is where the zstd frame at the start of b ends (RFC 8878 3.1.1: the frame header,
// its blocks to the last, and the checksum when the header says so), and whether b starts with a
// frame (not a skippable one) that parses that far.
func zstdFrameEnd(b []byte) (int, bool) {
	if len(b) < 6 || !bytes.Equal(b[:4], zstdMagic) {
		return 0, false
	}
	fhd := b[4]
	if fhd&0x08 != 0 { // the reserved bit
		return 0, false
	}
	single, checksum := fhd&0x20 != 0, fhd&0x04 != 0
	i := 5
	if !single {
		i++ // the window descriptor
	}
	i += [4]int{0, 1, 2, 4}[fhd&3] // the dictionary ID
	fcs := [4]int{0, 2, 4, 8}[fhd>>6]
	if fhd>>6 == 0 && single {
		fcs = 1
	}
	i += fcs
	for {
		if i+3 > len(b) {
			return 0, false
		}
		h := int(b[i]) | int(b[i+1])<<8 | int(b[i+2])<<16
		i += 3
		switch size := h >> 3; (h >> 1) & 3 {
		case 0, 2: // raw, compressed: size bytes
			i += size
		case 1: // RLE: one byte
			i++
		default: // reserved
			return 0, false
		}
		if i > len(b) {
			return 0, false
		}
		if h&1 != 0 { // the last block
			break
		}
	}
	if checksum {
		i += 4
	}
	return i, i <= len(b)
}

// readDecoded reads a decoder's output: in partial (a capped capture) at most limit bytes, as far
// as a stream cut short goes; strictly, the whole stream, failing on any error or past limit. The
// br and zstd readers fail on bytes after their stream themselves (brotli: excessive input; zstd:
// a frame that doesn't parse).
func readDecoded(r io.Reader, limit int64, partial bool, hold *bodyHold) ([]byte, error) {
	if partial {
		out, err := io.ReadAll(io.LimitReader(r, limit))
		if hold != nil && hold.busy {
			return nil, errBusy
		}
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && len(out) == 0 {
			return nil, err
		}
		return out, nil
	}
	out, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > limit {
		return nil, errTooLong
	}
	return out, nil
}

// unencoded reports whether a body under h is sent as it is: no Content-Encoding, or identity.
func unencoded(h http.Header) bool {
	enc, ok := contentEncoding(h)
	return ok && (enc == "" || enc == "identity")
}

// decodeHeader decodes b whole by h's Content-Encoding (contentEncoding); ok is false when it
// can't: an encoding it doesn't read, a stream cut short, corrupt or followed by other bytes, or
// more than limit bytes decoded. Guards, swapping, spend, shims and the cassette read bodies
// this way, since the upstream (or the agent) may read more of a body than a lenient decoder
// did.
func decodeHeader(h http.Header, b []byte, limit int64) ([]byte, bool) {
	return decodeHeaderHeld(h, b, limit, nil)
}

// decodeHeaderHeld is decodeHeader with what it decodes counted, as it's read, against hold (nil:
// not counted), so a body that decodes past the proxy's budget stops there rather than after.
func decodeHeaderHeld(h http.Header, b []byte, limit int64, hold *bodyHold) ([]byte, bool) {
	enc, ok := contentEncoding(h)
	if !ok {
		return nil, false
	}
	out, err := decodeBodyHeld(enc, b, limit, false, hold)
	return out, err == nil
}

// decodeHeaderPartial is decodeHeader for a capped record capture: a body cut short decodes as
// far as it goes, and at most limit bytes are kept. Only the record reads bodies this way.
func decodeHeaderPartial(h http.Header, b []byte, limit int64) ([]byte, bool) {
	enc, ok := contentEncoding(h)
	if !ok {
		return nil, false
	}
	out, err := decodeBody(enc, b, limit, true)
	return out, err == nil
}

// jsonType reports whether a Content-Type is JSON (application/json or a +json type).
func jsonType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json"))
}

// formType reports whether a Content-Type is application/x-www-form-urlencoded.
func formType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "application/x-www-form-urlencoded"
}

// textType reports whether a Content-Type is text/plain, or missing.
func textType(ct string) bool {
	if ct == "" {
		return true
	}
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "text/plain"
}

// errTooLong is a body that decodes to more than its limit.
var errTooLong = errors.New("decoded body over the limit")

// decodeBody decodes b by Content-Encoding. Strictly (partial false), any error decoding, bytes
// after the stream, or more than limit bytes decoded fail it. partial (a capped capture) reads at
// most limit bytes and decodes a body cut short as far as it goes.
func decodeBody(enc string, b []byte, limit int64, partial bool) ([]byte, error) {
	return decodeBodyHeld(enc, b, limit, partial, nil)
}

// decodeBodyHeld is decodeBody counting the bytes it decodes against hold (bodyHold.reader).
func decodeBodyHeld(enc string, b []byte, limit int64, partial bool, hold *bodyHold) ([]byte, error) {
	enc = strings.ToLower(strings.TrimSpace(enc))
	var r io.Reader
	src := bytes.NewReader(b) // a deflate stream's source, to find bytes after it
	switch enc {
	case "", "identity":
		if !partial && int64(len(b)) > limit {
			return nil, errTooLong
		}
		return b, nil
	case "gzip", "x-gzip":
		// Multistream: bytes after a member must be another member, or reading fails.
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		r = zr
	case "deflate":
		if zr, err := zlib.NewReader(src); err == nil {
			r = zr
		} else {
			src = bytes.NewReader(b)
			r = flate.NewReader(src)
		}
	default:
		return nil, errEncoding
	}
	r = hold.reader(r)
	if partial {
		out, err := io.ReadAll(io.LimitReader(r, limit))
		if hold != nil && hold.busy {
			return nil, errBusy
		}
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && len(out) == 0 {
			return nil, err
		}
		return out, nil
	}
	out, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > limit {
		return nil, errTooLong
	}
	if enc == "deflate" && src.Len() > 0 {
		return nil, errors.New("bytes after the deflate stream")
	}
	return out, nil
}

// acceptEncoding keeps, of an Accept-Encoding value (every header's joined with commas), only the
// encodings the proxy can decode (contentEncoding: gzip, x-gzip, deflate, identity), so upstreams
// answer in one it can: br, zstd, dcb, "*" and any encoding it doesn't know are dropped. It
// returns "" when nothing is left.
func acceptEncoding(v string) string {
	var keep []string
	for _, e := range strings.Split(v, ",") {
		e = strings.TrimSpace(e)
		switch strings.ToLower(strings.TrimSpace(strings.SplitN(e, ";", 2)[0])) {
		case "gzip", "x-gzip", "deflate", "identity":
			keep = append(keep, e)
		}
	}
	return strings.Join(keep, ", ")
}

// replacer builds a single-pass replacer from pairs, longest old string first, dropping empty
// and duplicate olds and no-op pairs. For swapping; redaction is internal/redact's.
func replacer(pairs [][2]string) *strings.Replacer {
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i][0]) > len(pairs[j][0]) })
	seen := map[string]bool{}
	var args []string
	for _, p := range pairs {
		if p[0] == "" || p[0] == p[1] || seen[p[0]] {
			continue
		}
		seen[p[0]] = true
		args = append(args, p[0], p[1])
	}
	return strings.NewReplacer(args...)
}

// jsonEscape is v as it appears inside a JSON string (redact's, so swapping and redaction agree).
func jsonEscape(v string, html bool) string { return redact.JSONEscape(v, html) }
