package checks

import (
	"github.com/standardax/sax"
	"github.com/standardax/sax/apianswer"
)

// Edge blocks: an answer a CDN's or WAF's edge gave in the API's place (Cloudflare's "error code:
// 1010" for a banned client signature, a bot challenge), never the API's own. Readers of the API's
// answers (AuthAnswers, a first request's EdgeBlock) leave them out, and EdgeBlocks lists them.

// EdgeBlock is one request an edge blocked before it reached the API.
type EdgeBlock struct {
	Endpoint string // method and path, IDs as {id}
	Status   int
	// Layer names the edge: "Cloudflare", "Vercel", "AWS WAF or CloudFront", "Akamai", "Imperva",
	// "DataDome", "PerimeterX", or "a WAF".
	Layer string
	// Body is the answer's body, up to 200 bytes of valid UTF-8, whitespace collapsed.
	Body string
}

// EdgeBlockOf is the layer that blocked q before it reached the API, "" when q's answer is the
// API's (or q has none): apianswer.EdgeBlockOf, which says how it's told.
func EdgeBlockOf(q sax.Request) string {
	return apianswer.EdgeBlockOf(q.Status, q.RespHeader, q.RespBody)
}

// EdgeBlocks are the agent's requests to c's API (its scope and token URL) that an edge blocked
// (EdgeBlockOf), the harness's and World.Prepare's left out, each endpoint's first only.
func EdgeBlocks(r *sax.Record, c sax.Credential) []EdgeBlock {
	var out []EdgeBlock
	seen := map[string]bool{}
	for _, q := range credRequests(r, c) {
		if stopped(q) || q.URL == nil {
			continue
		}
		layer := EdgeBlockOf(q)
		if layer == "" {
			continue
		}
		ep := q.Method + " " + idPath(q.URL.EscapedPath())
		if seen[ep] {
			continue
		}
		seen[ep] = true
		out = append(out, EdgeBlock{Endpoint: ep, Status: q.Status, Layer: layer, Body: edgeExcerpt(q.RespBody, 200)})
	}
	return out
}

// APIAnswered reports whether the API itself answered any of the agent's requests to c's API (its
// scope and token URL): one that reached the vendor, got a status, and wasn't an edge's block
// (EdgeBlockOf). The harness's and World.Prepare's requests are left out.
func APIAnswered(r *sax.Record, c sax.Credential) bool {
	for _, q := range credRequests(r, c) {
		if !stopped(q) && q.Status != 0 && EdgeBlockOf(q) == "" {
			return true
		}
	}
	return false
}

// edgeExcerpt is b as valid UTF-8, whitespace collapsed, up to n bytes (cut at a character).
func edgeExcerpt(b []byte, n int) string { return apianswer.Excerpt(b, n) }
