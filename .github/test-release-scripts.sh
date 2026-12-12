#!/usr/bin/env bash
# Tests the release scripts on throwaway repos, each with a release.conf of its
# own, so every kind of unit, way of keeping a version and version scheme is
# covered whichever this repo uses. Prints a line per check and exits 1 if any
# failed.
#
# Usage: .github/test-release-scripts.sh
set -euo pipefail

scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=release-test GIT_AUTHOR_EMAIL=release-test@example.invalid
export GIT_COMMITTER_NAME=release-test GIT_COMMITTER_EMAIL=release-test@example.invalid
# The date release-plan.sh writes and takes a calver version's month from.
export RELEASE_DATE=2026-03-09
# What changelog-check.sh reads to tell a pull request's run in GitHub
# Actions, which this suite runs in too.
unset GITHUB_ACTIONS GITHUB_EVENT_NAME GITHUB_BASE_REF GITHUB_EVENT_PATH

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
# with one commit on main holding the scripts, a release.conf, the version, a
# CHANGELOG.md whose newest section is it, and a ci.yml naming the release
# author, and prints its path.
new_repo() {
  local repo
  repo=$(new_base)
  if [[ $1 == file ]]; then
    printf '%s\n' "$2" >"$repo/VERSION"
    printf 'version_file=VERSION\nversion_kind=file\n' >>"$repo/.github/release.conf"
  else
    # shellcheck disable=SC2016 # $VERSION is the fixture script's own
    printf '#!/bin/sh\nVERSION="%s"\necho "$VERSION"\n' "$2" >"$repo/tool"
    chmod +x "$repo/tool"
    printf 'version_file=tool\nversion_kind=assignment\n' >>"$repo/.github/release.conf"
  fi
  printf '%s\n' units=version_file version_scheme=semver "shipping_paths=(src)" >>"$repo/.github/release.conf"
  mkdir -p "$repo/src"
  echo one >"$repo/src/code"
  printf '# Changelog\n\n## Contract\n\nNot a version.\n\n<!-- releases below -->\n\n## %s\n\n- The first release.\n' "$2" >"$repo/CHANGELOG.md"
  start "$repo"
}

# Takes a version scheme and "<plugin>=<version>" pairs. Makes a repo shaped
# like dnbg-plugins, the plugins in that order in its marketplace, each in its
# own directory with a section in CHANGELOG.md, and prints its path.
new_marketplace() {
  local repo scheme=$1 pair name
  shift
  repo=$(new_base)
  printf '%s\n' units=marketplace "version_scheme=$scheme" >>"$repo/.github/release.conf"
  mkdir -p "$repo/.claude-plugin"
  printf '# Changelog\n\n<!-- releases below -->\n' >"$repo/CHANGELOG.md"
  for pair in "$@"; do
    name=${pair%%=*}
    mkdir -p "$repo/$name/.claude-plugin" "$repo/$name/skills"
    printf '{\n  "name": "%s",\n  "version": "%s"\n}\n' "$name" "${pair#*=}" >"$repo/$name/.claude-plugin/plugin.json"
    echo one >"$repo/$name/skills/skill.md"
    printf '\n## %s %s — 2026-01-01\n\n- Its release.\n' "$name" "${pair#*=}" >>"$repo/CHANGELOG.md"
  done
  printf '%s\n' "$@" | jq -R 'split("=")[0] | {name: ., source: "./\(.)"}' | jq -s '{plugins: .}' >"$repo/.claude-plugin/marketplace.json"
  start "$repo"
}

# Makes a repo holding the scripts, a release.conf naming the release author
# and a ci.yml naming it, and prints its path.
new_base() {
  local repo
  repo=$(mktemp -d "$sandbox/repo.XXXXXX")
  mkdir -p "$repo/.github/workflows"
  git -C "$repo" init -q -b main
  cp "$scripts"/release-lib.sh "$scripts"/release-plan.sh "$scripts"/changelog-check.sh \
    "$scripts"/release-notes.sh "$scripts"/release-ci-commit.sh "$scripts"/release-ci-covered.sh \
    "$scripts"/release-merge.sh "$repo/.github/"
  printf '%s\n' "release_author='repo-dbaggott[bot]'" >"$repo/.github/release.conf"
  printf '%s\n' "if: github.event.pull_request.user.login != 'repo-dbaggott[bot]'" >"$repo/.github/workflows/ci.yml"
  echo "$repo"
}

