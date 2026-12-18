# Starter repos and files

A build case names a starter app in the config's folder: `repo: taskly` is `repo/taskly/`. sax copies it into the
agent's workspace, and, for the exercise, prepares and starts it itself:

- `prepare: [[npm, ci, --ignore-scripts, --no-audit, --no-fund]]` when the repo has a lockfile (`V-PREPARE` otherwise);
- `exercise: run: {start: [npm, start], ready: {get: 'http://localhost:3000/health', within: 60}, requests: [...]}`;
  the untouched repo must start and answer `ready`, or the exercise tests nothing.

Nothing in a repo may name the product's competitors or hold a key.
