package cli

import (
	"fmt"
	"os"
	"strings"
)

// shellHookFmt is the shell function printed by `aws-use shellenv`. `%[1]s` is
// replaced with the absolute path to this binary (via os.Executable), so the
// wrapper works even when the binary isn't on PATH — e.g. running it straight
// out of a build directory. Read-only subcommands pass straight through, while
// the switch path is run as `<bin> use …` and its `export AWS_PROFILE=…` output
// is eval'd into the current shell — the only way a child process can change
// the parent shell's environment.
const shellHookFmt = `# aws-use shell hook. Add to your ~/.zshrc or ~/.bashrc:
#   eval "$(aws-use shellenv)"
aws-use() {
  case "${1:-}" in
    ls|sync|console|open|current|logout|shellenv|version|completion|help|-h|--help|--version|__complete*)
      command %[1]s "$@"
      ;;
    *)
      # Accept an explicit leading "use" too, so "aws-use use dnbg" does not
      # become "aws-use use use dnbg".
      [ "${1:-}" = "use" ] && shift
      local _out
      _out="$(command %[1]s use "$@")" || return $?
      [ -n "$_out" ] && eval "$_out"
      ;;
  esac
}
`

// shortAliasHook defines "au" for aws-use, unless "au" already names an alias,
// function or command, which it leaves alone. zsh completes an alias as the
// command it expands to; bash completes it only when given the completion
// function, which the bash completion script defines.
const shortAliasHook = `# Short alias; "aws-use shellenv --no-alias" leaves it out.
if ! type au >/dev/null 2>&1; then
  alias au=aws-use
  if [ -n "${BASH_VERSION:-}" ]; then
    complete -o default -F __start_aws-use au
  fi
fi
`

// shellHook returns the hook with this binary's absolute path substituted in,
// followed by the "au" alias when shortAlias is set.
func shellHook(shortAlias bool) string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = "aws-use"
	}
	hook := fmt.Sprintf(shellHookFmt, shellQuote(exe))
	if shortAlias {
		hook += shortAliasHook
	}
	return hook
}

// shellQuote single-quotes s for POSIX shells, so no character in it — `$`,
// a backtick, a space — is expanded when the hook is eval'd.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
