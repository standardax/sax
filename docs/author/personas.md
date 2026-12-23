# A Drive that plays a person

Read this when a case is a conversation, not one prompt: the agent asks a question back, or a real user would follow
up ("now add tests", "that's not what I meant"), and what you're measuring is how the agent handles it. Drive can
script fixed follow-ups with `s.Say`; when the next message should depend on what the agent said, a simulated user
writes it. Runnable: [`examples/persona`](../../examples/persona/suite.go).

## The hook

```go
Drive: func(d *sax.Driver) {
	s := d.Start()
	for i := 0; i < 2; i++ {
		msg, ok := s.PersonaReply(dana, sax.PersonaMaxTokens(300))
		if !ok || strings.TrimSpace(msg) == "DONE" {
			return // no model can write it (offline), or the user is satisfied
		}
		s.Say(msg) // the user's message is the next turn
	}
},
```

`s.PersonaReply(system, opts...)` returns the simulated user's next message: the judge's model, told `system`, reads
the conversation so far (each turn's message and the agent's reply, redacted of the run's real values; never the
agent's commands, files or requests) and writes what the user says next. Nothing reaches the agent until Drive sends
it, with `s.Say` (or `s.Hint`, which counts as help). `sax.PersonaMaxTokens` bounds the message (default 1024 tokens).

**The prompt is yours:** who the user is, what they want, what they'd ask next, and how they say they're done (a
fixed word Drive checks, as `DONE` above). Write it as the user's brief, not as instructions about sax or the
measurement: the agent reads what the persona writes.

**When it returns false**, Drive should stop following up: no model can write the message. That's always so in
`manifest`'s and `validate`'s dry runs (they call no model), with a judge provider that only decides
(`openai-decisions`, `gemini-decisions`, `jev`), when the judge's key isn't set, before Start, or when the call failed or gave no text (the run's notes
say why). So the dry runs see the first turn only, and Drive stays deterministic: `validate` keeps passing.

**Spend:** the persona's calls are priced with the judge's and counted in the run's `judge_usd` (and `cost_usd`),
not the agent's `agent_usd`; a note says how many messages it wrote. They aren't counted against `Limits.USD`,
which caps the agent. Bound them with the loop's count and `Limits.Turns`.

## Testing it offline

`saxtest.Drive` plays Drive with no agent; its script answers each turn, and also the persona: a call with
`turn.Kind == "persona"` (its `Message` is the system prompt) returns the user's message, `""` for none.

```go
dana := []string{"Can you handle accents?", "DONE"}
turns := saxtest.Drive(t, Suite(), Slugify, func(f *sax.Fake, turn saxtest.Turn) string {
	if turn.Kind == "persona" {
		msg := dana[0]
		dana = dana[1:]
		return msg
	}
	return "Updated slugify.py."
})
// turns[1].Message == "Can you handle accents?"
```

Check stays the same as for any case: it judges the record, which holds every turn the persona's messages made.
