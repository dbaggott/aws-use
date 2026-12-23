package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	ssoapi "github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/browser"
	"github.com/dbaggott/aws-use/internal/credsd"
	"github.com/dbaggott/aws-use/internal/sso"
)

// credsdSignOutTimeout bounds a sign-out, for which the daemon itself allows
// AWS 30 seconds.
const credsdSignOutTimeout = 40 * time.Second

// openBrowser is browser.Open, swapped out by tests.
var openBrowser = browser.Open

// settle readies a session for a command that needs its sign-in, and returns
// it as the config now has it. A session in files is left alone. One in credsd
// goes back to files when its [sso-session] block says so, or when credsd is
// unavailable and the user, asked once, says to stop using it. While credsd is
// unavailable and still in use, the error is a credsd.ErrUnavailable. The
// session's other profiles, such as one written by hand since, join it there. A
// session with no profiles is in credsd only if credsd has its credential.
func settle(ctx context.Context, s awsconfig.SSOSession) (awsconfig.SSOSession, error) {
	if s.Credential == "" {
		return s, nil
	}
	client, err := credsd.Connect(ctx)
	if s.Storage == awsconfig.StorageFile {
		return leaveCredsd(ctx, client, s)
	}
	switch {
	case errors.Is(err, credsd.ErrUnavailable) && !s.KeptCredsd:
		yes, asked := ask(fmt.Sprintf("%s: credsd is no longer available. Stop using it, and keep this sign-in in files? [y/N] ", s.Name), false)
		if asked && yes {
			return leaveCredsd(ctx, nil, s)
		}
		if asked {
			s.KeptCredsd = true
			if kerr := awsconfig.KeepCredsd(s.Name, true); kerr != nil {
				return s, kerr
			}
		}
		return s, err
	case err != nil:
		return s, err
	case s.CredentialInferred:
		row, err := client.Find(ctx, s.Credential)
		if err != nil || row != nil {
			return s, err
		}
		s.Credential, s.CredentialInferred, s.Storage, s.KeptCredsd = "", false, "", false
		return s, awsconfig.ForgetCredsd(s.Name)
	case s.KeptCredsd || s.PartlyInCredsd:
		s.KeptCredsd, s.PartlyInCredsd = false, false
		return s, awsconfig.UseCredsd(s.Name, s.Credential)
	}
	return s, nil
}

// leaveCredsd moves a session's sign-in back to files, signing it out of credsd
// when client can reach it.
func leaveCredsd(ctx context.Context, client *credsd.Client, s awsconfig.SSOSession) (awsconfig.SSOSession, error) {
	if client == nil {
		fmt.Fprintf(os.Stderr, "%s: credsd could not be reached to sign out; if you use it again, run: creds logout --credential %s\n", s.Name, s.Credential)
	} else {
		signOutCtx, cancel := context.WithTimeout(ctx, credsdSignOutTimeout)
		defer cancel()
		if _, err := client.SignOut(signOutCtx, s.Credential); err != nil && !credsd.HasCode(err, credsd.CodeNotFound) {
			fmt.Fprintf(os.Stderr, "%s: could not sign out of credsd: %v\n", s.Name, err)
		}
	}
	if err := awsconfig.LeaveCredsd(s.Name); err != nil {
		return s, err
	}
	fmt.Fprintf(os.Stderr, "%s: no longer using credsd; the sign-in is kept in files\n", s.Name)
	s.Credential, s.Storage, s.KeptCredsd = "", awsconfig.StorageFile, false
	return s, nil
}

// listingFor returns what lists a session's accounts and roles: credsd for a
// session kept there, or else the SSO API.
func listingFor(ctx context.Context, s awsconfig.SSOSession) (sso.DiscoveryClient, error) {
	if s.Credential == "" {
		return newSSOClient(s.Region)
	}
	client, err := credsd.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return client.Listing(s.Credential), nil
}

// unserved returns the roles a listing found that credsd won't serve yet.
func unserved(listing sso.DiscoveryClient) []credsd.Role {
	if l, ok := listing.(*credsd.Listing); ok {
		return l.Unserved()
	}
	return nil
}

