# Changelog fragments

A pull request that changes what users get adds a fragment here, and never
edits the version or adds a version section to `CHANGELOG.md`. After it merges
and CI passes on its code, on the PR itself or else on `main`, the release-pr
workflow takes the next version, folds the pending fragments into
`CHANGELOG.md` under it, deletes them, and opens a release PR that merges
itself once its own checks pass. That merge is the release, and the version's
section is its release notes.

```
changelog.d/<level>/<short-slug>.md
```

The level is the semver bump the change needs:

- `major`: it breaks an existing command, flag, config or output that a script
  could rely on.
- `minor`: a new feature.
- `patch`: a fix.

A release bumps by the most significant level among its pending fragments.

## Format

The Markdown lines that go under the version heading, in `CHANGELOG.md`'s
style: usually one bullet, saying what changed for the user. A release lists
its fragments in path order: `major` first, then `minor`, then `patch`, each
by name.

## No user-visible change

CI fails a pull request that changes what ships without adding, moving or
editing a fragment.
When a change to a shipping path makes no difference users can see, such as a
refactor, say so in a trailer on one of its commits instead, in the block of
trailers that ends the message, after a blank line:

```
No-changelog: <why users see no change>
```
