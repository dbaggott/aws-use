package cli

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/credsd"
	"github.com/dbaggott/aws-use/internal/sso"
)

// roleCheckTimeout bounds each role check, so a hung network delays a switch by
// this much at most before it warns and goes on. Swapped out by tests.
var roleCheckTimeout = 10 * time.Second

// verifyRole checks with the portal that the role a command chose is still
// assigned to the user, since the catalog is only as fresh as the last sync,
// and returns the profile to go on with. The account and role checked are read
// back from p's profile block, which is what the command hands on.
//
// A role that is gone is re-synced out of the catalog and the picker reopens on
// the rest, with search typed in. A refused token signs in again and checks
// once more, when mayLogin allows a browser sign-in; a second refusal, a failed
// sign-in, or any other failure only warns: the check detects a stale catalog
// and doesn't gate access. action names what happens next, for the warning.
func verifyRole(ctx context.Context, s awsconfig.SSOSession, p awsconfig.Profile, token, search, action string, mayLogin bool) (awsconfig.Profile, error) {
	block, ok := awsconfig.ProfileInfo(p.Name)
	if !ok || block.AccountID == "" || block.RoleName == "" {
		return p, fmt.Errorf("profile %s has no sso_account_id/sso_role_name in %s", p.Name, awsconfig.Path())
	}
	status, err := checkRole(ctx, s, block, token)
	if status == sso.TokenInvalid && mayLogin {
		if s.Credential == "" {
			fmt.Fprintf(os.Stderr, "%s: AWS rejected the SSO token\n", s.Name)
		}
		inCredsd := s.Credential != ""
		if s, token, err = browserSignIn(ctx, s); err != nil && inCredsd {
			// Unlike a token AWS rejected, there was no sign-in to go on with.
			return p, err
		} else if err == nil {
			status, err = checkRole(ctx, s, block, token)
		} else {
			status = sso.CheckFailed
		}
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

// checkRole runs sso.CheckRole on a profile block's account and role, within
// roleCheckTimeout and behind the spinner.
func checkRole(ctx context.Context, s awsconfig.SSOSession, block awsconfig.Profile, token string) (sso.RoleStatus, error) {
	listing, err := listingFor(ctx, s)
	if err != nil {
		return sso.CheckFailed, err
	}
	ctx, cancel := context.WithTimeout(ctx, roleCheckTimeout)
	defer cancel()
	status := sso.CheckFailed
	err = spin("checking "+block.RoleName+" in "+accountCell(block.AccountName, block.AccountID), func() error {
		var err error
		status, err = sso.CheckRole(ctx, listing, token, block.AccountID, block.RoleName)
		return err
	})
	if slices.Contains(unserved(listing), credsd.Role{AccountID: block.AccountID, RoleName: block.RoleName}) {
		fmt.Fprintf(os.Stderr, "aws-use: credsd won't serve %s in %s until you approve it; run `aws-use sync %s`\n",
			block.RoleName, accountCell(block.AccountName, block.AccountID), s.Name)
	}
	return status, err
}

// repickGone handles a role the portal no longer assigns: it says so, re-syncs
// the session so the role's profile is removed, and reopens the picker on the
// session's refreshed catalog, matching as the list the role was picked from
// did, and saying how fresh the catalog now is. A failed re-sync fails, and so
// does one that leaves the role in the catalog, rather than offer the role
// again, and so, without a terminal to pick on, does any re-sync.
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
	if !interactive() {
		return awsconfig.Profile{}, fmt.Errorf("%s in %s is no longer assigned to you; run aws-use in a terminal to pick another",
			gone.RoleName, accountCell(gone.AccountName, gone.AccountID))
	}
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return awsconfig.Profile{}, err
	}
	// s was read before the sync; its stamp is the old one.
	var hint syncHint
	for _, fresh := range sessions {
		if fresh.Name == s.Name {
			hint = newSyncHint([]awsconfig.SSOSession{fresh}, len(sessions), now())
		}
	}
	orderRoles(roles)
	return pickRole(roles, search, len(sessions) > 1, hint)
}
