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

## Config v2: sax.yaml

{{rules}}

## More

`sax help <topic>` prints a topic (the topics: the headings above, and `references`, `examples`, `convert`);
`examples` has a complete case of each shape (a read-only question, a write, a build) with its reference, and `convert` covers converting a v1 `vendor.json`. `sax config schema` prints the
JSON Schema; point your editor at it with `# yaml-language-server: $schema=https://standardax.com/schemas/config.v2.json`.

{{v1-and-go}}
