<!--
Thanks for contributing. Write this for anyone reading the repository: no private links, internal names,
real run IDs or keys (CONTRIBUTING.md, "Issues and pull requests").
-->

**What this changes, and why**

**How it's tested**

**Checklist**

- [ ] `gofmt -l .` prints nothing, and `go vet ./...` and `go test ./...` pass
- [ ] A fix comes with a test that fails without it
- [ ] Docs updated where behavior changed, and `docs/guarantees.md` if a promise or a "Not covered" list changed
- [ ] Generated files regenerated (`go generate ./...`), and goldens updated only where the change intends it
- [ ] No keys, tokens, real run or session IDs, or local paths, in code, tests or this description

**Security-sensitive?** Does this touch the proxy, credentials, redaction or the sandbox's egress? yes / no
