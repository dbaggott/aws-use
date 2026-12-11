#!/usr/bin/env bash
# Takes the commit .github/release-ci-commit.sh prints, and prints the URL of
# the CI run of the PR that merged as it when that run already tested the code
# a release from it ships. It did when the run passed on the PR's head and
# every first-parent commit on main that the head lacked is a release commit:
# the run tested the head merged onto main as main stood then, so what it
# lacked from the commit's tree is versions and the changelog. Otherwise says
# why not on stderr and exits 1, and the release-pr workflow waits for the
# commit's own push run instead.
#
# Usage: .github/release-ci-covered.sh <commit>
# Reads GITHUB_REPOSITORY, and the repo's PRs and runs through gh. Anything
# it cannot read counts as not covered.
set -euo pipefail

# shellcheck source=.github/release-lib.sh
source .github/release-lib.sh

commit=$1

not_covered() {
  echo "Not covered by a PR's run: $1" >&2
  exit 1
}

pr=$(gh api "repos/$GITHUB_REPOSITORY/commits/$commit/pulls" |
  jq -r --arg c "$commit" '.[] | select(.merge_commit_sha == $c) | "\(.number) \(.head.sha) \(.user.login)"')
read -r number head author <<<"$pr"
[[ -n $number ]] || not_covered "no PR merged as $commit"
# shellcheck disable=SC2154 # release.conf sets release_author
[[ $author != "$release_author" ]] || not_covered "PR #$number is by $author, on whose PRs ci.yml tests no code"
# A run on the head is told from another PR's on the same head by nothing
# left once the PRs close.
others=$(gh api "repos/$GITHUB_REPOSITORY/commits/$head/pulls" |
  jq -r --arg h "$head" --argjson n "$number" '.[] | select(.head.sha == $h and .number != $n) | .number')
[[ -z $others ]] || not_covered "PR #$number's head $head is also the head of #${others//$'\n'/, #}"

run=$(gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yml --event pull_request --commit "$head" \
  --limit 1 --json status,conclusion,createdAt,url \
  --jq '.[0] // empty | "\(.status) \(.conclusion | select(. != "") // "none") \(.createdAt) \(.url)"')
read -r status conclusion created url <<<"$run"
[[ $status == completed && $conclusion == success ]] ||
  not_covered "PR #$number's run on its head $head is ${status:-missing}${conclusion:+ $conclusion}${url:+ ($url)}"
# A run before a change of base, a stacked PR's retargeting, tested the head
# on the old base, and changing the base starts no run.
rebased=$(gh api --paginate "repos/$GITHUB_REPOSITORY/issues/$number/timeline" |
  jq -r '.[] | select(.event == "base_ref_changed") | .created_at' | sort | tail -n 1)
[[ -z $rebased || $rebased < "$created" ]] || not_covered "PR #$number's base changed at $rebased, after its run ($url)"

git fetch --quiet origin "refs/pull/$number/head"
[[ $(git rev-parse FETCH_HEAD) == "$head" ]] || not_covered "PR #$number's head is no longer $head"
base=$(git merge-base "$head" "$commit^")
lacked=$(non_release_commits "$base..$commit^")
[[ -z $lacked ]] || not_covered "PR #$number's head $head lacked main's ${lacked//$'\n'/ }"
echo "$url"
