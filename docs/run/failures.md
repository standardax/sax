# Failure classes: whose failure it was

A run or a check can fail for reasons that have nothing to do with the product: a model provider's rate limit, a
test account with no credits left, a guard that did its job. Read as the product's failures, they make a report
wrong and a finding false. Every failure belongs to one of five classes. Only two of them, vendor and agent,
describe the product and the agents using it; the other three are the test's, and never belong in what a report
says about the product.

| Class | Whose it is | Examples |
|---|---|---|
| **vendor** | The product: its docs, API, SDK, CLI, errors, site or edge | the quickstart shows a field the API refuses; a bot wall answers agents' API calls with a 403; an error body that says nothing about the missing field; a docs page an agent can't read |
| **agent** | The coding agent, with the product working and its docs right | it invented an endpoint the docs never mention; it stopped after a 4xx its next call would have fixed; it left the key in a committed file; it called production when the docs pointed at the sandbox |
| **infrastructure** | What the test runs on and depends on: the sandbox, the proxy, the network, a package registry, the agent's model provider | npm's registry didn't answer the run's pre-flight; the model provider refused a turn for a rate limit or capacity (a 429, `RESOURCE_EXHAUSTED`, `overloaded_error`); the sandbox didn't start; an SDK that doesn't trust sax's certificate |
| **guard** | A limit the test set on purpose: a guard, a cap, a run limit | the vendor spend cap or the keyless request cap refused a call; the run's time, turn or spend limit stopped it; `-max-usd` left a step unrun |
| **setup** | The test account, or the configuration the test was given | the test account's key was refused (401); the account has no credits left (402, or a 200 that says so); the account lacks a permission the task needs (403); a free plan allows one database and two parallel runs each made one; `api.hosts` leaves out a host the API uses; a guard blocks an endpoint the task needs; a check that can't apply to the task |

Some statuses fit more than one class. A vendor API's 403 is a bot wall (vendor) or a test account missing a
permission (setup); its 429 is a limit agents hit in normal use (vendor) or one our own parallel runs or a free test
plan caused (setup). A model provider's quota is transient (infrastructure), unless the harness's own account ran
out of quota or billing (setup).

## What sax leaves out of pass rates, and what it doesn't

The rule is that infrastructure, guard and setup failures never count against the product. sax applies part of it
automatically:

