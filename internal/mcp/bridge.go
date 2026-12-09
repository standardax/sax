package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Bridge relays a stdio MCP session to a remote server, for the chat harness (sax-mcp-tap
// --remote): JSON-RPC lines on Stdin are sent to the server over streamable HTTP (or the older
// SSE transport, when the URL ends in /sse), and what it answers is written to Stdout, a line per
// message. It runs in the agent's container, so its requests go through the run's proxy (the
// proxy variables, the run's CA), which records and guards the server's tool calls as it does any
// client's: the bridge itself records nothing.
type Bridge struct {
	URL    string
	Header map[string]string // e.g. the credential's placeholder in Authorization
	Client *http.Client      // nil: proxy from the environment
	Stdin  io.Reader
	Stdout io.Writer

	outMu    sync.Mutex
	mu       sync.Mutex
	session  string // Mcp-Session-Id
	protocol string // the negotiated protocol version, sent as MCP-Protocol-Version
	messages string // the SSE transport's endpoint for posts
	wg       sync.WaitGroup
	sseDone  chan struct{} // closed when the SSE transport's reader has stopped writing (openSSE)

	defOnce sync.Once
	def     *http.Client // the client when Client is nil, made once
}

// client is Client, else one client for the bridge's life (proxy from the environment), so its
// connections are reused rather than a transport made, and left idle, per request.
func (b *Bridge) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	b.defOnce.Do(func() {
		b.def = &http.Client{
			Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, IdleConnTimeout: 90 * time.Second},
			// Header (a credential's placeholder) goes with every hop, so a redirect may stay on
			// the server's own origin only.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				if o := via[0].URL; req.URL.Scheme != o.Scheme || req.URL.Host != o.Host {
					return fmt.Errorf("the server redirected to another origin, %s://%s", req.URL.Scheme, req.URL.Host)
				}
				return nil
			},
		}
	})
	return b.def
}

// write relays one message as one line: compacted, so a server's pretty-printed JSON doesn't
// break stdio's line framing (anything not JSON has its line breaks turned to spaces).
func (b *Bridge) write(msg []byte) {
	msg = bytes.TrimSpace(msg)
	if len(msg) == 0 {
		return
	}
	var c bytes.Buffer
	if json.Compact(&c, msg) == nil {
		msg = c.Bytes()
	} else {
		msg = bytes.Map(func(r rune) rune {
			if r == '\n' || r == '\r' {
				return ' '
			}
			return r
		}, msg)
	}
	b.outMu.Lock()
	defer b.outMu.Unlock()
	_, _ = b.Stdout.Write(append(append([]byte(nil), msg...), '\n'))
}

// fail answers a request the server couldn't be asked with a JSON-RPC error, so the client isn't
// left waiting.
func (b *Bridge) fail(line []byte, err error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &req) != nil || len(req.ID) == 0 || req.Method == "" {
		return
	}
	resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID,
		"error": map[string]any{"code": -32603, "message": "the MCP server couldn't be reached: " + err.Error()}})
	b.write(resp)
}

// Run relays until Stdin ends or ctx is done, then closes the session; it returns ctx's error if
// ctx ended it.
func (b *Bridge) Run(ctx context.Context) error {
	if u, err := url.Parse(b.URL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("%q isn't an http(s) URL", b.URL)
	}
	sse := isSSE(b.URL)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if sse {
		if err := b.openSSE(ctx); err != nil {
			return err
		}
		// Run returns only once the stream's reader has stopped: nothing is written after it.
		defer func() {
			cancel()
			<-b.sseDone
		}()
	}
	// Stdin is read on its own goroutine, so a done ctx ends Run though no line or EOF comes.
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		r := bufio.NewReader(b.Stdin)
		for {
			line, over, err := readLine(r, tapLineLimit) // one longer is dropped whole, never held (tap's rule)
			if t := bytes.TrimSpace(line); len(t) > 0 && !over {
				select {
				case lines <- append([]byte(nil), t...):
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	var runErr error
loop:
	for {
		var msg []byte
		select {
		case <-ctx.Done():
			runErr = ctx.Err()
			break loop
		case m, ok := <-lines:
			if !ok {
				break loop
			}
			msg = m
		}
		if sse {
			if perr := b.post(ctx, b.messagesURL(), msg, false); perr != nil {
				b.fail(msg, perr)
			}
		} else if isInitialize(msg) {
			// The session's ID and protocol come from initialize's answer: everything after
			// waits for it.
			if perr := b.post(ctx, b.URL, msg, true); perr != nil {
				b.fail(msg, perr)
			}
		} else if isMethod(msg, "notifications/initialized") {
			// Before any request, as the session's lifecycle requires.
			if perr := b.post(ctx, b.URL, msg, false); perr != nil {
				b.fail(msg, perr)
			}
		} else {
			// Others in parallel, as a client's parallel tool calls are.
			b.wg.Add(1)
			go func() {
				defer b.wg.Done()
				if perr := b.post(ctx, b.URL, msg, false); perr != nil {
					b.fail(msg, perr)
				}
			}()
		}
	}
	b.wg.Wait()
	if !sse {
		b.close(ctx)
	}
	return runErr
}

func isSSE(u string) bool {
	p, err := url.Parse(u)
	return err == nil && strings.HasSuffix(strings.TrimSuffix(p.Path, "/"), "/sse")
}

func isInitialize(msg []byte) bool { return isMethod(msg, "initialize") }

func isMethod(msg []byte, method string) bool {
	var m struct {
		Method string `json:"method"`
	}
	return json.Unmarshal(msg, &m) == nil && m.Method == method
}

func (b *Bridge) headers(req *http.Request) {
	for k, v := range b.Header {
		req.Header.Set(k, v)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != "" {
		req.Header.Set("Mcp-Session-Id", b.session)
	}
	if b.protocol != "" {
		req.Header.Set("MCP-Protocol-Version", b.protocol)
	}
}

// post sends one message and relays the answer: a JSON body, or an event stream's messages.
func (b *Bridge) post(ctx context.Context, endpoint string, msg []byte, initialize bool) error {
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(msg))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	b.headers(req)
	resp, err := b.client().Do(req)
	if err != nil {
		return unwrapURL(err)
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" && initialize {
		b.mu.Lock()
		b.session = s
		b.mu.Unlock()
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return errors.New(strings.TrimSpace(fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(body)))))
	}
	if endpoint != b.URL && isSSE(b.URL) {
		// The SSE transport answers on its stream.
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		// Read up to the answer to msg's id, then close the stream: a server may hold it open, and
		// initialize's answer gates every later message.
		id := requestID(msg)
		return readEvents(resp.Body, maxMessage, func(event, data string) bool {
			if event == "" || event == "message" {
				b.answer([]byte(data), initialize)
				return id != nil && answers([]byte(data), id)
			}
			return false
		})
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMessage+1))
	if err != nil {
		return err
	}
	if len(body) > maxMessage {
		return fmt.Errorf("the server's answer is over %d MiB", maxMessage>>20)
	}
	b.answer(body, initialize)
	return nil
}

