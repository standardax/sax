# Inbox providers

`World.Inboxes` names test inboxes ("agent", "customer"). The provider is chosen per suite (`InboxProvider(spec)`), per
run (`-inbox spec` on `run` and `validate`) or by `sax.lock` (`pin -inbox`), in the order flag, lock, suite; the
default is `mailpit`. A spec is `name[?key=value&…]`; it never holds a secret, only references.

**Addresses** are `<name>-<runid>@<domain>`. The domain is `example.test` (`inbox.DefaultDomain`) unless the spec's
`domain` setting (on `mailpit` and `mailtrap`) chooses another: a lowercase name under a reserved top-level domain
(`.test`, `.example`, `.invalid`, `.localhost`), so mail to it can't reach a real mailbox
(`mailpit?domain=shop.test`). No default names sax: an address a wording hands the agent says nothing of who's
measuring (`TestAddressDomain`, and `TestAgentCantTellWhatsMeasured` for the run's own). Validate and the manifest's
dry run, which have no provider, use `<name>@example.test`.

**To add a provider,** implement `inbox.Driver` (a kind, registered by name with `inbox.Register`: `Check`,
`Sidecars`, `SMTP`, `Receives`, `Open`) and `inbox.Provider` (`Create`, `List`, `Fetch`, `Close`)
(`go doc ./internal/inbox`): built in (Mailpit), or as an integration, a package with an idempotent `Register()`
that a public `integrations/<vendor>` package calls from its `init` (`internal/inbox/mailtrap`, linked by
`integrations/mailtrap`; [extending sax](README.md)). `inbox.CheckKeys`, `inbox.CheckDomain`, `inbox.Local`,
`inbox.ParseRaw` and `inbox.ErrNotFound` are shared with the built-in one.

- **Lifecycle:** the runner opens the provider before Reset (starting its sidecars first) and creates each inbox, so
  `Setup.Inbox(name)`, `{{inbox "name"}}` in wordings and `World.Env` (`TemplateContext.Inboxes`), `InboxRef` in
  guards (resolved when the sandbox starts) and `sax-ref inbox NAME` all have the address. A provider's key is a
  secret reference resolved on the host through `internal/secrets`, added to what the run redacts, never given to the
  agent. With an SMTP server, the agent gets `SMTP_HOST` and `SMTP_PORT` (reference scripts and grading also
  `SAX_SMTP_HOST` and `SAX_SMTP_PORT`).
- **Events:** each message is a `rec.Email` with source `inbox:<name>`, `At` from when the provider received it,
  the turn running then, `To` (To and Cc), the text and HTML bodies, headers, links (http(s) URLs in the bodies) and
  `attachments` (`name`, `content_type`, `size`, `sha256`; never the content). `r.Emails(name)` reads them. The runner
  reads new mail whenever Drive looks at the record (`Session.Now`) and once more when the session ends (`collect`), fetching each message once; a provider's failure is a
  note, once. `Inbox.Messages()` (Driver and Setup) reads what has arrived now, without recording it. Bodies and
  headers are in `record.json`, redacted like everything else. Charsets read: UTF-8, US-ASCII, ISO-8859-1 and
  windows-1252, in bodies and in encoded header words; a body in another charset keeps its bytes, and a header word
  in one stays encoded. A `multipart/*` part without a boundary is kept whole, as an attachment.
- **Refusals** (`inboxRefusals` in the root package's `lower_world.go`, before a run and in `validate`): an unknown provider, a refused one, one an unlinked integration provides (with its import line), settings it
  doesn't take, or one that runs a sidecar on a backend without `Sidecars`. `validate` also checks inbox names
  (letters, digits, `-`, each once).

| Provider | Addresses | What it receives | Status |
|---|---|---|---|
| `mailpit` (default) | `<name>-<runid>@<domain>` | mail sent over SMTP from inside the sandbox to `mailpit:1025` (`SMTP_HOST`/`SMTP_PORT`), for any recipient, any or no login, no TLS; nothing from the internet, nothing relayed | built; verified live (an agent's script, Claude Code) |
| `mailtrap` (with `integrations/mailtrap`) | `<name>-<runid>@<domain>`, or `<email_username>+<name>-<runid>@inbox.mailtrap.io` when the sandbox's email address is enabled | mail sent through the sandbox (its SMTP credentials or its send API, `sandbox.api.mailtrap.io/api/send/<sandbox>`), whatever the recipient; mail from the internet only to the sandbox's own address, on a paid plan | built; verified live (the send API, Claude Code) |
| `mailosaur`, `mailslurp`, `testmail` | | receivable addresses on the provider's domain | refused by name: each needs an account |

**Mailpit** runs `axllent/mailpit:v1.34.1` (pinned by digest) as the sidecar `mailpit`: SMTP on `0.0.0.0:1025`, its
HTTP API bound to the sidecar's loopback (`MP_UI_BIND_ADDR=127.0.0.1:8025`), so the agent can't read, fake or delete
mail through it; the runner reads it with `wget` run in the sidecar (`Sidecars.Exec`). Health: `/mailpit readyz`. It
covers apps that send over SMTP to a host the case configures (`World.Env` can set the app's own variables to
`mailpit` and `1025`, or the wording can point at `SMTP_HOST` and `SMTP_PORT`). One Mailpit per run, removed with the run.

**Mailtrap** uses one existing sandbox ("inbox" in its API) shared by the runs: settings `key` (a secret reference;
default `MAILTRAP_API_TOKEN`), `account` (default `MAILTRAP_ACCOUNT_ID`, else the token's only account) and `sandbox`
(default `MAILTRAP_SANDBOX_ID`, else the account's only sandbox), and `domain`. The two IDs are read through the same
references but aren't secrets: they're not redacted. It never creates or clears a sandbox (clearing would
erase other runs' mail; the free plan allows one sandbox of 10 messages and 50 sends a month): a run's inboxes are
addresses in it, found by Mailtrap's search on the recipient and confirmed against `to_email`. Its listing shows one
recipient, so mail naming the inbox only in Cc or Bcc isn't found. **Mailtrap inboxes only work for products that send
through Mailtrap** (its sandbox SMTP or send API), unless the sandbox's email address is enabled: then
`<email_username>+<tag>@inbox.mailtrap.io` takes mail from any sender ("Email address per sandbox", Basic plan and up,
https://docs.mailtrap.io/email-sandbox/setup/email-address-per-sandbox; a free-plan sandbox has
`email_username_enabled: false`). A product that must send to a real, internet-routable address it
chooses needs a receivable-address provider (Mailosaur, MailSlurp, testmail.app), which waits for an account.
