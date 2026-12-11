#!/usr/bin/env bash
# Tests release-plan.sh and changelog-check.sh on throwaway repos, each with
# a release.conf of its own, so both ways of keeping the version are covered
# whichever this repo uses. Prints a line per check and exits 1 if any failed.
#
# Usage: .github/test-release-scripts.sh
set -euo pipefail

scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=release-test GIT_AUTHOR_EMAIL=release-test@example.invalid
export GIT_COMMITTER_NAME=release-test GIT_COMMITTER_EMAIL=release-test@example.invalid

sandbox=$(mktemp -d "${TMPDIR:-/tmp}/release-scripts-test.XXXXXX")
trap 'rm -rf "$sandbox"' EXIT
failures=0

check() {
  local desc=$1
  shift
  if "$@"; then
    echo "ok: $desc"
  else
    echo "FAIL: $desc"
    failures=$((failures + 1))
  fi
}

# Takes the version kind (file or assignment) and a version. Makes a repo
# with one commit on main holding the scripts, a release.conf, the version
# and a CHANGELOG.md whose newest section is it, and prints its path.
new_repo() {
  local repo
  repo=$(mktemp -d "$sandbox/repo.XXXXXX")
  mkdir -p "$repo/.github"
  git -C "$repo" init -q -b main
  cp "$scripts"/release-lib.sh "$scripts"/release-plan.sh "$scripts"/changelog-check.sh "$repo/.github/"
  if [[ $1 == file ]]; then
    printf '%s\n' "$2" >"$repo/VERSION"
    printf 'version_file=VERSION\nversion_kind=file\n' >"$repo/.github/release.conf"
  else
    # shellcheck disable=SC2016 # $VERSION is the fixture script's own
    printf '#!/bin/sh\nVERSION="%s"\necho "$VERSION"\n' "$2" >"$repo/tool"
    chmod +x "$repo/tool"
    printf 'version_file=tool\nversion_kind=assignment\n' >"$repo/.github/release.conf"
  fi
  printf '%s\n' "shipping_paths=(src)" "release_author='repo-dbaggott[bot]'" >>"$repo/.github/release.conf"
  mkdir -p "$repo/src"
  echo one >"$repo/src/code"
  printf '# Changelog\n\n## Contract\n\nNot a version.\n\n<!-- releases below -->\n\n## %s\n\n- The first release.\n' "$2" >"$repo/CHANGELOG.md"
  git -C "$repo" add -A
  git -C "$repo" commit -qm "Start"
  echo "$repo"
}

# Takes a repo, a level, a fragment's name and its content, and writes it.
fragment() {
  mkdir -p "$1/changelog.d/$2"
  printf '%s\n' "$4" >"$1/changelog.d/$2/$3.md"
}

plan() { (cd "$1" && .github/release-plan.sh) >"$sandbox/out" 2>"$sandbox/err"; }
version_of() { (cd "$1" && source .github/release-lib.sh && read_version <"$version_file"); }
fails() { ! "$@"; }
out_is() { [[ $(cat "$sandbox/out") == "$1" ]]; }
err_has() { grep -qF -- "$1" "$sandbox/err"; }

# release-plan.sh

repo=$(new_repo file 1.2.3)
check "no fragments: nothing printed" plan "$repo"
check "  … and nothing to print" out_is ""
check "  … and nothing changed" test -z "$(git -C "$repo" status --porcelain)"

for case in "patch 1.2.4" "minor 1.3.0" "major 2.0.0"; do
  read -r level want <<<"$case"
  repo=$(new_repo file 1.2.3)
  fragment "$repo" "$level" change "- A $level change."
  check "$level fragment: 1.2.3 -> $want" plan "$repo"
  check "  … printed" out_is "1.2.3 $want"
  check "  … written" test "$(version_of "$repo")" = "$want"
done

repo=$(new_repo file 1.2.3)
fragment "$repo" patch a-fix "- A fix."
fragment "$repo" minor b-feature "- A feature."
check "patch and minor: the minor bump" plan "$repo"
check "  … 1.3.0" out_is "1.2.3 1.3.0"

repo=$(new_repo file 1.2.3)
fragment "$repo" patch fix "- A fix."
fragment "$repo" major break "- A break."
check "patch and major: the major bump" plan "$repo"
check "  … 2.0.0" out_is "1.2.3 2.0.0"

