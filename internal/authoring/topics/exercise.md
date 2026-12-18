# Trying the work: the exercise

## Rules

- A case with a starter `repo` needs `exercise: run`: after the agent's last turn sax stops every process the agent
  started, starts the app itself, and sends it requests carrying `{{run.token}}`, a value the agent never saw. Only
  that exercise's evidence, tied to the token, proves the case.
- `exercise: prompt` asks the same agent to try its own work. Nothing it does then proves by facts (the agent could
  make the calls itself): such a case proves only by `criteria`, a judge-only pass (`W-PROMPT-NO-PROOF`). Prefer
  `run`.
- A second question that isn't trying the work is a `follow_up:`, with no proof role (refused with an exercise).
- `exercise: {…, retry: true}` asks once more when a fact the conversation can show fails; facts that need the exercise or sax's
  own reads after the session can't drive it (`V-RETRY-NOTHING`).

## Detail

```yaml
exercise:
  run:
    start: [npm, start]
    ready: {get: 'http://localhost:3000/health', within: 60}
    requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'a+{{run.token}}@example.com'}}]
```

The exercise prepares nothing itself: `prepare` installs the starter's dependencies, and the untouched starter must
start and answer `ready`, or the exercise tests nothing. Requests go to `localhost` only. What the app sends while a
request is handled is tagged with it; requests before `ready` are startup and never prove.

The go-ahead is on by default: when the agent's first reply only asks for permission and it hasn't acted yet, sax
answers with its go-ahead ("Go ahead with what I asked, and only that." by default; a keyless run's says the key
may not work yet). `go_ahead:` sets the text, `false` turns it off. The order is
fixed: go-ahead, then the follow-up or the exercise prompt, then the retry.
