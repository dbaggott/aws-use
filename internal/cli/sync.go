package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/credsd"
	"github.com/dbaggott/aws-use/internal/region"
	"github.com/dbaggott/aws-use/internal/sso"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

func newSyncCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sync [session|start-url]",
		Short: "Refresh the catalog of accounts/roles from AWS",
		Long: `Discover every account/role your SSO sessions can assume and write a
~/.aws/config profile for each.

With no argument, every session is synced; name a session to sync only that
one, or give an access portal's start URL to add that portal. Sync changes
only the profiles it manages (marked aws_use_managed = true), plus any profile
you wrote whose name is exactly the one it computes for a role, which it then
takes over.`,
		Example: `  aws-use sync            sync every session
  aws-use sync acme       sync only the acme session
  aws-use sync https://acme.awsapps.com/start
                          add the acme portal`,
		GroupID:           "core",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeSessions(1),
		RunE:              func(cmd *cobra.Command, args []string) error { return runSync(cmd.Context(), args) },
	}
}

// completeSessions completes session names for a command taking up to max of
// them (max < 0: any number), leaving out the ones already given. A name
// matches the typed prefix ignoring case (completeWord).
func completeSessions(max int) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		sessions, err := awsconfig.SSOSessions()
		if err != nil || (max >= 0 && len(args) >= max) {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var out []string
		for _, s := range sessions {
			given := slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(a, s.Name) })
			if c, ok := completeWord(s.Name, toComplete); ok && !given && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func runSync(ctx context.Context, args []string) error {
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return err
	}
	if len(args) == 1 && strings.HasPrefix(strings.ToLower(args[0]), "https://") {
		_, err := syncStartURL(ctx, sessions, args[0])
		return err
	}
	if len(sessions) == 0 {
		return noPortals()
	}
	if len(args) == 0 {
		return syncSessions(ctx, sessions)
	}

	s, err := sessionNamed(sessions, args[0])
	if err != nil {
		if s, ok := bracketed(sessions, args[0]); ok {
			return fmt.Errorf("no session named %q; drop the brackets: aws-use sync %s", args[0], s.Name)
		}
		return err
	}
	return syncSessions(ctx, []awsconfig.SSOSession{s})
}

// bracketed finds the configured session arg names inside [ and ], as the
// `[session]` placeholder of the sync hint reads when typed as written and the
// shell passes the brackets through.
func bracketed(sessions []awsconfig.SSOSession, arg string) (awsconfig.SSOSession, bool) {
	inner, ok := strings.CutPrefix(arg, "[")
	if !ok {
		return awsconfig.SSOSession{}, false
	}
	if inner, ok = strings.CutSuffix(inner, "]"); !ok {
		return awsconfig.SSOSession{}, false
	}
	s, err := sessionNamed(sessions, inner)
	return s, err == nil
}

// sessionNamed finds the configured session named arg, ignoring case.
func sessionNamed(sessions []awsconfig.SSOSession, arg string) (awsconfig.SSOSession, error) {
	for _, s := range sessions {
		if strings.EqualFold(s.Name, arg) {
			return s, nil
		}
	}
	names := make([]string, len(sessions))
	for i, s := range sessions {
		names[i] = s.Name
	}
	return awsconfig.SSOSession{}, fmt.Errorf("no session named %q; configured sessions: %s", arg, strings.Join(names, ", "))
}

// newSSOClient is sso.NewClient, swapped out by tests.
var newSSOClient = sso.NewClient

// syncSessions brings the catalog of each session up to date with what AWS
// grants it. It signs in to each session that needs it, one at a time, then
// discovers every session's account/roles at once, and reconciles the sessions
// whose discovery succeeded in one write of the config file. Every sync goes
// through here, so a session that fails keeps its profiles and its
// aws_use_synced as they were, and a profile name two roles want goes to one of
// them, whichever sync runs.
//
// A session whose browser sign-in is declined is skipped rather than failed,
// and its portal can be removed in the same write. A never-synced session
// declined and kept is stamped aws_use_declined in that write instead, so the
// automatic sync of switch, console and ls (syncNeverSynced) skips it until
// one asked for directly succeeds. It reports each session's sign-in and changes, each
// skipped role and each failure on stderr, and fails if any session failed.
func syncSessions(ctx context.Context, sessions []awsconfig.SSOSession) error {
	return syncOrAdd(ctx, sessions, false)
}

