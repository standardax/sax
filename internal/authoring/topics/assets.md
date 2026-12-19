# Starter repos and files

## Rules

- A starter app is a folder, `repo/<name>/`, named by the case's `repo:`; it needs `prepare` (with its lockfile) and
  an `exercise` (`V-REPO-EXERCISE`).
- Nothing in a repo or a reference may hold a key or name the product's competitors.

## Detail

A build case names a starter app in the config's folder: `repo: taskly` is `repo/taskly/`. sax copies it into the
agent's workspace, and, for the exercise, prepares and starts it itself:

- `prepare: [[npm, ci, --ignore-scripts, --no-audit, --no-fund]]` when the repo has a lockfile (`V-PREPARE` otherwise);
- an exercise; the untouched repo must start and answer `ready`, or the exercise tests nothing:

```yaml
exercise:
  run:
    start: [npm, start]
    ready: {get: 'http://localhost:3000/health', within: 60}
    requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'a+{{run.token}}@example.com'}}]
```

When `prepare` runs, the starter is already a git repository with one commit of every file git doesn't ignore (sax makes it, so the
agent's changes show as a diff): `prepare` must not run `git init` or commit.

A setup folder holding an app (at any depth) needs an exercise too (`V-REPO-EXERCISE`), and so does a case that
builds its app with `prepare` alone, or points `env` at a local app (`V-APP-NO-EXERCISE`).

`repo/<name>/` and `setup_files` are plain folders inside the config's folder: a path that is absolute, climbs out
with `..`, is the config's folder itself, names a file, or has a symbolic link on it is refused (`V-PATH`).

Nothing in a repo may name the product's competitors or hold a key.