# Takes a repo, commits it all as main's first commit, and prints its path.
start() {
  git -C "$1" add -A
  git -C "$1" commit -qm "Start"
  echo "$1"
}

# Takes a repo, a fragment directory below changelog.d, a fragment's name and
# its content, and writes it.
fragment() {
  mkdir -p "$1/changelog.d/$2"
  printf '%s\n' "$4" >"$1/changelog.d/$2/$3.md"
}

plan() { (cd "$1" && .github/release-plan.sh) >"$sandbox/out" 2>"$sandbox/err"; }
version_of() { (cd "$1" && source .github/release-lib.sh && load_unit "${2:-}" && read_version <"$unit_version_file"); }
fails() { ! "$@"; }
out_is() { [[ $(cat "$sandbox/out") == "$1" ]]; }
out_has() { grep -qF -- "$1" "$sandbox/out"; }
err_has() { grep -qF -- "$1" "$sandbox/err"; }
with_env() { (while [[ $1 == *=* ]]; do export "${1?}"; shift; done; "$@"); }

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
  check "  … printed" out_is "1.2.3 -> $want"
  check "  … written" test "$(version_of "$repo")" = "$want"
done

repo=$(new_repo file 1.2.3)
fragment "$repo" patch a-fix "- A fix."
fragment "$repo" minor b-feature "- A feature."
check "patch and minor: the minor bump" plan "$repo"
check "  … 1.3.0" out_is "1.2.3 -> 1.3.0"

repo=$(new_repo file 1.2.3)
fragment "$repo" patch fix "- A fix."
fragment "$repo" major break "- A break."
check "patch and major: the major bump" plan "$repo"
check "  … 2.0.0" out_is "1.2.3 -> 2.0.0"

repo=$(new_repo file 1.08.9)
fragment "$repo" patch fix "- A fix."
check "a part with a leading zero" plan "$repo"
check "  … is read as decimal" out_is "1.08.9 -> 1.8.10"

repo=$(new_repo file 0.9.9)
fragment "$repo" minor feature "- A feature."
check "0.9.9 + minor" plan "$repo"
check "  … is 0.10.0, counted as numbers" out_is "0.9.9 -> 0.10.0"

repo=$(new_repo file 1.2.3)
fragment "$repo" patch b-fix "- The second fix, with a \\n backslash."
fragment "$repo" patch a-fix "$(printf -- '- The first fix,\n  over two lines.\n\n')"
fragment "$repo" minor feature "- A feature."
plan "$repo"
expected="# Changelog

## Contract

Not a version.

<!-- releases below -->

## 1.3.0 — 2026-03-09

- A feature.

- The first fix,
  over two lines.

- The second fix, with a \\n backslash.

## 1.2.3

- The first release."
check "the section goes below the marker, fragments in path order, a blank line between them, text as written" \
  test "$(cat "$repo/CHANGELOG.md")" = "$expected"
check "  … and the fragments are gone" test -z "$(find "$repo/changelog.d" -name '*.md')"

repo=$(new_repo file 1.2.3)
fragment "$repo" patch a-prose "$(printf 'The first fragment.\n\nIts last paragraph.\n')"
fragment "$repo" patch b-prose "The second fragment's paragraph."
plan "$repo"
expected="## 1.2.4 — 2026-03-09

The first fragment.

Its last paragraph.

The second fragment's paragraph.

## 1.2.3"
check "prose fragments: one's last paragraph stays apart from the next's first" \
  test "$(sed -n '/^## 1\.2\.4/,/^## 1\.2\.3$/p' "$repo/CHANGELOG.md")" = "$expected"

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
check "  … naming the nested one" err_has "changelog.d/minor/nested/deep.md: changelog.d/ holds only"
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

# A pull_request run in GitHub Actions against main, its event file written by
# pr_event, which takes the pull request author's login.
pr_run=(GITHUB_ACTIONS=true GITHUB_EVENT_NAME=pull_request GITHUB_BASE_REF=main "GITHUB_EVENT_PATH=$sandbox/event.json")
pr_event() { printf '{"pull_request": {"user": {"login": "%s"}}}\n' "$1" >"$sandbox/event.json"; }

