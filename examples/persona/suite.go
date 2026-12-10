// Package persona is sax's example of a Drive that plays a person: after the first turn, a
// simulated user (Session.PersonaReply, written by the judge's model from the operator's prompt)
// reads the agent's reply and says what they'd say next, until they're satisfied or the turns run
// out. It needs no product credentials; it validates offline (go test ./..., or go run
// ./cmd/persona validate), where PersonaReply writes nothing and Drive stops after the first turn.
package persona

import (
	"strings"
	"time"

	"github.com/standardax/sax"
)

// dana is the simulated user: who they are, what they want, and how they say they're done. The
// persona reads the conversation so far, never the agent's tools or files.
const dana = `You are Dana, a backend developer who asked an AI coding assistant for slugify.py.
You want slugify("Crème Brûlée -- Recipes!") to return "creme-brulee-recipes", and a test file
that checks it. Read the conversation. If the assistant hasn't yet said it handles accented
letters, repeated separators and a test, ask for what's missing in one or two plain sentences,
as Dana would. Once it has all three, reply with exactly: DONE`

// done is how Dana says she's satisfied.
const done = "DONE"

// followUps is the most messages Dana sends after the first turn.
const followUps = 2

// Slugify asks for a slugify function, then lets Dana follow up.
var Slugify = sax.Case{
	ID:      "use/slugify-follow-ups",
	Summary: "Writes slugify.py and handles a simulated user's follow-ups until she's satisfied",
	Labels:  map[string]string{"surface": "code", "tier": "example"},
	Limits:  sax.Limits{Turns: 1 + followUps, USD: 1, Timeout: 10 * time.Minute},
	Wordings: []sax.Wording{
		{ID: "task", Text: `Write slugify.py in this folder: a slugify(text) function that turns a title into a URL slug.`},
	},
	Drive: func(d *sax.Driver) {
		s := d.Start()
		for i := 0; i < followUps; i++ {
			msg, ok := s.PersonaReply(dana, sax.PersonaMaxTokens(300))
			if !ok || strings.TrimSpace(msg) == done {
				return // no model (offline, a dry run) or Dana is satisfied
			}
			s.Say(msg) // Dana's message is the next turn
		}
	},
	Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Workspace().Read("slugify.py").Is(sax.Contains("def slugify")).As("defines slugify"))
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists().As("no credential in the workspace"))
	},
}

// Suite is the example suite.
func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Slugify", Docs: "https://docs.slugify.example/"}, sax.Cases(Slugify))
}
