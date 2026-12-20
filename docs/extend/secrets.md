# Secret sources

**To add a source,** implement `secrets.Source` (`Scheme`, `ResolveBatch`) and register its scheme with
`secrets.RegisterScheme` (a `SchemeDef`: its syntax check, its source for `Default`, any offline write check and its
one spelling for the cache) (`go doc ./internal/secrets`). The registry is internal, so a source lives in sax's
module: built in (the environment, `file://`), or an integration's package with an idempotent `Register()` that a
public `integrations/<vendor>` package calls from its `init` ([extending sax](README.md)). `Check` validates a
reference's syntax offline; a scheme an unlinked integration provides is refused with the import line that links it,
once its syntax checks (`op://` and `gcpsm://` read the same in every build). `IsRef` is the one rule every config
reader uses for a value given where a reference goes: an UPPER_CASE variable's name (letters, digits and underscores)
that no built-in key format matches, or a URI `Check` accepts or refuses only for a missing or unsupported source.

1Password and Secret Manager are integrations: a suite that uses `op://` links
`github.com/standardax/sax/integrations/onepassword`, and one that uses `gcpsm://`
`github.com/standardax/sax/integrations/gcp`, each with a blank import in its `main` (`sax` links both).

A credential's `Secrets` value, `-harness-key-env`, `-judge-key-env` and `-judge-escalate-key-env` are references:

| Reference | Source | Verified live |
|---|---|---|
| `NAME` (a variable name, as before) | the environment (the default) | yes (unchanged) |
| `op://Vault/Item/field`, `op://Vault/Item/section/field` (with `integrations/onepassword`) | 1Password: one `op inject` per batch (one sign-in prompt), with whatever sign-in `op` has (the desktop app, `OP_SERVICE_ACCOUNT_TOKEN`) | no: tested against a fake `op`; a live read needs the owner's approval |
| `gcpsm://project/name[/version]` (version a number or `latest`, the default; with `integrations/gcp`) | Google Secret Manager: `GET …/v1/projects/<p>/secrets/<n>/versions/<v>:access` with Application Default Credentials, a batch in parallel | no (stand-in) |
| `file:///absolute/path` | a file: this user's, a regular file (not a symlink), mode 0600 (no group or other bits), in an existing folder of this user's that no one else can write (not `/tmp`), every folder above it this user's or root's and not writable by others unless sticky (so no other user can swap the path), outside every git working tree (no `.git` in its folder or above, as written and with the folder's symlinks resolved), at most 1 MiB; a missing file is no value, a missing folder an error; read and written through the resolved folder (`os.Root`). Unix only: refused elsewhere | yes (tests) |
| `awssm://…`, `azkv://…`, `vault://…` | AWS Secrets Manager, Azure Key Vault, HashiCorp Vault | refused by this build: `supported` and `validate` say so |

Every source's value is trimmed of leading and trailing whitespace (a Secret Manager version made with `echo`,
a file's trailing newline): no key has any, and a vendor that echoes a value trimmed would otherwise get past the
proxy's shield, which searches for the value whole. Interior newlines (a PEM key's) stay; a test account's password
that starts or ends with a space can't be given through a reference. The proxy refuses a
credential part, and a run's Reset an issued part, that starts or ends with whitespace.

**Writing** (`secrets.Writer`, `Resolver.Write`, `Resolver.Writable`): `mcp-auth` stores a token, and a run stores a
rotated MCP OAuth refresh token back, through the source the reference names. `op://` reads the item with `op item
get --vault=<vault> --format=json -- <item>`, sets the field (by label or ID, in the section when the reference names
one; a reference naming two fields is refused) and pipes the item back to `op item edit --vault=<vault> -- <id>` on
its standard input alone (op refuses piped input combined with `--template`), so the value is never on a command line
or on disk (tested against a fake `op`, not yet against a live vault). As op warns, writing an item back as JSON
overwrites a passkey on it: keep a token in an item without one; a
reference's segments never start with `-` nor hold a control character, so none reads as a flag; `gcpsm://` adds a version (`POST …/secrets/<n>:addVersion`), refused for a reference
pinned to a version, which wouldn't read it (every rotation adds a version: destroy old ones by your own policy); `file://` writes a new 0600 file beside the old one and renames it over,
with the same checks as a read. A variable can't be written (`ReadOnlyError`, wrapping `ErrReadOnly`). A write's error never quotes the value: `op`'s
standard error and Secret Manager's message are scrubbed of it (and of a token bundle's tokens, secrets and keys, not its ordinary fields; for `op`, of every value the item holds, each line of a multi-line one too, but its ids, titles and labels), raw, escaped and in
base64, and clipped. `Resolver.Forget` drops cached values, so the next read asks the source again.

**Preflight** (`Resolver.Preflight`): `mcp-auth` checks, before the browser opens, that a write would be taken, so a
token issued isn't lost to a store that refuses it. A source that can check implements `Preflight(ctx, ref) error`
(the package's `preflighter`): `op://` reads the item and finds the field; `gcpsm://` reads the secret's metadata, never
a version (a 403 there passes, and the write decides); `file://` checks the folder as a write does, and that you can
write it, and an existing file without reading it.

**Secret Manager permissions:** a read needs `secretmanager.versions.access` (the Secret Manager Secret Accessor role);
a write needs `secretmanager.versions.add` (Secret Version Adder); `mcp-auth`'s preflight reads the secret's metadata
with `secretmanager.secrets.get` (Secret Manager Viewer) when it has it, and passes without it.

Every read goes through it: `loadCredentials` (one batch per run, with the harness key), `SavedRedactor` (judge's
redaction: `judge` refuses a run whose secrets can't all be read, rather than redact its verdict of fewer), `SavedCredEnv` (a Signing value for offline Exec) and every provider's key. Values read live in memory for the
invocation only: never written to disk by a read, never kept across runs, never printed; the environment is read afresh each time. `validate`
checks each reference's syntax offline and never resolves one; the manifest shows references as they're written.
