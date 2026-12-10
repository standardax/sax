// Package jev links TypeSafe's decision-only judge into a suite: -judge-provider jev, JudgeWith
// and EscalateJudge with "jev" (the key in JEV_API_KEY, the endpoint in JEV_ENDPOINT). Import it
// for its side effect, in the suite's main:
//
//	import _ "github.com/standardax/sax/integrations/jev"
//
// Without it, jev is refused with that import line. It adds no dependency.
package jev

import "github.com/standardax/sax/internal/llm/jev"

func init() { jev.Register() }
