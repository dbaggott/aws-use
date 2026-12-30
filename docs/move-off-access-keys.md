# Move off access keys

Instructions for an AI agent helping someone replace long-term AWS access keys with roles they sign in to through IAM Identity Center (AWS SSO). If you are that someone, give your agent this page's URL.

Agent: work from the full text, not a summary of it. If your web tool summarizes pages, run `curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/docs/move-off-access-keys.md`.

The end state: they sign in through a browser with MFA, `aws-use` switches their shell to a role whose credentials expire, and the old keys are deleted.

## Ground rules

* **The old keys work until the last step.** Retire them only after the user has done real work through the new access.
* **Ask before each change.** Looking is free. Before anything that creates, changes or deletes, in AWS or in the user's files, show what you will run and wait for a yes. One yes can cover one step's commands.
* **Never see a secret.** Don't read or print `~/.aws/credentials`, a `.env` file, or the value of a key variable. Key IDs (`AKIA…`) are fine to show; secret keys, session tokens and passwords are not, so have the user type those where they are needed.
* **Know who each command runs as.** A key in the environment silently wins over `AWS_PROFILE`, so a test of the new access can pass on the old key. From step 2 on, start each shell call with this, and check that the ARN is the one you mean:

  ```sh
  unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
  export AWS_PROFILE=<profile>
  aws sts get-caller-identity
  ```

  If the only administrator credentials are a key in the environment, leave out the first two lines until step 4.
* **Create no new access key**, not even a temporary one for this setup.
* **Tell the user which steps are theirs.** Turning on Identity Center, setting a password and registering MFA happen in their browser. Give them the link and what to choose, then check the result yourself.
* **AWS changes.** Where a command or console page doesn't match this guide, go by AWS's current documentation.

## 1. Look at what they have

All of this only reads. An access-denied error means you don't know the answer, not that the answer is no.

**The keys.** This prints the key ID in the environment and in each profile, never a secret. `AKIA` is a long-term key and `ASIA` a temporary one:

```sh
env | grep -o '^AWS_[A-Z_]*'    # names only
echo "environment: ${AWS_ACCESS_KEY_ID:-none}"
aws configure list-profiles | while IFS= read -r p; do
  printf '%s\t%s\n' "$p" "$(aws configure get aws_access_key_id --profile "$p")"
done
```

For each long-term key, run `aws sts get-caller-identity --profile <profile>`, or without `--profile` for the one in the environment. An ARN ending in `:root` is a root user key, the most dangerous kind: tell the user, and put it first in line to retire.

**The organization and Identity Center,** using the profile with the most access:

```sh
aws organizations describe-organization
aws sso-admin list-instances --region-scope ALL_REGIONS
grep -E '^\[|sso_start_url|sso_region' ~/.aws/config
```

* `AWSOrganizationsNotInUseException` means a standalone account. Otherwise `MasterAccountId` is the management account, and `FeatureSet` has to be `ALL` for Identity Center.
* An older AWS CLI rejects `--region-scope`. Upgrade it, or run `list-instances --region <region>` for every region they might have used: without the flag it sees only one region.
* Only an instance whose `OwnerAccountId` is the management account can give access to AWS accounts. Any other is an *account instance*, for applications only, and doesn't count here.
* From a member account, an empty list doesn't prove there is no instance.
* An `sso_start_url` in `~/.aws/config`, in an `[sso-session]` block or an older `[profile]` one, is an access portal they already have.

**How they manage AWS.** Look in their repositories for Terraform or OpenTofu (`*.tf`), CDK, CloudFormation or Pulumi, and for anything already managing Identity Center (`aws_ssoadmin_`, `aws_identitystore_`, `AWS::SSO::`).

**What only they can tell you.** Whether they administer the account, who else uses it, whether it belongs to a company or might join one, and whether the company signs in with Okta, Entra ID, Google or similar.

Then tell them what you found and which path they are on:

