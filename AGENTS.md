Setting up Standard AX for your own product? Follow [skills/sax-setup/SKILL.md](skills/sax-setup/SKILL.md) instead: this file is for contributors changing sax itself.

# Working on sax

Guide for coding agents changing this repository. Each fact lives in one place; start here, then read the linked
files before editing:

- [CONTRIBUTING.md](CONTRIBUTING.md): setup, test commands, code rules, images, releases, and the writing rules for
  issues, pull requests and commit messages.
- [docs/architecture.md](docs/architecture.md): the two-half split (`internal/runner` and package `sax`), package boundaries
  and the `sax` command (`cmd/sax`; its code is `cmd/internal/saxcmd`).
- [docs/internals](docs/internals/README.md): package map, run flow, [rules the code keeps](docs/internals/rules.md)
  and [guarantees](docs/guarantees.md).

`skills/` (`sax`, `sax-setup`, `sax-author`, `sax-fix`) are for users setting up and running sax against their own products, not for developing sax itself.

## Before you push or open a PR

- Run `gofmt -l .`, `go vet ./...`, and `go test ./...` from the repository root (and `go test -tags docker -p 1` on
  affected packages when changing the sandbox, proxy, harnesses or images).
- Run `go generate ./...` when flags, schemas or packages change (it also rewrites the size and import list in
  `docs/internals/packages.md`); update goldens (`TestCLIGolden`, `TestImageInputsMoveTheTag`, the public packages'
  `TestSurface`) only when the change is intended.
- Follow [Issues and pull requests](CONTRIBUTING.md#issues-and-pull-requests) in `CONTRIBUTING.md` for every commit
  message, issue, PR description and comment:
  - Stand alone for an outside reader: no private repo, mirror, export, issue or research-note names or links.
  - No internal machines, worktrees, helper scripts or untracked CI/test config; report tests with this repo's own
    commands.
  - No plan/phase/note numbers, finding codes, review rounds, or internal review tool/persona names; record design
    trade-offs and rejected review suggestions by their technical substance.
  - No unpublished third-party run results, secrets, real run IDs or local home-directory paths.
- Merge once `merge-gate` passes on your exact head; for a pull request that changes a security-sensitive path it
  waits for every full job (paths and jobs: [Test](CONTRIBUTING.md#test)).
- Update docs, [docs/architecture.md](docs/architecture.md), and [docs/guarantees.md](docs/guarantees.md) in the same PR as
  behavior changes (`TestDocs` and `TestGuaranteesNameRealTests` enforce links, API names, word budgets and tests).