// browserSignIn signs in to a session interactively. A session in files moves
// into credsd here when credsd is set up and can hold it, since this is when
// the user signs in anyway. It returns the session as the config now has it,
// and its token, which is empty for a session in credsd.
func browserSignIn(ctx context.Context, s awsconfig.SSOSession) (awsconfig.SSOSession, string, error) {
	if s.Credential != "" {
		client, err := credsd.Connect(ctx)
		if err != nil {
			return s, "", err
		}
		_, err = signInToCredsd(ctx, client, s, s.Credential, nil)
		return s, "", err
	}
	if !mayMove(s) {
		token, err := login(ctx, s.Name, s.StartURL, s.Region, rerunFrom(ctx))
		return s, token, err
	}
	if client, err := credsd.Connect(ctx); err == nil {
		moved, final, err := moveToCredsd(ctx, client, s)
		if err == nil || final {
			return moved, "", err
		}
		fmt.Fprintf(os.Stderr, "%s: could not move the sign-in to credsd, so it stays in files: %v\n", s.Name, err)
	}
	token, err := login(ctx, s.Name, s.StartURL, s.Region, rerunFrom(ctx))
	if err != nil {
		return s, "", err
	}
	// Another aws-use may have moved the session while this one waited on the
	// browser. Its token must not stay behind in a file then.
	if fresh, ok := currentSession(s.Name); ok && fresh.Credential != "" {
		return fresh, "", sso.Forget(s.Name, nil)
	}
	return s, token, nil
}

// mayMove is whether a session in files may move into credsd. One never synced
// may not, since credsd would then serve only the few roles written by hand and
// ask for approval of every other.
func mayMove(s awsconfig.SSOSession) bool {
	return s.FitsCredsd && s.Synced != "" && s.Storage != awsconfig.StorageFile &&
		!strings.EqualFold(os.Getenv("AWS_CREDENTIAL_STORAGE"), awsconfig.StorageFile)
}

// currentSession reads a session from the config again.
func currentSession(name string) (awsconfig.SSOSession, bool) {
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return awsconfig.SSOSession{}, false
	}
	i := slices.IndexFunc(sessions, func(s awsconfig.SSOSession) bool { return s.Name == name })
	if i < 0 {
		return awsconfig.SSOSession{}, false
	}
	return sessions[i], true
}

// moveToCredsd signs a session in through credsd instead of files. The config
// changes, and the session's files go, only once credsd has served a role. A
// credential credsd has already, such as one the AWS CLI made, keeps the roles
// it serves, and needs no sign-in if it is signed in. A failed move leaves
// credsd as it was. final is whether it failed in a sign-in the user was asked
// for, which files should not follow with another.
func moveToCredsd(ctx context.Context, client *credsd.Client, s awsconfig.SSOSession) (_ awsconfig.SSOSession, final bool, err error) {
	roles, err := profileRoles(s.Name)
	if err != nil {
		return s, false, err
	}
	name := credsd.CredentialName(s.Name)
	row, err := client.Find(ctx, name)
	if err != nil {
		return s, false, err
	}
	signIn := true
	if row != nil {
		err := servesOne(ctx, client, name, roles)
		if credsd.HasCode(err, credsd.CodeRoleNotAllowed) {
			// Signing in would not change that.
			return s, false, err
		}
		signIn = err != nil
	}
	if signIn {
		asked, err := signInToCredsd(ctx, client, s, name, nil)
		if err != nil {
			if asked {
				err = fmt.Errorf("%w (to sign in with files instead, set %s = %s under [sso-session %s] in %s)",
					err, awsconfig.KeyStorage, awsconfig.StorageFile, s.Name, awsconfig.Path())
			}
			return s, asked, err
		}
	}
	err = servesOne(ctx, client, name, roles)
	if err == nil {
		err = awsconfig.UseCredsd(s.Name, name)
	}
	if err != nil {
		if row == nil || !signedIn(row) {
			_, _ = client.SignOut(ctx, name)
		}
		return s, false, err
	}
	s.Credential, s.Storage = name, awsconfig.StorageDaemon
	fmt.Fprintf(os.Stderr, "%s: this sign-in is now kept in credsd (to go back, set %s = %s under [sso-session %s] in %s)\n",
		s.Name, awsconfig.KeyStorage, awsconfig.StorageFile, s.Name, awsconfig.Path())
	if err := sso.Forget(s.Name, ssoRoles(roles)); err != nil {
		fmt.Fprintf(os.Stderr, "%s: could not delete the old sign-in's files: %v\n", s.Name, err)
	}
	return s, false, nil
}

