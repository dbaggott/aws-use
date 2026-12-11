#!/usr/bin/env bash
# Prints a release's notes: the lines of its section in CHANGELOG.md, below
# its "## [<unit> ]<version>[ — <date>]" heading and up to the next release's,
# without the blank lines around them. Exits 1 when CHANGELOG.md has no such
# section. Each repo's release workflow publishes them.
#
# Usage: .github/release-notes.sh <version> [<unit>]
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
# shellcheck source=.github/release-lib.sh
source .github/release-lib.sh

if (($# < 1 || $# > 2)); then
  echo "usage: .github/release-notes.sh <version> [<unit>]" >&2
  exit 2
fi
unit=${2:-}
notes=$(heading="$(heading_prefix)$1" next=$release_heading_re marker=$marker awk '
  $0 == ENVIRON["marker"] { below = 1; next }
  !below { next }
  in_section && $0 ~ ENVIRON["next"] { exit }
  in_section { line[++n] = $0; if (NF) { last = n; if (!first) first = n } }
  $0 == ENVIRON["heading"] || index($0, ENVIRON["heading"] " — ") == 1 { in_section = found = 1 }
  END {
    if (!found) exit 1
    for (i = first; first && i <= last; i++) print line[i]
  }' CHANGELOG.md) || {
  echo "release-notes.sh: CHANGELOG.md has no ${unit:+$unit }$1 section below '$marker'" >&2
  exit 1
}
printf '%s\n' "$notes"
