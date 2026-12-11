# shellcheck shell=bash disable=SC2034 # the scripts that source this read its variables
# Sourced by release-plan.sh and changelog-check.sh, from the checkout's top
# level. Reads this repo's .github/release.conf, and reads and writes the
# version where it says the version lives. The same file in every repo that
# releases from changelog fragments; what differs between them is in
# release.conf.

# shellcheck source=.github/release.conf
source .github/release.conf

# The levels a fragment's directory names, most significant first.
levels=(major minor patch)
marker='<!-- releases below -->'
version_re='^[0-9]+\.[0-9]+\.[0-9]+$'

# Reads a version file's content on stdin, and prints the version in it.
read_version() {
  case $version_kind in
    file) head -n 1 | tr -d '[:space:]' ;;
    assignment) sed -nE '/^VERSION="/{s/^VERSION="([^"]*)".*/\1/p;q;}' ;;
  esac
}

# Takes a version, and writes it to the version file in place, keeping the
# file's mode.
write_version() {
  case $version_kind in
    file) printf '%s\n' "$1" >"$version_file" ;;
    assignment)
      local updated
      updated=$(awk -v v="$1" '!done && /^VERSION="/ { sub(/"[^"]*"/, "\"" v "\""); done = 1 } { print }' "$version_file")
      printf '%s\n' "$updated" >"$version_file"
      ;;
  esac
}
