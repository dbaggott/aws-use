#!/usr/bin/env bash
# Checks the changelog rules in CLAUDE.md, printing each failure to stderr and
# exiting 1 if any failed:
#   - CHANGELOG.md's newest section, the first below its
#     "<!-- releases below -->" line, is the version;
#   - every file under changelog.d/ but README.md is a fragment, with a
#     non-blank line, in changelog.d/major, changelog.d/minor or
#     changelog.d/patch.
# Given the pull request's base, and its author unless that is the release
# PR's (release_author in .github/release.conf), it checks the pull request's
# commits too:
#   - they leave the version as it was where they branched from the base;
#   - when they change a shipping path, they add, move or edit a fragment,
#     or one of them carries a "No-changelog: <reason>" trailer, unless the
#     author is dependabot[bot], which can do neither, so its updates ride the
#     next release.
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

version=$(read_version <"$version_file")
# The first heading below the marker, which release-plan.sh adds each
# release above.
newest=$(marker=$marker awk '$0 == ENVIRON["marker"] { below = 1; next } below && /^## / { sub(/^## /, ""); print; exit }' CHANGELOG.md)
if ! grep -qxF -- "$marker" CHANGELOG.md; then
  fail "CHANGELOG.md has no '$marker' line, which the release adds its section below"
elif [[ $newest != "$version" ]]; then
  fail "CHANGELOG.md's newest section, the first below '$marker', is '$newest', and the version is '$version'"
fi

while IFS= read -r f; do
  case $f in
    changelog.d/README.md) ;;
    changelog.d/major/*/* | changelog.d/minor/*/* | changelog.d/patch/*/*)
      fail "$f: a fragment goes directly in changelog.d/major, changelog.d/minor or changelog.d/patch" ;;
    changelog.d/major/*.md | changelog.d/minor/*.md | changelog.d/patch/*.md)
      if [[ -f $f ]] && ! grep -q '[^[:space:]]' "$f"; then
        fail "$f: the fragment is empty, and a fragment holds the lines its release lists"
      fi
      ;;
    *) fail "$f: changelog.d/ holds only <level>/<name>.md fragments, the level major, minor or patch (changelog.d/README.md)" ;;
  esac
done < <(git ls-files --cached --others --exclude-standard -- changelog.d)

if (($# >= 1)) && [[ ${2:-} != "$release_author" ]]; then
  base=$1
  branched=$(git merge-base "$base" HEAD)
  branched_version=$(git show "$branched:$version_file" | read_version)
  head_version=$(git show "HEAD:$version_file" | read_version)
  if [[ $head_version != "$branched_version" ]]; then
    fail "the version moves from $branched_version to $head_version: only the release PR changes it, and a pull request adds a changelog fragment instead (CLAUDE.md)"
  fi

  # Three dots for diff (the changes since the branch point), two for log (the
  # pull request's own commits, not main's since then).
  shipped=$(git diff --name-only "$base"...HEAD -- "${shipping_paths[@]}")
  if [[ -n $shipped && ${2:-} != 'dependabot[bot]' ]]; then
    # Added, moved or edited: a pending fragment updated for the change counts.
    added=$(git diff --name-only --diff-filter=AMR "$base"...HEAD -- changelog.d/major changelog.d/minor changelog.d/patch)
    excused=$(git log --format='%(trailers:key=No-changelog,valueonly)' "$base"..HEAD | grep -v '^[[:space:]]*$' || true)
    if [[ -z $added && -z $excused ]]; then
      fail "these change what ships, so add a changelog fragment (changelog.d/README.md), or a 'No-changelog: <reason>' trailer when users see no change:
  ${shipped//$'\n'/$'\n'  }"
    fi
  fi
fi

if ((failed)); then
  exit 1
fi
echo "ok: changelog $version"