repo=$(new_repo file 1.08.9)
fragment "$repo" patch fix "- A fix."
check "a part with a leading zero" plan "$repo"
check "  … is read as decimal" out_is "1.08.9 1.8.10"

repo=$(new_repo file 0.9.9)
fragment "$repo" minor feature "- A feature."
check "0.9.9 + minor" plan "$repo"
check "  … is 0.10.0, counted as numbers" out_is "0.9.9 0.10.0"

repo=$(new_repo file 1.2.3)
fragment "$repo" patch b-fix "- The second fix, with a \\n backslash."
fragment "$repo" patch a-fix "$(printf -- '- The first fix,\n  over two lines.\n\n')"
fragment "$repo" minor feature "- A feature."
plan "$repo"
expected="# Changelog

## Contract

Not a version.

<!-- releases below -->

## 1.3.0

- A feature.
- The first fix,
  over two lines.
- The second fix, with a \\n backslash.

## 1.2.3

- The first release."
check "the section goes below the marker, fragments in path order, text as written" \
  test "$(cat "$repo/CHANGELOG.md")" = "$expected"
check "  … and the fragments are gone" test -z "$(find "$repo/changelog.d" -name '*.md')"

repo=$(new_repo assignment 2.4.3)
fragment "$repo" minor feature "- A feature."
check "a VERSION= line: 2.4.3 -> 2.5.0" plan "$repo"
# shellcheck disable=SC2016 # $VERSION is the fixture script's own
check "  … written on its line only" test "$(cat "$repo/tool")" = '#!/bin/sh
VERSION="2.5.0"
echo "$VERSION"'
check "  … keeping the file executable" test -x "$repo/tool"

repo=$(new_repo file 1.2.3)
fragment "$repo" patch fix "- A fix."
grep -vxF '<!-- releases below -->' "$repo/CHANGELOG.md" >"$sandbox/cl" && cp "$sandbox/cl" "$repo/CHANGELOG.md"
check "no marker: refused" fails plan "$repo"
check "  … saying so" err_has "has no '<!-- releases below -->' line"

# changelog-check.sh

cl_check() { (cd "$1" && shift && .github/changelog-check.sh "$@") >"$sandbox/out" 2>"$sandbox/err"; }

# Takes a repo, and makes a branch "pr" off main.
branch() { git -C "$1" checkout -qb pr; }
commit() {
  local repo=$1
  shift
  git -C "$repo" add -A
  git -C "$repo" commit -q "$@"
}

repo=$(new_repo file 1.2.3)
check "tree checks pass on a valid tree, skipping ## Contract" cl_check "$repo"

repo=$(new_repo file 1.2.3)
echo 1.2.4 >"$repo/VERSION"
check "newest section differs from the version: fails" fails cl_check "$repo"
check "  … naming both" err_has "is '1.2.3', and the version is '1.2.4'"

repo=$(new_repo file 1.2.3)
awk '{ print } $0 == "<!-- releases below -->" { print ""; print "## v1.2.4"; print ""; print "- By hand." }' "$repo/CHANGELOG.md" >"$sandbox/cl"
cp "$sandbox/cl" "$repo/CHANGELOG.md"
check "a malformed heading below the marker: fails" fails cl_check "$repo"
check "  … naming it" err_has "is 'v1.2.4', and the version is '1.2.3'"

repo=$(new_repo file 1.2.3)
grep -vxF '<!-- releases below -->' "$repo/CHANGELOG.md" >"$sandbox/cl" && cp "$sandbox/cl" "$repo/CHANGELOG.md"
check "no marker: fails" fails cl_check "$repo"
check "  … saying so" err_has "CHANGELOG.md has no '<!-- releases below -->' line"

repo=$(new_repo file 1.2.3)
fragment "$repo" minor/nested deep "- Deep."
fragment "$repo" feature stray "- Stray."
check "files outside the level directories: fails" fails cl_check "$repo"
check "  … naming the nested one" err_has "changelog.d/minor/nested/deep.md: a fragment goes directly in"
check "  … and the stray one" err_has "changelog.d/feature/stray.md: changelog.d/ holds only"

repo=$(new_repo file 1.2.3)
fragment "$repo" minor blank "  "
check "an empty fragment: fails" fails cl_check "$repo"
check "  … naming it" err_has "changelog.d/minor/blank.md: the fragment is empty"