- **An incomplete run is left out of pass rates** ([the run folder](results.md#a-runs-outcome-cost-and-stop)). Most
  infrastructure failures and the run limits end a run incomplete.
- **Two exceptions count anyway.** A run its spend limit stopped after its requirements held is decided
  (`cut_after_pass`), and under `fix` the case's own time, turn and spend limits count as failures.
- **Setup failures mostly complete.** A setup step or `World.Reset` that fails ends the run incomplete, before the
  agent starts. A refused key, an empty account or a collision between runs the agent meets during its session ends
  in a complete, failed run. sax voids a failed run (counted as the test's, out of the pass rate) when it sees the
  test's own fault: a guard that protects the account blocked the agent, the vendor spend cap refused a request, the
  proxy couldn't swap a stand-in key, the vendor rejected a stand-in key the proxy didn't swap and the agent's call
  there never worked (a 401 to a second copy beside the declared one, or one sent to a host of the product's outside the key's
  scope before the key worked anywhere), a stand-in key lost its declared prefix and never worked, sax refused a
  response, the client rejected sax's certificate, sax killed the program a deciding check read while the agent's
  turn ran, a template didn't render ([the run's state](results.md#a-runs-outcome-cost-and-stop)). Otherwise, faults
  that are often the agent's (a key placed only where the credential doesn't declare it, a host outside the key's
  scope, an ambiguous request) are shown beside the verdict and void nothing. A keyed check (`sax test --full --keyed`) now checks the account its key belongs to before any attempt ([the preflight](../check/config.md#the-preflight)):
  a key it refuses or an account that can't pay blocks the run as a setup failure (`report.json`'s `preflight`), so
  those never reach the runs. What the preflight can't see, a reader still has to tell apart.

## How to tell them apart

- **Check setup first.** Decide on the account and the configuration, not the status: does the key work outside the
  run, does the account have the credit, plan or permission the task needs, does `api.hosts` name every host the API
  uses? When the account or the configuration is wrong, the failure is setup, whatever the agent did. A failure every
  run, every harness and every task hit on the same call, from the first request, is a reason to check setup first;
  a broken quickstart or a bot wall fails that way too.
- **A guard that refused a request did its job.** The refusal is the guard's, never the product's; why the agent sent
  the request is agent or vendor (it called production because the docs pointed there). A guard that refuses what the
  task needs is setup.
- **A collision between runs is setup.** Runs that share one test account can see or break each other's objects.
  When a run fails because another run's object was there (a free plan's one slot taken, a name already used), the
  test's isolation failed, not the product. Give each run its own object, or keep the runs that share one from
  overlapping ([per-run vendor state](../author/vendor-state.md)).
- **Vendor or agent** is a reading of a complete run with the account and configuration right: what the docs and the
  API told the agent, and what it did with that. When the docs teach the wrong thing, or the API answers in a way an
  agent can't recover from, it's the vendor's, even if a better agent would have coped. When the docs and the API were
  right and the agent ignored them, it's the agent's.
- **The static probe runs from your machine.** A TLS-inspecting proxy or a firewall on your side can read as the
  vendor's `tls` failure; a probe with no network exits 1 ([guarantees](../guarantees.md)).

## What sax records, by class

| What the run's files say | Class |
|---|---|
| `report.json` `preflight.result: "setup_failure"`: the keyed preflight's key refused, no credit, a declared condition unmet; no agent ran | setup |
| `report.json` `preflight.result: "inconclusive"`: the preflight got no usable answer; no agent ran | infrastructure |
| `record.json` `incomplete_kind: "registry"`: a package registry didn't answer the run's pre-flight, and nothing else failed | infrastructure |
| `record.json` `incomplete_kind: "provider"`: the model provider refused a turn for a rate limit, quota or capacity, and nothing else failed | infrastructure (setup when the harness's own account ran out) |
| `record.json` `incomplete` with no `incomplete_kind` and no `stopped`: the sandbox, the proxy, the harness or the network kept sax from observing the run (`environment: …`, a turn that failed another way, a message the proxy couldn't read, an interrupt) | infrastructure |
| `record.json` `incomplete` because `World.Reset`, `Prepare` or a service failed, or a setup step failed | setup when the account or the step was wrong (a refused key, a missing object), else infrastructure |
| `record.json` `incomplete` because the simulated person met a CAPTCHA or a page it couldn't drive | vendor (a sign-up agents can't pass), unless the test chose that path |
| `record.json` `stopped`: `timeout`, `turn limit`, `usd limit`, `suite budget`, `vendor budget` | guard |
| `record.json` `failures` (a local MCP server that never started) | setup or infrastructure, unless the vendor's own server crashed |
| `verdict.json` `incomplete`: no deciding check applied to the run | setup |
| `verdict.json` `faults` `setup/process killed`: sax killed (SIGKILL) the deliverable's last run, or a process a deciding `processes` check with `exit` read, while it stopped the agent's processes inside a turn; its evidence is the process in `processes.jsonl`. sax's stop after the session, and a sandbox that stopped (the run's timeout, its memory or process cap), never raise it | setup |
| a request's or tool call's `blocked` by a guard (the `guards` Fact); a request `refused` as `vendor spend cap` or `keyless request cap` (the keyless cap's refusals are in `record.json`'s `keyless`) | guard (and the request itself: agent or vendor, above) |
| a request `refused` as `ambiguous path`, `ambiguous query`, `ambiguous body` or `ambiguous header` | agent |
| a request `refused` as `unreadable response`, or `api-calls-succeed` Not settled for a body sax couldn't read | infrastructure, unless the vendor's response is malformed |
| `api-calls-succeed` Not settled because the key went to a host outside `api.hosts`, or to a place `credential.placement` doesn't name | setup when the host or place is really the API's; agent or vendor when the agent invented it or followed wrong docs |
| `api-calls-succeed` Not settled because the client sent nothing through its connection (`checks.EmptyTunnels`), or a request's `tls` is `client_rejected_cert` | infrastructure |
| a `cert-rejected` Fact (the proxy marked the client's rejection, or an agent's failed command printed one, `CERTIFICATE_VERIFY_FAILED` and the like, beside a connection that carried no request); `task-outcome` Not settled for a failed run whose connections to the API carried no request, and report.json's `outcomes[].class` `infrastructure` | infrastructure |
| a request's `lookup` that failed another way than `no such host` (a name that doesn't exist is `nonexistent-host`: agent or vendor) | infrastructure |
| `agent_unpriced`, `judge_unpriced`, `vendor_uncounted`: a spend sax couldn't count | setup (a model with no price) or infrastructure (an uncapped run's turn that didn't report its spend; under a cap it's counted, `turns[].spend`) |
| an `env-precheck` row that failed: a harness key unset, a model unpriced, the key's reference unset, a guard that blocks the docs | setup |
| an `env-precheck` row that failed: Docker or the sandbox image lacking a tool, the proxy not building | infrastructure |
| `selection.json` `errors` | infrastructure; `skipped` `refused`: setup; `skipped` `budget` and `stopped`: guard |
| a pick run's `classification.json` `incomplete`, or a classifier that couldn't decide | infrastructure |
| any other failed check or verdict of a complete run | vendor, agent or setup: check setup first (above) |

The class says what to fix: the product or the agent's guidance (vendor, agent), the machine or a dependency
(infrastructure), the test's limits (guard), or the test account and the configuration (setup). `incomplete_kind`
keeps its own values, `registry` and `provider`, for programs that need the finer split.
