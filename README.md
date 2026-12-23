# aws-use

Switch AWS SSO sessions, accounts, and roles in one command.

```
$ aws-use acme prod admin
* acme    acme-production   123456789012   AdministratorAccess  (expires in 8h)
```

## Why aws-use?

* **No profiles to write:** Every account and role you can assume is discovered from your SSO login, and `aws-use sync` writes a profile to `~/.aws/config` for each of them.
* **Type what you mean:** `prod` matches `acme-production` and `admin` matches `AdministratorAccess`. A unique match switches immediately; otherwise the picker opens with your words already typed, and narrows as you keep typing. The roles you use most, and most recently, come first.
* **Logs in for you:** Switching renews your session silently, and opens the browser only when it has to. It shares the `aws sso login` token cache, or [credsd](#sign-ins-in-credsd) when you have that set up.
* **All your orgs in one place:** Work, client, and personal SSO sessions live in one list.
* **Plain AWS profiles:** Sets `AWS_PROFILE` to a standard SSO profile, so the AWS CLI, Terraform, and SDKs just work.
* **Console in one command:** `aws-use console` opens the AWS console for any account/role, even without switching your shell.
* **One small binary:** A single Go executable with no runtime to install.

## Install

On macOS with Homebrew (recommended):

```sh
brew install dbaggott/tap/aws-use
```

On Linux (or macOS without Homebrew):

```sh
curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh | sh
```

Both end by printing the shell hook to add to `~/.zshrc` or `~/.bashrc`. It's required: it's what lets `aws-use` set `AWS_PROFILE`.

```sh
eval "$(aws-use shellenv)"
```

The hook also makes `au` a short alias for `aws-use`, so `au acme prod admin` works too. It leaves `au` alone when that name is already an alias, function or command; `eval "$(aws-use shellenv --no-alias)"` leaves the alias out altogether.

aws-use keeps itself up to date: when a newer release is out, a switch, `console` or `sync` at a terminal ends by offering to upgrade, through brew for a Homebrew install and `install.sh` otherwise. It never waits on the network: it checks for a release in the background at most once a day, and the next run sees the answer. Declining a release holds off asking until a newer one is out or 30 days pass; `aws-use self-upgrade` upgrades at any time, and `AWS_USE_UPDATE_CHECK=0` turns the offer off.

The first time you run `aws-use`, it asks for your AWS access portal's start URL, its SSO region, a default region for new profiles (pre-filled with the SSO region) and a name for the portal's session, signs you in, and syncs every account and role you can assume. The default region is written as `aws_use_default_region` on the portal's `[sso-session]` block. To add another portal later, run `aws-use sync <start-url>`; run `aws-use sync` when your access changes.

<details>
<summary>Install script options</summary>

`install.sh` verifies the release checksum and installs to `~/.local/bin`; pipe to `sudo sh` for `/usr/local/bin`. Set `AWS_USE_VERSION` to pin a release, or `PREFIX` to install to `$PREFIX/bin`, on the `sh` side of the pipe:

```sh
curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh | AWS_USE_VERSION=v0.1.6 sh
```

`install.sh` also checks each release's build provenance when it can; [Security](#security) says what it checks and how to verify a release by hand.

Only Homebrew installs shell completions. To install by hand, download `aws-use_<os>_<arch>.tar.gz` from the [releases page](https://github.com/dbaggott/aws-use/releases) and put `aws-use` on your `PATH`.
</details>

## Commands

| Command | What it does |
| :--- | :--- |
| `aws-use [filter…]` | Pick an account/role and switch to it. Filter words match account names, IDs and roles anywhere, ignoring case, or abbreviate them (`prd` for `production`); a word equal to a session name narrows the list to that session. With more than one session, the list spans them all, and a word can also match a session name. A unique match switches immediately, and so does a unique exact one (`acme` over `acme-production`) or a unique one at the start of a word (`ad` for `AdministratorAccess` over `ReadOnlyAccess`); an abbreviation switches immediately only when it is the one match, and otherwise opens the picker to confirm. Words that match nothing open the picker too, so a typo can be fixed there. Without a terminal the picker never opens: words that match nothing are an error, words that match several roles without naming one are an error listing them, and so is giving no words when there is more than one role. The picker's title says when the sessions listed were last synced (the oldest of them, when there are several), and when nothing matches, the picker and the error both say so with the command that re-syncs, since a role granted since the last sync isn't listed until `aws-use sync` runs. Before switching, it checks with AWS that the role is still assigned to you; if it isn't, it re-syncs that session and opens the picker again, or, without a terminal, fails saying so. |
| `aws-use sync [session\|start-url]` | Discover every account/role your sessions can assume and write a profile for each to `~/.aws/config`, adding, renaming and removing only the profiles it manages (`aws_use_managed = true`). A profile you wrote yourself is left alone unless it has exactly the name `sync` computes for a role, which `sync` then takes over. A profile's `region` is set only when the profile has none, to the portal's default region: its `[sso-session]` block's `aws_use_default_region`, or its `sso_region` when that key is missing or empty. A region you change by hand is kept. To give a portal you already have a default region, add `aws_use_default_region` to its block by hand; to re-apply the default to existing profiles, delete their `region` lines and run `sync`. Switching, `ls` and `current` read those profiles, so run it again when your access changes. With a session name, syncs only that session; one typed in brackets, as the `[session]` in the hint reads, is an error naming the command without them. With a start URL, adds that portal: it asks for the portal's SSO region, a default region for new profiles and a session name, refusing one that is a command such as `ls` or `open`, and writes the session to `~/.aws/config` together with its profiles. |
| `aws-use ls [filter…]` | List every account/role you can assume. `*` marks the active one. Filter words list only the accounts/roles they match, as the switch matches them, including a session word; the list keeps its order. Words that match nothing are an error, which, as the switch's does, says when the sessions searched were last synced, if known, and the command that re-syncs; when a session was left out, its error comes instead. After the list, each listed session's last-sync age goes to stderr (`acme: synced 3 hours ago`), so piped output is the list alone. |
| `aws-use current` | Show the active account/role and when its session expires. |
| `aws-use console [filter…]` | Open the AWS console for an account/role (default: the active one) without switching. When your CLI session is signed in, it checks the role the way switching does. Alias: `open`. |
| `aws-use logout [session…]` | Sign out of every SSO session, or only the ones named: end each session on AWS, then delete its cached token and the role credentials the AWS CLI cached for its profiles, as `aws sso logout` does. Credentials a program already holds stay valid until they expire, and the browser's portal sign-in, which `console` uses, is separate. |
| `aws-use self-upgrade` | Upgrade to the latest release: through brew for a Homebrew install, and otherwise by running `install.sh` into the directory the running copy is in. |
| `aws-use shellenv [--no-alias]` | Print the shell hook, which also makes `au` an alias for `aws-use` unless `--no-alias` is given. |

```sh
aws-use console --region us-west-2                      # land on a region's console home
aws-use console -d https://console.aws.amazon.com/s3/home
aws-use console --print                                 # print the link instead of opening it
```

## Configuration

| Environment variable | Effect |
| :--- | :--- |
| `AWS_USE_PROFILE_TEMPLATE` | Name for generated profiles. Default `{session}-{account}-{role}`; tokens `{session}`, `{account}`, `{role}`. Takes effect at the next `aws-use sync`, which renames the profiles. A template without `{session}` can give two sessions' roles the same name: the session already holding a name keeps it, and `sync` warns about the role it skips. Profiles earlier versions wrote under the old default, `{account}-{role}`, are left as they are for you to delete. |
| `AWS_USE_DEVICE_AUTH` | How to sign in. Unset, aws-use signs in with a device code on a remote or headless machine (an SSH session, or Linux with no `DISPLAY` or `WAYLAND_DISPLAY`), where the browser can't reach the local sign-in callback, and with a local browser otherwise. `0` or `false` always uses the local browser, for example when your SSH session forwards ports; any other value always uses a device code. Some remote sessions look local, such as a terminal multiplexer's pane started outside SSH, so a browser sign-in also prints the command that runs it again with a device code. |
| `AWS_USE_UPDATE_CHECK` | `0` or `false` turns off the upgrade offer and its background release check. `aws-use self-upgrade` still works. |
| `XDG_CACHE_HOME` | Where aws-use keeps the latest release it found and the release you last declined: `$XDG_CACHE_HOME/aws-use/`, or `~/.cache/aws-use/` when it's unset, on every platform. |
| `XDG_STATE_HOME` | Where aws-use keeps the history of the roles you switch to and open the console for, which puts your most-used roles first in the picker after the active one: `$XDG_STATE_HOME/aws-use/usage.json`, or `~/.local/state/aws-use/usage.json` when it's unset, on every platform. Roles unused for 90 days drop out of it. Deleting the file resets the order. |

## Sign-ins in credsd

[credsd](https://github.com/aws/credential-daemon), the AWS credential daemon, keeps a sign-in encrypted instead of in a plaintext file. When it is set up, aws-use follows: the next time a portal needs a browser sign-in, that sign-in goes to credsd, the portal's profiles get their credentials from it (`credential_daemon`), and the old token file is deleted. Set up means that it answers where the AWS CLI looks for it, `~/.aws/credential-daemon.sock` or `AWS_CREDENTIAL_DAEMON_SOCKET`. Without it, nothing changes.

* **Your other tools must support credsd too.** One that doesn't can't use a portal that has moved. As of December 2026 that includes the stable AWS CLI and Terraform.
* **Going back:** set `credential_storage = file` in the portal's `[sso-session]` block, and the next switch or `sync` goes back to files. The same line keeps a portal out of credsd. If credsd itself is gone, a switch or `sync` in a terminal asks once whether to stop using it. If a sign-in through credsd fails, the switch fails too, and says how to use files instead.
* **New roles need your approval.** credsd serves only the roles you had when the portal moved, or, if you had already set the portal up in credsd, those you allowed there. When `aws-use sync` finds new ones, it shows the command that approves them; run `sync` again after it, which signs in again.
* **A portal stays in files** when it has just been added, until the first sign-in after its first `sync`; when one of its profiles names no account and role; or when it has more than the default `sso_registration_scopes`, since other tools then read its token file.
* `ls` and `current` say whether you are logged in, but not until when, which credsd doesn't tell. `aws sso logout` leaves sign-ins that aws-use made in credsd; use `aws-use logout`.

<details>
<summary>Console caveats</summary>

* Identity Center doesn't say which roles can use the console, so a role that can't is rejected by the portal after the browser opens. The link is printed first so you can see what was tried.
* The browser uses its own portal sign-in, so `console` with no filter words works even when your CLI session has expired.
</details>

<details>
<summary>Development</summary>

Needs Go 1.26+. With [mise](https://mise.jdx.dev), the repo's `mise.toml` selects it (run `mise trust` once).

```sh
source dev.sh    # build from the checkout and load the hook + completion into this shell
make test        # go test -race -cover
make vulncheck   # govulncheck: reachable vulnerabilities only
make lint        # golangci-lint + gofmt
make shellcheck  # lint the shell hook, install.sh + test harness
make shelltest   # run the hook under bash 3.2 and zsh
make install     # install the checkout's build to ~/.local/bin; or PREFIX=/usr/local
```

**Releasing:** a PR that changes what users get adds a changelog fragment ([`changelog.d/README.md`](changelog.d/README.md)). After it merges to `main` and CI passes on its code, on the PR itself or else on `main`, the `release-pr` workflow takes the next `VERSION`, folds the fragments into [`CHANGELOG.md`](CHANGELOG.md), and opens a release PR that merges itself once its checks pass. That merge is the release: CI tags `v<VERSION>`, builds and attests the archives, then publishes the GitHub Release, its notes the version's `CHANGELOG.md` section, and updates the Homebrew formula. If another PR merges first, that release PR is closed and the run the second merge starts releases both. If a release doesn't go out, its fragments stay on `main` and the next merge releases them; `gh workflow run release-pr.yml` releases them now, and the comment at the top of [`.github/workflows/release.yml`](.github/workflows/release.yml) says how to finish a release that failed partway.
</details>

## Security

**How releases are built.** Only the `release` workflow builds releases, from `main`, with GoReleaser. Each release stays a draft until its archives have a build provenance attestation (from `v0.1.6` on). From `v0.1.7` on, releases are immutable: once a release is published, its archives and tag can't be changed.

**What each install path checks.**

* **Homebrew:** the formula's SHA-256, written by the release workflow and pushed to [`dbaggott/homebrew-tap`](https://github.com/dbaggott/homebrew-tap). There is no provenance check.
* **`install.sh`:** the archive against the release's `checksums.txt` every time, plus its build provenance whenever `gh` is new enough and logged in. A failed provenance check stops the install, so a logged-in `gh` also refuses releases older than `v0.1.6`, which have no attestation. When it can't check, it warns and installs anyway: `gh` isn't installed, is too old, isn't logged in (which includes most `sudo` installs, since `gh` then runs as root, which usually has no login), or its token was rejected.

**Verifying by hand.** Check an archive's build provenance:

```sh
GH_HOST=github.com gh attestation verify aws-use_darwin_arm64.tar.gz --repo dbaggott/aws-use \
  --signer-workflow dbaggott/aws-use/.github/workflows/release.yml \
  --source-ref refs/heads/main
```

For releases from `v0.1.7` on, also check the release itself and an archive against it:

```sh
GH_HOST=github.com gh release verify v0.1.7 -R dbaggott/aws-use
GH_HOST=github.com gh release verify-asset v0.1.7 aws-use_darwin_arm64.tar.gz -R dbaggott/aws-use
```

**Reporting a vulnerability.** Report it privately through [GitHub's vulnerability reporting](https://github.com/dbaggott/aws-use/security/advisories/new), not in a public issue.

## License

MIT — see [LICENSE](LICENSE).
