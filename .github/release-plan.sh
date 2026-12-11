#!/usr/bin/env bash
# Folds the pending changelog fragments into a release of every unit that has
# some (.github/release-lib.sh says what a unit is). For each, takes its next
# version above the current one, by version_scheme in .github/release.conf:
#   - semver: by the most significant level among its fragments, in the
#     major, minor and patch directories;
#   - calver: YYYY.M.N, the Nth release in the month, which restarts at 1 in
#     a new month.
# Writes the version where the unit keeps it; adds a "## [<unit> ]<version> —
# <date>" section to CHANGELOG.md below its "<!-- releases below -->" line,
# holding the fragments' lines in the order release-lib.sh lists them, the
# units' sections in the order it lists them; and deletes the fragments.
#
# Prints a line per unit released, "[<unit> ]<old version> -> <new version>",
# or nothing when no fragment is pending. The release-pr workflow runs it on
# main. The date is RELEASE_DATE (YYYY-MM-DD) when set, else today's in UTC.
#
# Usage: .github/release-plan.sh
set -euo pipefail

# Byte order, so the fragments' path order is the same on every machine.
export LC_ALL=C
cd "$(git rev-parse --show-toplevel)"
# shellcheck source=.github/release-lib.sh
source .github/release-lib.sh

date=${RELEASE_DATE:-$(date -u +%Y-%m-%d)}
if [[ ! $date =~ ^([0-9]{4})-([0-9]{2})-[0-9]{2}$ ]]; then
  echo "release-plan.sh: the date is '$date', not YYYY-MM-DD" >&2
  exit 1
fi
# Unpadded, since semver, which tags are resolved by, rejects leading zeros.
year=$((10#${BASH_REMATCH[1]})) month=$((10#${BASH_REMATCH[2]}))

if ! grep -qxF -- "$marker" CHANGELOG.md; then
  echo "release-plan.sh: CHANGELOG.md has no '$marker' line to add the release below" >&2
  exit 1
fi

# Takes a unit's current version and its fragments, and prints its next.
next_version() {
  local old=$1 f level=
  shift
  case $version_scheme in
    semver)
      if [[ ! $old =~ $semver_re ]]; then
        echo "release-plan.sh: $unit_version_file holds version '$old', not <major>.<minor>.<patch>" >&2
        return 1
      fi
      # The fragments are listed most significant level first.
      level=${1#"$unit_fragments"/}
      level=${level%%/*}
      local major minor patch
      IFS=. read -r major minor patch <<<"$old"
      # 10#, so a part with a leading zero is read as decimal, not octal.
      case $level in
        major) echo "$((10#$major + 1)).0.0" ;;
        minor) echo "$((10#$major)).$((10#$minor + 1)).0" ;;
        patch) echo "$((10#$major)).$((10#$minor)).$((10#$patch + 1))" ;;
      esac
      ;;
    calver)
      # Any other version, the month before's or a scheme before this one,
      # starts the month's count.
      if [[ $old =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] &&
        ((10#${BASH_REMATCH[1]} == year && 10#${BASH_REMATCH[2]} == month)); then
        echo "$year.$month.$((10#${BASH_REMATCH[3]} + 1))"
      else
        echo "$year.$month.1"
      fi
      ;;
    *)
      echo "release-plan.sh: release.conf's version_scheme is '$version_scheme', not semver or calver" >&2
      return 1
      ;;
  esac
}

entry='' summary=() consumed=() names=()
append_lines names < <(units)
for name in "${names[@]}"; do
  load_unit "$name"
  fragments=()
  append_lines fragments < <(unit_fragment_files)
  ((${#fragments[@]})) || continue
  old=$(read_version <"$unit_version_file")
  new=$(next_version "$old" "${fragments[@]}")
  # A fragment's trailing blank lines are dropped, and one blank line separates
  # it from the next, so a fragment's last paragraph never runs into the next
  # one's first.
  entry+=$(
    printf '\n%s%s — %s\n' "$(heading_prefix)" "$new" "$date"
    for f in "${fragments[@]}"; do
      echo
      awk '{ line[NR] = $0 } NF { last = NR } END { for (i = 1; i <= last; i++) print line[i] }' "$f"
    done
  )$'\n'
  write_version "$new"
  summary+=("${unit:+$unit }$old -> $new")
  consumed+=("${fragments[@]}")
done
((${#summary[@]})) || exit 0

# Through the environment, since awk -v would read backslashes in the
# fragments as escapes.
changelog=$(marker=$marker entry=${entry%$'\n'} awk '{ print } $0 == ENVIRON["marker"] && !done { print ENVIRON["entry"]; done = 1 }' CHANGELOG.md)
printf '%s\n' "$changelog" >CHANGELOG.md
rm -- "${consumed[@]}"
printf '%s\n' "${summary[@]}"