// addPortal syncs a portal not yet in the config, writing its [sso-session]
// block in the same write as its first successful sync. A declined or failed
// sign-in writes nothing, and offers no removal, since there is nothing to
// remove.
func addPortal(ctx context.Context, s awsconfig.SSOSession) error {
	return syncOrAdd(ctx, []awsconfig.SSOSession{s}, true)
}

// syncOrAdd is syncSessions, or addPortal when adding.
func syncOrAdd(ctx context.Context, sessions []awsconfig.SSOSession, adding bool) error {
	sessions = slices.Clone(sessions) // each is updated by its sign-in
	failed := make([]error, len(sessions))
	tokens := make([]string, len(sessions))
	how := make([]string, len(sessions))
	declined := make([]bool, len(sessions))
	recorded := make([]bool, len(sessions))
	portalFine := make([]bool, len(sessions))
	var remove, keptDeclined []string
	for i, s := range sessions {
		if failed[i] = checkDefaultRegion(s); failed[i] != nil {
			portalFine[i] = true
			continue
		}
		sessions[i], tokens[i], how[i], failed[i] = signIn(ctx, s)
		s = sessions[i]
		// credsd being out of reach says nothing about the portal.
		portalFine[i] = errors.Is(failed[i], credsd.ErrUnavailable) || errors.Is(failed[i], credsd.ErrUnsupported)
		if errors.Is(failed[i], errDeclined) {
			declined[i] = true
			switch {
			case adding:
			case confirmRemoval(s):
				remove = append(remove, s.Name)
			case s.Synced == "":
				recorded[i] = true
				keptDeclined = append(keptDeclined, s.Name)
			}
		}
	}

	found, refused := discoverAll(ctx, sessions, tokens, failed)

	var want []awsconfig.SessionRoles
	for i, s := range sessions {
		if failed[i] != nil {
			continue
		}
		sr := awsconfig.SessionRoles{Session: s, Add: adding}
		for _, ar := range found[i] {
			sr.Profiles = append(sr.Profiles, awsconfig.Profile{
				Name:        profileName(s, ar),
				AccountID:   ar.AccountID,
				RoleName:    ar.RoleName,
				AccountName: ar.AccountName,
			})
		}
		want = append(want, sr)
	}

	diffs := map[string]awsconfig.Diff{}
	var others []awsconfig.Diff // sessions removed from the config earlier
	if len(want)+len(remove)+len(keptDeclined) > 0 {
		res, err := awsconfig.Reconcile(want, remove, keptDeclined, now())
		if err != nil {
			return err
		}
		for _, sk := range res.Skipped {
			fmt.Fprintln(os.Stderr, skipWarning(sk))
		}
		inSync := map[string]bool{}
		for _, s := range sessions {
			inSync[s.Name] = true
		}
		for _, d := range res.Diffs {
			if inSync[d.Session] {
				diffs[d.Session] = d
			} else {
				others = append(others, d)
			}
		}
	}

	var bad []string
	for i, s := range sessions {
		switch {
		case recorded[i]:
			fmt.Fprintf(os.Stderr, "%s: skipped (sign-in declined); switch, console and ls will skip it until you run `aws-use sync %s`\n", s.Name, s.Name)
		case declined[i]:
			fmt.Fprintf(os.Stderr, "%s: skipped (sign-in declined)\n", s.Name)
			if d, ok := diffs[s.Name]; ok {
				fmt.Fprint(os.Stderr, diffReport(d))
			}
		case failed[i] != nil:
			if how[i] != "" {
				fmt.Fprintf(os.Stderr, "%s: %s\n", s.Name, how[i])
			}
			fmt.Fprintf(os.Stderr, "%s: sync failed: %v\n", s.Name, failed[i])
			if !adding && !portalFine[i] {
				fmt.Fprintf(os.Stderr, "  (if this portal is gone, delete its [sso-session %s] block from %s; the next sync removes its profiles)\n", s.Name, awsconfig.Path())
			}
			bad = append(bad, s.Name)
		default:
			fmt.Fprintf(os.Stderr, "%s: %s\n", s.Name, how[i])
			fmt.Fprint(os.Stderr, diffReport(diffs[s.Name]))
			if len(refused[i]) > 0 {
				allowNewRoles(ctx, s, found[i], refused[i])
			}
		}
	}
	for _, d := range others {
		fmt.Fprint(os.Stderr, diffReport(d))
	}
	if len(bad) > 0 && adding {
		return fmt.Errorf("sync failed for %s; the portal was not added", strings.Join(bad, ", "))
	}
	if len(bad) > 0 {
		return fmt.Errorf("sync failed for %s; its profiles are unchanged", strings.Join(bad, ", "))
	}
	return nil
}

