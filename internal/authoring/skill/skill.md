---
name: sax-author
description: Write, validate and verify a sax config for a vendor's product: a config v2 (sax.yaml, written by hand, checked offline with sax config check, approved by a person, then recorded), or a v1 vendor.json or Go suite where those are needed. Use when asked to measure how coding agents find, pick and use a product with sax, or to add or fix cases in a config or a Go suite.
---

# Writing a sax config

A sax config says what a developer would ask a coding agent to do with a product, and the facts that prove the
agent did it. sax runs agents in a sandbox, with the product's real API behind a recording proxy that holds the
real keys, and grades each run by those facts. You write the config; a person approves it; sax runs it.

This skill is generated from the guidance `sax help <topic>` prints (`sax help skill` prints all
of it): `sax help <topic>` has the detail and examples for each part below.

{{hard-rules}}

## Worked examples

Before you write a case, read the worked example of its shape in `examples/` beside this file: each folder is a
complete config that passes `sax config check`, with its reference.

- [`examples/read/`](examples/read/sax.yaml): a read-only question, proved by what the vendor answered the agent's own read.
- [`examples/write/`](examples/write/sax.yaml): a write, proved by the state change sax reads before and after.
- [`examples/build/`](examples/build/sax.yaml): a build into a starter app (`repo/taskly/`), proved by the app's own
  call under `exercise: run`; its reference is an `app.patch`.

Copy the shape, never the values: the product in them is made up. Reading this from `sax help skill`, with no folder
beside it? `sax help examples` prints the same three cases and their references; the build's starter app is only in the
folder (`examples/build/repo/taskly/`).

## Config v2: sax.yaml

{{rules}}

## More

`sax help <topic>` prints a topic (the topics: the headings above, and `references`, `examples`, `convert`);
`examples` has a complete case of each shape (a read-only question, a write, a build) with its reference, and `convert` covers converting a v1 `vendor.json`. `sax config schema` prints the
JSON Schema; point your editor at it with `# yaml-language-server: $schema=https://standardax.com/schemas/config.v2.json`.

{{v1-and-go}}
