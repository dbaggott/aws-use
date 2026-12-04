package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

func newSyncCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sync [session|start-url]",
		Short: "Refresh the catalog of accounts/roles from AWS",
		Long: `Discover every account/role your SSO sessions can assume and write a
~/.aws/config profile for each, so switching, "ls" and "current" can read them
without asking AWS.

With no argument every session is synced; name a session to sync only that one.
A sync adds profiles for new roles, renames them when their computed name
changes (an account rename, or a new AWS_USE_PROFILE_TEMPLATE), and removes the
ones for roles you no longer have. It only ever changes the profiles it wrote
itself (marked aws_use_managed = true), and logs in when a session needs it.`,
		Example: `  aws-use sync            sync every session
  aws-use sync dnbg       sync only the dnbg session`,
		GroupID: "core",
		Args:    cobra.MaximumNArgs(1),
		RunE:    func(cmd *cobra.Command, args []string) error { return runSync(cmd.Context(), args) },
	}
}

func runSync(ctx context.Context, args []string) error {
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return fmt.Errorf("no [sso-session] blocks in %s — run `aws configure sso` first", awsconfig.Path())
	}
	if len(args) == 0 {
		return syncSessions(ctx, sessions)
	}

	arg := args[0]
	if strings.HasPrefix(arg, "https://") {
		return fmt.Errorf("aws-use can't add a portal from its start URL yet: add its [sso-session] block to %s by hand or with `aws configure sso`, then run `aws-use sync <session>`", awsconfig.Path())
	}
	for _, s := range sessions {
		if strings.EqualFold(s.Name, arg) {
			return syncSessions(ctx, []awsconfig.SSOSession{s})
		}
	}
	names := make([]string, len(sessions))
	for i, s := range sessions {
		names[i] = s.Name
	}
	return fmt.Errorf("no session named %q; configured sessions: %s", arg, strings.Join(names, ", "))
}

// newSSOClient is sso.NewClient, swapped out by tests.
var newSSOClient = sso.NewClient

// syncSessions brings the catalog of each session up to date with what AWS
// grants it. It logs in to each session that needs it, one at a time, then
// discovers every session's account/roles at once, and reconciles the sessions
// whose discovery succeeded in one write of the config file. Every sync goes
// through here, so a session that fails keeps its profiles and its
// aws_use_synced as they were, and a profile name two roles want goes to one of
// them, whichever sync runs. It reports each session's changes, each skipped
// role and each failure on stderr, and fails if any session did.
func syncSessions(ctx context.Context, sessions []awsconfig.SSOSession) error {
	failed := make([]error, len(sessions))
	tokens := make([]string, len(sessions))
	for i, s := range sessions {
		tokens[i], failed[i] = signIn(ctx, s)
	}

	found := discoverAll(ctx, sessions, tokens, failed)

	var want []awsconfig.SessionRoles
	for i, s := range sessions {
		if failed[i] != nil {
			continue
		}
		sr := awsconfig.SessionRoles{Session: s}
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

	if len(want) > 0 {
		res, err := awsconfig.Reconcile(want, time.Now())
		if err != nil {
			return err
		}
		for _, sk := range res.Skipped {
			fmt.Fprintln(os.Stderr, skipWarning(sk))
		}
		for _, d := range res.Diffs {
			fmt.Fprint(os.Stderr, diffReport(d))
		}
	}

	var bad []string
	for i, s := range sessions {
		if failed[i] != nil {
			fmt.Fprintf(os.Stderr, "%s: sync failed: %v\n", s.Name, failed[i])
			fmt.Fprintf(os.Stderr, "  (if this portal is gone, delete its [sso-session %s] block from %s; the next sync removes its profiles)\n", s.Name, awsconfig.Path())
			bad = append(bad, s.Name)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("sync failed for %s; its profiles are unchanged", strings.Join(bad, ", "))
	}
	return nil
}

// errSkipped is a session's failure when its sign-in was declined.
var errSkipped = errors.New("sign-in skipped")

// Swapped out by tests.
var (
	silentToken = sso.SilentToken
	login       = sso.Login
)

// signIn gets a session's token: a cached or silently refreshed one, or else a
// browser sign-in, after asking first when there is a terminal to ask on. A
// declined sign-in fails the session with errSkipped, so a dead portal doesn't
// hold up the rest of the sync.
func signIn(ctx context.Context, s awsconfig.SSOSession) (string, error) {
	if tok, ok := silentToken(ctx, s.Name, s.Region); ok {
		return tok, nil
	}
	if !confirmSignIn(s) {
		return "", errSkipped
	}
	return login(ctx, s.Name, s.StartURL, s.Region)
}

// confirmSignIn asks on stderr whether to sign in to a session in the browser,
// and reports the answer. Without a terminal on stdin and stderr there is no
// one to ask, so the sign-in goes ahead. Swapped out by tests.
var confirmSignIn = func(s awsconfig.SSOSession) bool {
	if !isatty.IsTerminal(os.Stdin.Fd()) || !isatty.IsTerminal(os.Stderr.Fd()) {
		return true
	}
	return askYesNo(os.Stdin, os.Stderr, fmt.Sprintf("%s: sign-in needed (%s). Sign in now? [Y/n] ", s.Name, s.StartURL))
}

// askYesNo writes question to out and reads answers from in until one is yes
// (y, yes, or nothing) or no (n, no), ignoring case. End of input is a no.
func askYesNo(in io.Reader, out io.Writer, question string) bool {
	r := bufio.NewReader(in)
	for {
		_, _ = fmt.Fprint(out, question)
		line, err := r.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "", "y", "yes":
			if err != nil && line == "" {
				_, _ = fmt.Fprintln(out)
				return false
			}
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
// all at once, recording each session's failure in failed.
func discoverAll(ctx context.Context, sessions []awsconfig.SSOSession, tokens []string, failed []error) [][]sso.AccountRole {
	found := make([][]sso.AccountRole, len(sessions))
	var names []string
	for i, s := range sessions {
		if failed[i] == nil {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return found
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
				client, err := newSSOClient(s.Region)
				if err != nil {
					failed[i] = err
					return
				}
				found[i], failed[i] = sso.Discover(ctx, client, s.Name, tokens[i])
			}()
		}
		wg.Wait()
		return nil
	})
	return found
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
		return d.Session + ": no changes\n"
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
	return b.String()
}