repo=$(new_repo file 1.2.3)
git -C "$repo" update-ref refs/remotes/origin/main main
branch "$repo"
echo 1.2.4 >"$repo/VERSION"
awk '{ print } $0 == "<!-- releases below -->" { print ""; print "## 1.2.4"; print ""; print "- Bumped by hand." }' "$repo/CHANGELOG.md" >"$sandbox/cl"
cp "$sandbox/cl" "$repo/CHANGELOG.md"
commit "$repo" -m "Bump by hand"
pr_event someone
check "a pull request run, no arguments: checks the commits against origin/<base>" fails with_env "${pr_run[@]}" cl_check "$repo"
check "  … printing the base and author it took" out_is "pull request run: base origin/main, author someone"
check "  … the version change failing" err_has "the version moves from 1.2.3 to 1.2.4"
pr_event 'repo-dbaggott[bot]'
check "  … the release PR's author taken from the event: passes" with_env "${pr_run[@]}" cl_check "$repo"
check "  … printing it" out_has "pull request run: base origin/main, author repo-dbaggott[bot]"
pr_event someone
check "  … a base given wins over the run's" fails with_env "${pr_run[@]}" GITHUB_BASE_REF=gone cl_check "$repo" main other
check "  … checking the commits against it" err_has "the version moves from 1.2.3 to 1.2.4"
check "  … printing no run line" fails out_has "pull request run"
check "a push run, no arguments: the tree alone" with_env "${pr_run[@]}" GITHUB_EVENT_NAME=push cl_check "$repo"
check "  … printing no run line" fails out_has "pull request run"
check "a pull_request_target run takes its base too" fails with_env "${pr_run[@]}" GITHUB_EVENT_NAME=pull_request_target cl_check "$repo"
check "  … printing it" out_has "pull request run: base origin/main, author someone"

repo=$(new_repo file 1.2.3)
git -C "$repo" update-ref refs/remotes/origin/main main
check "a pull request run with no GITHUB_BASE_REF: fails" fails with_env "${pr_run[@]}" GITHUB_BASE_REF= cl_check "$repo"
check "  … saying so" err_has "a pull_request run has no GITHUB_BASE_REF"
check "a pull request run whose base is not in the checkout: fails" fails with_env "${pr_run[@]}" GITHUB_BASE_REF=gone cl_check "$repo"
check "  … naming the fetch depth it needs" err_has "origin/gone, is not in the checkout: check out with fetch-depth: 0"
printf '{"pull_request": {}}\n' >"$sandbox/event.json"
check "a pull request run whose event has no author: fails" fails with_env "${pr_run[@]}" cl_check "$repo"
check "  … saying so" err_has "has no .pull_request.user.login"
printf 'not json\n' >"$sandbox/event.json"
echo 1.2.4 >"$repo/VERSION"
check "a pull request run whose event file is not JSON: fails" fails with_env "${pr_run[@]}" cl_check "$repo"
check "  … saying so" err_has "has no .pull_request.user.login"
check "  … and still checking the tree" err_has "is '1.2.3', and the version is '1.2.4'"
check "a pull request run with no event file: fails" fails with_env "${pr_run[@]}" GITHUB_EVENT_PATH="$sandbox/none.json" cl_check "$repo"
check "  … saying so" err_has "has no .pull_request.user.login"

repo=$(new_repo file 1.2.3)
printf 'jobs: {}\n' >"$repo/.github/workflows/ci.yml"
check "a ci.yml not naming the release author: fails" fails cl_check "$repo"
check "  … saying so" err_has "has no \"github.event.pull_request.user.login != 'repo-dbaggott[bot]'\""

# The calver scheme

for case in "2026.3.4 2026.3.5" "2026.2.9 2026.3.1" "2025.3.2 2026.3.1" "2026.3 2026.3.1"; do
  read -r old want <<<"$case"
  repo=$(new_marketplace calver "p=$old")
  fragment "$repo" p change "- A change."
  check "calver $old on $RELEASE_DATE: $want" plan "$repo"
  check "  … printed" out_is "p $old -> $want"
  check "  … written" test "$(version_of "$repo" p)" = "$want"
