# About this fork

This is a fork of [prassanna-ravishankar/repowire](https://github.com/prassanna-ravishankar/repowire),
kept so that builds come from a reviewed, pinned upstream version.

## Branches

| Branch | Contents |
|---|---|
| `main` | Exact mirror of upstream `main`. No commits of its own. |
| `rb` | Default branch: an upstream release tag plus this fork's patches. Builds come from here. |
| `rb-<topic>` | A patch for this fork. Cut from `rb`, merged into `rb` by pull request. |
| `up-<topic>` | A change proposed upstream. Cut from `main`, contains only that change. |
| `sync-<tag>` | Moving `rb` to a newer upstream tag. Merged with a merge commit, never squashed. |

Upstream version under `rb`: `git describe --tags --abbrev=0 rb`.
Patches on top of it: `git log --oneline <that tag>..rb`.

## Rules

- Changes that are useful to everyone go upstream first, as an `up-<topic>` pull request.
- Upstream tags are merged into `rb` only after the diff between the old and the new tag has been read.
- GitHub Actions are disabled here: upstream workflows publish releases and deploy the hosted relay.
- Upstream `CLAUDE.md`, `AGENTS.md` and other tracked files are not edited for fork-specific notes;
  those live in this file.
