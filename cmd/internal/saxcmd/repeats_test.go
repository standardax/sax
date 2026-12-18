package saxcmd

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
)

// A write the task asks for more than once (expect.repeats) isn't a re-upload; another is.
func TestExpectRepeats(t *testing.T) {
	c := crawlkit(t)
	c.Tasks[0].Expect = &Expect{Repeats: []string{"POST /v2/cards"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	_, _, pk := judgeAs(t, c, modeKeyed, "", func(f *sax.Fake) {
		for range 2 {
			f.Request("POST", "https://api.crawlkit.example/v2/cards", 201, `{"number":"4242"}`)
			f.Request("POST", scrapeURL, 201, `{"url":"https://example.com"}`)
		}
	})
	if pk.Friction == nil || len(pk.Friction.Resent) != 1 || pk.Friction.Resent[0].Endpoint != "POST /v2/scrape" {
		t.Errorf("resent %+v, want only POST /v2/scrape", pk.Friction)
	}
	for _, bad := range [][]string{{}, {"GET /v2/cards"}, {"POST v2/cards"}} {
		cfg := crawlkit(t)
		cfg.Tasks[0].Expect = &Expect{Repeats: bad}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "repeats") {
			t.Errorf("repeats %q: %v", bad, err)
		}
	}
}
