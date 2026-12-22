package llm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/standardax/sax/internal/verdict"
)

const geminiURL = "https://generativelanguage.googleapis.com/v1beta"

func init() {
	Register(&Provider{
		Name: Gemini, KeyEnv: "GEMINI_API_KEY", OutputRoom: geminiThinkingRoom,
		Judge: func(c Config, k Key) JudgeProvider { return &geminiJudge{text: geminiText{conn: newConn(c, k)}} },
		Text:  func(c Config, k Key) TextModel { return &geminiText{conn: newConn(c, k)} },
		Tool:  func(c Config, k Key) ToolModel { return &geminiTools{newConn(c, k)} },
	})
}

// geminiText is the Gemini API's generateContent as a TextModel. The key goes only in the
// x-goog-api-key header, never the URL.
type geminiText struct {
	conn
	json bool // ask for a JSON answer (the judge)
}

func (g *geminiText) Name() string { return Gemini }

// geminiThinkingRoom is what Complete adds to maxTokens for the model's thinking: the Gemini API
// counts thoughts against maxOutputTokens, so a thinking model given only the answer's budget can
// spend it all on thinking and answer nothing.
const geminiThinkingRoom = 16384

// Complete asks for an answer of at most maxTokens, with room for thinking besides
// (geminiThinkingRoom). An answer with no text is a NoAnswerError, and one stopped partway (its
// output limit, a safety block, a recitation) a CutOffError, each naming why.
func (g *geminiText) Complete(ctx context.Context, system, user string, maxTokens int) (string, Tokens, error) {
	text, tok, finish, err := g.complete(ctx, system, user, maxTokens)
	switch {
	case err != nil:
	case strings.TrimSpace(text) == "":
		err = &NoAnswerError{Why: fmt.Sprintf("the model stopped with no answer (finish reason %s)", cmp.Or(finish, "STOP, or not given"))}
	case finish != "":
		err = &CutOffError{Why: fmt.Sprintf("the answer was cut off (finish reason %s; %d of its output tokens were thinking)", finish, tok.Reasoning)}
	}
	return text, tok, err
}

// complete is Complete, also giving the answer's finish reason when it isn't STOP.
func (g *geminiText) complete(ctx context.Context, system, user string, maxTokens int) (string, Tokens, string, error) {
	if err := g.key.Check(); err != nil {
		return "", Tokens{}, "", err
	}
	req := map[string]any{
		"contents":         []map[string]any{{"role": "user", "parts": []map[string]string{{"text": user}}}},
		"generationConfig": map[string]any{"maxOutputTokens": maxTokens + geminiThinkingRoom},
	}
	if g.json {
		req["generationConfig"].(map[string]any)["responseMimeType"] = "application/json"
	}
	if system != "" {
		req["systemInstruction"] = map[string]any{"parts": []map[string]string{{"text": system}}}
	}
	body, _ := json.Marshal(req)
	base := g.endpoint
	if base == "" {
		base = geminiURL
	}
	u := strings.TrimSuffix(base, "/") + "/models/" + url.PathEscape(g.model) + ":generateContent"
	rb, err := PostJSON(ctx, g.client, u, body, map[string]string{"x-goog-api-key": g.key.value})
	if err != nil {
		return "", Tokens{}, "", ScrubErr(err, g.key.value)
	}
	var r struct {
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		UsageMetadata struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rb, &r); err != nil {
		return "", Tokens{}, "", fmt.Errorf("the API's response isn't JSON: %v", err)
	}
	um := r.UsageMetadata
	tok := Tokens{Input: um.PromptTokenCount, Cached: um.CachedContentTokenCount,
		Output: um.CandidatesTokenCount + um.ThoughtsTokenCount, Reasoning: um.ThoughtsTokenCount}
	ReportUsage(ctx, Gemini, g.model, tok) // Gemini reports no cache writes
	if r.PromptFeedback.BlockReason != "" {
		return "", tok, "", &NoAnswerError{Why: "the prompt was blocked: " + r.PromptFeedback.BlockReason}
	}
	var sb strings.Builder
	if len(r.Candidates) > 0 {
		for _, p := range r.Candidates[0].Content.Parts {
			if !p.Thought {
				sb.WriteString(p.Text)
			}
		}
	}
	finish := ""
	if len(r.Candidates) > 0 && r.Candidates[0].FinishReason != "STOP" {
		finish = r.Candidates[0].FinishReason
	}
	switch {
	case sb.Len() == 0 && finish == "MAX_TOKENS":
		return "", tok, finish, &NoAnswerError{Why: fmt.Sprintf("the model reached its output limit with no answer (%d of its output tokens were thinking)", um.ThoughtsTokenCount)}
	case sb.Len() == 0 && finish != "":
		return "", tok, finish, &NoAnswerError{Why: fmt.Sprintf("the model stopped with no answer (finish reason %s)", finish)}
	}
	return sb.String(), tok, finish, nil
}

// geminiJudge is a generative judge over the Gemini API, with Anthropic's prompt and answer.
type geminiJudge struct{ text geminiText }

func (g *geminiJudge) Name() string     { return Gemini }
func (g *geminiJudge) Model() string    { return g.text.model }
func (g *geminiJudge) CheckAuth() error { return g.text.key.Check() }
func (g *geminiJudge) Endpoint() string { return g.text.endpoint }

func (g *geminiJudge) Grade(ctx context.Context, rubric, bundle string) verdict.Sample {
	return g.GradeSystem(ctx, judgeSystem, rubric, bundle)
}

// GradeSystem is Grade under another system prompt (SystemGrader).
func (g *geminiJudge) GradeSystem(ctx context.Context, system, rubric, bundle string) verdict.Sample {
	return g.grade(ctx, system, judgePrompt(rubric, bundle), parseJudgeReply)
}

// GradeSystemParse is GradeSystem with the answer its system prompt describes, read by parse (ParseGrader).
func (g *geminiJudge) GradeSystemParse(ctx context.Context, system, rubric, bundle string, parse func(string) (verdict.Sample, error)) verdict.Sample {
	return g.grade(ctx, system, partsPrompt(rubric, bundle), parse)
}

func (g *geminiJudge) grade(ctx context.Context, system, prompt string, parse func(string) (verdict.Sample, error)) verdict.Sample {
	if g.text.key.Check() != nil {
		return verdict.Sample{Undecided: true, Reason: g.text.key.NotSet("judge")}
	}
	t := g.text
	t.json = true
	return GradeWithRetry(ctx, t.key, "judge", func() (verdict.Sample, error, error) {
		text, _, finish, err := t.complete(ctx, system, prompt, judgeMaxTokens)
		var na *NoAnswerError
		if errors.As(err, &na) {
			return verdict.Sample{}, nil, err // answered, with nothing to read: not a call that failed
		}
		if err != nil {
			return verdict.Sample{}, err, nil
		}
		s, perr := parse(text)
		if perr != nil && finish != "" {
			perr = fmt.Errorf("the model stopped before a complete answer (finish reason %s)", finish)
		}
		return s, nil, perr
	})
}