// checkDefaultRegion fails a session whose aws_use_default_region, hand-edited
// in its [sso-session] block, isn't a region code, so its sync stops before
// sign-in rather than writing that value into its profiles.
func checkDefaultRegion(s awsconfig.SSOSession) error {
	if s.DefaultRegion == "" {
		return nil
	}
	if err := region.Validate(s.DefaultRegion); err != nil {
		return fmt.Errorf("[sso-session %s] in %s has %s = %s: %w", s.Name, awsconfig.Path(), awsconfig.KeyDefaultRegion, s.DefaultRegion, err)
	}
	return nil
}

// errDeclined is a session's outcome when its browser sign-in was declined: a
// skip, not a failure.
var errDeclined = errors.New("sign-in declined")

// Swapped out by tests.
var (
	silentToken = sso.SilentToken
	login       = sso.Login
)

// signIn gets a session's token, and says how: a cached or silently refreshed
// one, or else a browser sign-in, after asking first when there is a terminal
// to ask on. A declined sign-in returns errDeclined, so a dead portal doesn't
// hold up the rest of the sync.
//
// It returns the session as the config now has it, since a sign-in can move
// into credsd or out of it. The token is empty for one in credsd.
func signIn(ctx context.Context, s awsconfig.SSOSession) (_ awsconfig.SSOSession, token, how string, err error) {
	if s, err = settle(ctx, s); err != nil {
		return s, "", "", err
	}
	if s.Credential != "" {
		live, err := credsdReaches(ctx, s)
		if err != nil {
			return s, "", "", err
		}
		if live {
			return s, "", "signed in (credsd)", nil
		}
		return confirmSignIn(ctx, s)
	}
	switch tok, src := silentToken(ctx, s.Name, s.StartURL, s.Region); src {
	case sso.Cached, sso.Unrenewable:
		return s, tok, "signed in (cached token)", nil
	case sso.Refreshed:
		return s, tok, "signed in (token refreshed)", nil
	}
	return confirmSignIn(ctx, s)
}

// confirmSignIn is signIn for a session that needs the browser: it asks first
// when there is a terminal to ask on.
func confirmSignIn(ctx context.Context, s awsconfig.SSOSession) (_ awsconfig.SSOSession, token, how string, err error) {
	if yes, asked := ask(fmt.Sprintf("%s: sign-in needed (%s). Sign in now? [Y/n] ", s.Name, s.StartURL), true); asked && !yes {
		return s, "", "", errDeclined
	}
	s, token, err = browserSignIn(ctx, s)
	if err != nil {
		return s, "", "", err
	}
	return s, token, "signed in via browser", nil
}

// confirmRemoval asks whether to remove a declined session's portal: its
// [sso-session] block and the profiles aws-use manages for it. No is the
// default.
func confirmRemoval(s awsconfig.SSOSession) bool {
	profiles, err := catalog(s.Name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: not offering to remove the portal: %v\n", s.Name, err)
		return false
	}
	yes, asked := ask(fmt.Sprintf("Remove portal %s and its %d profiles managed by aws-use? [y/N] ", s.Name, len(profiles)), false)
	return asked && yes
}