repo=$(new_repo file 1.2.3)
mkdir -p "$repo/changelog.d" && echo readme >"$repo/changelog.d/README.md"
check "README.md is allowed" cl_check "$repo"

repo=$(new_repo file 1.2.3)
branch "$repo"
echo two >"$repo/src/code"
commit "$repo" -m "Change the code"
check "shipping change, no fragment: fails" fails cl_check "$repo" main someone
check "  … naming the path" err_has "  src/code"

fragment "$repo" patch fix "- A fix."
commit "$repo" -m "Add a fragment"
check "shipping change with a fragment: passes" cl_check "$repo" main someone

repo=$(new_repo file 1.2.3)
branch "$repo"
echo two >"$repo/src/code"
commit "$repo" -m "Bump a dependency"
check "Dependabot's shipping change, no fragment: passes" cl_check "$repo" main 'dependabot[bot]'

repo=$(new_repo file 1.2.3)
fragment "$repo" patch pending "- A pending fix."
commit "$repo" -m "A pending fix"
branch "$repo"
echo two >"$repo/src/code"
mkdir -p "$repo/changelog.d/minor"
git -C "$repo" mv changelog.d/patch/pending.md changelog.d/minor/pending.md
commit "$repo" -m "The fix grew into a feature"
check "shipping change moving a pending fragment: passes" cl_check "$repo" main someone

repo=$(new_repo file 1.2.3)
fragment "$repo" patch pending "- A pending fix."
commit "$repo" -m "A pending fix"
branch "$repo"
echo two >"$repo/src/code"
fragment "$repo" patch pending "- A pending fix, and its follow-up."
commit "$repo" -m "Follow up"
check "shipping change editing a pending fragment: passes" cl_check "$repo" main someone

repo=$(new_repo file 1.2.3)
branch "$repo"
echo two >"$repo/src/code"
commit "$repo" -m "Refactor" -m "No-changelog: users see no change"
check "shipping change with a No-changelog trailer: passes" cl_check "$repo" main someone

repo=$(new_repo file 1.2.3)
git -C "$repo" checkout -qb pr
git -C "$repo" checkout -q main
echo other >"$repo/src/other"
commit "$repo" -m "Another PR's squash" -m "No-changelog: that PR's reason"
git -C "$repo" checkout -q pr
echo two >"$repo/src/code"
commit "$repo" -m "Change the code"
check "a trailer that reached the base through another PR does not count" fails cl_check "$repo" main someone

repo=$(new_repo file 1.2.3)
branch "$repo"
echo 1.2.4 >"$repo/VERSION"
awk '{ print } $0 == "<!-- releases below -->" { print ""; print "## 1.2.4"; print ""; print "- Bumped by hand." }' "$repo/CHANGELOG.md" >"$sandbox/cl"
cp "$sandbox/cl" "$repo/CHANGELOG.md"
commit "$repo" -m "Bump by hand"
check "a version change by another author: fails" fails cl_check "$repo" main someone
check "  … saying only the release PR changes it" err_has "the version moves from 1.2.3 to 1.2.4"
check "the release PR's version change: passes" cl_check "$repo" main 'repo-dbaggott[bot]'
check "Dependabot's version change: fails" fails cl_check "$repo" main 'dependabot[bot]'

repo=$(new_repo file 1.2.3)
branch "$repo"
echo two >"$repo/src/code"
fragment "$repo" patch fix "- A fix."
commit "$repo" -m "A fix"
git -C "$repo" checkout -q main
fragment "$repo" minor feature "- A feature."
commit "$repo" -m "A feature"
(cd "$repo" && .github/release-plan.sh >/dev/null)
commit "$repo" -m "auto: release 1.2.3 -> 1.3.0"
git -C "$repo" checkout -q pr
check "a PR branched before a release that moved the base's version: passes" cl_check "$repo" main someone

repo=$(new_repo file 1.2.3)
branch "$repo"
echo 1.2.4 >"$repo/VERSION"
check "no base: only the tree checks run" fails cl_check "$repo"
check "  … so a version change alone fails only on the newest section" fails err_has "the version moves"

if ((failures)); then
  echo "$failures failed"
  exit 1
fi
echo "all passed"