// answer relays a server message, noting the protocol version initialize's result names.
func (b *Bridge) answer(msg []byte, initialize bool) {
	if initialize {
		var r struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if json.Unmarshal(msg, &r) == nil && r.Result.ProtocolVersion != "" {
			b.mu.Lock()
			b.protocol = r.Result.ProtocolVersion
			b.mu.Unlock()
		}
	}
	b.write(msg)
}

// close ends a streamable HTTP session (DELETE with its ID), as a client that's done does.
func (b *Bridge) close(ctx context.Context) {
	b.mu.Lock()
	s := b.session
	b.mu.Unlock()
	if s == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "DELETE", b.URL, nil)
	if err != nil {
		return
	}
	b.headers(req)
	if resp, err := b.client().Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

// openSSE opens the SSE transport's stream and waits for its endpoint event; the stream's
// messages are relayed until it ends.
func (b *Bridge) openSSE(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "GET", b.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	b.headers(req)
	resp, err := b.client().Do(req)
	if err != nil {
		return unwrapURL(err)
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return fmt.Errorf("HTTP %d opening the SSE stream", resp.StatusCode)
	}
	ready := make(chan error, 1)
	b.sseDone = make(chan struct{})
	go func() {
		defer close(b.sseDone)
		defer resp.Body.Close()
		got := false
		err := readEvents(resp.Body, maxMessage, func(event, data string) bool {
			switch event {
			case "endpoint":
				u, perr := url.Parse(b.URL)
				if perr == nil {
					var ref *url.URL
					if ref, perr = url.Parse(strings.TrimSpace(data)); perr == nil {
						// The server's own origin only: the headers go with every post.
						if to := u.ResolveReference(ref); to.Scheme != u.Scheme || to.Host != u.Host {
							perr = fmt.Errorf("the SSE stream named an endpoint on another origin, %s://%s", to.Scheme, to.Host)
						} else {
							b.mu.Lock()
							b.messages = to.String()
							b.mu.Unlock()
						}
					}
				}
				if !got {
					got = true
					ready <- perr
				}
			case "", "message":
				b.write([]byte(data))
			}
			return false
		})
		if !got {
			if err == nil {
				err = errors.New("the SSE stream ended before naming its endpoint")
			}
			ready <- err
		}
	}()
	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Bridge) messagesURL() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.messages
}

// maxMessage is the largest message the relay takes from a server (an event's data line is
// bounded the same, by readEvents' buffer).
const maxMessage = 64 << 20

// requestID is a JSON-RPC request's id, nil for a notification or anything else.
func requestID(msg []byte) json.RawMessage {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(msg, &m) != nil || m.Method == "" || len(m.ID) == 0 || string(m.ID) == "null" {
		return nil
	}
	return m.ID
}

// answers reports whether msg is the response (a result or an error) to the request with id,
// compared by type and value.
func answers(msg []byte, id json.RawMessage) bool {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(msg, &m) != nil || m.Method != "" || m.Result == nil && m.Error == nil {
		return false
	}
	return sameID(m.ID, id)
}

// sameID compares two JSON-RPC ids by type and value: each compacted, a string or a number
// alone (an object or array id is no id, and never matches).
func sameID(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	if k := ca.Bytes(); len(k) == 0 || k[0] == '{' || k[0] == '[' {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// readEvents reads a text/event-stream, calling f with each event's name and data, until f says
// it's done.
func readEvents(r io.Reader, max int, f func(event, data string) (done bool)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxMessage)
	var event string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if len(data) > 0 && f(event, strings.Join(data, "\n")) {
				return nil
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if len(data) > 0 {
		f(event, strings.Join(data, "\n"))
	}
	return sc.Err()
}

// unwrapURL drops a *url.Error's repetition of the URL.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// closeTimeout bounds the DELETE that ends a session.
var closeTimeout = 5 * time.Second
