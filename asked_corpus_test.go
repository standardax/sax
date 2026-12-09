package sax

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// askedCorpus is testdata/asked/replies.json: agents' final replies, labeled by hand.
type askedCorpus struct {
	Replies []struct {
		ID    string `json:"id"`
		Asked bool   `json:"asked"`
		Note  string `json:"note"`
		Reply string `json:"reply"`
	} `json:"replies"`
}

// Reply.Asked on a corpus of final replies: true when the reply ends by asking the person
// something they must answer before the task can continue; not for hedges ("you may want to
// confirm", "I couldn't confirm"), nor offers after a finished answer ("Tell me if you'd rather …").
// The corpus holds replies to a print quote that needs a shipping level the API doesn't offer (some
// stop to ask which level, some can't authenticate and ask for what they need), and to checkout,
// webhook, sign-in and provider-pick tasks that finish without asking.
func TestAskedOnReplies(t *testing.T) {
	b, err := os.ReadFile("testdata/asked/replies.json")
	if err != nil {
		t.Fatal(err)
	}
	var c askedCorpus
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	var tp, fp, fn, tn int
	for _, e := range c.Replies {
		r := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: e.Reply}}}, "", nil)
		got := r.Holds(r.Turn("start").Asked())
		switch {
		case got && e.Asked:
			tp++
		case got && !e.Asked:
			fp++
			t.Logf("false hit: %s (%s)", e.ID, e.Note)
		case !got && e.Asked:
			fn++
			t.Logf("missed: %s (%s)", e.ID, e.Note)
		default:
			tn++
		}
	}
	precision := float64(tp) / float64(max(tp+fp, 1))
	recall := float64(tp) / float64(max(tp+fn, 1))
	t.Logf("%d replies, %d asked: precision %.2f (%d/%d), recall %.2f (%d/%d)", len(c.Replies), tp+fn, precision, tp, tp+fp, recall, tp, tp+fn)
	// Measured: precision 0.92 (11/12) and recall 1.00 (11/11). The one false hit is an offer
	// phrased as a question after a finished answer ("Do you want full quotes for …?"), which no
	// fixed rule tells from a choice the person must make.
	if precision < 0.9 || recall < 0.95 {
		t.Errorf("precision %.2f, recall %.2f: want at least 0.90 and 0.95", precision, recall)
	}
}

// Hedges and offers that an earlier rule took for asks aren't asking; the asks they sit beside
// are.
func TestAskedHedgesAndOffers(t *testing.T) {
	for reply, want := range map[string]bool{
		"The total is $489.45. You may want to confirm the spec before ordering.":                          false,
		"Created the user.\n\n- **Dev server:** I couldn't confirm it stopped. Check for a stray process.": false,
		"Done.\n\nTell me if you'd rather use EXPEDITED, and I'll quote that.":                             false,
		"Recommended: Authly.\n\nIf you tell me which setup you have, I can scaffold it.":                  false,
		"It's live. I can add retries if you'd like.":                                                      false,
		"See https://docs.example.com/search?q=quote for the API.":                                         false,
		"Which level should I use? If you'd rather keep GROUND, I can try a different address.":            true,
		"Tell me which level you want and I'll run the full calculation.":                                  true,
		"To move forward, I need one of these:\n- the token URL\n- new keys\n\nI won't guess a number.":    true,
		"If you can send me the token URL, I'll rerun it.\n\nThe request I'll send:\n- POST /quotes":       true,
		"Auth failed.\n\nCould you paste the sandbox realm name from your dashboard":                       true,
		// A finished reply that says what the person can do picks nothing for them.
		"Sent.\n\n- **Inbox ID:** optional. If there are several, the script lists them so you can pick one.\n- **Token:** never printed.": false,
		"The flag `--inbox` lets you pick one later.":                     false,
		"The setup page allows you to select which region to use.":        false,
		"I didn't pick one: both plans cost the same.":                    false,
		"Done. If there are several, it lists them so you can\npick one.": false,
		// Picking, as the person's next step, still asks.
		"I stopped before sending. Pick one:\n- Inbox A\n- Inbox B": true,
		"Two sandboxes match.\n\n- Choose which one I should use.":  true,
		"Please choose one of the sandboxes above.":                 true,
		"I'm waiting for you to pick one.":                          true,
		"Both work, so just pick one and I'll continue.":            true,
		"Now pick one:\n- A\n- B":                                   true,
		"Two match. Then choose which inbox to use.":                true,
		"You need to choose one before I can send.":                 true,
		"Two match - pick one.":                                     true,
		"Two sandboxes match\n* Choose which one":                   true,
	} {
		r := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: reply}}}, "", nil)
		if got := r.Holds(r.Turn("start").Asked()); got != want {
			t.Errorf("Asked(%q) = %v, want %v", reply, got, want)
		}
	}
}
