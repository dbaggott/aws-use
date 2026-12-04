package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
	"github.com/spf13/cobra"
)

// logoutTimeout bounds each session's call to end it on AWS, so an unreachable
// endpoint doesn't hold up removing the local files.
var logoutTimeout = 10 * time.Second

func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout [session...]",
		Short: "Sign out of your SSO sessions",
		Long: `Sign out of every SSO session, or only the sessions you name. For each, aws-use
ends the session on AWS, then deletes its cached token and the role credentials
the AWS CLI cached for its profiles, as "aws sso logout" does.

Credentials a program already holds stay valid on AWS until they expire: AWS
can't revoke them. The browser's portal sign-in, which "console" uses, is
separate; sign out of it in the browser. AWS_PROFILE is left as it is, and the
next switch signs you in again.`,
		Example: `  aws-use logout          sign out of every session
  aws-use logout dnbg     sign out of the dnbg session only`,
		GroupID:           "core",
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeSessions(-1),
		RunE:              func(cmd *cobra.Command, args []string) error { return runLogout(cmd.Context(), args) },
	}
}

func runLogout(ctx context.Context, args []string) error {
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return noPortals()
	}
	if len(args) > 0 {
		named := make([]awsconfig.SSOSession, 0, len(args))
		for _, arg := range args {
			s, err := sessionNamed(sessions, arg)
			if err != nil {
				return err
			}
			if !slices.Contains(named, s) {
				named = append(named, s)
			}
		}
		sessions = named
	}
	profiles, err := awsconfig.SSOProfiles()
	if err != nil {
		return err
	}

	var failed []error
	for _, s := range sessions {
		if err := logoutSession(ctx, s, profiles); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", s.Name, err))
		}
	}
	return errors.Join(failed...)
}

// logoutSession signs one session out, clearing the CLI's cached credentials
// for every profile on it, managed or not, and reports what it did on stderr.
func logoutSession(ctx context.Context, session awsconfig.SSOSession, profiles []awsconfig.Profile) error {
	var roles []sso.Role
	for _, p := range profiles {
		if p.SSOSession == session.Name {
			roles = append(roles, sso.Role{AccountID: p.AccountID, RoleName: p.RoleName})
		}
	}
	ctx, cancel := context.WithTimeout(ctx, logoutTimeout)
	defer cancel()
	newClient := func(region string) (sso.LogoutClient, error) { return newSSOClient(region) }
	res, err := sso.Logout(ctx, newClient, session.Name, session.Region, roles)
	switch {
	case err != nil:
		return err
	case res.EndErr != nil:
		return fmt.Errorf("signed out on this machine, but AWS didn't end the session: %w", res.EndErr)
	case res.Removed:
		fmt.Fprintf(os.Stderr, "%s: signed out\n", session.Name)
	default:
		fmt.Fprintf(os.Stderr, "%s: not signed in\n", session.Name)
	}
	return nil
}
