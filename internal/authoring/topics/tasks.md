# Tasks

Write each task the way a developer would ask a colleague: the job and its context, never an endpoint, a package or
a URL (`W-TASK-NAMES` warns). Rate each one 1-10 for "would a developer at a customer write this?" and rewrite
anything under 8.

- `task:` is one string, or named versions (`plain`, `vague`, `expert`) a run rotates through.
- Use `{{setup.<name>}}` for what setup made, `{{run.id}}` for a per-run value the agent may see.
- `follow_up:` is a plain second turn with no proof role; it's refused on cases with an exercise.
- One case per job. Don't fold two jobs into one task.
