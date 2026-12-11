#!/usr/bin/env bash
# Prints the commit whose CI run tested the code a release from HEAD ships:
# the newest non-release commit on HEAD's first-parent history, since a
# release commit tests no code and the code is what is below it. The
# release-pr workflow releases nothing until a run on this code has passed.
#
# Usage: .github/release-ci-commit.sh
set -euo pipefail

# shellcheck source=.github/release-lib.sh
source .github/release-lib.sh

commits=$(non_release_commits HEAD)
if [[ -z $commits ]]; then
  echo "release-ci-commit.sh: every commit is a release commit" >&2
  exit 1
fi
echo "${commits%%$'\n'*}"
