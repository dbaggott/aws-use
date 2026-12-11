#!/usr/bin/env bash
# Folds the pending changelog fragments into a release. Takes the next version
# above the current one, by the most significant level among the fragments in
# changelog.d/major, changelog.d/minor and changelog.d/patch; writes it where
# .github/release.conf says the version lives; adds its section to
# CHANGELOG.md below the "<!-- releases below -->" line, holding the
# fragments' lines in path order; and deletes the fragments.
#
# Prints "<old version> <new version>", or nothing when no fragment is pending.
# The release-pr workflow runs it on main.
#
# Usage: .github/release-plan.sh
set -euo pipefail

# Byte order, so the fragments' path order is the same on every machine.
export LC_ALL=C
cd "$(git rev-parse --show-toplevel)"
# shellcheck source=.github/release-lib.sh
source .github/release-lib.sh

fragments=() level=
for l in "${levels[@]}"; do
  for f in changelog.d/"$l"/*.md; do
    [[ -f $f ]] || continue
    fragments+=("$f")
    [[ -n $level ]] || level=$l
  done
done
[[ -n $level ]] || exit 0

old=$(read_version <"$version_file")
if [[ ! $old =~ $version_re ]]; then
  echo "release-plan.sh: $version_file holds version '$old', not <major>.<minor>.<patch>" >&2
  exit 1
fi
IFS=. read -r major minor patch <<<"$old"
# 10#, so a part with a leading zero is read as decimal, not octal.
case $level in
  major) new=$((10#$major + 1)).0.0 ;;
  minor) new=$((10#$major)).$((10#$minor + 1)).0 ;;
  patch) new=$((10#$major)).$((10#$minor)).$((10#$patch + 1)) ;;
esac

if ! grep -qxF -- "$marker" CHANGELOG.md; then
  echo "release-plan.sh: CHANGELOG.md has no '$marker' line to add the release below" >&2
  exit 1
fi

# A fragment's trailing blank lines are dropped, so the section's lines run on
# from one fragment to the next.
entry=$(
  printf '\n## %s\n\n' "$new"
  for f in "${fragments[@]}"; do
    awk '{ line[NR] = $0 } NF { last = NR } END { for (i = 1; i <= last; i++) print line[i] }' "$f"
  done
)
# Through the environment, since awk -v would read backslashes in the
# fragments as escapes.
changelog=$(marker=$marker entry=$entry awk '{ print } $0 == ENVIRON["marker"] && !done { print ENVIRON["entry"]; done = 1 }' CHANGELOG.md)
printf '%s\n' "$changelog" >CHANGELOG.md

write_version "$new"
rm -- "${fragments[@]}"
echo "$old $new"
