// Package jev is TypeSafe's decision-only judge (-judge-provider jev). A suite links it with the
// integrations/jev package, whose init calls Register.
package jev

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// Jev is TypeSafe's decision-only judge model: the probability that a question's answer is yes,
// no reason. One rubric is one question:
//
//	POST $JEV_ENDPOINT (default https://api.typesafe.ai/v1/systemone)
//	Authorization: Bearer $JEV_API_KEY
//	{"model": "jev-latest", "state": <bundle>,
//	 "questions": {"meets_rubric": {"type": "noul", "instructions": <framing + rubric>}}}
//	→ {"answers": {"meets_rubric": {"noul": <P(yes), 0..1>}}, "usage": {"input_tokens", "output_tokens"}}
//
// The run passes when P(yes) ≥ 0.5 (decided). usage is read when the API sends it.
const defaultURL = "https://api.typesafe.ai/v1/systemone"

// Register registers the jev judge with the model providers, once: a second call, concurrent or
// not, does nothing.
func Register() {
	registerMu.Lock()
	defer registerMu.Unlock()
	if llm.Registered(llm.Jev) {
		return
	}
	llm.Register(&llm.Provider{
		Name: llm.Jev, KeyEnv: "JEV_API_KEY", DefaultModel: "jev-latest", Decision: true,
		Judge: func(c llm.Config, k llm.Key) llm.JudgeProvider {
			ep := c.Endpoint
			if ep == "" {
				ep = os.Getenv("JEV_ENDPOINT")
			}
			if ep == "" {
				ep = defaultURL
			}
			return &jevJudge{endpoint: ep, key: k, model: c.Model, endpointErr: llm.CheckEndpoint("JEV_ENDPOINT", ep)}
		},
	})
}

// registerMu makes Register's check and registration one step.
var registerMu sync.Mutex

type jevJudge struct {
	endpoint    string
	endpointErr error // the endpoint can't carry the key (llm.CheckEndpoint)
	key         llm.Key
	model       string
	client      *http.Client
}

func (j *jevJudge) Name() string  { return llm.Jev }
func (j *jevJudge) Model() string { return j.model }

// Endpoint is the endpoint jev was given, "" for its own (the default, or JEV_ENDPOINT's when the
// same): the judge's cache keys on it.
func (j *jevJudge) Endpoint() string {
	if j.endpoint == defaultURL {
		return ""
	}
	return j.endpoint
}
func (j *jevJudge) CheckAuth() error {
	if j.endpointErr != nil {
		return j.endpointErr
	}
	return j.key.Check()
}

func (j *jevJudge) Grade(ctx context.Context, rubric, bundle string) verdict.Sample {
	if j.endpointErr != nil {
		return verdict.Sample{Undecided: true, Reason: j.endpointErr.Error()}
	}
	if j.key.Check() != nil {
		return verdict.Sample{Undecided: true, Reason: j.key.NotSet("judge")}
	}
	return llm.GradeWithRetry(ctx, j.key, "judge", func() (verdict.Sample, error, error) {
		body, _ := json.Marshal(map[string]any{
			"model": j.model,
			"state": bundle,
			"questions": map[string]any{
				llm.DecisionQuestion: map[string]any{"type": "noul", "instructions": llm.StateInstructions(rubric)},
			},
		})
		rb, err := llm.PostJSON(ctx, j.client, j.endpoint, body, map[string]string{"authorization": "Bearer " + j.key.Value()})
		if err != nil {
			return verdict.Sample{}, llm.ScrubErr(err, j.key.Value()), nil
		}
		var r struct {
			Answers map[string]struct {
				Noul *float64 `json:"noul"`
			} `json:"answers"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(rb, &r); err != nil {
			return verdict.Sample{}, nil, fmt.Errorf("the API's response isn't JSON: %v", err)
		}
		llm.ReportUsage(ctx, llm.Jev, j.model, llm.Tokens{Input: r.Usage.InputTokens, Output: r.Usage.OutputTokens})
		a, ok := r.Answers[llm.DecisionQuestion]
		if !ok || a.Noul == nil {
			names := make([]string, 0, len(r.Answers))
			for n := range r.Answers {
				names = append(names, n)
			}
			sort.Strings(names)
			return verdict.Sample{}, nil, fmt.Errorf("no answer %q with a noul probability (answers: %s)", llm.DecisionQuestion, strings.Join(names, ", "))
		}
		p := *a.Noul
		if p < 0 || p > 1 {
			return verdict.Sample{}, nil, fmt.Errorf("a probability out of range: %g", p)
		}
		return llm.Decided(p, llm.Jev, j.model), nil, nil
	})
}
