package cli

import (
	"context"
	"fmt"
	"os"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
)

// verifyRole checks with the portal that the role a command chose is still
// assigned to the user, since the catalog is only as fresh as the last sync,
// and returns the profile to go on with. The account and role checked are read
// back from p's profile block, which is what the command hands on.
//
// A role that is gone is re-synced out of the catalog and the picker reopens on
// the rest, with search typed in. A refused token signs in again and checks
// once more, when mayLogin allows a browser sign-in; a second refusal, or any
// other failure, only warns: the check detects a stale catalog and doesn't
// gate access. action names what happens next, for the warning.
func verifyRole(ctx context.Context, s awsconfig.SSOSession, p awsconfig.Profile, token, search, action string, mayLogin bool) (awsconfig.Profile, error) {
	block, ok := awsconfig.ProfileInfo(p.Name)
	if !ok || block.AccountID == "" || block.RoleName == "" {
		return p, fmt.Errorf("profile %s has no sso_account_id/sso_role_name in %s", p.Name, awsconfig.Path())
	}
	client, err := newSSOClient(s.Region)
	if err != nil {
		return p, err
	}
	status, err := sso.CheckRole(ctx, client, token, block.AccountID, block.RoleName)
	if status == sso.TokenInvalid && mayLogin {
		fmt.Fprintf(os.Stderr, "%s: the portal refused the sign-in token; signing in again\n", s.Name)
		if token, err = login(ctx, s.Name, s.StartURL, s.Region); err != nil {
			return p, err
		}
		status, err = sso.CheckRole(ctx, client, token, block.AccountID, block.RoleName)
	}
	switch status {
	case sso.RoleOK:
		return p, nil
	case sso.RoleGone:
		return repickGone(ctx, s, block, search)
	default:
		fmt.Fprintf(os.Stderr, "aws-use: could not check %s in %s (%v); %s anyway\n",
			block.RoleName, accountCell(block.AccountName, block.AccountID), err, action)
		return p, nil
	}
}

// repickGone handles a role the portal no longer assigns: it says so, re-syncs
// the session so the role's profile is removed, and reopens the picker on the
// session's refreshed catalog. A failed re-sync fails, and so does one that
// leaves the role in the catalog, rather than offer the role again.
func repickGone(ctx context.Context, s awsconfig.SSOSession, gone awsconfig.Profile, search string) (awsconfig.Profile, error) {
	fmt.Fprintf(os.Stderr, "aws-use: %s in %s is no longer assigned to you; re-syncing %s\n",
		gone.RoleName, accountCell(gone.AccountName, gone.AccountID), s.Name)
	if err := syncSessions(ctx, []awsconfig.SSOSession{s}); err != nil {
		return awsconfig.Profile{}, err
	}
	roles, err := catalog(s.Name)
	if err != nil {
		return awsconfig.Profile{}, err
	}
	for _, r := range roles {
		if r.AccountID == gone.AccountID && r.RoleName == gone.RoleName {
			return awsconfig.Profile{}, fmt.Errorf("%s in %s is still in the catalog after re-syncing %s",
				gone.RoleName, accountCell(gone.AccountName, gone.AccountID), s.Name)
		}
	}
	if len(roles) == 0 {
		return awsconfig.Profile{}, fmt.Errorf("no account/role left in %s after the re-sync", s.Name)
	}
	currentFirst(roles)
	return pickRole(roles, search)
}