| What you found | Do |
| :--- | :--- |
| They already have an access portal and roles in it | [Step 4](#4-connect-with-aws-use) |
| An organization instance, and they administer it | [Step 3](#3-give-people-access) |
| An organization without an instance, and they administer the management account | [Step 2](#2-turn-on-identity-center). If `FeatureSet` isn't `ALL`, first [enable all features](https://docs.aws.amazon.com/organizations/latest/userguide/orgs_manage_org_support-all-features.html), which invited accounts must approve |
| A standalone account that they own | [Step 2](#2-turn-on-identity-center) |
| The same, with an account instance | Stop and ask. A standalone account can have only one instance, so this one would have to be deleted first, and the applications that use it lose their users |
| Someone else administers the organization | [Ask the administrator](#ask-the-administrator) |

### Ask the administrator

Write the user a message to send, and stop until it is answered. It should ask for the access portal's start URL and SSO region, and an assignment to the accounts they need, naming the account IDs and the access their current key has. If the company has no Identity Center, link its administrator to this page. Then go on from [step 4](#4-connect-with-aws-use).

### When Identity Center isn't possible

If they can't use an organization, or decide against it in step 2, `aws login` (AWS CLI 2.32 or later) still replaces keys on their own machine: it turns a console sign-in into temporary credentials. aws-use doesn't work with it. On this path:

1. Have them run `aws login --profile <name>`, following [AWS's guide](https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-sign-in.html). Unless they sign in as root, which is no way to work day to day, their identity needs the `SignInLocalDevelopmentAccess` managed policy, which an administrator may have to attach. Their console user should have MFA.
2. Skip steps 2 to 4, but do the two checks at the end of [step 4](#4-connect-with-aws-use), with this profile. The ARN is still their IAM user's, so run `aws configure list` too: the type beside `access_key` must be `login`.
3. In steps 5 and 6, this profile takes the place of `aws-use` and of the new role. Keep the IAM user: it is what they sign in with. Only its keys go.

## 2. Turn on Identity Center

This is the user's step, in the console: no API or Terraform resource creates an organization instance. `aws sso-admin create-instance` and `AWS::SSO::Instance` make an account instance, which can't give access to AWS accounts.

**Before they start, tell them what is hard to undo, and get a yes:**

* **A standalone account becomes the management account of a new organization.** It can't join another organization until that one is deleted, which deletes all of this setup. If the account may join a company's organization, stop and ask the company first.
* **An account on the AWS Free plan is upgraded to pay-as-you-go,** and AWS says its free credits expire immediately. Check with `aws freetier get-account-plan-state --region us-east-1`: `accountPlanType` is `FREE` on that plan. If it is, `aws login`, [above](#when-identity-center-isnt-possible), avoids this.
* **The region is fixed.** Changing it means deleting the instance and starting over. Suggest the one closest to the people signing in, usually the one they already work in. It doesn't limit which regions they can use.

**Then have them:**

1. Sign in to the [console](https://console.aws.amazon.com/) for the management account, or their standalone account, as an administrator. The root user works if there is no other. If root has no MFA, have them add it now.
2. Open `https://console.aws.amazon.com/singlesignon/home?region=<region>` and check that the region shown is the chosen one.
3. Choose **Enable** for an *organization* instance, not an account instance. Where it asks, a **Single-Region instance** is right for most; multi-Region adds AWS KMS charges.
4. If you will create users in step 3 by CLI or infrastructure code: under **Settings > Authentication > Standard authentication**, turn on **Send email OTP**. Such users have no password, and this lets them set one at first sign-in.
5. Under **Settings > Authentication > Multi-factor authentication**, check that users are prompted for MFA, and that one without a device is required to register it at sign-in. These are the defaults.

Confirm with `aws sso-admin list-instances --region <region>`: `Status` is `ACTIVE`, and `OwnerAccountId` is the management account. Note its `InstanceArn` and `IdentityStoreId`.

## 3. Give people access

### Decide who gets what

Agree on this with the user before writing anything:

* **People.** With an external identity provider or Active Directory, users and groups come from there: don't create them here. If it isn't connected yet, have them follow AWS's guide for [their provider](https://docs.aws.amazon.com/singlesignon/latest/userguide/tutorials.html) first. Otherwise, one user per person, with an email address they can read.
* **Permission sets,** the roles they will switch to. aws-use lists them by name, so keep names short and distinct. For an administrator, suggest two: `AdministratorAccess`, and `ReadOnlyAccess` for everyday looking around and for you. For anyone else, match what their key can do now (`aws iam list-attached-user-policies`, `list-user-policies` and `list-groups-for-user`), and leave out what they don't need. A customer managed policy has to exist, under the same name, in every account the permission set is assigned in.
* **Assignments,** each a person or group, a permission set and an account. Use groups where several people share access. In the management account, AWS advises assigning users directly, since anyone who can edit a group could otherwise give themselves that access. A standalone account is now a management account.

### Choose how to make it

* **Their infrastructure code manages this account or organization:** write it [there](#with-infrastructure-code).
* **It doesn't, or they have none:** run [the AWS CLI](#with-the-aws-cli) for them. Don't introduce Terraform for this.
* **They would rather click:** give them the same decisions as steps for the Identity Center console: Users, then Permission sets, then AWS accounts.

Either of the first two needs administrator credentials for the management account, used in the Identity Center region. (A delegated administrator account works too, except for access to the management account itself.) An existing admin key is fine for this one last job. Without one, have the user run `aws login --profile idc-setup`, which gives temporary credentials from their console sign-in, and use that profile. Check the identity first, as the ground rules say: it must be an administrator in the management account.

First list what exists, and reuse it: `aws sso-admin list-permission-sets`, `aws identitystore list-users` and `aws identitystore list-groups`.

### With infrastructure code

Follow the repository's own layout, naming, review and apply process. Run a plan and show it; let the user apply it the way they apply everything else. Import what already exists rather than creating it twice.

This Terraform (AWS provider) gives one person two roles in one account. Its provider must use the Identity Center region. If `list-instances` there shows more than one instance, set the first two locals to the organization instance's values instead:

```terraform
data "aws_ssoadmin_instances" "this" {}

locals {
  instance_arn      = tolist(data.aws_ssoadmin_instances.this.arns)[0]
  identity_store_id = tolist(data.aws_ssoadmin_instances.this.identity_store_ids)[0]
  permission_sets   = toset(["AdministratorAccess", "ReadOnlyAccess"])
}

resource "aws_identitystore_user" "jane" {
  identity_store_id = local.identity_store_id
  user_name         = "jane"
  display_name      = "Jane Doe"

  name {
    given_name  = "Jane"
    family_name = "Doe"
  }

  emails {
    value   = "jane@example.com"
    primary = true
  }
}

resource "aws_ssoadmin_permission_set" "this" {
  for_each     = local.permission_sets
  instance_arn = local.instance_arn
  name         = each.key
}

resource "aws_ssoadmin_account_assignment" "jane" {
  for_each           = local.permission_sets
  instance_arn       = local.instance_arn
  permission_set_arn = aws_ssoadmin_permission_set.this[each.key].arn
  principal_type     = "USER"
  principal_id       = aws_identitystore_user.jane.user_id
  target_type        = "AWS_ACCOUNT"
  target_id          = "123456789012"
}

resource "aws_ssoadmin_managed_policy_attachment" "this" {
  for_each           = local.permission_sets
  instance_arn       = local.instance_arn
  permission_set_arn = aws_ssoadmin_permission_set.this[each.key].arn
  managed_policy_arn = "arn:aws:iam::aws:policy/${each.key}"

  # Destroys the assignments before the policies they rely on.
  depends_on = [aws_ssoadmin_account_assignment.jane]
}
```

For a group, use `aws_identitystore_group` and `aws_identitystore_group_membership`, and assign with `principal_type = "GROUP"`. CloudFormation and CDK have the same pieces: `AWS::IdentityStore::User`, `Group` and `GroupMembership`, and `AWS::SSO::PermissionSet` and `Assignment`.

If the pipeline that applies this uses an access key itself, that key is one more to replace in [step 5](#5-move-everything-that-uses-the-old-keys).

### With the AWS CLI

The same thing. Fill in the values from step 2, and run it as one script:

```sh
set -eu
export AWS_PAGER="" AWS_REGION=<Identity Center region>
instance=<InstanceArn>
store=<IdentityStoreId>
account=<account ID>

user=$(aws identitystore create-user --identity-store-id "$store" \
  --user-name jane --display-name "Jane Doe" \
  --name GivenName=Jane,FamilyName=Doe \
  --emails Value=jane@example.com,Type=work,Primary=true \
  --query UserId --output text)

for role in AdministratorAccess ReadOnlyAccess; do
  set_arn=$(aws sso-admin create-permission-set --instance-arn "$instance" \
    --name "$role" --query PermissionSet.PermissionSetArn --output text)
  aws sso-admin attach-managed-policy-to-permission-set --instance-arn "$instance" \
    --permission-set-arn "$set_arn" \
    --managed-policy-arn "arn:aws:iam::aws:policy/$role"
  aws sso-admin create-account-assignment --instance-arn "$instance" \
    --permission-set-arn "$set_arn" \
    --principal-type USER --principal-id "$user" \
    --target-type AWS_ACCOUNT --target-id "$account"
done
```

If it stops partway, don't run it again whole: look up what it made, and create only the rest.

Assignments finish in the background. For each `RequestId` it prints, run `aws sso-admin describe-account-assignment-creation-status --instance-arn <InstanceArn> --account-assignment-creation-request-id <RequestId>` until `Status` is `SUCCEEDED`. `FAILED` comes with a `FailureReason`.

**Changing a permission set later:** a policy you add to one that is already assigned reaches the accounts only after `aws sso-admin provision-permission-set --instance-arn <InstanceArn> --permission-set-arn <arn> --target-type ALL_PROVISIONED_ACCOUNTS`. Terraform's policy attachment does this by itself.

### First sign-in

The start URL is on the Identity Center dashboard. Unless it was customized, it is `https://<IdentityStoreId>.awsapps.com/start`. Have each user open it, set a password and register MFA, preferably a passkey or authenticator app plus a second one as a backup.

A user made by CLI or infrastructure code has no password. With **Send email OTP** on, AWS emails them when they first try to sign in. Without it, an administrator opens the user in the Identity Center console and chooses **Reset password**.

They should see their accounts and roles in the portal before you go on.

## 4. Connect with aws-use

Follow [Set it up](agents.md#set-it-up) with the start URL and the Identity Center region (`PrimaryRegion` in `list-instances`). It adds profiles beside the old ones, which keep working.

Then prove the new access, in this order:

1. **It signs in as the role.** Switch and check the identity the way [Use it](agents.md#use-it) says. The ARN contains `assumed-role/AWSReservedSSO_`.
2. **It does their work.** In the user's own shell, have them run `unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN`, switch, and check that `aws sts get-caller-identity` shows the role there too. Then have them do in that shell what they do in a normal day: a Terraform plan, a deploy, `kubectl`. An access denied here is a permission to [add to the permission set](#3-give-people-access), or a policy that [names the old user](#5-move-everything-that-uses-the-old-keys).

## 5. Move everything that uses the old keys

A key is often used in more places than its owner remembers. Look before you change anything:

* `aws iam list-access-keys --user-name <user>` for each IAM user, then `aws iam get-access-key-last-used --access-key-id <id>`.
* `aws cloudtrail lookup-events --lookup-attributes AttributeKey=AccessKeyId,AttributeValue=<id> --region <region>`, whose events show the source address and program. It covers 90 days of management events in one region, so it misses reads of S3 objects, for example, and finding nothing proves nothing.
* `grep -rl <key ID> <directory>` in their repositories and dotfiles, which prints file names only. Also check shell startup files, `.envrc` and `.env` files, and CI secrets by name.

Then replace each use with what fits it:

| Where the key is used | Replace it with |
| :--- | :--- |
| Their shell and local tools | `aws-use`, with the key's `export` lines removed |
| A script or tool that names a profile | The new profile's name, from `aws-use ls` or `~/.aws/config` |
| A local program that takes only environment variables | `(creds="$(aws configure export-credentials --profile <new profile> --format env)" && eval "$creds" && <program>)`, run each time. Never run the `aws` command in it by itself: it prints the secret key |
| GitHub Actions, GitLab CI and other CI | [An OIDC identity provider and a role](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_create_oidc.md), limited to the repository and branch |
| EC2, ECS, EKS, Lambda | The role attached to the instance, task, pod or function |
| Servers outside AWS | [IAM Roles Anywhere](https://docs.aws.amazon.com/rolesanywhere/latest/userguide/introduction.html) |
| A vendor's service | A role the vendor assumes, with an external ID, if it supports one |
| Amazon SES over SMTP | Nothing yet: an SMTP password is made from an access key and stops working with it. Keep that key on a user that can only send mail |

Make these changes where the user makes such changes, in infrastructure code if that is how they work, and test each one. aws-use needs a person to sign in, so nothing that runs unattended can use it or its profiles.

**Policies that name the IAM user** need the new role too: S3 bucket policies, KMS key policies, role trust policies, and EKS access entries or `aws-auth`. Add the role before the user is removed, and keep a second way in to KMS keys and EKS clusters: the role's ARN changes if its last assignment in the account is removed. AWS explains [how to reference it](https://docs.aws.amazon.com/singlesignon/latest/userguide/referencingpermissionsets.html).

If a use can't move, leave that key, limit its user to what the job needs, and tell the user it stays.

## 6. Retire the keys

Don't start until all of these hold:

* The user has done real work through the new role, in every account the key was used in.
* Every use you found in step 5 has moved, and was tested.
* They can still get in if Identity Center can't: they have signed in as root recently, with MFA, or have an [emergency user](https://docs.aws.amazon.com/IAM/latest/UserGuide/getting-started-emergency-iam-user.html) with a console password, MFA and no access keys.

For each key, running as the new role and not as the key itself:

1. **Deactivate it,** which can be undone: `aws iam update-access-key --user-name <user> --access-key-id <id> --status Inactive`. Give the user the same command with `Active`, to run if something breaks.
2. **Wait** long enough for occasional jobs to run: a week or two, or past the next monthly job. Tell the user what to come back and ask you, since you may not be there to remind them.
3. **Delete it,** once nothing has broken and they have said yes to this key: `aws iam delete-access-key --user-name <user> --access-key-id <id>`. This can't be undone.
4. **Clean up locally.** Have the user delete the key's section from `~/.aws/credentials` themselves, along with any `export` lines and CI secrets.

A root user key can only be managed as root: the user [deletes it in the console](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_root-user_manage_delete-key.html), by the same steps. An IAM user left with no keys, that nobody signs in to the console as, can be deleted too, unless it is the emergency user.

Finish by telling the user what they have now: the portal's URL, their roles, `aws-use <account> <role>` as the daily command, any key that stays and why, and when to delete the ones that are only deactivated.