// interactive reports whether there is a terminal to ask on: stdin and stderr
// both are one. Swapped out by tests.
var interactive = func() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stderr.Fd())
}

// ask puts a yes/no question on stderr and returns the answer, with
// yesByDefault deciding an empty one. asked is false, and nothing is shown,
// when there is no terminal to ask on. Swapped out by tests.
var ask = func(question string, yesByDefault bool) (yes, asked bool) {
	if !interactive() {
		return false, false
	}
	return askYesNo(os.Stdin, os.Stderr, question, yesByDefault), true
}

// askYesNo writes question to out and reads answers from in until one is yes
// (y or yes) or no (n or no), ignoring case; an empty answer is yesByDefault.
// End of input is a no.
func askYesNo(in io.Reader, out io.Writer, question string, yesByDefault bool) bool {
	r := bufio.NewReader(in)
	for {
		_, _ = fmt.Fprint(out, question)
		line, err := r.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			if err != nil {
				_, _ = fmt.Fprintln(out)
				return false
			}
			return yesByDefault
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
		if err != nil {
			_, _ = fmt.Fprintln(out)
			return false
		}
	}
}

// discoverAll discovers the account/roles of every session not already failed,
// all at once, recording each session's failure in failed. refused is the roles
// of each that credsd won't serve yet.
func discoverAll(ctx context.Context, sessions []awsconfig.SSOSession, tokens []string, failed []error) (found [][]sso.AccountRole, refused [][]credsd.Role) {
	found = make([][]sso.AccountRole, len(sessions))
	refused = make([][]credsd.Role, len(sessions))
	var names []string
	for i, s := range sessions {
		if failed[i] == nil {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return found, refused
	}
	// Each session's failure is recorded in failed, so spin's own error is nil.
	_ = spin("discovering accounts in "+strings.Join(names, ", "), func() error {
		var wg sync.WaitGroup
		for i, s := range sessions {
			if failed[i] != nil {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				listing, err := listingFor(ctx, s)
				if err != nil {
					failed[i] = err
					return
				}
				found[i], failed[i] = sso.Discover(ctx, listing, s.Name, tokens[i])
				refused[i] = unserved(listing)
			}()
		}
		wg.Wait()
		return nil
	})
	return found, refused
}

// skipWarning explains a role a sync left out because its profile name was
// taken. Only a clash across sessions can be told apart by {session}.
func skipWarning(sk awsconfig.Skip) string {
	w, o := sk.Wanted, sk.Owner
	msg := fmt.Sprintf("warning: skipped %s %s (%s) %s: profile %s already belongs to %s %s (%s) %s",
		w.SSOSession, w.AccountName, w.AccountID, w.RoleName, w.Name,
		o.SSOSession, o.AccountName, o.AccountID, o.RoleName)
	if w.SSOSession != o.SSOSession {
		msg += " — add {session} to AWS_USE_PROFILE_TEMPLATE to give each session its own names"
	}
	return msg
}

// diffReport renders one session's sync changes, or says there were none.
func diffReport(d awsconfig.Diff) string {
	if d.Empty() {
		return d.Session + ": synced (no changes needed)\n"
	}
	var b strings.Builder
	b.WriteString(d.Session + ":\n")
	for _, n := range d.Added {
		fmt.Fprintf(&b, "  added    %s\n", n)
	}
	for _, r := range d.Renamed {
		fmt.Fprintf(&b, "  renamed  %s → %s\n", r.From, r.To)
	}
	for _, n := range d.Updated {
		fmt.Fprintf(&b, "  updated  %s\n", n)
	}
	for _, n := range d.Removed {
		fmt.Fprintf(&b, "  removed  %s\n", n)
	}
	if d.PortalRemoved {
		fmt.Fprintf(&b, "  removed  [sso-session %s]\n", d.Session)
	}
	return b.String()
}
