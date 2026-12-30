# aws-use reference

Every command, setting and edge case. The [README](../README.md) shows what
aws-use does and how to set it up.

* [Commands](#commands): [switch](#aws-use-filter), [`sync`](#aws-use-sync-sessionstart-url), [`ls`](#aws-use-ls-filter), [`current`](#aws-use-current), [`console`](#aws-use-console-filter), [`logout`](#aws-use-logout-session), [`self-upgrade`](#aws-use-self-upgrade), [`shellenv`](#aws-use-shellenv---no-alias)
* [Configuration](#configuration)
* [Sign-ins in credsd](#sign-ins-in-credsd)
* [Installing with `install.sh` or by hand](#installing-with-installsh-or-by-hand)
* [Upgrades](#upgrades)

## Commands

### `aws-use [filter…]`

Pick an account/role and switch to it. Filter words match account names, IDs and roles anywhere, ignoring case, or abbreviate them (`prd` for `production`); a word equal to a session name narrows the list to that session. With more than one session, the list spans them all, and a word can also match a session name.

A unique match switches immediately, and so does a unique exact one (`acme` over `acme-production`) or a unique one at the start of a word (`ad` for `AdministratorAccess` over `ReadOnlyAccess`); an abbreviation switches immediately only when it is the one match, and otherwise opens the picker to confirm. Words that match nothing open the picker too, so a typo can be fixed there.

Without a terminal the picker never opens: words that match nothing are an error, words that match several roles without naming one are an error listing them, and so is giving no words when there is more than one role.

The picker's title says when the sessions listed were last synced (the oldest of them, when there are several), and when nothing matches, the picker and the error both say so with the command that re-syncs, since a role granted since the last sync isn't listed until `aws-use sync` runs.

Before switching, it checks with AWS that the role is still assigned to you; if it isn't, it re-syncs that session and opens the picker again, or, without a terminal, fails saying so.

### `aws-use sync [session|start-url]`

Discover every account/role your sessions can assume and write a profile for each to `~/.aws/config`, adding, renaming and removing only the profiles it manages (`aws_use_managed = true`). A profile you wrote yourself is left alone unless it has exactly the name `sync` computes for a role, which `sync` then takes over.

A profile's `region` is set only when the profile has none, to the portal's default region: its `[sso-session]` block's `aws_use_default_region`, or its `sso_region` when that key is missing or empty. A region you change by hand is kept. To give a portal you already have a default region, add `aws_use_default_region` to its block by hand; to re-apply the default to existing profiles, delete their `region` lines and run `sync`.

Switching, `ls` and `current` read those profiles, so run it again when your access changes.

With a session name, syncs only that session; one typed in brackets, as the `[session]` in the hint reads, is an error naming the command without them.

With a start URL, adds that portal: it asks for the portal's SSO region, a default region for new profiles and a session name, refusing one that is a command such as `ls` or `open`, and writes the session to `~/.aws/config` together with its profiles.

### `aws-use ls [filter…]`

List every account/role you can assume. `*` marks the active one.

Filter words list only the accounts/roles they match, as the switch matches them, including a session word; the list keeps its order. Words that match nothing are an error, which, as the switch's does, says when the sessions searched were last synced, if known, and the command that re-syncs; when a session was left out, its error comes instead.

After the list, each listed session's last-sync age goes to stderr (`acme: synced 3 hours ago`), so piped output is the list alone.

### `aws-use current`

Show the active account/role and when its session expires.

### `aws-use console [filter…]`

Open the AWS console for an account/role (default: the active one) without switching. When your CLI session is signed in, it checks the role the way switching does. Alias: `open`.

```sh
aws-use console --region us-west-2                      # land on a region's console home
aws-use console -d https://console.aws.amazon.com/s3/home
aws-use console --print                                 # print the link instead of opening it
```

* Identity Center doesn't say which roles can use the console, so a role that can't is rejected by the portal after the browser opens. The link is printed first so you can see what was tried.
* The browser uses its own portal sign-in, so `console` with no filter words works even when your CLI session has expired.

### `aws-use logout [session…]`

Sign out of every SSO session, or only the ones named: end each session on AWS, then delete its cached token and the role credentials the AWS CLI cached for its profiles, as `aws sso logout` does. Credentials a program already holds stay valid until they expire, and the browser's portal sign-in, which `console` uses, is separate.

### `aws-use self-upgrade`

Upgrade to the latest release: through brew for a Homebrew install, and otherwise by running `install.sh` into the directory the running copy is in.

### `aws-use shellenv [--no-alias]`

Print the shell hook, which also makes `au` an alias for `aws-use` unless `--no-alias` is given. The hook leaves `au` alone when that name is already an alias, function or command.

## Configuration

Settings are environment variables, plus two keys in a portal's `[sso-session]` block in `~/.aws/config`: `aws_use_default_region` (see [`sync`](#aws-use-sync-sessionstart-url)) and `credential_storage` (see [credsd](#sign-ins-in-credsd)).

### `AWS_USE_PROFILE_TEMPLATE`

Name for generated profiles. Default `{session}-{account}-{role}`; tokens `{session}`, `{account}`, `{role}`. Takes effect at the next `aws-use sync`, which renames the profiles. A template without `{session}` can give two sessions' roles the same name: the session already holding a name keeps it, and `sync` warns about the role it skips. Profiles earlier versions wrote under the old default, `{account}-{role}`, are left as they are for you to delete.

### `AWS_USE_DEVICE_AUTH`

How to sign in. Unset, aws-use signs in with a device code on a remote or headless machine (an SSH session, or Linux with no `DISPLAY` or `WAYLAND_DISPLAY`), where the browser can't reach the local sign-in callback, and with a local browser otherwise. `0` or `false` always uses the local browser, for example when your SSH session forwards ports; any other value always uses a device code. Some remote sessions look local, such as a terminal multiplexer's pane started outside SSH, so a browser sign-in also prints the command that runs it again with a device code.

### `AWS_USE_UPDATE_CHECK`

`0` or `false` turns off the upgrade offer and its background release check. `aws-use self-upgrade` still works.

### `XDG_CACHE_HOME`

Where aws-use keeps the latest release it found and the release you last declined: `$XDG_CACHE_HOME/aws-use/`, or `~/.cache/aws-use/` when it's unset, on every platform.

### `XDG_STATE_HOME`

Where aws-use keeps the history of the roles you switch to and open the console for, which puts your most-used roles first in the picker after the active one: `$XDG_STATE_HOME/aws-use/usage.json`, or `~/.local/state/aws-use/usage.json` when it's unset, on every platform. Roles unused for 90 days drop out of it. Deleting the file resets the order.

## Sign-ins in credsd

[credsd](https://github.com/aws/credential-daemon), the AWS credential daemon, keeps a sign-in encrypted instead of in a plaintext file. When it is set up, aws-use follows: the next time a portal needs a browser sign-in, that sign-in goes to credsd, the portal's profiles get their credentials from it (`credential_daemon`), and the old token file is deleted. Set up means that it answers where the AWS CLI looks for it, `~/.aws/credential-daemon.sock` or `AWS_CREDENTIAL_DAEMON_SOCKET`. Without it, nothing changes.

* **Your other tools must support credsd too.** One that doesn't can't use a portal that has moved. As of December 2026 that includes the stable AWS CLI and Terraform.
* **Going back:** set `credential_storage = file` in the portal's `[sso-session]` block, and the next switch or `sync` goes back to files. The same line keeps a portal out of credsd. If credsd itself is gone, a switch or `sync` in a terminal asks once whether to stop using it. If a sign-in through credsd fails, the switch fails too, and says how to use files instead.
* **New roles need your approval.** credsd serves only the roles you had when the portal moved, or, if you had already set the portal up in credsd, those you allowed there. When `aws-use sync` finds new ones, it shows the command that approves them; run `sync` again after it, which signs in again.
* **A portal stays in files** when it has just been added, until the first sign-in after its first `sync`; when one of its profiles names no account and role; or when it has more than the default `sso_registration_scopes`, since other tools then read its token file.
* `ls` and `current` say whether you are logged in, but not until when, which credsd doesn't tell. `aws sso logout` leaves sign-ins that aws-use made in credsd; use `aws-use logout`.

## Installing with `install.sh` or by hand

`install.sh` verifies the release checksum and installs to `~/.local/bin`; pipe to `sudo sh` for `/usr/local/bin`. Set `AWS_USE_VERSION` to pin a release, or `PREFIX` to install to `$PREFIX/bin`, on the `sh` side of the pipe:

```sh
curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh | AWS_USE_VERSION=v0.1.6 sh
```

`install.sh` also checks each release's build provenance when it can; [Security](../README.md#security) says what it checks and how to verify a release by hand.

Only Homebrew installs shell completions. To install by hand, download `aws-use_<os>_<arch>.tar.gz` from the [releases page](https://github.com/dbaggott/aws-use/releases) and put `aws-use` on your `PATH`.

## Upgrades

aws-use keeps itself up to date: when a newer release is out, a switch, `console` or `sync` at a terminal ends by offering to upgrade, through brew for a Homebrew install and `install.sh` otherwise. It never waits on the network: it checks for a release in the background at most once a day, and the next run sees the answer. Declining a release holds off asking until a newer one is out or 30 days pass; `aws-use self-upgrade` upgrades at any time, and `AWS_USE_UPDATE_CHECK=0` turns the offer off.