// servesOne checks that credsd hands out credentials for one of the roles. The
// catalog can hold roles since taken from the user, which AWS refuses, so it
// tries a few; one the credential doesn't serve costs no call to AWS.
func servesOne(ctx context.Context, client *credsd.Client, name string, roles []credsd.Role) error {
	var err error
	refused := 0
	for _, r := range roles {
		err = client.Serves(ctx, name, r)
		switch {
		case credsd.HasCode(err, credsd.CodeRoleNotAllowed):
		case credsd.HasCode(err, credsd.CodeProviderRefused) && refused < 4:
			refused++
		default:
			return err
		}
	}
	return err
}

// signInToCredsd signs in to a session's credential with a browser or a device
// code. allowed is the roles the credential is to serve, or nil to keep those
// it has; a credential credsd doesn't have is created to serve the roles of the
// session's profiles. It reports whether it asked the user to sign in, which
// it doesn't when credsd refuses first.
func signInToCredsd(ctx context.Context, client *credsd.Client, s awsconfig.SSOSession, name string, allowed []credsd.Role) (asked bool, err error) {
	in := credsd.SignIn{Credential: name, StartURL: s.StartURL, Region: s.Region, Allowed: allowed}
	row, err := client.Find(ctx, name)
	switch {
	case err != nil:
		return false, err
	case row == nil:
		if in.Allowed == nil {
			if in.Allowed, err = profileRoles(s.Name); err != nil {
				return false, err
			}
		}
		if len(in.Allowed) == 0 {
			return false, fmt.Errorf("%s has no profile to sign in to credsd for", s.Name)
		}
		in.First = &in.Allowed[0]
	case row.Source != credsd.SourceSSO:
		return false, fmt.Errorf("credsd's %s is not an SSO sign-in", name)
	}
	device, detected := sso.UseDeviceCode()
	in.DeviceCode = device
	err = client.SignIn(ctx, in, func(p credsd.Prompt) {
		asked = true
		fmt.Fprintf(os.Stderr, "%s: signing in through credsd (%s)\n", s.Name, s.StartURL)
		if p.Code != "" {
			sso.PromptDeviceCode(os.Stderr, openBrowser, p.URL, p.Code, !detected)
			return
		}
		sso.PromptBrowser(os.Stderr, openBrowser, p.URL, rerunFrom(ctx))
	})
	return asked, err
}

// allowNewRoles has credsd serve every role in found, when a sync found some it
// won't serve yet. credsd asks the user to approve that first, so the first try
// only says how; the sync after the approval signs in again and is done.
func allowNewRoles(ctx context.Context, s awsconfig.SSOSession, found []sso.AccountRole, refused []credsd.Role) {
	client, err := credsd.Connect(ctx)
	if err == nil {
		roles := make([]credsd.Role, len(found))
		for i, r := range found {
			roles[i] = credsd.Role{AccountID: r.AccountID, RoleName: r.RoleName}
		}
		_, err = signInToCredsd(ctx, client, s, s.Credential, sortRoles(roles))
	}
	count := fmt.Sprintf("%d new roles", len(refused))
	if len(refused) == 1 {
		count = "1 new role"
	}
	var refusal *credsd.Error
	switch {
	case err == nil:
		fmt.Fprintf(os.Stderr, "%s: credsd now serves %s\n", s.Name, count)
	case errors.As(err, &refusal) && refusal.Code == credsd.CodeApprovalRequired:
		how := cmp.Or(refusal.Remediation, "approve credsd's pending request")
		fmt.Fprintf(os.Stderr, "%s: credsd needs your approval to serve %s:\n  %s\n  then, within 5 minutes: aws-use sync %s\n", s.Name, count, how, s.Name)
	default:
		fmt.Fprintf(os.Stderr, "%s: credsd doesn't serve %s yet: %v\n", s.Name, count, err)
	}
}

