# aws-use

## Every user-facing change is a release

A PR that changes what a user gets (the binary, `install.sh`, the shell hook,
the Homebrew formula `.goreleaser.yaml` writes) bumps `VERSION` and adds a section for that version at
the top of `CHANGELOG.md`, saying what changed for the user. Merging it
releases it. A PR that changes only tests, CI or contributor docs does neither.

Bump by semver: major for a change that breaks an existing command, flag,
config or output a script could rely on; minor for a new feature; patch for a
fix. When `main`'s `VERSION` moves while the PR is open, rebase and take the
next version above it, moving the changelog section to match.
