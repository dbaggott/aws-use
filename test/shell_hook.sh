#!/usr/bin/env bash
# Verifies the `aws-use shellenv` hook dispatches correctly. Run it under every
# shell we support (bash 3.2 and zsh) in CI. A stub stands in for the binary so
# no AWS is needed — we're testing the shell function, not the tool.
#
# Usage: <bash|zsh> test/shell_hook.sh ./aws-use
set -u

REAL="${1:?usage: shell_hook.sh <path-to-aws-use-binary>}"
pass=0
fail=0
check() { # desc want got
  if [ "$2" = "$3" ]; then
    echo "ok   - $1"
    pass=$((pass + 1))
  else
    echo "FAIL - $1: want [$2] got [$3]"
    fail=$((fail + 1))
  fi
}

stubdir="$(mktemp -d)"
stub="$stubdir/aws-use"
cat >"$stub" <<'EOF'
#!/bin/sh
case "$1" in
  use) shift; echo "export AWS_PROFILE=switched-${1:-interactive}" ;;
  *)   echo "PASSTHROUGH: $*" ;;
esac
EOF
chmod +x "$stub"

# Point the real hook's `command <bin>` at the stub, so we exercise the real
# dispatch logic (case branches, leading-"use" strip, eval) against a
# controllable backend.
hook="$("$REAL" shellenv)"
# The emitted path is single-quoted, so the capture includes its quotes.
emitted="$(printf '%s\n' "$hook" | sed -n 's/^ *command \(.*\) "\$@"$/\1/p' | head -1)"
hook="$(printf '%s\n' "$hook" | sed "s#$emitted#'$stub'#g")"

check "--no-alias leaves au undefined" "undefined" \
  "$(eval "$("$REAL" shellenv --no-alias)"; type au >/dev/null 2>&1 && echo defined || echo undefined)"

# An au the user defined before the hook is kept. Each step is its own
# top-level line, so it is parsed after the one before has run.
if [ -n "${BASH_VERSION:-}" ]; then shopt -s expand_aliases; fi
alias au='echo alias-mine'
eval "$hook"
check "an au alias defined earlier is kept" "alias-mine" "$(au)"
unalias au
au() { echo function-mine; }
eval "$hook"
check "an au function defined earlier is kept" "function-mine" "$(au)"
unset -f au
eval "$hook"

check "passthrough (ls)" "PASSTHROUGH: ls" "$(aws-use ls)"
# `sync` must pass through, or the hook would run it as a switch for "sync".
check "passthrough (sync)" "PASSTHROUGH: sync dnbg" "$(aws-use sync dnbg)"
# `console` and its `open` alias must pass through, or the hook would rewrite
# them into `use console …` and switch the shell instead of opening a browser.
check "passthrough (console)" "PASSTHROUGH: console prod" "$(aws-use console prod)"
check "passthrough (open)" "PASSTHROUGH: open --print" "$(aws-use open --print)"
check "passthrough (logout)" "PASSTHROUGH: logout dnbg" "$(aws-use logout dnbg)"
# `self-upgrade` must pass through, or its installer and brew output would be
# eval'd as the switch's export line.
check "passthrough (self-upgrade)" "PASSTHROUGH: self-upgrade" "$(aws-use self-upgrade)"
unset AWS_PROFILE; aws-use >/dev/null 2>&1; check "bare switch" "switched-interactive" "${AWS_PROFILE:-}"
unset AWS_PROFILE; aws-use dnbg admin >/dev/null 2>&1; check "query switch" "switched-dnbg" "${AWS_PROFILE:-}"
# `login` is no longer a command, so the hook runs it as a switch filter word.
unset AWS_PROFILE; aws-use login >/dev/null 2>&1; check "login is a filter word" "switched-login" "${AWS_PROFILE:-}"
unset AWS_PROFILE; aws-use use foo >/dev/null 2>&1; check "explicit use (stripped)" "switched-foo" "${AWS_PROFILE:-}"
check "au passes through" "PASSTHROUGH: ls" "$(au ls)"
unset AWS_PROFILE; au dnbg admin >/dev/null 2>&1; check "au switches" "switched-dnbg" "${AWS_PROFILE:-}"

# The hook embeds the binary's own path, so a path with shell syntax in it
# must reach the binary literally rather than be expanded by the eval.
odd="$stubdir/it's \$HOME \`x\`"
mkdir -p "$odd"
cp "$REAL" "$odd/aws-use"
# An au the user defines after the hook replaces it and leaves aws-use alone.
au() { echo mine; }
check "an au defined later replaces the hook's" "mine" "$(au)"
check "an au defined later leaves aws-use working" "PASSTHROUGH: ls" "$(aws-use ls)"
unset -f au

check "binary path with shell syntax" "$("$REAL" version)" "$(eval "$("$odd/aws-use" shellenv)"; aws-use version)"

echo "---- $pass passed, $fail failed ----"
[ "$fail" -eq 0 ]
