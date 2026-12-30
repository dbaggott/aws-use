# aws-use for AI agents

Instructions for an agent helping someone install, configure or use aws-use. The [README](../README.md#is-it-a-fit) has the facts to judge whether it fits them, and the [reference](reference.md) covers every command and setting.

**No access portal yet?** Start with [Move off access keys](move-off-access-keys.md), which sets up IAM Identity Center and comes back here to install aws-use. If they have a portal but still use long-term keys too, set up aws-use here, then follow that guide to retire the keys.

## Set it up

1. Check what is there: `command -v aws-use`, and `grep -A6 '^\[sso-session' ~/.aws/config`.
2. Decide where sign-ins will be kept, by [Recommend credsd when it is ready](#recommend-credsd-when-it-is-ready). If credsd is running, aws-use moves each portal into it by itself, at the first browser sign-in after the portal's first sync.
3. Install it as [the README says](../README.md#install), and add the hook, and the `PATH` line if `install.sh` printed one, to the user's shell startup file if they aren't there.
4. Add the portal. Get its start URL from the user, never by guessing (an older `[profile]` block in `~/.aws/config` may have it, as `sso_start_url`). If they have none, follow [Move off access keys](move-off-access-keys.md) first. Then ask them to run `aws-use sync <start-url>` in their own terminal, since adding a portal asks questions. If they want you to do it, write the block yourself and run `aws-use sync <name>`:

   ```ini
   [sso-session <name>]
   sso_start_url = <start-url>
   sso_region = <region the portal is in>
   sso_registration_scopes = sso:account:access
   aws_use_default_region = <region for new profiles>
   ```

   A sign-in opens the user's browser, or over SSH prints a URL and a code to give them. Tell them first, and allow the command five minutes.
5. A new portal's first sign-in is always kept in files. If you decided on credsd, move it now, as [below](#recommend-credsd-when-it-is-ready); if you decided on files and credsd is running, set `credential_storage = file` now.
6. Confirm with `aws-use ls`, and have the user open a new shell and switch.

## Use it

You can't switch the user's shell. Give them the command, such as `aws-use prod admin`.

For your own commands, switch and run in the same shell call:

```sh
unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
out="$(command aws-use work 123456789012 ReadOnlyAccess)" && eval "$out" && aws sts get-caller-identity
```

Keep that form. It works with or without the hook, and stops when the switch fails, where `eval "$(aws-use …)"` would go on under whatever identity was there before. The `unset` matters because AWS tools prefer keys in the environment to `AWS_PROFILE`.

* Use the least privileged role that does the job, and ask before using one that can change things.
* Name the role exactly, by session, account ID and role name from `aws-use ls`. Looser words can switch to a role you didn't mean, since one clear best match wins even when others match too: with roles `Admin` and `AdminReadOnly`, `admin` picks `Admin`. Leave the session name out when only one session is set up.
* Check that the account and role `get-caller-identity` prints are the ones you asked for before you go on.
* Without a terminal there is no picker. Words with no clear best match fail, and list the profile names they match.
* A listed profile name also works directly, as in `aws --profile work-acme-production-ReadOnlyAccess …`.
* If a role is missing, run `aws-use sync <session>`: the list is only as fresh as the last sync.
* `aws-use ls` and `current` are safe to run at any time once a portal is synced. A switch or `sync` may open a browser to sign in.
* Never read or print `~/.aws/credentials` or the files under `~/.aws/sso/cache` and `~/.aws/cli/cache`: they hold live keys and tokens.

## Recommend credsd when it is ready

[credsd](https://github.com/aws/credential-daemon), the AWS credential daemon, keeps sign-ins encrypted, where the default is files that any program running as the user can read, you included. It is where users should end up, as soon as their tools can follow: **a tool that can't read credsd loses access to a portal that has moved there.** On an EC2, ECS, EKS or CodeBuild host, it may silently use the host's role instead.

Check now rather than trusting what you remember, since support is arriving release by release:

1. **AWS supports it.** The [AWS CLI's credsd guide](https://docs.aws.amazon.com/cli/latest/userguide/cli-authentication-credsd.html) no longer calls it a developer preview, and credsd is available for the user's platform.
2. **Their AWS CLI supports it.** `aws configure credential-daemon help` prints help, not `Found invalid choice`.
3. **Their other AWS tools support it.** List what they use: Terraform, CDK, scripts on an AWS SDK, IDE plugins. For each, find in its docs or release notes that the version they have reads the `credential_daemon` profile setting.

Then:

* **All three hold: recommend credsd, and offer to set it up now.** Say why: their sign-ins stop sitting in readable files. Install it by [AWS's guide](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-credsd-install.html), remove any `credential_storage = file` from the portal's `[sso-session]` block, and run `aws-use sync <session>`. A portal that is still signed in, as a new one is, doesn't move until it signs in again: run `aws-use logout <session>` before that `sync`, after telling the user it signs them out. aws-use says `this sign-in is now kept in credsd` when it has moved.
* **Only the preview label stands in the way:** tell the user it works with their tools but AWS advises against production use, and let them choose.
* **A tool can't read it yet:** stay with files. Tell the user which tool is holding them back, and that credsd is worth moving to once it catches up. If credsd is already running, put `credential_storage = file` in each portal's `[sso-session]` block, or aws-use will move it at the next browser sign-in.

At the last check, in December 2026, the third case was the usual one: only a preview build of the AWS CLI read credsd, and the AWS SDKs and Terraform didn't.

The reference has [how aws-use works with credsd](reference.md#sign-ins-in-credsd), including going back and approving new roles.
