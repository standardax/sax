package proxy

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// socketRWC is a harness socket's upstream for its unit tests: Write keeps what goes upstream,
// Read serves the server's bytes queued with serve (EOF once they run out).
type socketRWC struct {
	mu   sync.Mutex
	up   bytes.Buffer
	down bytes.Buffer
}

func (f *socketRWC) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up.Write(b)
}

func (f *socketRWC) Read(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down.Len() == 0 {
		return 0, io.EOF
	}
	return f.down.Read(b)
}

func (f *socketRWC) Close() error { return nil }

func (f *socketRWC) serve(msgs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range msgs {
		f.down.Write(wsFrame(true, 0x1, []byte(m), false))
	}
}

func (f *socketRWC) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up.Len()
}

func socketMeter(t *testing.T, cap float64) *harnessMeter {
	t.Helper()
	return newHarnessMeter(Config{OutDir: t.TempDir(), Harness: &HarnessKey{CapUSD: cap, Prices: meterPrices,
		Ceiling: HarnessPrice{Input: 3, Output: 15}}})
}

func (m *harnessMeter) snapshot() HarnessSpend {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spend
}

// readSocket reads the server's queued bytes through the socket, stopping before its end (an EOF
// would end the socket).
func readSocket(s *harnessSocket) {
	rwc := s.rwc.(*socketRWC)
	buf := make([]byte, 64<<10)
	for {
		rwc.mu.Lock()
		left := rwc.down.Len()
		rwc.mu.Unlock()
		if left == 0 {
			return
		}
		if _, err := s.Read(buf); err != nil {
			return
		}
	}
}

func clientMsg(m string) []byte { return wsFrame(true, 0x1, []byte(m), true) }

const (
	wsCreate = `{"type":"response.create","model":"gpt-6.2-sol"}`
	// $14 at the test's prices.
	wsCompletedBig = `{"type":"response.completed","response":{"id":"resp_1","model":"gpt-6.2-sol","status":"completed","output":[],"usage":{"input_tokens":2000000,"output_tokens":1000000}}}`
)

