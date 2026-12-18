# Examples

Each case shape, one that passes `config check` and one that fails it with the code you'll see. The product part of
every snippet is the same Acme Mail API (`instructions config`).

A read-only question (passes):

{{example read-pass}}

The same, failing:

{{example read-fail}}

A write (passes):

{{example write-pass}}

The same, failing:

{{example write-fail}}

A build with a starter app (passes):

{{example build-pass}}

The same, failing:

{{example build-fail}}

A fuller build, for later: `examples/v2/veridex/sax.yaml` in sax's repository adds `app_state`, which this sax
refuses (`V-NEEDS-ENGINE`) until the engine reads the exercise's snapshots.
