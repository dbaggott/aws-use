# Changelog

<!-- releases below -->

## 1.3.1 — 2026-12-27

- The page the browser shows at the end of a sign-in is now designed rather than a line of plain text: it names the session you signed in to, or says what went wrong and what to do next.

## 1.3.0 — 2026-12-23

- When the AWS credential daemon, credsd, is set up, aws-use keeps your SSO sign-ins in it instead of in files under `~/.aws/sso/cache`. Each portal moves the next time it needs a browser sign-in, and says so. If credsd later goes away, aws-use asks once whether to go back to files; `credential_storage = file` in a portal's `[sso-session]` block goes back while credsd still runs, or keeps a portal out of it. A role granted after the move needs your approval in credsd, which `aws-use sync` explains. Without credsd nothing changes. Tools that can't read credsd yet, which today include the stable AWS CLI and Terraform, can't use a portal that has moved.

## 1.2.2 — 2026-12-21

- A browser sign-in now also prints the command that signs in with a device code instead: for a switch, one naming the role you picked (`AWS_USE_DEVICE_AUTH=1 aws-use acme 123456789012 AdministratorAccess`), and otherwise the command you ran. Use it when the browser opened on a screen you can't see, such as on a remote machine aws-use took for local. A sign-in that times out prints the same command.

## 1.2.1 — 2026-12-18

- Accepting the upgrade offer, or running `aws-use self-upgrade`, on a Homebrew install no longer has Homebrew ask for confirmation a second time.

## 1.2.0 — 2026-12-11

- When a newer release is out, a switch, `console` or `sync` at a terminal ends by offering to upgrade, through brew or `install.sh`, whichever installed the running copy. The check for a release runs in the background at most once a day, so no command waits on it. Declining holds off until a newer release or 30 days pass. `aws-use self-upgrade` upgrades on demand, and `AWS_USE_UPDATE_CHECK=0` turns the offer off.
- `install.sh` run over an existing copy now says which version it replaced and leaves out the first-install setup steps.

## 1.1.2 — 2026-12-11

- A release's GitHub Release notes are now its `CHANGELOG.md` section, rather than a generated list of pull requests.

## 1.1.1

- An expired SSO token's refresh gives up after 30 seconds, and a fresh token is no longer called cached.
- Without a terminal, a switch that needs a choice fails instead of opening the role picker.
- `install.sh` verifies build provenance against github.com even when `GH_HOST` names another host.
- A filtered `ls` that matches nothing shows the catalog's sync age.
- A setup prompt that quits without a submit fails instead of carrying on.
- Shorter command help.

## 1.1.0

- Cancelling the picker or a prompt exits quietly with code 130.
- Completion matches session names ignoring case, and completes account and role names too.
- `ls` takes filter words, and shows when each session was last synced.
- Output and picker columns are sized to the longest name.
- An abbreviation that matches one role switches to it without asking.
- Sign-in uses the device-code flow on SSH and headless machines.
- The SSO token is refreshed within 15 minutes of expiry, and a switch signs in when it can't be renewed.
- SSO discovery retries adaptively, with more attempts.
- The role check uses `ListAccountRoles` instead of `GetRoleCredentials`.
- Hand-set profile regions are kept, and each portal can set a default region.
- A search that matches nothing opens the picker.
- Matches at the start of a word rank above mid-word ones.

## 1.0.0

- Breaking: `login` is removed; `sync <start-url>` adds a portal, and first use onboards automatically.
- A local catalog: `aws-use` keeps managed profiles, syncs them from each portal and reconciles the AWS config, and reads roles locally.
- `logout` signs out of every SSO session, or the ones named.
- The picker searches across all sessions in one list and ranks by frecency.
- Switching and `console` check the role first.
- `au` is a short alias in the shell hook.
- Config block headers are read the way the AWS CLI reads them, and `[sso-session]` blocks are found by trimmed name.
- A portal you declined to keep is skipped by the automatic sync.
- The session-name prompt rejects subcommand names.

## 0.1.7

- The pickers filter as you type.
- `install.sh` verifies build provenance when `gh` can, and warns when `gh`'s token is rejected.

## 0.1.6

- `install.sh`, a curl-able install for Linux.
- Release archives carry a build provenance attestation.
- `console --region` builds URLs on the region's partition console host, and `console --destination` accepts only AWS console hosts.
- Hardened file writes, sign-in callback and shell hook.

## 0.1.5

- `console` opens the AWS console for an account and role.

## 0.1.4

- `login` signs in with authorization code and PKCE, refreshing silently.

## 0.1.3

- Unified output, clearer help, completion and a spinner.

## 0.1.2

- `ls` headers, a login prompt, grouped help and completions.

## 0.1.1

- Clearer guidance when `aws-use` is run directly instead of through the shell hook.

## 0.1.0

- A switcher for accounts and roles across several SSO portals.
