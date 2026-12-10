---
name: Bug report
about: sax-check, a suite, a harness or a report didn't do what it should
labels: bug
---

**What happened**

<!-- What you expected, and what happened instead. -->

**Steps to reproduce**

<!-- The command you ran, with its flags, and the vendor.json or suite, trimmed to what reproduces it.
Use the made-up example vendors under examples/ where you can. -->

1.
2.
3.

**Versions**

- sax: the `sax` line of the report's header, or `git rev-parse --short HEAD` in your checkout:
- Go (`go version`):
- Docker (`docker version --format '{{.Server.Version}}'`), and local, remote (`DOCKER_HOST`) or Modal:
- OS and architecture:
- Harness and its version, if a run is involved (e.g. Claude Code 2.1.330, Codex 0.169.0), and the model:

**Logs**

<!--
The relevant lines of sax-check's output, report.json or the run's files.
Never paste API keys, test keys, tokens, OAuth codes, secret references' values or real account IDs:
replace them with <redacted>. If the bug lets the agent see a real key or get past the proxy, don't file
it here: report it privately (SECURITY.md).
-->

```text

```
