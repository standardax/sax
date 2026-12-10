// The readers the proxy wraps bodies in: counting, reading a head, capturing a response and calling done before its last bytes.

package proxy

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
)

// countingReader counts what's read through it. The transport reads it on its own goroutine
// while finish may read the count: n is atomic.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// headBudget is the most memory the request bodies being read whole at once (each up to
// swapLimit) may take together; a request that would pass it is refused with a 503.
const headBudget = 256 << 20

// errBusy is a request body refused because the bodies held at once would pass headBudget.
var errBusy = errors.New("too many request bodies held at once")

// budgetReader counts the bytes read through it against a shared budget of bytes held, until
// done: a read that passes max fails with errBusy. taken is what it counted, for releasing.
type budgetReader struct {
	r     io.Reader
	used  *atomic.Int64
	max   int64
	taken int64
	done  bool
}

func (b *budgetReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 && !b.done {
		b.taken += int64(n)
		if b.used.Add(int64(n)) > b.max {
			return n, errBusy
		}
	}
	return n, err
}

// bodyHold is the budget a request body is decoded against in admission (admitIn.hold): the
// proxy's bodies held at once (heldBytes, headBudget). taken is what the decode counted, to give
// back when the exchange ends; busy, that it would have passed the budget, where decoding stopped.
// A nil bodyHold counts nothing (Blocks, the meter).
type bodyHold struct {
	used  *atomic.Int64
	max   int64
	taken int64
	busy  bool
}

// reader counts what's read through r against h.
func (h *bodyHold) reader(r io.Reader) io.Reader {
	if h == nil {
		return r
	}
	return &holdReader{r: r, h: h}
}

type holdReader struct {
	r io.Reader
	h *bodyHold
}

func (hr *holdReader) Read(p []byte) (int, error) {
	n, err := hr.r.Read(p)
	if n > 0 {
		hr.h.taken += int64(n)
		if hr.h.used.Add(int64(n)) > hr.h.max {
			hr.h.busy = true
			return n, errBusy
		}
	}
	return n, err
}

// readHead reads up to limit bytes of body. If there's more, rest streams the remainder.
func readHead(body io.Reader, limit int64) (head []byte, rest *countingReader, err error) {
	if body == nil || body == http.NoBody {
		return nil, nil, nil
	}
	head, err = io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return head, nil, err
	}
	if int64(len(head)) > limit {
		return head, &countingReader{r: body}, nil
	}
	return head, nil, nil
}

// capture keeps the first max bytes of a response body as it streams to the client.
type capture struct {
	rc  io.ReadCloser
	max int64
	buf []byte
	n   int64
}

func (c *capture) Read(b []byte) (int, error) {
	n, err := c.rc.Read(b)
	if n > 0 {
		c.n += int64(n)
		if room := c.max - int64(len(c.buf)); room > 0 {
			c.buf = append(c.buf, b[:min(int64(n), room)]...)
		}
	}
	return n, err
}

func (c *capture) Close() error { return c.rc.Close() }

// lastRead calls done before handing on a response's last bytes: those that complete the
// Content-Length the client was given, else the read that ends the body (EOF or an error). A
// response without a length ends for the client only once the handler returns, after done.
type lastRead struct {
	rc   io.ReadCloser
	left int64 // bytes of the declared length still to come; -1 when none was declared
	done func()
}

func (l *lastRead) Read(b []byte) (int, error) {
	n, err := l.rc.Read(b)
	if l.left >= 0 {
		l.left -= int64(n)
	}
	if err != nil || l.left == 0 {
		l.done()
	}
	return n, err
}

func (l *lastRead) Close() error { return l.rc.Close() }

// declaredLength is a response's Content-Length as the client is told it, -1 when there is none.
func declaredLength(h http.Header) int64 {
	n, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// holdDecoded counts what reading the body for guards made beside its head (a decoded copy, a
// second reading, the two joined) against the budget of bodies held, given back with the head;
// false when it would pass the budget.
func (p *Proxy) holdDecoded(e *entry, decoded int64) bool {
	var n int64
	seen := [][]byte{e.head}
	for _, b := range [][]byte{e.gr.body, e.gr.alt, e.usingBody} {
		if len(b) == 0 || slices.ContainsFunc(seen, func(s []byte) bool { return len(s) > 0 && &s[0] == &b[0] }) {
			continue
		}
		seen = append(seen, b)
		n += int64(len(b))
	}
	n = max(0, n-decoded) // what admission's decode already counted (bodyHold)
	if n == 0 {
		return true
	}
	if p.heldBytes.Add(n) > p.headBudget {
		p.heldBytes.Add(-n)
		return false
	}
	head := e.releaseHead
	var once sync.Once
	e.releaseHead = func() {
		once.Do(func() {
			if head != nil {
				head()
			}
			p.heldBytes.Add(-n)
		})
	}
	return true
}
