# verify and advise: facts

## Rules

- Facts first. Prefer, in order: a `state` transition sax reads before and after; `app_calls` correlated to the
  exercise; `reads`/`calls` whose answer matches content; `app_state` under `exercise: run`; `response` (it proves only in a `local: true` case).
- Take each fact from a named, current docs page (`docs:`). Never guess a response field: record a reference run
  and read the sample.
- Use `criteria` only where no fact can say it, with a comment above it saying why. A criteria-only case passes
  judge-only and is reported apart.
- Accept every documented way with `any:`, each branch proving on its own (`V-ANY-WEAK`); record the way as a
  `metric`, never require it.
- Write "does not" facts for what the docs call wrong: `{endpoints: ['* /v1/legacy/*'], not: true}`, `hosts`,
  `packages` (`npm:old-sdk`), `reply_mentions`. They decide, never prove.
- Never pin a print format, a command line, or a route the docs don't require.
- Match a field's shape as the docs define it: a list (`to: [...]`) takes `has:` (an element matches) or
  `includes:` (an element, or the value itself when the API also takes one string); text matchers (`contains`,
  `fold`, `regex`) never match a list. An address that may carry a name (`Ana <a@x.example>`) takes `address:`
  inside: `to: {includes: {address: {fold: a@x.example}}}`. An element or object with several fields takes `fields:`:
  `data: {has: {fields: {name: Ana, email: {fold: a@x.example}}}}` (a bare map of fields where a matcher goes is
  refused, V-MATCHER).
- To prove who a message went to, require at least one recipient and only allowed ones:
  `to: {all_of: [{has_addresses: true}, {only_addresses: {suffix: '@test.acme.example'}}]}`. `only_addresses` alone
  also matches no recipient at all, and `present: true` holds on `[]` and blank text. For a list of messages:
  `emails: {each: {fields: {to: {all_of: [...]}}}}`, never a `*.to` path.
- In a case with keys, `reads` and `calls` count only requests made with the agent's key (their names say "with its
  key"): a request the docs make without a key (a public endpoint) needs `key: false` on its fact. `key_optional`
  is v1's task flag; a v2 case never takes it.

## Detail

`verify` facts decide the case; `advise` facts are reported only. Advice reads only evidence already captured and
never runs steps (no `state` under `advise`); an advising `criteria` may call the judge (sax's conversation judge, 3
samples, only when a judge key is set; its spend counts toward `-max-usd`). Prefer, in order:

1. a `state` transition: the vendor's object changed as the task asks, read by sax before and after (`verify`
   only, never with `not: true`);
2. `app_calls` correlated to the exercise (`sent:` matching `{{run.token}}`);
3. `reads` / `calls` with content: `reads: 'GET /emails/{{setup.email_id}}'` and `body: {last_event: bounced}`;
   each way a case can pass needs one that matches content (`V-WEAK-ANSWER`).

`response` to an exercise request checks the app's answer but never proves, except in a `local: true` case: there a
`response` whose `body` requires `{{run.token}}` (no `http_status`, or a 2xx one) proves it.

Inside an `any:` branch there's no `any`, `metric`, `expr`, `deliverable` or deciding `criteria`. A product's MCP
server and CLI are ways an agent may take, but v2 can't give the agent an MCP server or read its tool calls yet:
prove such a task by what changed (`state`), never by an `any` branch about tools.

"Does not" facts read complete records: `endpoints` and `hosts` the proxy's, `packages` the manifests the agent
wrote (`package.json`, `requirements*.txt`, `pyproject.toml`, `go.mod`) and the install commands it ran. A run whose
record of them is incomplete is `not_graded` on a deciding `not` fact, never a pass.

Never write the root path alone (`POST /`): it's refused, as sax would read it as every path. `not: true` on
`reads`/`calls` forbids an answered request with the key, not an attempt (`endpoints` with `not: true` forbids any);
in a case with an exercise it reads the app's requests too. `not: true` facts, `expr` and metrics never prove. `reply_mentions: [a, [b, c]]` needs `a` and one of `b`, `c`.