done

repo=$(new_marketplace calver p=2026.11.2)
fragment "$repo" p change "- A change."
# shellcheck disable=SC2016 # $1 and $2 are bash -c's own
check "calver in November" env RELEASE_DATE=2026-11-30 bash -c 'cd "$1" && .github/release-plan.sh >"$2"' _ "$repo" "$sandbox/out"
check "  … counts on in its month" out_is "p 2026.11.2 -> 2026.11.3"

repo=$(new_marketplace calver p=2026.3.1)
fragment "$repo" p change "- A change."
# shellcheck disable=SC2016 # $1 is bash -c's own
check "a malformed date: refused" fails env RELEASE_DATE=2026-3-9 bash -c 'cd "$1" && .github/release-plan.sh 2>/dev/null' _ "$repo"

repo=$(new_base)
printf '%s\n' units=version_file version_scheme=calver version_file=VERSION version_kind=file "shipping_paths=(src)" >>"$repo/.github/release.conf"
echo 2026.3.1 >"$repo/VERSION"
printf '# Changelog\n\n<!-- releases below -->\n\n## 2026.3.1\n\n- The first release.\n' >"$repo/CHANGELOG.md"
mkdir -p "$repo/changelog.d" && echo readme >"$repo/changelog.d/README.md"
start "$repo" >/dev/null
check "calver for the repo itself, with only the README in changelog.d: nothing to release" plan "$repo"
check "  … nothing printed" out_is ""
fragment "$repo" . change "- A change."
check "  … with a fragment beside it" plan "$repo"
check "  … released" out_is "2026.3.1 -> 2026.3.2"
check "  … the README kept" test -f "$repo/changelog.d/README.md"
check "  … and out of the section" fails grep -q readme "$repo/CHANGELOG.md"

# Several units: a repo shaped like dnbg-plugins.

repo=$(new_marketplace calver alpha=2026.3.7 beta=2026.2.4 gamma=2026.3.1)
fragment "$repo" beta b-second "- Beta's second change."
fragment "$repo" beta a-first "$(printf -- '- Beta'"'"'s first change.\n\n## Migration\n\nDo a thing.\n')"
fragment "$repo" alpha change "- Alpha's change."
check "several plugins with fragments" plan "$repo"
check "  … each released, in marketplace order, a plugin without fragments not" out_is "alpha 2026.3.7 -> 2026.3.8
beta 2026.2.4 -> 2026.3.1"
check "  … alpha's version written" test "$(version_of "$repo" alpha)" = 2026.3.8
check "  … beta's" test "$(version_of "$repo" beta)" = 2026.3.1
check "  … gamma's kept" test "$(version_of "$repo" gamma)" = 2026.3.1
check "  … plugin.json still JSON with its other fields" test "$(jq -r .name "$repo/beta/.claude-plugin/plugin.json")" = beta
expected="# Changelog

<!-- releases below -->

## alpha 2026.3.8 — 2026-03-09

- Alpha's change.

## beta 2026.3.1 — 2026-03-09

- Beta's first change.

## Migration

Do a thing.

- Beta's second change.

## alpha 2026.3.7 — 2026-01-01"
check "  … a section each, below the marker, in marketplace order" test "$(head -n 19 "$repo/CHANGELOG.md")" = "$expected"
check "  … and the fragments are gone" test -z "$(find "$repo/changelog.d" -name '*.md')"
git -C "$repo" add -A && git -C "$repo" commit -qm "auto: release"
check "  … and the tree passes the check" cl_check "$repo"

repo=$(new_marketplace semver alpha=1.2.3 beta=0.4.0)
fragment "$repo" alpha/minor feature "- A feature."
fragment "$repo" beta/patch fix "- A fix."
check "semver plugins" plan "$repo"
check "  … each bumped by its own fragments' level" out_is "alpha 1.2.3 -> 1.3.0
beta 0.4.0 -> 0.4.1"

