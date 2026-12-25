# Agent entry point

For installing the GrafQLite binary into the operating system, follow the
repository runbook in [AGENTS.install.md](AGENTS.install.md).

For contribution conventions and release-sensitive checks, also read
[CONTRIBUTING.md](CONTRIBUTING.md) and [docs/README.md](docs/README.md).

## Agent skills

### Issue tracker

Specs and tickets are GitHub issues in this repo, accessed through `gh api`
(REST). See [docs/agents/issue-tracker.md](docs/agents/issue-tracker.md).

### Triage labels

The five default triage roles, each label named after its role. See
[docs/agents/triage-labels.md](docs/agents/triage-labels.md).

### Domain docs

Single-context: `GLOSSARY.md` and `docs/adr/` at the repo root, created when
first needed. See [docs/agents/domain.md](docs/agents/domain.md).

Before creating a branch, commit, or pull request, read the Branches, Commits,
and Pull requests sections of [CONTRIBUTING.md](CONTRIBUTING.md). They apply to
agents too, including the rules on readable branch names and atomic pull
requests.
