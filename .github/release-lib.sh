# shellcheck shell=bash disable=SC2034 # the scripts that source this read its variables
# Sourced by the release scripts, from the checkout's top level. Reads this
# repo's .github/release.conf, and finds, reads and writes the versions of the
# units it releases. The same file in every repo that releases from changelog
# fragments; what differs between them is in release.conf.
#
# A unit is what carries a version and a tag: the repo itself (units=version_file),
# or each plugin in .claude-plugin/marketplace.json (units=marketplace). A
# unit's fragments are under its fragment directory: changelog.d for the repo
# itself, changelog.d/<unit> for a plugin. Under semver they sit in a
# directory per level, which the bump reads; under calver, directly in it.

# shellcheck source=.github/release.conf
source .github/release.conf

# The levels a semver fragment's directory names, most significant first.
levels=(major minor patch)
marker='<!-- releases below -->'
semver_re='^[0-9]+\.[0-9]+\.[0-9]+$'
# A release's heading, as release-plan.sh writes it, of any unit; what ends a
# release's section in CHANGELOG.md, since a fragment may hold "## " headings
# of its own.
release_heading_re='^## ([^ ]+ )?[0-9]+\.[0-9]+\.[0-9]+( — .*)?$'

# Takes an array's name, and appends stdin's lines to it. Stands in for
# mapfile, which the bash 3.2 that macOS runs as bash lacks.
append_lines() {
  local line
  while IFS= read -r line; do
    eval "$1+=(\"\$line\")"
  done
}

# Prints the units' names, one per line, in the order their sections are
# listed in a release. The repo itself is the one unit with an empty name.
units() {
  case $units in
    version_file) echo ;;
    marketplace) jq -r '.plugins[].name' .claude-plugin/marketplace.json ;;
    *)
      echo "release-lib.sh: release.conf's units is '$units', not version_file or marketplace" >&2
      return 1
      ;;
  esac
}

# Takes a unit's name, and sets what the scripts need to know about it:
# unit_version_file and unit_version_kind, where and how its version is kept;
# unit_fragments, its fragment directory; and unit_shipping, the pathspecs
# whose changes reach its users.
# shellcheck disable=SC2154 # release.conf sets version_file, version_kind and shipping_paths for units=version_file
load_unit() {
  unit=$1
  case $units in
    version_file)
      unit_version_file=$version_file
      unit_version_kind=$version_kind
      unit_fragments=changelog.d
      unit_shipping=("${shipping_paths[@]}")
      ;;
    marketplace)
      local source
      source=$(jq -r --arg n "$unit" '.plugins[] | select(.name == $n) | .source' .claude-plugin/marketplace.json)
      source=${source#./}
      unit_version_file=$source/.claude-plugin/plugin.json
      unit_version_kind=json
      unit_fragments=changelog.d/$unit
      unit_shipping=("$source")
      ;;
  esac
}

# Prints the directories the unit's fragments go directly in, one per line: a
# level's each, most significant first, under semver; its fragment directory
# under calver.
unit_fragment_dirs() {
  if [[ $version_scheme == semver ]]; then
    printf '%s\n' "${levels[@]/#/$unit_fragments/}"
  else
    printf '%s\n' "$unit_fragments"
  fi
}

# Prints the unit's pending fragments, one per line, in path order within the
# order of unit_fragment_dirs.
unit_fragment_files() {
  local d f
  while IFS= read -r d; do
    for f in "$d"/*.md; do
      [[ -f $f && $f != changelog.d/README.md ]] && printf '%s\n' "$f"
    done
  done < <(unit_fragment_dirs)
  return 0
}

# Reads a version file's content on stdin, and prints the version in it.
read_version() {
  case $unit_version_kind in
    file) head -n 1 | tr -d '[:space:]' ;;
    assignment) sed -nE '/^VERSION="/{s/^VERSION="([^"]*)".*/\1/p;q;}' ;;
    json) jq -r .version ;;
  esac
}

# Takes a version, and writes it to the unit's version file in place, keeping
# the file's mode.
write_version() {
  local updated
  case $unit_version_kind in
    file) updated=$1 ;;
    assignment) updated=$(awk -v v="$1" '!done && /^VERSION="/ { sub(/"[^"]*"/, "\"" v "\""); done = 1 } { print }' "$unit_version_file") ;;
    json) updated=$(jq --arg v "$1" '.version = $v' "$unit_version_file") ;;
  esac
  printf '%s\n' "$updated" >"$unit_version_file"
}

# Prints the heading release-plan.sh gives the unit's sections, up to the
# version: "## " for the repo itself, "## <unit> " for a plugin.
heading_prefix() { printf '## %s' "${unit:+$unit }"; }

# Prints the version of the unit's newest section in CHANGELOG.md, the first
# below the marker whose heading starts with its prefix, without the date.
newest_section() {
  prefix=$(heading_prefix) marker=$marker awk '
    $0 == ENVIRON["marker"] { below = 1; next }
    below && index($0, ENVIRON["prefix"]) == 1 {
      v = substr($0, length(ENVIRON["prefix"]) + 1)
      sub(/ — .*/, "", v)
      print v
      exit
    }' CHANGELOG.md
}

# Takes git log's revision arguments, and prints the commits on their
# first-parent history that are not release commits, newest first. A release
# commit, the merge of a release PR, changes only versions, CHANGELOG.md and
# changelog.d/, so CI tests no code on it; its message starts "auto: release".
non_release_commits() {
  local history
  history=$(git log --first-parent --format='%H%x09%s' "$@") || return
  [[ -n $history ]] || return 0
  awk -F '\t' 'index($2, "auto: release") != 1 { print $1 }' <<<"$history"
}

# Prints the commit main is at on origin, which moves as PRs merge.
origin_main() {
  local line
  line=$(git ls-remote --exit-code origin refs/heads/main) || return
  echo "${line%%$'\t'*}"
}

# Takes the commit a release was planned from and the commit main has moved to
# since, and prints why that release stands down for the next.
moved_message() {
  echo "main moved from $1, which this release was planned from, to $2, so this run releases nothing. The release-pr run that the push of $2 started plans from it and releases these fragments with it."
}