repo=$(new_marketplace calver alpha=2026.3.1 beta=2026.3.1)
awk '{ print } $0 == "<!-- releases below -->" { print ""; print "## alpha 2026.3.2 — 2026-03-09"; print ""; print "- By hand." }' "$repo/CHANGELOG.md" >"$sandbox/cl"
cp "$sandbox/cl" "$repo/CHANGELOG.md"
check "a plugin's newest section differs from its version: fails" fails cl_check "$repo"
check "  … naming the plugin" err_has "newest alpha section, the first below '<!-- releases below -->', is '2026.3.2', and the version is '2026.3.1'"
check "  … and not the other" fails err_has "newest beta section"

repo=$(new_marketplace calver alpha=2026.3.1)
fragment "$repo" alpha/nested deep "- Deep."
fragment "$repo" . stray "- No plugin."
fragment "$repo" nobody change "- No such plugin."
fragment "$repo" alpha blank "  "
check "plugin fragments out of place: fails" fails cl_check "$repo"
check "  … nested" err_has "changelog.d/alpha/nested/deep.md: changelog.d/ holds only"
check "  … directly in changelog.d" err_has "changelog.d/stray.md: changelog.d/ holds only"
check "  … under a name no plugin has" err_has "changelog.d/nobody/change.md: changelog.d/ holds only"
check "  … and empty" err_has "changelog.d/alpha/blank.md: the fragment is empty"

repo=$(new_marketplace calver alpha=2026.3.1 beta=2026.3.1)
fragment "$repo" alpha pending "- Another PR's pending change."
commit "$repo" -m "Another PR"
branch "$repo"
echo two >"$repo/alpha/skills/skill.md"
fragment "$repo" beta change "- Beta's change."
commit "$repo" -m "Change alpha"
check "a plugin changed, a fragment only for another, one pending from another PR: fails" fails cl_check "$repo" main someone
check "  … naming the plugin" err_has "alpha: these change what ships, so add a changelog fragment in changelog.d/alpha"
check "  … and only it" fails err_has "beta: these change"
fragment "$repo" alpha change "- Alpha's change."
commit "$repo" -m "Add alpha's fragment"
check "  … with its own fragment: passes" cl_check "$repo" main someone

repo=$(new_marketplace calver alpha=2026.3.1)
branch "$repo"
echo two >"$repo/alpha/skills/skill.md"
commit "$repo" -m "Reword a comment" -m "No-changelog: users see no change"
check "a plugin changed with a No-changelog trailer: passes" cl_check "$repo" main someone

repo=$(new_marketplace calver alpha=2026.3.1 beta=2026.3.1)
branch "$repo"
jq '.version = "2026.3.2"' "$repo/beta/.claude-plugin/plugin.json" >"$sandbox/pj"
cp "$sandbox/pj" "$repo/beta/.claude-plugin/plugin.json"
awk '{ print } $0 == "<!-- releases below -->" { print ""; print "## beta 2026.3.2 — 2026-03-09"; print ""; print "- By hand." }' "$repo/CHANGELOG.md" >"$sandbox/cl"
cp "$sandbox/cl" "$repo/CHANGELOG.md"
fragment "$repo" beta change "- Beta's change."
commit "$repo" -m "Bump beta by hand"
check "a plugin's version changed by another author: fails" fails cl_check "$repo" main someone
check "  … naming it" err_has "beta: the version moves from 2026.3.1 to 2026.3.2"
check "the release PR's change to it: passes" cl_check "$repo" main 'repo-dbaggott[bot]'

repo=$(new_marketplace calver alpha=2026.3.1)
branch "$repo"
mkdir -p "$repo/delta/.claude-plugin"
printf '{"name": "delta", "version": "2026.3.1"}\n' >"$repo/delta/.claude-plugin/plugin.json"
jq '.plugins += [{name: "delta", source: "./delta"}]' "$repo/.claude-plugin/marketplace.json" >"$sandbox/mj"
cp "$sandbox/mj" "$repo/.claude-plugin/marketplace.json"
mkdir -p "$repo/delta/skills" && echo one >"$repo/delta/skills/skill.md"
printf '\n## delta 2026.3.1 — 2026-03-09\n\n- The first release.\n' >>"$repo/CHANGELOG.md"
commit "$repo" -m "Add delta"
check "a PR adding a plugin with its first section, and no fragment: passes" cl_check "$repo" main someone
rm "$repo/CHANGELOG.md" && git -C "$repo" checkout -q main -- CHANGELOG.md
check "  … without its first section: fails" fails cl_check "$repo"
check "  … saying so" err_has "newest delta section, the first below '<!-- releases below -->', is '', and the version is '2026.3.1'"

