package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/standardax/sax/internal/verdict"
)

// geminiDecisionsURL is the Gemini Decisions API (Gemini Developer API v1beta only).
const geminiDecisionsURL = "https://generativelanguage.googleapis.com/v1beta/decisions"

func init() {
	Register(&Provider{
		Name: GeminiDecisions, KeyEnv: "GEMINI_API_KEY", DefaultModel: "gemini-decision-2", Decision: true,
		Judge: func(c Config, k Key) JudgeProvider { return &geminiDecisionsJudge{newConn(c, k)} },
	})
}

// geminiDecisionsJudge is Google's Gemini Decisions API, decision-only: a rubric is one yes-or-no
// ("noul") question, answered with the probability that it's yes and no reason. Only input
// tokens are charged. The key goes only in the x-goog-api-key header.
//
//	POST https://generativelanguage.googleapis.com/v1beta/decisions
//	{"model": "gemini-decision-2", "input": <bundle>,
//	 "questions": {"meets_rubric": {"type": "noul", "instructions": <framing + rubric>}}}
//	→ {"answers": {"meets_rubric": {"type": "noul", "noul": <P(yes), 0..1>, "confidence"}},
//	   "usage": {"total_input_tokens", "total_cached_tokens"}, "prompt_feedback": {"block_reason"}}
type geminiDecisionsJudge struct{ conn }

func (g *geminiDecisionsJudge) Name() string { return GeminiDecisions }

// endpointErr refuses an endpoint given in place of Google's that would carry the key and the
// evidence in clear (CheckEndpoint).
func (g *geminiDecisionsJudge) endpointErr() error {
	if g.endpoint == "" {
		return nil
	}
	return CheckEndpoint("the gemini-decisions endpoint", g.endpoint)
}

// CheckAuth is nil when the key resolved and the endpoint can carry it.
func (g *geminiDecisionsJudge) CheckAuth() error {
	if err := g.endpointErr(); err != nil {
		return err
	}
	return g.key.Check()
}

// geminiBlockCodes are the Decisions API's error codes for input its safety filters blocked
// (documented as an HTTP 400; any 4xx but 408 and 429 is read so): a refusal about this bundle,
// not a call that failed.
var geminiBlockCodes = []string{"safety", "prohibited_content", "blocklist", "image_safety", "content_blocked"}

func (g *geminiDecisionsJudge) Grade(ctx context.Context, rubric, bundle string) verdict.Sample {
	if err := g.endpointErr(); err != nil {
		return verdict.Sample{Undecided: true, Reason: "not judged: " + err.Error()}
	}
	if g.key.Check() != nil {
		return verdict.Sample{Undecided: true, Reason: g.key.NotSet("judge")}
	}
	refused := func(why string) verdict.Sample {
		return verdict.Sample{Undecided: true, Reason: "the judge refused: the input was blocked (" + ScrubKey(why, g.key.value) + ")",
			Provider: GeminiDecisions, Model: g.model}
	}
	return GradeWithRetry(ctx, g.key, "judge", func() (verdict.Sample, error, error) {
		body, _ := json.Marshal(map[string]any{
			"model": g.model,
			"input": bundle,
			"questions": map[string]any{
				DecisionQuestion: map[string]any{"type": "noul", "instructions": decisionInstructions(rubric)},
			},
		})
		endpoint := g.endpoint
		if endpoint == "" {
			endpoint = geminiDecisionsURL
		}
		rb, err := PostJSON(ctx, g.client, endpoint, body, map[string]string{"x-goog-api-key": g.key.value})
		if err != nil {
			err = ScrubErr(err, g.key.value)
			var he *HTTPError
			if errors.As(err, &he) && he.Status/100 == 4 && he.Status != 408 && he.Status != 429 && slices.Contains(geminiBlockCodes, he.Reason) {
				why := he.Reason
				if he.Message != he.Reason {
					why += ": " + he.Message
				}
				return refused(why), nil, nil
			}
			return verdict.Sample{}, err, nil
		}
		var r struct {
			Answers map[string]struct {
				Type string   `json:"type"`
				Noul *float64 `json:"noul"`
			} `json:"answers"`
			Usage struct {
				TotalInputTokens  int `json:"total_input_tokens"`
				TotalCachedTokens int `json:"total_cached_tokens"`
			} `json:"usage"`
			PromptFeedback struct {
				BlockReason        string `json:"block_reason"`
				BlockReasonMessage string `json:"block_reason_message"`
			} `json:"prompt_feedback"`
		}
		if err := json.Unmarshal(rb, &r); err != nil {
			return verdict.Sample{}, nil, fmt.Errorf("the API's response isn't JSON: %v", err)
		}
		// Input is billed even when it's blocked; output is always 0.
		ReportUsage(ctx, GeminiDecisions, g.model, Tokens{Input: r.Usage.TotalInputTokens, Cached: r.Usage.TotalCachedTokens})
		if pf := r.PromptFeedback; pf.BlockReason != "" {
			why := pf.BlockReason
			if pf.BlockReasonMessage != "" {
				why += ": " + pf.BlockReasonMessage
			}
			return refused(why), nil, nil
		}
		a, ok := r.Answers[DecisionQuestion]
		if !ok && len(r.Answers) == 1 {
			for _, only := range r.Answers {
				a, ok = only, true
			}
		}
		if !ok || a.Type != "noul" || a.Noul == nil {
			return verdict.Sample{}, nil, fmt.Errorf("no %q answer with a noul probability", DecisionQuestion)
		}
		if p := *a.Noul; p < 0 || p > 1 {
			return verdict.Sample{}, nil, fmt.Errorf("a probability out of range: %g", p)
		}
		return Decided(*a.Noul, GeminiDecisions, g.model), nil, nil
	})
}
