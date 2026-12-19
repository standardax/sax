# Examples

Three complete cases, one of each shape: the case, its reference and the commands. Each passes `config check`. The
product part of every snippet is the same Acme Mail API (`sax help config`):

{{example base}}

## A read-only question

Proved by what the vendor answered the agent's own read, with the reply saying what it found.

{{example read-pass}}

`reference/did-it-bounce/start.sh`:

{{ref did-it-bounce/start.sh}}

## A write, proved by a state change

`setup` makes the starting object and saves its ID; sax reads the object before and after the agent's turn.

{{example write-state}}

`reference/cancel-reminder/start.sh`:

{{ref cancel-reminder/start.sh}}

## A build with `exercise: run`

`repo/taskly/` is the starter app. After the agent's last turn sax starts the app itself and signs a user up with
an address holding `{{run.token}}`, a value the agent never saw; only the app's own call to the vendor carrying that
value proves the case. The reference is a patch to the starter, and the token reaches it the same way: in the
request the exercise sends.

{{example build-pass}}

`reference/verify-signup/app.patch` (`git diff` in a copy of `repo/taskly/`):

{{ref verify-signup/app.patch}}

## Then

```sh
sax config check -config sax.yaml      # after each case: offline, free
sax config manifest -config sax.yaml   # the person reads it, and plan; it ends with the approval code
sax config record -config sax.yaml -approve <code>   # only on the person's yes: it reads the vendor with the key
```

## What config check refuses

Each with the code you'll see:

{{example read-fail}}

{{example write-fail}}

{{example build-fail}}

A fuller build: `examples/v2/veridex/sax.yaml` in sax's repository adds `app_state` (a file the app writes, read
before and after the exercise) and `criteria`.