# release-notes.sh

notes() { (cd "$1" && shift && .github/release-notes.sh "$@") >"$sandbox/out" 2>"$sandbox/err"; }

repo=$(new_marketplace calver alpha=2026.3.7 beta=2026.2.4)
fragment "$repo" beta change "$(printf -- '- Beta'"'"'s change.\n\n## Migration\n\nDo a thing.\n')"
fragment "$repo" alpha change "- Alpha's change."
plan "$repo"
check "a plugin's notes" notes "$repo" 2026.3.1 beta
check "  … are its section, its own ## headings kept, up to the next release's" out_is "- Beta's change.

## Migration

Do a thing."
check "an older release's notes" notes "$repo" 2026.2.4 beta
check "  … up to the end of the file" out_is "- Its release."
check "a release with no section" fails notes "$repo" 2026.3.9 alpha
check "  … says so" err_has "CHANGELOG.md has no alpha 2026.3.9 section"

repo=$(new_repo file 1.2.3)
fragment "$repo" minor feature "- A feature."
plan "$repo"
check "the repo's notes, under a dated heading" notes "$repo" 1.3.0
check "  … are its section" out_is "- A feature."
check "the repo's notes, under an undated heading" notes "$repo" 1.2.3
check "  … are its section" out_is "- The first release."
check "a version that prefixes another's: not found" fails notes "$repo" 1.3

# release-ci-commit.sh

ci_commit() { (cd "$1" && .github/release-ci-commit.sh) >"$sandbox/out" 2>"$sandbox/err"; }

repo=$(new_repo file 1.2.3)
check "no release commits: the tip" ci_commit "$repo"
check "  … is it" out_is "$(git -C "$repo" rev-parse HEAD)"
echo two >"$repo/src/code"
commit "$repo" -m "A change"
code=$(git -C "$repo" rev-parse HEAD)
echo 1.3.0 >"$repo/VERSION"
commit "$repo" -m "auto: release 1.2.3 -> 1.3.0"
echo 1.3.1 >"$repo/VERSION"
commit "$repo" -m "auto: release 1.3.0 -> 1.3.1"
check "release commits at the tip" ci_commit "$repo"
check "  … the newest commit below them" out_is "$code"
git -C "$repo" checkout -qb side "$code~1"
echo side >"$repo/src/side"
commit "$repo" -m "auto: release on a side branch"
git -C "$repo" checkout -q main
git -C "$repo" merge -q --no-ff -m "Merge a side branch" side
check "a merge commit at the tip" ci_commit "$repo"
check "  … is it, the side branch not walked" out_is "$(git -C "$repo" rev-parse HEAD)"

# A stand-in for gh, on PATH for the scripts below: logs each call to
# $sandbox/gh.log, and answers what they ask from GH_* variables.
mkdir -p "$sandbox/bin"
cat >"$sandbox/bin/gh" <<'STUB'
#!/usr/bin/env bash
echo "$*" >>"$GH_LOG"
case "$1 $2" in
  "api repos/"*) echo "${GH_PULLS:-[]}" ;;
  "api --paginate") echo "${GH_TIMELINE:-[]}" ;;
  "run list") echo "${GH_RUN:-}" ;;
  "pr create") eval "${GH_ON_CREATE:-}" && [[ ${GH_CREATE:-ok} == ok ]] ;;
  "pr merge") [[ ${GH_MERGE:-refuse} == ok ]] ;;
  "pr checks") echo "${GH_FAILED:-}" ;;
  "pr view") echo "${GH_STATE:-OPEN}" ;;
  "pr close") [[ ${GH_CLOSE:-ok} == ok ]] ;;
  *) echo "gh stub: unexpected: $*" >&2; exit 2 ;;
esac
STUB
chmod +x "$sandbox/bin/gh"
export GH_LOG=$sandbox/gh.log GITHUB_REPOSITORY=owner/repo GITHUB_SERVER_URL=https://github.example \
  GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1 RELEASE_POLL_SECONDS=0

