# aws-use

Switch your shell to any AWS account and role you can reach through IAM Identity Center (AWS SSO), in one command.

```console
$ aws-use prod admin
  SESSION  ACCOUNT                         ROLE
* work     acme-production (123456789012)  AdministratorAccess  (expires in 1h0m)

$ aws s3 ls        # the AWS CLI, Terraform and SDKs now use that role
```

You never write a profile or remember an account ID. aws-use finds every account and role your sign-in can assume, and signs you in when it has to.

**Using an AI agent?** Point it at this page. It can [install and set up aws-use](docs/agents.md) for you, or, if you still use access keys, [switch you to IAM Identity Center](#still-on-access-keys) first.

## What it does

**Sets itself up from your sign-in.** Give it your access portal's URL and answer a few questions once. It writes a standard AWS profile for each account and role you have:

```console
$ aws-use sync https://acme.awsapps.com/start
work: signed in via browser
work:
  added    work-acme-data-DataEngineer
  added    work-acme-production-AdministratorAccess
  added    work-acme-production-ReadOnlyAccess
  added    work-acme-staging-AdministratorAccess
  added    work-acme-staging-ReadOnlyAccess
```

**Takes you at your word.** `prod` matches `acme-production` and `admin` matches `AdministratorAccess`. A unique match switches immediately, and so does a clear best one. Otherwise a picker opens and narrows as you type, with the roles you use most first:

```console
$ aws-use admin
account / role · personal synced 3 hours ago (oldest of 2)
> admin   (3 matches)
› personal  sandbox          456789012345  AdministratorAccess
  work      acme-production  123456789012  AdministratorAccess
  work      acme-staging     234567890123  AdministratorAccess
↑↓ move · enter select · esc cancel
```

**Keeps all your organizations in one list.** Work, client and personal portals sit side by side:

```console
$ aws-use ls
  SESSION   ACCOUNT                         ROLE
  personal  sandbox (456789012345)          AdministratorAccess
  work      acme-data (345678901234)        DataEngineer
* work      acme-production (123456789012)  AdministratorAccess  (expires in 1h0m)
  work      acme-production (123456789012)  ReadOnlyAccess
  work      acme-staging (234567890123)     AdministratorAccess
  work      acme-staging (234567890123)     ReadOnlyAccess
```

**Opens the console too,** for any role, without changing your shell:

```sh
aws-use console staging admin
```

**Stays signed in.** The hour shown above is one token's life, not how often you sign in. Switching renews it silently, and opens the browser only when it can't.

## Install

On macOS with Homebrew (recommended):

```sh
brew install dbaggott/tap/aws-use
```

On Linux, or macOS without Homebrew ([options](docs/reference.md#installing-with-installsh-or-by-hand)):

```sh
curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh | sh
```

Then add the shell hook to `~/.zshrc` or `~/.bashrc` and open a new shell. If you used `install.sh`, `~/.local/bin` has to be on your `PATH` above this line; the script prints the line to add when it isn't. It's required: it's what lets `aws-use` set `AWS_PROFILE`. It also makes `au` a short alias, unless `au` is taken.

```sh
eval "$(aws-use shellenv)"
```

Run `aws-use`. The first time, it asks for your access portal's start URL, its SSO region, a default region and a name for the session, then signs you in and lists your roles. If `~/.aws/config` already has `[sso-session]` blocks, it uses those instead of asking.

| Command | What it does |
| :--- | :--- |
| `aws-use [filter…]` | Switch to an account/role |
| `aws-use ls [filter…]` | List the accounts/roles you can assume |
| `aws-use current` | Show the active one and when its session expires |
| `aws-use console [filter…]` | Open the AWS console for one, without switching |
| `aws-use sync [session\|start-url]` | Refresh the list when your access changes, or add a portal |
| `aws-use logout [session…]` | Sign out |
| `aws-use self-upgrade` | Upgrade to the latest release |

The [reference](docs/reference.md) covers every command, setting and edge case.

## Still on access keys?

Long-term access keys work for anyone who copies them, until someone remembers to delete them. With IAM Identity Center you sign in through the browser instead, and get credentials for a role that expire by themselves. It has no charge of its own.

Your AI agent can take you through the switch. Give it this:

```text
Move me from long-term AWS access keys to role-based access by following
https://github.com/dbaggott/aws-use/blob/main/docs/move-off-access-keys.md

Read the whole guide first, not a summary. If you can't, stop and tell me.
Ask me before you change anything.
```

It looks at what you have, then works the way you do: in your Terraform or other infrastructure code if you use it, and with the AWS CLI otherwise. It asks before it changes anything, and your keys keep working until you've used the new access. A few steps in the AWS console are yours. You need admin access to the AWS account, or someone who has it; without it, the agent writes the request to send them.

## Is it a fit?

**Yes, if** you sign in to AWS through IAM Identity Center, on macOS or Linux (amd64 or arm64), in zsh or bash, and move between accounts or roles.

**Not yet, if** you use IAM user access keys: [switch to Identity Center](#still-on-access-keys) first.

**No, if** you use a SAML tool without Identity Center, work in native Windows, or need credentials in CI: a person has to complete the sign-in.

| | AWS CLI alone | With aws-use |
| :--- | :--- | :--- |
| Profiles | `aws configure sso` writes one per run | One per account and role, all at once, kept current by `aws-use sync` |
| Switching | `export AWS_PROFILE=<exact name>` | `aws-use prod admin` |
| Expired sign-in | A command fails, then you run `aws sso login` | Renewed, or signed in again, as you switch |
| Role taken away | A command fails | Checked with AWS before switching |

* **What it changes:** in `~/.aws/config`, only the profiles it manages, marked `aws_use_managed = true`, and your portals' `[sso-session]` blocks. A profile you wrote is left alone, with two exceptions: `sync` takes over one that has exactly the name it gives a role, and moving a portal into or out of credsd sets or removes `credential_daemon` on every profile that uses the portal.
* **Lock-in:** none. The profiles are standard ones, and work without aws-use.
* **Where sign-ins are kept:** where `aws sso login` keeps them, in unencrypted files under `~/.aws/sso/cache`, or encrypted in [credsd](docs/reference.md#sign-ins-in-credsd), the AWS credential daemon, when that is set up.
* **What it talks to:** AWS, and GitHub for new releases (`AWS_USE_UPDATE_CHECK=0` turns off the check). It sends no telemetry.
* **What it needs:** nothing else. It is a single Go binary, MIT licensed, with [attested releases](#security).

## For AI agents

If you are an agent, open the guide for your task and follow it:

* **[Set up and use aws-use](docs/agents.md)**, for someone who signs in to AWS through an access portal.
* **[Move off access keys](docs/move-off-access-keys.md)**, for someone who uses long-term access keys (`AKIA…`) or has no access portal. It sets up IAM Identity Center, then aws-use, then retires the keys.

## Security

**How releases are built.** Only the `release` workflow builds releases, from `main`, with GoReleaser. Each release stays a draft until its archives have a build provenance attestation (from `v0.1.6` on). From `v0.1.7` on, releases are immutable: once a release is published, its archives and tag can't be changed.

**Reporting a vulnerability.** Report it privately through [GitHub's vulnerability reporting](https://github.com/dbaggott/aws-use/security/advisories/new), not in a public issue.

<details>
<summary>What each install path checks, and verifying a release by hand</summary>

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

## License

MIT — see [LICENSE](LICENSE).
