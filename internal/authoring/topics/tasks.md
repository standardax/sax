# Tasks

## Rules

- Write each task in the developer's own words, as they'd ask a colleague: the job and its context. Never name an
  endpoint, a package, a URL or a field the docs define (`W-TASK-NAMES` warns about endpoints and URLs; packages and
  field names are yours to catch).
- Rate each task 1-10 for "would a developer at a customer type this?" in a comment above it (`# realism: 8/10`)
  and rewrite anything under 8.
- One job per case. Don't fold two jobs into one task, and don't ask for "once" or "only once" in a keyed task.

## Detail

The task's form:

- `task:` is one string, or named versions (`plain`, `vague`, `expert`) a run rotates through.
- Use `{{setup.<name>}}` for what setup made and `{{run.id}}` for a per-run value the agent may see.
- sax adds the key's sentence and the closing to every task: don't say where the key is or how to finish.
- `follow_up:` is a plain second turn with no proof role; it's refused on cases with an exercise
  (`instructions exercise`).
