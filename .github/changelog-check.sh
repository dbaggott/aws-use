#!/usr/bin/env bash
# Checks the release rules, printing each failure to stderr and exiting 1 if
# any failed. Units, fragment directories and the version schemes are
# .github/release-lib.sh's.
#   - .github/workflows/ci.yml names release_author, from
#     .github/release.conf, in the condition that skips its code tests on the
#     release PR;
#   - CHANGELOG.md's newest section for each unit, the first below its
#     "<!-- releases below -->" line, is the unit's version;
#   - every file under changelog.d/ but README.md is a fragment, with a
#     non-blank line, in a unit's fragment directory (in a level's directory
#     under semver).
# Given the pull request's base, and its author unless that is the release
# PR's (release_author), it checks the pull request's commits too:
#   - they leave each unit's version as it was where they branched from the
#     base;
#   - when they change a unit's shipping paths, they add, move or edit one of
#     its fragments, or one of them carries a "No-changelog: <reason>"
#     trailer, unless the author is dependabot[bot], which can do neither, so
#     its updates ride the next release, or they add the unit, whose first
#     CHANGELOG.md section they add by hand.
# Given no arguments, a GitHub Actions run of a pull_request or
# pull_request_target event takes the base and author from the run, and prints
# them: origin/$GITHUB_BASE_REF, which needs the checkout's fetch-depth: 0,
# and the event's pull_request.user.login, read with jq. A run missing either
# fails. Anywhere else, as on a push, no arguments check the tree alone.
#
# Usage: .github/changelog-check.sh [<base> [<author login>]]
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
# shellcheck source=.github/release-lib.sh
source .github/release-lib.sh

failed=0
fail() {
  echo "$1" >&2
  failed=1
}

if (($# == 0)) && [[ ${GITHUB_ACTIONS:-} == true ]] &&
  [[ ${GITHUB_EVENT_NAME:-} == pull_request || ${GITHUB_EVENT_NAME:-} == pull_request_target ]]; then
  run="a $GITHUB_EVENT_NAME run"
  pr_author=
  if [[ -r ${GITHUB_EVENT_PATH:-} ]]; then
    # A file jq can't read prints jq's error, then fails below like a missing login.
    pr_author=$(jq -r '.pull_request.user.login // empty' "$GITHUB_EVENT_PATH") || pr_author=
  fi
  if [[ -z ${GITHUB_BASE_REF:-} ]]; then
    fail "$run has no GITHUB_BASE_REF, so its pull request checks have no base"
  elif ! git rev-parse -q --verify "origin/$GITHUB_BASE_REF^{commit}" >/dev/null; then
    fail "$run's base, origin/$GITHUB_BASE_REF, is not in the checkout: check out with fetch-depth: 0"
  elif [[ -z $pr_author ]]; then
    fail "$run's event file, GITHUB_EVENT_PATH '${GITHUB_EVENT_PATH:-}', has no .pull_request.user.login"
  else
    set -- "origin/$GITHUB_BASE_REF" "$pr_author"
    echo "pull request run: base $1, author $2"
  fi
fi

skip="github.event.pull_request.user.login != '$release_author'"
if ! grep -qF -- "$skip" .github/workflows/ci.yml; then
  fail ".github/workflows/ci.yml has no \"$skip\", which skips its code tests on the release PR"
fi

has_marker=1
if ! grep -qxF -- "$marker" CHANGELOG.md; then
  fail "CHANGELOG.md has no '$marker' line, which the release adds its sections below"
  has_marker=0
fi

names=()
append_lines names < <(units)
# The fragment layout as case patterns, one set per unit.
fragment_dirs=()
for name in "${names[@]}"; do
  load_unit "$name"
  version=$(read_version <"$unit_version_file")
  if ((has_marker)); then
    newest=$(newest_section)
    if [[ $newest != "$version" ]]; then
      fail "CHANGELOG.md's newest ${unit:+$unit }section, the first below '$marker', is '$newest', and the version is '$version'"
    fi
  fi
  append_lines fragment_dirs < <(unit_fragment_dirs)
done

while IFS= read -r f; do
  [[ $f == changelog.d/README.md ]] && continue
  placed=0
  for d in "${fragment_dirs[@]}"; do
    [[ $f == "$d"/*.md && ${f#"$d"/} != */* ]] && placed=1
  done
  if ((!placed)); then
    fail "$f: changelog.d/ holds only fragments, <name>.md each, in ${fragment_dirs[*]} (changelog.d/README.md)"
  elif [[ -f $f ]] && ! grep -q '[^[:space:]]' "$f"; then
    fail "$f: the fragment is empty, and a fragment holds the lines its release lists"
  fi
done < <(git ls-files --cached --others --exclude-standard -- changelog.d)

if (($# >= 1)) && [[ ${2:-} != "$release_author" ]]; then
  base=$1
  branched=$(git merge-base "$base" HEAD)
  # Two dots for log: the pull request's own commits, not the base's since.
  excused=$(git log --format='%(trailers:key=No-changelog,valueonly)' "$base"..HEAD | grep -v '^[[:space:]]*$' || true)
  for name in "${names[@]}"; do
    load_unit "$name"
    # A unit the pull request adds has no version to keep, and its first
    # section is its release notes.
    git cat-file -e "$branched:$unit_version_file" 2>/dev/null || continue
    branched_version=$(git show "$branched:$unit_version_file" | read_version)
    head_version=$(git show "HEAD:$unit_version_file" | read_version)
    if [[ $head_version != "$branched_version" ]]; then
      fail "${unit:+$unit: }the version moves from $branched_version to $head_version: only the release PR changes it, and a pull request adds a changelog fragment instead (changelog.d/README.md)"
    fi

    # Three dots for diff: the changes since the branch point.
    shipped=$(git diff --name-only "$base"...HEAD -- "${unit_shipping[@]}")
    [[ -n $shipped && ${2:-} != 'dependabot[bot]' && -z $excused ]] || continue
    # Added, moved or edited: a pending fragment updated for the change counts.
    dirs=()
    append_lines dirs < <(unit_fragment_dirs)
    if [[ -z $(git diff --name-only --diff-filter=AMR "$base"...HEAD -- "${dirs[@]}") ]]; then
      fail "${unit:+$unit: }these change what ships, so add a changelog fragment in $unit_fragments (changelog.d/README.md), or a 'No-changelog: <reason>' trailer when users see no change:
  ${shipped//$'\n'/$'\n'  }"
    fi
  done
fi

if ((failed)); then
  exit 1
fi
for name in "${names[@]}"; do
  load_unit "$name"
  echo "ok: changelog ${unit:+$unit }$(read_version <"$unit_version_file")"
done