// S2-SA4-1: an error event the client provoked (a message the server can't read, sent after a
// create) never makes the create's response free: a response's end is paired with its create by
// the response's ID, an error naming no response once the client sent other messages is
// unmetered, and a terminal event the socket can't pair with a create is counted, priced and as
// unmetered, never dropped.
func TestHarnessSocketErrorDoesNotEndAResponse(t *testing.T) {
	for _, c := range []struct {
		name      string
		server    []string
		usd       float64
		calls     int
		unmetered int
	}{
		{"error before the response started", []string{
			`{"type":"error","error":{"message":"unknown event type"}}`,
			wsCompletedBig,
		}, 14, 1, 1}, // the error is unmetered (the client sent another message); the completion settles the create
		{"error after the response started", []string{
			`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
			`{"type":"error","error":{"message":"unknown event type"}}`,
			wsCompletedBig,
		}, 14, 1, 0},
		{"a cancelled response with no usage", []string{
			`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
			`{"type":"response.cancelled","response":{"id":"resp_1","status":"cancelled","usage":null}}`,
		}, 0, 0, 1},
		{"an error naming the started response", []string{
			`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
			`{"type":"error","response_id":"resp_1","error":{"message":"server_error"}}`,
		}, 0, 0, 1},
		{"an error naming no response, after another message", []string{
			`{"type":"error","error":{"message":"invalid model"}}`,
		}, 0, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			hm := socketMeter(t, 0)
			rwc := &socketRWC{}
			s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
			if _, err := s.Write(clientMsg(wsCreate)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Write(clientMsg(`{"type":"bogus"}`)); err != nil {
				t.Fatal(err)
			}
			rwc.serve(c.server...)
			readSocket(s)
			hs := hm.snapshot()
			if !near(hs.USD, c.usd) || hs.Calls != c.calls || hs.Unmetered != c.unmetered {
				t.Errorf("spend %+v, want $%v, %d calls, %d unmetered", hs, c.usd, c.calls, c.unmetered)
			}
		})
	}
}

// A terminal event that arrives with no create pending is counted, priced and as unmetered: under
// a cap, the next create is refused.
func TestHarnessSocketUnpairedEndClosesTheCap(t *testing.T) {
	hm := socketMeter(t, 100)
	rwc := &socketRWC{}
	s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	rwc.serve(wsCompletedBig)
	readSocket(s)
	if hs := hm.snapshot(); !near(hs.USD, 14) || hs.Unmetered != 1 {
		t.Errorf("spend %+v", hs)
	}
	if !hm.closed() {
		t.Error("the cap is open after an unpaired response")
	}
}

// Responses on one socket are each settled by their own ID, in any order, priced by the model
// their create named when the answer names none (S2-SA4-25).
func TestHarnessSocketPairsByID(t *testing.T) {
	hm := socketMeter(t, 0)
	rwc := &socketRWC{}
	s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	if _, err := s.Write(append(clientMsg(`{"type":"response.create","model":"gpt-6.2-sol"}`), clientMsg(`{"type":"response.create","model":"claude-haiku-5-5"}`)...)); err != nil {
		t.Fatal(err)
	}
	rwc.serve(
		`{"type":"response.created","response":{"id":"a","status":"in_progress"}}`,
		`{"type":"response.created","response":{"id":"b","status":"in_progress"}}`,
		`{"type":"response.completed","response":{"id":"b","status":"completed","usage":{"input_tokens":1000000,"output_tokens":0}}}`,
		`{"type":"response.completed","response":{"id":"a","status":"completed","usage":{"input_tokens":1000000,"output_tokens":0}}}`,
	)
	readSocket(s)
	// gpt-6.2-sol $2 + claude-haiku-5-5 $1 per million input tokens.
	if hs := hm.snapshot(); !near(hs.USD, 3) || hs.Calls != 2 || hs.Unmetered != 0 || hs.Unpriced != 0 {
		t.Errorf("spend %+v", hs)
	}
}

// S2-SA4-2: a create's settings are read from both levels, merged: a premium tier, background work
// or (under a cap) a missing or unpriced model on either level is refused, as is a field set on
// both, and a nested "response" that can't be read.
func TestHarnessSocketCreateChecksBothLevels(t *testing.T) {
	for msg, refuse := range map[string]bool{
		`{"type":"response.create","service_tier":"priority","response":{"model":"gpt-6.2-sol"}}`:            true,
		`{"type":"response.create","model":"gpt-6.2-sol","response":{"service_tier":"priority"}}`:            true,
		`{"type":"response.create","response":{}}`:                                                           true,
		`{"type":"response.create","service_tier":"priority","response":{}}`:                                 true,
		`{"type":"response.create","model":"gpt-6.2-sol","response":{"background":true,"Background":false}}`: true,
		`{"type":"response.create","model":"gpt-6.2-sol","response":{"background":true}}`:                    true,
		`{"type":"response.create","model":"gpt-6.2-sol","service_tier":"priority"}`:                         true,
		`{"type":"response.create","model":"gpt-6.2-sol","response":{"model":"gpt-6.2-sol"}}`:                true,
		`{"type":"response.create","model":"gpt-6.2-sol","response":"x"}`:                                    true,
		`{"type":"response.create","model":"gpt-9-unknown"}`:                                                 true,
		`{"type":"response.create"}`:                                                          true,
		`{"type":"response.create","model":"gpt-6.2-sol"}`:                                    false,
		`{"type":"response.create","model":"gpt-6.2-sol","response":null,"background":false}`: false,
		`{"type":"response.create","response":{"model":"gpt-6.2-sol","service_tier":"auto"}}`: false,
		`{"type":"session.update"}`:                                                           false,
	} {
		s := newHarnessSocket(socketMeter(t, 10), MeterOpenAIResponses, &socketRWC{})
		if _, _, reason, _ := s.checkMessage([]byte(msg)); (reason != "") != refuse {
			t.Errorf("%s: refused %q, want %v", msg, reason, refuse)
		}
	}
}

// S2-SA4-5: creates pipelined in one write each take a slot as they go, waiting only on slots
// held by creates already sent: five creates under four slots send four, and the fifth goes once a
// response ends. A create that waited while the cap closed is the cap's refusal, not unmetered.
func TestHarnessSocketPipelinedCreates(t *testing.T) {
	old := socketSlotWait
	socketSlotWait = 5 * time.Second
	defer func() { socketSlotWait = old }()
	hm := socketMeter(t, 100)
	rwc := &socketRWC{}
	s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	one := len(clientMsg(wsCreate))
	var b []byte
	for range 5 {
		b = append(b, clientMsg(wsCreate)...)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Write(b)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for rwc.sent() < 4*one && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := rwc.sent(); got != 4*one {
		t.Fatalf("sent %d bytes before a slot came back, want 4 creates (%d)", got, 4*one)
	}
	rwc.serve(`{"type":"response.completed","response":{"id":"r1","model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":10,"output_tokens":1}}}`)
	readSocket(s)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := rwc.sent(); got != 5*one {
		t.Errorf("sent %d bytes, want 5 creates", got)
	}
	if hs := hm.snapshot(); hs.Unmetered != 0 || hs.Calls != 1 {
		t.Errorf("spend %+v", hs)
	}

	// The cap closes while a create waits for its slot: it's refused, and nothing unsent is
	// counted unmetered.
	hm = socketMeter(t, 1)
	rwc = &socketRWC{}
	s = newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	go func() {
		_, err := s.Write(b)
		done <- err
	}()
	for rwc.sent() < 4*one && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	rwc.serve(`{"type":"response.completed","response":{"id":"r1","model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":1000000,"output_tokens":0}}}`)
	readSocket(s)
	if err := <-done; !errors.Is(err, net.ErrClosed) {
		t.Errorf("the fifth create: %v, want closed", err)
	}
	if got := rwc.sent(); got != 4*one {
		t.Errorf("sent %d bytes, want the 4 creates before the cap", got)
	}
	if hs := hm.snapshot(); hs.Refused != 1 || hs.Unmetered != 3 {
		// The three sent creates still open when the socket closed are unmetered.
		t.Errorf("spend %+v, want 1 refused and the 3 open responses unmetered", hs)
	}
}

// S2-SA4-6: the client's frames are bounded: a binary message is refused at its first frame, and
// a message's frames past wsMaxFrames or its raw bytes past meterLimit are refused.
func TestHarnessSocketClientFramesBounded(t *testing.T) {
	var f wsFrames
	f.masked = true
	if _, ok := f.pass(wsFrame(false, 0x2, []byte("x"), true)); ok {
		t.Error("a binary message's first frame passed")
	}
	var g wsFrames
	g.masked = true
	g.pass(wsFrame(false, 0x1, []byte("{"), true))
	ok := true
	for i := 0; i < wsMaxFrames+1 && ok; i++ {
		_, ok = g.pass(wsFrame(false, 0x0, nil, true))
	}
	if ok {
		t.Errorf("%d empty continuation frames passed", wsMaxFrames+1)
	}
	var h wsFrames
	h.masked = true
	chunk := make([]byte, 1<<20)
	h.pass(wsFrame(false, 0x1, chunk, true))
	ok = true
	for i := 0; i < 20 && ok; i++ {
		_, ok = h.pass(wsFrame(false, 0x0, chunk, true))
	}
	if ok || h.raw != nil {
		t.Errorf("a message past meterLimit: passed %v, holding %d bytes", ok, len(h.raw))
	}
}

// A client that sends another message before its creates can't have the server's answer to it
// read as a create's rejection: an error naming no response is then unmetered, and a response no
// create was waiting for is unmetered when it starts, so it can't settle a later create's.
func TestHarnessSocketOtherMessagesCantFreeACreate(t *testing.T) {
	hm := socketMeter(t, 100)
	rwc := &socketRWC{}
	s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	if _, err := s.Write(append(clientMsg(`{"type":"bogus"}`), clientMsg(wsCreate)...)); err != nil {
		t.Fatal(err)
	}
	rwc.serve(`{"type":"error","error":{"message":"unknown event type"}}`)
	readSocket(s)
	if hs := hm.snapshot(); hs.Unmetered != 1 || !hm.closed() {
		t.Errorf("an error naming no response after another message: %+v, closed %v", hs, hm.closed())
	}

	// No other message: the error is the create's rejection, but a response that then starts with
	// no create waiting is unmetered at once, and its end can't settle a later create.
	hm = socketMeter(t, 0)
	rwc = &socketRWC{}
	s = newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	s.Write(clientMsg(wsCreate))
	rwc.serve(`{"type":"error","error":{"message":"x"}}`, `{"type":"response.created","response":{"id":"r1"}}`)
	readSocket(s)
	if hs := hm.snapshot(); hs.Unmetered != 1 {
		t.Errorf("a response no create waited for: %+v", hs)
	}
	s.Write(clientMsg(wsCreate))
	rwc.serve(`{"type":"response.completed","response":{"id":"r1","model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":10,"output_tokens":1}}}`)
	readSocket(s)
	s.mu.Lock()
	waiting := len(s.unstarted)
	s.mu.Unlock()
	if hs := hm.snapshot(); waiting != 1 || hs.Unmetered != 1 || hs.Calls != 1 {
		t.Errorf("r1's end: %d creates waiting, spend %+v; want the second create waiting, r1 counted once unmetered and its usage as a call", waiting, hs)
	}
	// A control frame that isn't whole, or is too long, closes the socket.
	var f wsFrames
	f.masked = true
	if _, ok := f.pass(wsFrame(false, 0x9, nil, true)); ok {
		t.Error("a fragmented ping passed")
	}
}

// A terminal event naming no response settles no create: it's counted unmetered, and the create
// keeps its slot.
func TestHarnessSocketEndWithoutIDSettlesNothing(t *testing.T) {
	hm := socketMeter(t, 0)
	rwc := &socketRWC{}
	s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	s.Write(clientMsg(wsCreate))
	rwc.serve(`{"type":"response.completed","response":{"model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":1000000,"output_tokens":0}}}`)
	readSocket(s)
	s.mu.Lock()
	waiting := len(s.unstarted)
	s.mu.Unlock()
	if hs := hm.snapshot(); hs.Unmetered != 1 || !near(hs.USD, 2) || waiting != 1 {
		t.Errorf("spend %+v, %d creates waiting", hs, waiting)
	}
	var f wsFrames
	f.masked = true
	if _, ok := f.pass(wsFrame(true, 0xB, nil, true)); ok {
		t.Error("a reserved control opcode passed")
	}
}

// A socket holds at most socketMaxPending open responses, cap or not; an error naming a response
// not seen to start is a create's rejection; an event naming a response ended lately starts and
// ends nothing.
func TestHarnessSocketBoundsAndLateEvents(t *testing.T) {
	hm := socketMeter(t, 0)
	s := newHarnessSocket(hm, MeterOpenAIResponses, &socketRWC{})
	var err error
	n := 0
	for ; n <= socketMaxPending && err == nil; n++ {
		_, err = s.Write(clientMsg(wsCreate))
	}
	if !errors.Is(err, net.ErrClosed) || n != socketMaxPending+1 {
		t.Errorf("create %d: %v, want the socket closed past %d", n, err, socketMaxPending)
	}

	hm = socketMeter(t, 0)
	rwc := &socketRWC{}
	s = newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	s.Write(clientMsg(wsCreate))
	rwc.serve(`{"type":"error","response_id":"resp_never","error":{"message":"invalid"}}`)
	readSocket(s)
	s.mu.Lock()
	waiting := len(s.unstarted)
	s.mu.Unlock()
	if hs := hm.snapshot(); waiting != 0 || hs.Unmetered != 0 {
		t.Errorf("an error naming an unseen response: %d waiting, %+v", waiting, hm.snapshot())
	}
	s.Write(clientMsg(wsCreate))
	rwc.serve(`{"type":"response.created","response":{"id":"r1"}}`,
		`{"type":"response.completed","response":{"id":"r1","model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":1000000,"output_tokens":0}}}`,
		`{"type":"response.completed","response":{"id":"r1","model":"gpt-6.2-sol","status":"completed","usage":{"input_tokens":1000000,"output_tokens":0}}}`,
		`{"type":"codex.rate_limits","response":{"id":"r1"}}`)
	readSocket(s)
	s.Write(clientMsg(wsCreate))
	s.mu.Lock()
	waiting = len(s.unstarted)
	s.mu.Unlock()
	if hs := hm.snapshot(); hs.Calls != 1 || hs.Unmetered != 0 || !near(hs.USD, 2) || waiting != 1 {
		t.Errorf("late events for an ended response: %+v, %d creates waiting", hs, waiting)
	}
}
