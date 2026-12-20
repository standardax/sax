package ready

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/results"
)

// wallFixture is testdata/walls.json: a scope and requests with the wall each should read as ("" for
// none). Bodies are plain text, so hosted's tests can read the same file.
type wallFixture struct {
	Scope Scope `json:"scope"`
	Cases []struct {
		Name    string `json:"name"`
		Want    string `json:"want"`
		Request struct {
			Source     string              `json:"source"`
			Turn       string              `json:"turn"`
			Method     string              `json:"method"`
			URL        string              `json:"url"`
			Header     map[string][]string `json:"header"`
			RespHeader map[string][]string `json:"resp_header"`
			Body       string              `json:"body"`
			RespBody   string              `json:"resp_body"`
			Status     int                 `json:"status"`
			Refused    string              `json:"refused"`
			Blocked    string              `json:"blocked"`
			Lookup     string              `json:"lookup"`
			Harness    bool                `json:"harness_traffic"`
			Replay     string              `json:"replay"`
		} `json:"request"`
	} `json:"cases"`
}

func TestWallFixtures(t *testing.T) {
	b, err := os.ReadFile("testdata/walls.json")
	if err != nil {
		t.Fatal(err)
	}
	var f wallFixture
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) < 30 {
		t.Fatalf("only %d cases", len(f.Cases))
	}
	for _, c := range f.Cases {
		r := c.Request
		q := &results.Request{Event: rec.Event{Source: r.Source, Turn: r.Turn}, Method: r.Method, URL: r.URL, Header: r.Header,
			Body: []byte(r.Body), Status: r.Status, RespHeader: r.RespHeader, RespBody: []byte(r.RespBody), Refused: r.Refused, Blocked: r.Blocked, Lookup: r.Lookup, Harness: r.Harness, Replay: r.Replay}
		kind, ok := Wall(q, f.Scope)
		if string(kind) != c.Want || ok != (c.Want != "") {
			t.Errorf("%s: Wall = %q, %v; want %q", c.Name, kind, ok, c.Want)
		}
	}
}
