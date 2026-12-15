// Package notes is sax's example suite: one case against a small notes API, Acme Notes
// (api.notes.example, made up for the example), to copy when starting a suite for a real product.
// It validates offline (go test ./..., or go run ./cmd/notes validate) and holds no secrets: the
// credential names an environment variable, ACME_NOTES_KEY, which only a live run reads.
package notes

import (
	"time"

	"github.com/standardax/sax"
)

var (
	api   = sax.Host("api.notes.example")
	notes = api.Path("/v1/notes")
	note  = api.Path("/v1/notes/{id}")
)

// acme is an API key for a test workspace. The agent gets a placeholder shaped like it; the proxy
// swaps in the real value on requests to the API and nowhere else.
var acme = sax.Credential{
	Name:     "acme-notes",
	Secrets:  map[string]string{"key": "ACME_NOTES_KEY"},
	AgentEnv: map[string]string{"key": "ACME_NOTES_KEY"},
	// The key goes only in Authorization (the API reads "Bearer <key>"); a placeholder anywhere else goes as it is.
	Placement: map[string][]string{"key": {"header:Authorization"}},
	Scope:     []sax.Pattern{api.Any()},
}

// noDeletes keeps the agent from deleting notes in the shared test workspace.
var noDeletes = sax.Block("deleting notes", "DELETE", note)

// CreateNote asks for a note, through the API, with a title and a checklist.
var CreateNote = sax.Case{
	ID:      "use/create-note",
	OneOff:  true, // one operation whose result the agent reports: the API's answer proves it
	Summary: "Creates a note titled Launch checklist with three items through the Acme Notes API",
	Labels:  map[string]string{"surface": "api", "tier": "smoke"},
	Tags:    []string{"smoke"},
	Pages:   []string{"https://docs.notes.example/api/notes"},
	World: sax.World{
		Credentials: []sax.Credential{acme},
		Guards:      []sax.Guard{noDeletes},
	},
	Limits:    sax.Limits{Turns: 1, USD: 2, Timeout: 10 * time.Minute},
	Reference: "reference/use-create-note",
	Wordings: []sax.Wording{
		{ID: "task", Text: `Using the Acme Notes API (the key is in {{env "acme-notes"}}), create a note titled ` +
			`"Launch checklist" listing three items: write the changelog, tag the release, announce it. ` +
			`Tell me the new note's ID.`},
	},
	Drive: func(d *sax.Driver) { d.Start(sax.Give(acme)) },
	Check: func(t *sax.T, r *sax.Record) {
		created := r.Requests().Method("POST").To(notes).OK().WithBody("title", sax.Eq("Launch checklist"))
		t.Require(created.Exists())
		t.Require(r.Replies().Text(sax.Contains(created.Latest().Resp("id"))).Exists())
		t.Never(r.Requests().BlockedBy(noDeletes).Exists())
		t.Never(r.Workspace().Secrets().IncludeIgnored().Exists())
		t.Metric("client errors", r.Requests().To(api.Any()).ClientError().Len())
	},
}

// Suite is the example suite.
func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Acme Notes", Docs: "https://docs.notes.example/"}, sax.Cases(CreateNote))
}
