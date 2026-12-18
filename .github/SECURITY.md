# Security

sax holds real credentials while an untrusted agent works beside them, so we treat a way around its isolation as a
vulnerability.

## Reporting

Report a vulnerability privately, never in a public issue or pull request:

- with GitHub's private vulnerability reporting: this repository's **Security** tab, **Report a vulnerability**
  ([report one](https://github.com/standardax/sax/security/advisories/new)); or
- by email to [security@standardax.com](mailto:security@standardax.com).

Include the version or commit, what you did, what you saw, and a way to reproduce it if you have one. We acknowledge a
report within 3 business days, keep you informed while we fix it, and credit you when the fix is released unless you'd
rather we didn't. Please give us a reasonable time to fix it before you disclose it.

## Supported versions

Fixes go to the latest release only: a fix ships as a new release, and older releases don't get one. Upgrade to the
latest to have it.

## In scope

- **The proxy** (`internal/proxy`, `cmd/sax-proxy`): a real credential reaching the agent, a request outside its
  scope, or a run folder; a placeholder swapped on a request it shouldn't be; a guard or spending cap that a request
  gets past; a recorded file holding a real value.
- **Credentials**: placeholders that reveal or can be turned back into the real value; secret references
  (`op://`, `gcpsm://`, files) read or written where they shouldn't be; OAuth tokens (`mcp-auth`, token
  substitution) left unprotected.
- **The sandbox's egress**: any way for the agent to reach the network except through the proxy, to read the proxy's
  configuration or the host's files, or to escape its container; and anything in the agent's view that tells it it's
  being measured.
- **sax-check's static probe**: a request that sends a credential, writes, or ignores robots.txt.
- **sax-check's site crawl** (`sax-check discover crawl`, `internal/crawl`): a hosted crawler's key reaching anything sax-check
  prints or writes, or sent anywhere but its service's origin; a hosted crawl reserving past `-max-usd`, or billed past
  it without that being recorded, charged and warned about; a crawled page kept, or its text written, outside the
  filter's rules.

What each of these promises, and the test that holds it, is in [docs/guarantees.md](../docs/guarantees.md). A break of
any promise there is in scope.

## Out of scope

- A harness's or model provider's own vulnerabilities (report them to the vendor), and Docker's or Modal's own
  isolation, except where sax configures them wrongly.
- Whoever can use the Docker daemon a run uses can read the proxy's configuration, real values included, while the
  run lasts ([remote Docker](../docs/run/remote-docker.md)): that's by design.
- Whoever can use the local Docker daemon on Linux (the `docker` group) is root on the host: don't give its socket to a
  coding agent, including one that drives sax; use Docker in a local VM that shares no folders
  ([local VM](../docs/run/local-vm.md)) or a remote daemon
  ([remote Docker](../docs/run/remote-docker.md#keep-the-socket-from-coding-agents)). Podman isn't supported.
- What a suite's own code does on the host (`Reset`, `Cleanup`, reference scripts): a suite is trusted code you run.

## Safe harbor

We won't take legal action against research done in good faith under this policy. Test against your own machines,
accounts and keys; don't read, change or keep other people's data (stop and tell us if you reach any); don't run
sax's agents or probe against a service you aren't allowed to test; and don't degrade anyone's service.
