---
name: New harness or check
about: Propose an agent sax should drive, or a check its reports should make
labels: enhancement
---

<!-- Fill in the half that applies, and delete the other. -->

## A new harness

- The agent's CLI, and its version:
- How it runs headless (one command per turn, a message on stdin, resuming a session?):
- What it reports per turn (tokens, dollars, its transcript's format):
- Its own hosts (model API, telemetry) and the variable it reads its key from:
- Can its web search be turned off? Does it fetch pages itself, and with what user agent?
- Its license, and whether its CLI may be put in a published image:

<!-- How a harness is added: docs/extend/harnesses.md. -->

## A new check

- The stage (find, pick, or use: sign up, connect, the work) and the question it answers:
- Its evidence: the static probe, agents' records, or the pick study:
- When it passes, when it's a finding, and what could make it a false finding:
- The standard or spec it answers, if any:

<!-- The checks today: docs/check/checks.md. Use made-up vendors (examples/), never a real company's results. -->