# Takes a repo, and gives it a bare clone as origin, which it prints.
add_origin() {
  git clone -q --bare "$1" "$1.git"
  git -C "$1" remote add origin "$1.git"
  git -C "$1" fetch -q origin
  echo "$1.git"
}
# Takes VAR=value pairs and a command, and runs the command in a subshell with
# them exported.
gh_called() { grep -q -- "$1" "$GH_LOG"; }
gh_fresh() { : >"$GH_LOG"; }

# release-ci-covered.sh

covered() { (cd "$1" && PATH="$sandbox/bin:$PATH" .github/release-ci-covered.sh "$2") >"$sandbox/out" 2>"$sandbox/err"; }

# Takes a repo and the base of PR 7's branch, and makes PR 7 off it with a
# code change, without merging it. Prints its head.
pr7() {
  git -C "$1" checkout -q -b pr7 "$2"
  echo seven >"$1/src/seven"
  commit "$1" -m "PR 7's change"
  git -C "$1" push -q origin HEAD:refs/pull/7/head
  git -C "$1" rev-parse HEAD
  git -C "$1" checkout -q main
}
# Takes a repo, and squash-merges pr7 onto main. Prints the merge.
merge7() {
  git -C "$1" merge -q --squash pr7 >/dev/null 2>&1
  commit "$1" -m "PR 7's change (#7)"
  git -C "$1" rev-parse HEAD
}
# Takes the commit PR 7 merged as, its head and its author.
pr_json() {
  printf '[{"number": 7, "merge_commit_sha": "%s", "head": {"sha": "%s"}, "user": {"login": "%s"}}]' "$1" "$2" "${3:-someone}"
}
export GH_RUN="completed success 2026-03-09T10:00:00Z https://run.example/7"
retargeted() { printf '[{"event": "base_ref_changed", "created_at": "%s"}]' "$1"; }

repo=$(new_repo file 1.2.3)
add_origin "$repo" >/dev/null
head=$(pr7 "$repo" main)
echo 1.2.4 >"$repo/VERSION"
commit "$repo" -m "auto: release 1.2.3 -> 1.2.4"
c=$(merge7 "$repo")
check "head lacked only a release commit: covered" with_env GH_PULLS="$(pr_json "$c" "$head")" covered "$repo" "$c"
check "  … printing the PR's run" out_is "https://run.example/7"
check "  … but not when the run failed" with_env GH_PULLS="$(pr_json "$c" "$head")" GH_RUN="completed failure https://run.example/7" fails covered "$repo" "$c"
check "  … saying so" err_has "is completed failure"
check "  … nor with no PR merged as it" with_env GH_PULLS="$(pr_json other "$head")" fails covered "$repo" "$c"
check "  … saying so" err_has "no PR merged as $c"
check "  … nor when its author is the release author's" with_env GH_PULLS="$(pr_json "$c" "$head" "repo-dbaggott[bot]")" fails covered "$repo" "$c"
check "  … saying so" err_has "is by repo-dbaggott[bot]"
check "  … nor when another PR has its head" \
  with_env GH_PULLS="[$(pr_json "$c" "$head" | jq -c '.[0]'), {\"number\": 8, \"head\": {\"sha\": \"$head\"}}]" fails covered "$repo" "$c"
check "  … saying so" err_has "is also the head of #8"
check "  … nor when its base changed after its run" \
  with_env GH_PULLS="$(pr_json "$c" "$head")" GH_TIMELINE="$(retargeted 2026-03-09T11:00:00Z)" fails covered "$repo" "$c"
check "  … saying so" err_has "base changed at 2026-03-09T11:00:00Z"
check "  … but still when it changed before" \
  with_env GH_PULLS="$(pr_json "$c" "$head")" GH_TIMELINE="$(retargeted 2026-03-09T09:00:00Z)" covered "$repo" "$c"

