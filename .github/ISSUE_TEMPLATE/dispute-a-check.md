---
name: Dispute a check
about: Report a check that misfired, misread a run, or should be a Fact instead of a finding
title: "dispute(<check-id>): "
labels: ""
assignees: ""
---

If a check in Standard AX misfired on your site or misread a run record, fill in the details below. A check shown to be
wrong is fixed or demoted to a `Fact` in the next method version.

**Never paste real API keys, tokens, or private credentials.**

## Check and version

- **Check ID** (from `report.json` or `docs/check/checks.md`):
- **Method version** (e.g. `v0.1`):
- **sax commit or release**:
- **Command run** (e.g. `sax-check -config vendor.json -static-only`):

## What the check reported

Paste the finding row from `report.txt` or `report.json` (status, text, counts).

```text

```

## Evidence

Paste the relevant `probe.json` exchange or redacted `record.json` excerpt that the finding cites.

```json

```

## Why the check is wrong

Explain what actually happened and whether the check's rule should be fixed or demoted to a `Fact`.

## How to rerun (optional)

Public URL, minimal `vendor.json`, or test case that shows the issue.
