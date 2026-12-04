# aws-use

Switch AWS SSO sessions, accounts, and roles in one command.

```
$ aws-use acme prod admin
* acme    acme-production   123456789012   AdministratorAccess  (expires in 8h)
```

## Why aws-use?

* **No profiles to write:** Every account and role you can assume is discovered from your SSO login. A profile is written to `~/.aws/config` only the first time you use it.
* **Type what you mean:** `prod` matches `acme-production` and `admin` matches `AdministratorAccess`. A unique match switches immediately; otherwise the picker opens with your words already typed, and narrows as you keep typing.
* **Logs in for you:** Switching renews your session silently, and opens the browser only when it has to. It shares the `aws sso login` token cache.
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

Needs at least one `[sso-session …]` block in `~/.aws/config`. No sessions yet? Run `aws configure sso` once per portal, and give it a session name: leaving the name blank writes the legacy format, which `aws-use` can't read.

<details>
<summary>Install script options</summary>

`install.sh` verifies the release checksum and installs to `~/.local/bin`; pipe to `sudo sh` for `/usr/local/bin`. Set `AWS_USE_VERSION` to pin a release, or `PREFIX` to install to `$PREFIX/bin`, on the `sh` side of the pipe:

```sh
curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh | AWS_USE_VERSION=v0.1.6 sh
```

Release archives from `v0.1.6` on carry a build provenance attestation. When `gh` is installed and logged in, `install.sh` verifies it and stops if it fails, so it cannot install an earlier release; otherwise it says provenance was not verified and installs anyway. Under `sudo sh`, `gh` runs as root, which usually has no login, so a `sudo` install is not verified. To check an archive by hand:

```sh
gh attestation verify aws-use_darwin_arm64.tar.gz --repo dbaggott/aws-use \
  --signer-workflow dbaggott/aws-use/.github/workflows/release.yml \
  --source-ref refs/heads/main
```

Only Homebrew installs shell completions. To install by hand, download `aws-use_<os>_<arch>.tar.gz` from the [releases page](https://github.com/dbaggott/aws-use/releases) and put `aws-use` on your `PATH`.
</details>

## Commands

| Command | What it does |
| :--- | :--- |
| `aws-use [filter…]` | Pick an account/role and switch to it. Filter words match account names, IDs and roles anywhere, ignoring case, or abbreviate them (`prd` for `production`); a word equal to a session name picks that session. A unique match switches immediately, and so does a unique exact one (`acme` over `acme-production`); an abbreviation always opens the picker to confirm. |
| `aws-use ls` | List every account/role you can assume. `*` marks the active one. |
| `aws-use current` | Show the active account/role and when its session expires. |
| `aws-use console [filter…]` | Open the AWS console for an account/role (default: the active one) without switching. Alias: `open`. |
| `aws-use login [session]` | Log in to a session. Rarely needed: switching logs in when it has to. |
| `aws-use shellenv` | Print the shell hook. |

```sh
aws-use console --region us-west-2                      # land on a region's console home
aws-use console -d https://console.aws.amazon.com/s3/home
aws-use console --print                                 # print the link instead of opening it
```

## Configuration

| Environment variable | Effect |
| :--- | :--- |
| `AWS_USE_PROFILE_TEMPLATE` | Name for generated profiles. Default `{account}-{role}`; tokens `{session}`, `{account}`, `{role}`. |
| `AWS_USE_DEVICE_AUTH` | Log in with a device code instead of a local browser, for headless or remote shells. |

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

**Releasing:** bump `VERSION` and merge to `main`. CI tags `v<VERSION>`, builds and attests the archives, then publishes the GitHub Release and updates the Homebrew formula.
</details>

## License

MIT — see [LICENSE](LICENSE).
