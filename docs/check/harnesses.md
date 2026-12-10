# Choosing harnesses

Which agents `sax-check` runs, and what happens when a key is missing. [sax-check](README.md) has the rest of its flags.

- **Without `-harness`**, sax-check runs each default harness (`claude-code`, `codex`, `agy`) whose key variable is
  set (`ANTHROPIC_API_KEY`, `CODEX_API_KEY`, `GEMINI_API_KEY`, or the one `-harness-key-env` names), and skips each
  other with one warning line: `skipping agy: GEMINI_API_KEY isn't set (pass -harness to choose harnesses)`. With
  none set it exits 1 before the probe, naming each variable. A default harness that `-harness-key-env` or `-model`
  names isn't skipped: its key must be set. The estimate line, the report's header and warnings, and report.json's
  `harness_selection` say which harnesses ran and which were skipped, and why.
- **With `-harness`**, exactly those run: a listed harness whose key isn't set fails env-precheck (exit 1, nothing
  paid runs), naming the harness and the variable.
- **A key set for a harness that won't run is refused** (exit 2, before the probe): a `-harness-key-env` entry for a
  harness `-harness` doesn't list, or, without `-harness`, for one that isn't a default. Add the harness, or remove
  the entry. `vendor.json` and `sax.lock` hold no harness list and no key variable: only these flags choose them.
- **A variable that merely exists in your shell isn't a key setting.** A `GEMINI_API_KEY` exported for other tools
  never fails a run whose `-harness` leaves out agy; sax-check reads only the variables of the harnesses that run,
  and only whether they're set, never their values.
- Skipping `claude-code` doesn't move the pick study's classifier, which reads `ANTHROPIC_API_KEY` by default: pass
  `-classifier-provider`, `-classifier-model` and `-classifier-key-env`, or `-no-pick`.