// profileRoles returns the roles of a session's profiles that can get them from
// credsd, managed or not.
func profileRoles(session string) ([]credsd.Role, error) {
	profiles, err := awsconfig.SSOProfiles()
	if err != nil {
		return nil, err
	}
	var out []credsd.Role
	for _, p := range profiles {
		if p.SSOSession == session && p.FitsCredsd() {
			out = append(out, credsd.Role{AccountID: p.AccountID, RoleName: p.RoleName})
		}
	}
	return sortRoles(out), nil
}

// sortRoles sorts roles and drops repeats. An approval is for one exact list,
// so the same roles must always make the same one.
func sortRoles(roles []credsd.Role) []credsd.Role {
	slices.SortFunc(roles, func(a, b credsd.Role) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.RoleName, b.RoleName))
	})
	return slices.Compact(roles)
}

func ssoRoles(roles []credsd.Role) []sso.Role {
	out := make([]sso.Role, len(roles))
	for i, r := range roles {
		out[i] = sso.Role(r)
	}
	return out
}

// signOutOfCredsd signs a session out of credsd, and reports it on stderr.
func signOutOfCredsd(ctx context.Context, s awsconfig.SSOSession) error {
	client, err := credsd.Connect(ctx)
	if err != nil {
		return fmt.Errorf("not signed out: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, credsdSignOutTimeout)
	defer cancel()
	res, err := client.SignOut(ctx, s.Credential)
	switch {
	case credsd.HasCode(err, credsd.CodeNotFound), err == nil && !res.SignedOut:
		fmt.Fprintf(os.Stderr, "%s: not signed in\n", s.Name)
	case err != nil:
		return err
	case res.Provider == credsd.ProviderFailed:
		return fmt.Errorf("signed out on this machine, but AWS didn't end the session; sign out at %s", s.StartURL)
	default:
		fmt.Fprintf(os.Stderr, "%s: signed out\n", s.Name)
	}
	return nil
}

// credsdReaches is whether a session's sign-in in credsd still works, which
// renews it if it can be renewed without a browser.
func credsdReaches(ctx context.Context, s awsconfig.SSOSession) (bool, error) {
	listing, err := listingFor(ctx, s)
	if err != nil {
		return false, err
	}
	_, err = listing.ListAccounts(ctx, &ssoapi.ListAccountsInput{})
	var signedOut *ssotypes.UnauthorizedException
	if errors.As(err, &signedOut) {
		return false, nil
	}
	return err == nil, err
}

// credsdSignedIn is whether credsd holds a session for the credential, live or
// renewable as far as credsd can tell.
func credsdSignedIn(ctx context.Context, credential string) bool {
	client, err := credsd.Connect(ctx)
	if err != nil {
		return false
	}
	row, err := client.Find(ctx, credential)
	return err == nil && row != nil && signedIn(row)
}

// signedIn is whether a credential has a session, as far as its status tells:
// credsd may still renew an expired one.
func signedIn(row *credsd.Credential) bool {
	return slices.Contains([]string{"active", "expiring", "expired"}, row.Status)
}

// credsdNote is expiryNote for a sign-in in credsd, which gives no expiry. An
// expired token doesn't mean signed out, since credsd may renew it silently.
func credsdNote(credential string) string {
	ctx := context.Background()
	client, err := credsd.Connect(ctx)
	if err != nil {
		return "  (credsd not available)"
	}
	row, err := client.Find(ctx, credential)
	switch {
	case err != nil:
		return "  (sign-in in credsd)"
	case row == nil:
		return "  (not logged in)"
	}
	switch row.Status {
	case "active", "expiring":
		return "  (logged in)"
	case "no_session", "sign_in_required":
		return "  (not logged in)"
	}
	return "  (sign-in in credsd)"
}
