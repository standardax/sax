package saxcmd

import (
	"strings"
	"testing"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/checkcatalog"
)

// edgePack is pgPack's run as a pack reads it now: the edge's 403 ("error code: 1010") is an edge
// block, not the API's auth answer.
func edgePack(docs int) Pack {
	p := pgPack(docs)
	p.First = []checks.FirstRequest{p.First[0]}
	p.First[0].EdgeBlock = "Cloudflare"
	p.AuthAnswers = nil
	p.EdgeBlocks = []checks.EdgeBlock{{Endpoint: "POST /v2/scrape", Status: 403, Layer: "Cloudflare", Body: "error code: 1010"}}
	no := false
	p.APIAnswered = &no
	return p
}

// An edge's block isn't the API's answer: auth-error-clarity doesn't fail on it (no run got the
// API's answer) and shows the block as its own fact; agent-404s isn't tested, saying why.
func TestEdgeBlocksAreNotAPIAnswers(t *testing.T) {
	packs := map[string][]Pack{"claude-code": {edgePack(0), edgePack(0)}, "codex": {edgePack(0), edgePack(0)}}
	rep := pgReport(t, packs)
	c := checkOf(t, rep, checkcatalog.AuthErrorClarity)
	// The probe's own answer (a 401 naming the key) still informs it; the fact shows beside it.
	if c.Result != resInfo || !strings.Contains(c.Detail, "the vendor's edge (Cloudflare) blocked POST /v2/scrape") {
		t.Errorf("auth-error-clarity: %+v", c)
	}
	fact := false
	var all []Finding
	for _, st := range rep.Stages {
		all = append(all, st.Findings...)
	}
	for _, f := range all {
		if f.Check == checkcatalog.AuthErrorClarity && f.Status == stFact &&
			f.Text == `the vendor's edge (Cloudflare) blocked POST /v2/scrape before it reached the API: 403 error code: 1010` {
			fact = true
		}
		if f.Check == checkcatalog.AuthErrorClarity && f.Status != stFact {
			t.Errorf("a row other than the fact: %+v", f)
		}
	}
	if !fact {
		t.Errorf("no edge fact: %+v", all)
	}
	if a := checkOf(t, rep, checkcatalog.Agent404s); a.Result != resNotTested || !strings.Contains(a.Reason, "the vendor's edge (Cloudflare) blocked every request") {
		t.Errorf("agent-404s: %+v", a)
	}

	// A run whose later request got past the edge reached the API: the fact shows beside a pass.
	got := edgePack(0)
	answered := true
	got.APIAnswered = &answered // a later request the API answered (a 422, say)
	packs["codex"][1] = got
	c = checkOf(t, pgReport(t, packs), checkcatalog.AuthErrorClarity)
	if c.Result == resFail || c.Result == resNotTested || !strings.Contains(c.Detail, "the vendor's edge (Cloudflare) blocked") {
		t.Errorf("one run past the edge: %+v", c)
	}
}
