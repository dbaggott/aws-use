#!/usr/bin/env bash
# Prints the commit whose CI run tested the code a release from HEAD ships:
# the newest on HEAD's first-parent history whose message does not start with
# "auto: release". A release commit changes only versions, CHANGELOG.md and
# changelog.d/, so CI tests no code on it, and the code is what is below it.
# The release-pr workflow waits for this commit's CI run before planning.
#
# Usage: .github/release-ci-commit.sh
set -euo pipefail

# Read whole rather than piped, so awk's early exit does not fail git log.
history=$(git log --first-parent --format='%H%x09%s' HEAD)
awk -F '\t' 'index($2, "auto: release") != 1 { print $1; found = 1; exit }
  END { if (!found) { print "release-ci-commit.sh: every commit is a release commit" > "/dev/stderr"; exit 1 } }' <<<"$history"
