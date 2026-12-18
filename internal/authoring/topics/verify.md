# verify and advise: facts

`verify` facts decide the case; `advise` facts are reported only. Prefer, in order:

1. a `state` transition: the vendor's object changed as the task asks, read by sax before and after;
2. `app_calls` correlated to the exercise (`sent:` matching `{{run.token}}`, or `phase: request:<id>`);
3. `reads` / `calls` with content: `reads: 'GET /emails/{{setup.email_id}}'` and `body: {last_event: bounced}`;
4. `app_state` under `exercise: run`: a file the app wrote, read after the exercise;
5. `response` to an exercise request.

Accept every documented way with `any:` (each branch must prove on its own). Record the way as a `metric`; never
require it. Never pin a print format, a command line, or a route the docs don't require. Take each fact from a named,
current docs page (`docs:`), and never guess a response field: record a reference run and read the sample.

`not: true` facts, `expr` and metrics never prove. `reply_mentions: [a, [b, c]]` needs `a` and one of `b`, `c`.