repo=$(new_repo file 1.2.3)
add_origin "$repo" >/dev/null
head=$(pr7 "$repo" main)
echo other >"$repo/src/other"
commit "$repo" -m "Another PR's change"
other=$(git -C "$repo" rev-parse HEAD)
c=$(merge7 "$repo")
check "head lacked a code commit: not covered" with_env GH_PULLS="$(pr_json "$c" "$head")" fails covered "$repo" "$c"
check "  … naming it" err_has "lacked main's $other"

repo=$(new_repo file 1.2.3)
add_origin "$repo" >/dev/null
head=$(pr7 "$repo" main)
c=$(merge7 "$repo")
check "head lacked nothing: covered" with_env GH_PULLS="$(pr_json "$c" "$head")" covered "$repo" "$c"

# release-merge.sh

release_merge() { (cd "$1" && PATH="$sandbox/bin:$PATH" .github/release-merge.sh "1.2.3 -> 1.2.4") >"$sandbox/out" 2>"$sandbox/err"; }

# Makes a repo with an origin, a release planned in its working tree, and a
# commit on origin's "other" branch for main to move to, and the merge
# deadline in minutes given, 15 when not. Sets repo, origin, planned and other.
planned_release() {
  repo=$(new_repo file 1.2.3)
  printf 'merge_deadline_minutes=%s\n' "${1:-15}" >>"$repo/.github/release.conf"
  commit "$repo" -m "Deadline"
  git -C "$repo" commit -q --allow-empty -m "Other"
  other=$(git -C "$repo" rev-parse HEAD)
  git -C "$repo" reset -q --hard HEAD~1
  origin=$(add_origin "$repo")
  git -C "$repo" push -q origin "$other:refs/heads/other"
  planned=$(git -C "$repo" rev-parse HEAD)
  echo 1.2.4 >"$repo/VERSION"
  gh_fresh
}
planned_release
check "main unmoved: merged" with_env GH_MERGE=ok release_merge "$repo"
check "  … on the release commit's head" gh_called "--match-head-commit $(git -C "$repo" rev-parse HEAD)"
check "  … which sits on the planned commit" test "$(git -C "$repo" rev-parse HEAD~1)" = "$planned"
check "  … and says so" out_has "Merged: auto: release 1.2.3 -> 1.2.4"
check "  … closing nothing" fails gh_called "pr close"

planned_release
git -C "$origin" update-ref refs/heads/main "$other"
check "main moved before the push: stands down" with_env GH_MERGE=ok release_merge "$repo"
check "  … pushing no branch" test -z "$(git -C "$origin" branch --list 'auto-release/*')"
check "  … opening no PR" fails gh_called "pr create"
check "  … naming the new main" out_has "::notice::main moved from $planned, which this release was planned from, to $other"

planned_release
check "main moved once the PR opened: stands down" with_env GH_MERGE=ok GH_ON_CREATE="git -C $origin update-ref refs/heads/main $other" release_merge "$repo"
check "  … closing it" gh_called "pr close auto-release/1-1"
check "  … merging nothing" fails gh_called "pr merge"
check "  … naming the new main" out_has "to $other"

planned_release
check "a required check failed: closed and failed" with_env GH_FAILED=ci-required fails release_merge "$repo"
check "  … closing it" gh_called "pr close auto-release/1-1"
check "  … naming the check" err_has "required checks failed (ci-required)"

planned_release 0
check "the deadline passed: closed and failed" fails release_merge "$repo"
check "  … closing it" gh_called "pr close auto-release/1-1"
check "  … saying so" err_has "did not merge within 0 minutes"

planned_release
check "the close failed on a PR that merged meanwhile: merged" \
  with_env GH_FAILED=ci-required GH_CLOSE=fail GH_STATE=MERGED release_merge "$repo"
check "  … and says so" out_has "Merged: auto: release 1.2.3 -> 1.2.4"

planned_release
check "an error once the PR opened: closed and failed" \
  with_env GH_ON_CREATE="mv $origin $origin.gone" fails release_merge "$repo"
check "  … closing it" gh_called "pr close auto-release/1-1"

planned_release
check "opening the PR failed: failed" with_env GH_CREATE=fail fails release_merge "$repo"
check "  … deleting the branch it pushed" test -z "$(git -C "$origin" branch --list 'auto-release/*')"

if ((failures)); then
  echo "$failures failed"
  exit 1
fi
echo "all passed"
