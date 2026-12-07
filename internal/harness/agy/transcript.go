package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// agy's stream says a search_web step happened but not what it found; the conversation's full
// transcript in agy's own state (StateDir), brain/<conversation>/.system_generated/logs/
// transcript_full.jsonl, a JSON line per step ({"step_index", "type", "content", ...}), holds
// each tool step's output under the step's index, the stream's step_index.

// TranscriptCap caps the transcript sax reads, in bytes.
const TranscriptCap = 64 << 20

// TranscriptPath is a conversation's full transcript under the agent's home (slash-separated).
func TranscriptPath(home, conversationID string) string {
	return strings.TrimSuffix(home, "/") + "/" + StateDir + "/brain/" + conversationID + "/.system_generated/logs/transcript_full.jsonl"
}

// conversationRE is what a conversation ID may be before it's put in a path: agy's are UUIDs.
var conversationRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,79}$`)

// Transcripts lets the session read agy's own transcript of the conversation after each turn
// that searched, for the searches' results: copyOut copies an agent's path out of the sandbox
// (Instance.CopyOut), home is the agent's home in it. The copy is read confined and removed
// (sandbox.ReadOut); what's kept is in the record, redacted with it.
func Transcripts(copyOut sandbox.Copier, home string) Option {
	return func(s *Session) { s.copyOut, s.home = copyOut, home }
}

// readSearches adds what agy's transcript says each of the turn's searches found. It returns why
// it couldn't, if it couldn't ("" otherwise, or when the turn didn't search).
func (s *Session) readSearches(ctx context.Context, tr *turn, steps []int) string {
	if len(steps) == 0 || s.copyOut == nil {
		return ""
	}
	id := tr.conversationID
	if id == "" {
		id = s.id // a resumed turn that failed before naming its conversation: the session's
	}
	if !conversationRE.MatchString(id) {
		return "agy's searches' results aren't recorded: no conversation ID to find its transcript by"
	}
	b, err := sandbox.ReadOut(ctx, s.copyOut, TranscriptPath(s.home, id), TranscriptCap)
	if err != nil {
		return "agy's searches' results aren't recorded: its transcript couldn't be read: " + err.Error()
	}
	enrichSearches(&tr.Events, steps, b)
	return ""
}

// enrichSearches sets each search's results from the transcript's output of its step.
func enrichSearches(ev *Events, steps []int, transcript []byte) {
	out := map[int]string{}
	want := map[int]bool{}
	for _, st := range steps {
		want[st] = true
	}
	for _, l := range bytes.Split(transcript, []byte("\n")) {
		if !bytes.Contains(l, []byte(`"step_index"`)) {
			continue
		}
		var step struct {
			Index   *int   `json:"step_index"`
			Content string `json:"content"`
		}
		if json.Unmarshal(l, &step) != nil || step.Index == nil || !want[*step.Index] {
			continue
		}
		out[*step.Index] = step.Content
	}
	for i := range ev.Searches {
		if i >= len(steps) {
			break
		}
		c, ok := out[steps[i]]
		if !ok {
			continue
		}
		sr := &ev.Searches[i]
		text, hits := searchOutput(c)
		sr.Text = rec.CapText(text)
		// The transcript's output is the search's, sources or none.
		sr.Hits, sr.Results, sr.Domains = nil, nil, nil
		for _, h := range hits {
			sr.Hits = append(sr.Hits, h)
			sr.Results = append(sr.Results, h.URL)
			sr.Domains = rec.AddDomain(sr.Domains, hitDomain(h))
		}
	}
}

var (
	sourceRE   = regexp.MustCompile(`^\[\d+\]\s+\[([^\]]*)\]\((\S+?)\)\s*$`)
	summaryRE  = regexp.MustCompile(`^The search for .* returned the following summary:$`)
	stampRE    = regexp.MustCompile(`^(Created|Completed) At: `)
	domainLike = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
)

// searchOutput reads a search_web step's output: a header ("The search for "…" returned the
// following summary:"), the summary, then "Sources:" and a line per source, "[n] [label](url)",
// where the URL is a Google grounding redirect and the label the source's domain.
func searchOutput(c string) (text string, hits []rec.SearchHit) {
	lines := strings.Split(strings.ReplaceAll(c, "\r\n", "\n"), "\n")
	var body []string
	inSources := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case !inSources && t == "Sources:":
			inSources = true
		case inSources:
			if m := sourceRE.FindStringSubmatch(t); m != nil {
				hits = append(hits, rec.SearchHit{URL: m[2], Title: m[1]})
			}
		case stampRE.MatchString(t) || summaryRE.MatchString(t):
		default:
			body = append(body, l)
		}
	}
	return strings.TrimSpace(strings.Join(body, "\n")), hits
}

// hitDomain is a result's domain: its label when that's a domain (the URL is a redirect), else the
// URL's host.
func hitDomain(h rec.SearchHit) string {
	if domainLike.MatchString(h.Title) {
		return h.Title
	}
	if u, err := url.Parse(h.URL); err == nil {
		return u.Hostname()
	}
	return ""
}
