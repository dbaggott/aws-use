// Package cli wires the command surface for aws-use.
package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/credsd"
	"github.com/dbaggott/aws-use/internal/match"
	"github.com/dbaggott/aws-use/internal/sso"
	"github.com/dbaggott/aws-use/internal/usage"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

// Version is overridden at build time via -ldflags.
var Version = "dev"

// defaultProfileTemplate names the profiles `sync` writes. Tokens: {session},
// {account}, {role}. Overridable with AWS_USE_PROFILE_TEMPLATE.
const defaultProfileTemplate = "{session}-{account}-{role}"

func Execute() {
	cmd, err := run(os.Args[1:])
	if err == nil {
		offerAfter(context.Background(), cmd)
	}
	code, report := exitStatus(err)
	if report {
		fmt.Fprintln(os.Stderr, "aws-use:", err)
	}
	if code != 0 {
		os.Exit(code)
	}
}

// exitStatus is the exit code for err, the error a command returned, and
// whether to print err. Cancelling the picker or a prompt is the user's choice,
// not a failure, so it exits 130, the shell's code for an interrupted command,
// without a message.
func exitStatus(err error) (code int, report bool) {
	switch {
	case err == nil:
		return 0, false
	case errors.Is(err, huh.ErrUserAborted), errors.Is(err, tea.ErrInterrupted):
		return 130, false
	default:
		return 1, true
	}
}

// run runs the command args name, offering args as the command to rerun with
// a device code when a browser sign-in can't be completed (withRerun).
func run(args []string) (*cobra.Command, error) {
	root := newRoot()
	root.SetArgs(args)
	return root.ExecuteContextC(withRerun(context.Background(), args))
}

// rerunKey is the context key of the command withRerun records.
type rerunKey struct{}

// withRerun records args, without the program name, as the aws-use command
// that does again what the user asked for: what a browser sign-in under ctx
// offers to run with a device code instead, for when it opened out of the
// user's reach.
func withRerun(ctx context.Context, args []string) context.Context {
	return context.WithValue(ctx, rerunKey{}, args)
}

// rerunFrom is the command withRerun recorded in ctx.
func rerunFrom(ctx context.Context) []string {
	args, _ := ctx.Value(rerunKey{}).([]string)
	return args
}

// switchArgs is the arguments that run the switch with query: query itself,
// after "use" when its first word would otherwise run a command, and after "--"
// when a word would otherwise be read as a flag.
func switchArgs(query []string) []string {
	var lead []string
	if len(query) > 0 && commandWords()[strings.ToLower(query[0])] {
		lead = append(lead, "use")
	}
	if slices.ContainsFunc(query, func(w string) bool { return strings.HasPrefix(w, "-") }) {
		lead = append(lead, "--")
	}
	return append(lead, query...)
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "aws-use [filter...]",
		Short: "Switch your shell's AWS account/role",
		Long: `Switch your shell to any AWS account/role, from any of your SSO logins.

With no arguments, aws-use opens a picker listing every account/role you can
assume. Filter words fuzzy-match account names, IDs, roles and session names
("prod", "admin", "prd"), and switch straight away when they pick out one
account/role.

aws-use sets AWS_PROFILE to a standard SSO profile, which "aws-use sync"
writes to ~/.aws/config, so the AWS CLI, SDKs and Terraform just work. The
shell hook also makes "au" an alias for aws-use, unless "au" is taken.`,
		Example: `  aws-use                 pick an account/role interactively
  aws-use prod admin      jump to the admin role on the account matching "prod"
  aws-use acme prod       match "prod" within the acme session only
  aws-use ls prod         list the accounts/roles matching "prod"
  aws-use console         open the AWS console for the active account/role`,
		Version:           Version,
		SilenceUsage:      true,
		SilenceErrors:     true,
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeFilter,
		RunE:              func(cmd *cobra.Command, args []string) error { return runUse(cmd.Context(), args) },
	}

	// The `completion` command is auto-installed by the Homebrew formula and
	// never run by hand — hide it so it doesn't clutter help or tab-completion.
	root.CompletionOptions.HiddenDefaultCmd = true

	root.AddGroup(&cobra.Group{ID: "core", Title: "Commands:"})

	root.AddCommand(
		// Internal: the shell hook invokes this as `aws-use use …`. Hidden — you
		// run bare `aws-use`, and the hook translates it.
		&cobra.Command{
			Use:    "use [query...]",
			Short:  "internal: switch flow used by the shell hook",
			Hidden: true,
			Args:   cobra.ArbitraryArgs,
			RunE:   func(cmd *cobra.Command, args []string) error { return runUse(cmd.Context(), args) },
		},
		&cobra.Command{
			Use:               "ls [filter...]",
			Short:             "List every account/role you can assume, or those matching filter words",
			GroupID:           "core",
			Args:              cobra.ArbitraryArgs,
			ValidArgsFunction: completeFilter,
			RunE:              func(cmd *cobra.Command, args []string) error { return runLs(cmd.Context(), args) },
		},
		newSyncCmd(),
		&cobra.Command{
			Use:     "current",
			Short:   "Show the active AWS_PROFILE",
			GroupID: "core",
			Args:    cobra.NoArgs,
			RunE:    func(cmd *cobra.Command, args []string) error { return runCurrent() },
		},
		newConsoleCmd(),
		newLogoutCmd(),
		newShellenvCmd(),
		newSelfUpgradeCmd(),
		newRefreshLatestReleaseCmd(),
		newOfferUpgradeCmd(),
		// Hidden from help/completion (still runnable): the --version flag covers it.
		&cobra.Command{
			Use:    "version",
			Short:  "Print the aws-use version",
			Hidden: true,
			Args:   cobra.NoArgs,
			RunE:   func(cmd *cobra.Command, args []string) error { fmt.Println(Version); return nil },
		},
	)
	return root
}

// newShellenvCmd prints the shell hook. It is hidden from help/completion (still
// runnable): setup you do once, and the hook is already documented in the long
// description, README, and caveats.
func newShellenvCmd() *cobra.Command {
	var noAlias bool
	cmd := &cobra.Command{
		Use:    "shellenv",
		Short:  "Print the shell hook to add to your shell rc",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { fmt.Print(shellHook(!noAlias)); return nil },
	}
	cmd.Flags().BoolVar(&noAlias, "no-alias", false, `don't define "au" as a short alias for aws-use`)
	return cmd
}

// commandWords is every name and alias of a root subcommand, lowercased,
// help and completion included. `aws-use <word>` runs that command, so a
// session with such a name can't be picked with `aws-use <name>`. Internal
// commands, named "__…", are left out: aws-use runs them itself, never
// through the hook, and no session name starts with "_".
func commandWords() map[string]bool {
	root := newRoot()
	// Execute adds these two; the set must hold them before it runs.
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	words := map[string]bool{}
	for _, c := range root.Commands() {
		if strings.HasPrefix(c.Name(), "__") {
			continue
		}
		for _, w := range append([]string{c.Name()}, c.Aliases...) {
			words[strings.ToLower(w)] = true
		}
	}
	return words
}

// runUse resolves an account/role from the catalog, ensures a token for its
// session alone, and prints `export AWS_PROFILE=...` to stdout (everything else goes to
// stderr so the shell hook can eval stdout cleanly).
func runUse(ctx context.Context, query []string) error {
	// The shell hook runs the switch as "use", which the user didn't type.
	ctx = withRerun(ctx, switchArgs(query))
	sessions, err := portals(ctx)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return errNoPortalAdded
	}

	session, p, search, err := resolveRole(ctx, sessions, query)
	if err != nil {
		return err
	}

	// The catalog needs no token, but the AWS CLI and SDKs only refresh one
	// silently, so log in here rather than leave the next `aws` command to fail.
	ctx = withRerun(ctx, switchArgs(switchCommand(len(sessions) > 1, p)))
	session, err = settle(ctx, session)
	switch {
	case session.Credential != "" && (errors.Is(err, credsd.ErrUnavailable) || errors.Is(err, credsd.ErrUnsupported)):
		// As with a role check that fails: say so, and leave the choice to
		// the user.
		fmt.Fprintf(os.Stderr, "aws-use: %v, so AWS tools can't use %s; switching anyway\n", err, session.Name)
	case err != nil:
		return err
	default:
		var token string
		// credsd renews its own sign-in, and the role check finds one that is over.
		if session.Credential == "" {
			token, err = acquireToken(ctx, session.Name, session.StartURL, session.Region, func() (token string, err error) {
				session, token, err = browserSignIn(ctx, session)
				return token, err
			})
			if err != nil {
				return err
			}
		}
		if p, err = verifyRole(ctx, session, p, token, search, "switching", true); err != nil {
			return err
		}
	}
	// The sign-in may have moved into credsd or out of it.
	if info, ok := awsconfig.ProfileInfo(p.Name); ok {
		p.Credential = info.Credential
	}

	layout := newRowLayout(p)
	fmt.Fprint(os.Stderr, layout.header())
	fmt.Fprint(os.Stderr, layout.line(true, p))
	recordUse(p)

	// The shell hook captures stdout via command substitution, so a piped stdout
	// means we're running under the hook: print only the export line for it to
	// eval. A terminal stdout means we were run directly — the export would have
	// no effect on the shell, so suppress that noise and guide the user to the
	// hook (which self-suppresses this branch once set up). The profile exists
	// either way, so offer the manual export as a fallback.
	if isatty.IsTerminal(os.Stdout.Fd()) {
		fmt.Fprintln(os.Stderr, "aws-use: shell not switched — set up the shell hook once to enable switching:")
		fmt.Fprintln(os.Stderr, `  add to ~/.zshrc or ~/.bashrc:  eval "$(aws-use shellenv)"`)
		fmt.Fprintln(os.Stderr, "  then re-run: aws-use")
		fmt.Fprintf(os.Stderr, "  (or set it now: export AWS_PROFILE=%s)\n", p.Name)
		return nil
	}
	fmt.Printf("export AWS_PROFILE=%s\n", p.Name)
	return nil
}

// acquireToken is sso.AcquireToken, swapped out by tests.
var acquireToken = sso.AcquireToken

// switchCommand is the switch query that names p outright: its account ID and
// role name, which as whole fields match p alone in its session, after its
// session's name when withSession, since a session word narrows the list only
// when there is more than one session.
func switchCommand(withSession bool, p awsconfig.Profile) []string {
	words := []string{p.AccountID, p.RoleName}
	if withSession {
		words = append([]string{p.SSOSession}, words...)
	}
	return words
}

// resolveRole picks the (session, catalog profile) a command targets. A query
// word equal to a session name narrows the list to that session, which is
// synced first if it never has been (ensureSynced); otherwise the list spans
// every synced session (syncedSessions). It ranks the list's account/roles by
// the remaining words and prompts unless they name one role outright, even when
// they match none, so a typo is fixed in the picker. An empty list is an error,
// and so, without a terminal, is any search not naming one role. Shared by the
// switch and by `console`, so both match, rank and prompt identically. It also
// returns those remaining words as the picker's search, for a picker reopened
// later.
func resolveRole(ctx context.Context, sessions []awsconfig.SSOSession, query []string) (awsconfig.SSOSession, awsconfig.Profile, string, error) {
	var listed []awsconfig.SSOSession
	named, terms, ok := sessionWord(sessions, query)
	if ok {
		s, err := ensureSynced(ctx, named)
		if err != nil {
			return s, awsconfig.Profile{}, "", err
		}
		listed = []awsconfig.SSOSession{s}
	} else {
		var err error
		if listed, err = syncedSessions(ctx, sessions); err != nil {
			return awsconfig.SSOSession{}, awsconfig.Profile{}, "", err
		}
	}

	names := sessionNames(listed)
	roles, err := catalog(names...)
	if err != nil {
		return awsconfig.SSOSession{}, awsconfig.Profile{}, "", err
	}
	orderRoles(roles)
	search := strings.Join(terms, " ")
	withSession := len(sessions) > 1
	results := match.Rank(roleFields(roles, withSession), search)
	hint := newSyncHint(listed, len(sessions), now())
	if len(roles) == 0 || (len(results) == 0 && !interactive()) {
		return awsconfig.SSOSession{}, awsconfig.Profile{}, search, noMatch(names, search, hint)
	}
	var p awsconfig.Profile
	if i, ok := match.Unambiguous(results); ok {
		p = roles[i]
	} else if !interactive() {
		return awsconfig.SSOSession{}, awsconfig.Profile{}, search, ambiguous(roles, results, search)
	} else if p, err = pickRole(roles, search, withSession, hint); err != nil {
		return awsconfig.SSOSession{}, awsconfig.Profile{}, search, err
	}
	for _, s := range listed {
		if s.Name == p.SSOSession {
			return s, p, search, nil
		}
	}
	return awsconfig.SSOSession{}, p, search, fmt.Errorf("profile %s is in session %q, which was not listed", p.Name, p.SSOSession)
}

// maxListed is how many matches ambiguous names before summing up the rest.
const maxListed = 10

// ambiguous is the error, without a terminal, when search does not name one
// of roles outright: it lists the profiles of results in rank order.
func ambiguous(roles []awsconfig.Profile, results []match.Result, search string) error {
	if search == "" {
		return errors.New("choosing an account/role needs a terminal; pass words that name one")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%q matches %d account/roles; add words to pick one:", search, len(results))
	for i, r := range results {
		if i == maxListed {
			fmt.Fprintf(&b, "\n  … and %d more", len(results)-maxListed)
			break
		}
		fmt.Fprintf(&b, "\n  %s", roles[r.Index].Name)
	}
	return errors.New(b.String())
}

// noMatch is the error when no account/role in the named sessions matches
// search, with hint under it.
func noMatch(names []string, search string, hint syncHint) error {
	return hint.under(fmt.Sprintf("no account/role in %s matches %q", strings.Join(names, ", "), search))
}

// sessionWord finds the first query word equal to a session name, ignoring
// case, and returns that session and the query without the word. With a single
// session configured no word is taken, so every word filters its roles.
func sessionWord(sessions []awsconfig.SSOSession, query []string) (awsconfig.SSOSession, []string, bool) {
	if len(sessions) > 1 {
		for i, term := range query {
			for _, s := range sessions {
				if strings.EqualFold(s.Name, term) {
					return s, append(append([]string{}, query[:i]...), query[i+1:]...), true
				}
			}
		}
	}
	return awsconfig.SSOSession{}, query, false
}

// syncedSessions returns the sessions whose roles a list spanning every session
// shows: those `sync` has synced. With a terminal, it first syncs the sessions
// never synced, as syncNeverSynced does, leaving out any whose sync fails or
// whose sign-in is declined, now or earlier. Without one it syncs nothing, and
// names each session never synced on stderr. It fails only when no synced
// session is left.
func syncedSessions(ctx context.Context, sessions []awsconfig.SSOSession) ([]awsconfig.SSOSession, error) {
	unsynced := neverSynced(sessions)
	tty := interactive()
	var failed error
	if len(unsynced) > 0 && tty {
		var err error
		if sessions, failed, err = syncNeverSynced(ctx, sessions); err != nil {
			return nil, err
		}
	}
	var synced []awsconfig.SSOSession
	for _, s := range sessions {
		if s.Synced != "" {
			synced = append(synced, s)
		}
	}
	switch {
	case len(synced) > 0:
		if !tty {
			for _, s := range unsynced {
				reportNotSynced(s)
			}
		}
		return synced, nil
	case failed != nil:
		return nil, failed
	case tty:
		return nil, noneSynced(sessions)
	case len(unsynced) == 1:
		return nil, notSynced(unsynced[0])
	default:
		return nil, fmt.Errorf("sessions %s have not been synced — run `aws-use sync`", strings.Join(sessionNames(unsynced), ", "))
	}
}

// syncNeverSynced syncs, in one sync, the sessions never synced, except those
// whose sign-in was declined earlier and their portal kept (aws_use_declined):
// it asks nothing about those, and names each on stderr with the command that
// syncs it. It returns the sessions as the sync left them, and the sync's error.
func syncNeverSynced(ctx context.Context, sessions []awsconfig.SSOSession) (_ []awsconfig.SSOSession, failed, err error) {
	var toSync []awsconfig.SSOSession
	for _, s := range neverSynced(sessions) {
		if s.Declined != "" {
			fmt.Fprintf(os.Stderr, "%s: skipped (sign-in declined earlier; run `aws-use sync %s`)\n", s.Name, s.Name)
		} else {
			toSync = append(toSync, s)
		}
	}
	if len(toSync) == 0 {
		return sessions, nil, nil
	}
	failed = syncSessions(ctx, toSync)
	// The sync stamped each session it synced or declined, and may have removed
	// a declined one, so the sessions read before it are stale.
	sessions, err = awsconfig.SSOSessions()
	return sessions, failed, err
}

// noneSynced is the error when a sync on a terminal left no session synced: it
// names the command that syncs each session left, or else, when the sync
// removed every portal, how to add one.
func noneSynced(sessions []awsconfig.SSOSession) error {
	if len(sessions) == 0 {
		return noPortals()
	}
	cmds := make([]string, len(sessions))
	for i, s := range sessions {
		cmds[i] = fmt.Sprintf("`aws-use sync %s`", s.Name)
	}
	return fmt.Errorf("no session was synced — run %s", strings.Join(cmds, " or "))
}

// neverSynced returns the sessions `aws-use sync` has never synced.
func neverSynced(sessions []awsconfig.SSOSession) []awsconfig.SSOSession {
	var out []awsconfig.SSOSession
	for _, s := range sessions {
		if s.Synced == "" {
			out = append(out, s)
		}
	}
	return out
}

// reportNotSynced names on stderr a session left out because it was never
// synced, with the command that syncs it.
func reportNotSynced(s awsconfig.SSOSession) {
	fmt.Fprintf(os.Stderr, "%s: not synced (run `aws-use sync %s`)\n", s.Name, s.Name)
}

func sessionNames(sessions []awsconfig.SSOSession) []string {
	names := make([]string, len(sessions))
	for i, s := range sessions {
		names[i] = s.Name
	}
	return names
}

// notSynced is the error for a session `aws-use sync` has never synced, whose
// catalog is therefore unknown rather than empty.
func notSynced(s awsconfig.SSOSession) error {
	return fmt.Errorf("session %s has not been synced — run `aws-use sync %s`", s.Name, s.Name)
}

// catalog returns the catalog profiles of the named sessions, in
// awsconfig.SortProfiles order.
func catalog(sessions ...string) ([]awsconfig.Profile, error) {
	all, err := awsconfig.ManagedProfiles()
	if err != nil {
		return nil, err
	}
	var out []awsconfig.Profile
	for _, p := range all {
		if slices.Contains(sessions, p.SSOSession) {
			out = append(out, p)
		}
	}
	return out, nil
}

// roleFields is what a query is matched against for each role: account name,
// account ID and role name, and the session too when withSession. A caller sets
// it when more than one session is configured: with one, a word equal to its
// name would match every role exactly, and none could be unambiguous.
func roleFields(roles []awsconfig.Profile, withSession bool) [][]string {
	fields := make([][]string, len(roles))
	for i, r := range roles {
		fields[i] = []string{r.AccountName, r.AccountID, r.RoleName}
		if withSession {
			fields[i] = append(fields[i], r.SSOSession)
		}
	}
	return fields
}

// now is the clock frecency and sync ages are measured with, swapped out by
// tests.
var now = time.Now

// orderRoles puts roles in the order the picker shows before anything is
// typed: the active AWS_PROFILE first, then by frecency, highest first, and
// otherwise in the order given. match.Rank sorts stably, so with a query this
// order decides only among results of equal tier and score.
func orderRoles(roles []awsconfig.Profile) {
	h, at := usage.Load(), now()
	slices.SortStableFunc(roles, func(a, b awsconfig.Profile) int {
		return cmp.Compare(h.Frecency(useKey(b), at), h.Frecency(useKey(a), at))
	})
	currentFirst(roles)
}

// useKey is the usage key of a catalog profile's role.
func useKey(p awsconfig.Profile) string {
	return usage.Key(p.SSOSession, p.AccountID, p.RoleName)
}

// recordUse counts a use of p's role for frecency. A failed write is reported
// on stderr and goes no further: the history only ranks the picker.
func recordUse(p awsconfig.Profile) {
	if err := usage.Record(useKey(p), now()); err != nil {
		fmt.Fprintf(os.Stderr, "aws-use: could not record the use of %s: %v\n", p.Name, err)
	}
}

// currentFirst moves the profile that is the active AWS_PROFILE to the front,
// keeping the rest in order.
func currentFirst(roles []awsconfig.Profile) {
	active := os.Getenv("AWS_PROFILE")
	if active == "" {
		return
	}
	for i, r := range roles {
		if r.Name == active {
			copy(roles[1:i+1], roles[:i])
			roles[0] = r
			return
		}
	}
}

// runLs lists the catalog of every synced session, first syncing the sessions
// never synced, as syncNeverSynced does. A session whose sync fails is left out
// and makes `ls` exit non-zero; one whose sign-in is declined, now or earlier,
// is left out too. Without a terminal it syncs nothing: a session never synced
// is named on stderr, left out, and makes `ls` exit non-zero.
//
// Filter words limit the list to the rows the switch would match, in catalog
// order. A session word lists that session alone, which is synced first if it
// never has been, as ensureSynced does, leaving the other sessions untouched.
// The rest match as match.Rank matches them. Words leaving no row are an
// error, unless a session was left out, whose rows they might have matched;
// the error carries the listed sessions' sync hint, as the switch's does.
//
// After the table, each listed session's last-sync age goes to stderr.
func runLs(ctx context.Context, filter []string) error {
	sessions, err := portals(ctx)
	if err != nil {
		return err
	}
	withSession := len(sessions) > 1
	named, terms, byName := sessionWord(sessions, filter)
	synced := map[string]bool{}
	var listed []awsconfig.SSOSession
	var failed error
	if byName {
		s, err := ensureSynced(ctx, named)
		if err != nil {
			return err
		}
		synced[s.Name] = true
		listed = []awsconfig.SSOSession{s}
	} else {
		unsynced := neverSynced(sessions)
		switch {
		case len(unsynced) == 0:
		case interactive():
			// The sync reports each session's outcome on stderr.
			if sessions, failed, err = syncNeverSynced(ctx, sessions); err != nil {
				return err
			}
		default:
			for _, s := range unsynced {
				reportNotSynced(s)
			}
			failed = fmt.Errorf("left out sessions never synced: %s", strings.Join(sessionNames(unsynced), ", "))
		}
		for _, s := range sessions {
			if s.Synced != "" {
				synced[s.Name] = true
				listed = append(listed, s)
			}
		}
	}

	all, err := awsconfig.ManagedProfiles()
	if err != nil {
		return err
	}
	var rows []awsconfig.Profile
	for _, p := range all {
		if synced[p.SSOSession] {
			rows = append(rows, p)
		}
	}
	if len(filter) > 0 {
		search := strings.Join(terms, " ")
		var keep []int
		for _, r := range match.Rank(roleFields(rows, withSession), search) {
			keep = append(keep, r.Index)
		}
		slices.Sort(keep)
		matched := make([]awsconfig.Profile, len(keep))
		for i, k := range keep {
			matched[i] = rows[k]
		}
		rows = matched
		if len(rows) == 0 {
			if failed != nil {
				return failed
			}
			hint := newSyncHint(listed, len(sessions), now())
			return hint.under(fmt.Sprintf("no account/role matches %q", strings.Join(filter, " ")))
		}
	}

	active := os.Getenv("AWS_PROFILE")
	layout := newRowLayout(rows...)
	if len(rows) > 0 {
		fmt.Print(layout.header())
	}
	for _, r := range rows {
		fmt.Print(layout.line(active != "" && r.Name == active, r))
	}
	// On stderr, so the table stays the whole of stdout.
	at := now()
	for _, s := range listed {
		if age, ok := syncAge(s.Synced, at); ok {
			fmt.Fprintf(os.Stderr, "%s: synced %s\n", s.Name, age)
		}
	}
	return failed
}

func runCurrent() error {
	profile := os.Getenv("AWS_PROFILE")
	if profile == "" {
		fmt.Fprintln(os.Stderr, "AWS_PROFILE is not set")
		return nil
	}
	info, ok := awsconfig.ProfileInfo(profile)
	if !ok {
		fmt.Println(profile) // not an SSO profile we can describe
		return nil
	}
	layout := newRowLayout(info)
	fmt.Print(layout.header())
	fmt.Print(layout.line(true, info))
	return nil
}

// spin runs fn while animating a spinner on stderr, so a slow network doesn't
// look like a hang. It renders only when stderr is a terminal (piped/scripted
// output stays clean) and never touches stdout, which the shell hook captures.
func spin(title string, fn func() error) error {
	if !isatty.IsTerminal(os.Stderr.Fd()) {
		return fn()
	}
	done := make(chan error, 1)
	go func() { done <- fn() }()

	frames := []rune{'⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for i := 0; ; i++ {
		select {
		case err := <-done:
			fmt.Fprint(os.Stderr, "\r\033[K") // clear the spinner line
			return err
		case <-ticker.C:
			fmt.Fprintf(os.Stderr, "\r%c %s", frames[i%len(frames)], title)
		}
	}
}

// rowLayout is the column layout shared by `ls`, `current`, the switch
// confirmation and `console`: marker, session, account, role, note. The session
// and account columns are as wide as the longest value in the rows shown, so a
// long name widens its column rather than pushing the rest out of line.
type rowLayout struct{ session, account int }

// newRowLayout sizes the columns to fit rows and the header words.
func newRowLayout(rows ...awsconfig.Profile) rowLayout {
	l := rowLayout{session: len("SESSION"), account: len("ACCOUNT")}
	for _, r := range rows {
		l.session = max(l.session, lipgloss.Width(r.SSOSession))
		l.account = max(l.account, lipgloss.Width(accountCell(r.AccountName, r.AccountID)))
	}
	return l
}

func (l rowLayout) format(marker, session, account, role, note string) string {
	return marker + " " + padRight(session, l.session) + "  " + padRight(account, l.account) + "  " + role + note + "\n"
}

// padRight pads s with spaces to width terminal cells. fmt's %-*s pads by
// rune, which misaligns names holding wide characters such as CJK.
func padRight(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-lipgloss.Width(s)))
}

// header is the column header printed above the rows.
func (l rowLayout) header() string {
	return l.format(" ", "SESSION", "ACCOUNT", "ROLE", "")
}

// accountCell combines the account name and id into one column — "name (id)", or
// just "id" when the name isn't known (a profile aws-use doesn't manage).
func accountCell(name, id string) string {
	if name == "" {
		return id
	}
	return name + " (" + id + ")"
}

// expiryNote renders the parenthetical sign-in status of a profile's session.
func expiryNote(p awsconfig.Profile) string {
	if p.Credential != "" {
		return credsdNote(p.Credential)
	}
	switch exp, present := sso.TokenExpiry(p.SSOSession); {
	case !present:
		return "  (not logged in)"
	case time.Now().After(exp):
		return "  (expired)"
	default:
		return "  (expires in " + humanDuration(time.Until(exp)) + ")"
	}
}

// line renders one account/role row. The active row gets a "*" marker and an
// expiry note.
func (l rowLayout) line(active bool, p awsconfig.Profile) string {
	marker, note := " ", ""
	if active {
		marker, note = "*", expiryNote(p)
	}
	return l.format(marker, p.SSOSession, accountCell(p.AccountName, p.AccountID), p.RoleName, note)
}

// humanDuration renders a positive duration as e.g. "3h42m" or "42m" (or "<1m"),
// rounded to the minute.
func humanDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm", m)
	default:
		return "<1m"
	}
}

// completeFilter offers shell completions for the filter words: the words of
// the account and role names in the configured sessions' synced catalog, plus
// SSO session names. It reads only ~/.aws/config (no network), so completion
// stays instant.
//
// A name is offered word by word ("Acme Production" as "Acme" and
// "Production"), since the switch splits its query into words anyway and a
// candidate holding a space does not survive bash's completion. Only the names
// of roles matching the words already typed are offered, matched the way the
// switch matches them, and a word already typed is not offered again. Every
// word matches the typed prefix ignoring case (completeWord).
//
// Session names are offered only until one is chosen, and only with more than
// one session, the same rule sessionWord applies to a query: with a single
// session there's nothing to narrow, and once a prior word names a session the
// rest filter accounts/roles within it. After other words, only the sessions
// holding a matching role are offered.
func completeFilter(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	seen := map[string]bool{}
	for _, a := range args {
		seen[strings.ToLower(a)] = true
	}
	offer := func(word string) {
		if c, ok := completeWord(word, toComplete); ok && !seen[strings.ToLower(c)] {
			seen[strings.ToLower(c)] = true
			out = append(out, c)
		}
	}
	scope := sessions
	named, terms, chosen := sessionWord(sessions, args)
	if chosen {
		scope = []awsconfig.SSOSession{named}
	}
	roles, err := catalog(sessionNames(scope)...)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	results := match.Rank(roleFields(roles, len(sessions) > 1), strings.Join(terms, " "))
	if !chosen && len(sessions) > 1 {
		for _, s := range sessions {
			holds := func(r match.Result) bool { return roles[r.Index].SSOSession == s.Name }
			if c, ok := completeWord(s.Name, toComplete); ok && !seen[strings.ToLower(c)] && (len(terms) == 0 || slices.ContainsFunc(results, holds)) {
				seen[strings.ToLower(c)] = true
				out = append(out, c)
			}
		}
	}
	for _, r := range results {
		p := roles[r.Index]
		for _, w := range append(strings.Fields(p.AccountName), strings.Fields(p.RoleName)...) {
			offer(w)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeWord reports whether name starts with toComplete, ignoring case, and
// if so returns name with toComplete's own spelling of that prefix. Cobra's
// bash script filters candidates against the typed word case-sensitively, so a
// candidate must start with toComplete exactly; every command reading these
// words ignores case, so the changed case is harmless.
func completeWord(name, toComplete string) (string, bool) {
	n := len(toComplete)
	if name == "" || len(name) < n || !strings.EqualFold(name[:n], toComplete) {
		return "", false
	}
	return toComplete + name[n:], true
}

var slugRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(s, "-"), "-")
}

func profileName(s awsconfig.SSOSession, ar sso.AccountRole) string {
	tmpl := os.Getenv("AWS_USE_PROFILE_TEMPLATE")
	if tmpl == "" {
		tmpl = defaultProfileTemplate
	}
	r := strings.NewReplacer(
		"{session}", s.Name,
		"{account}", ar.AccountName,
		"{role}", ar.RoleName,
	)
	// Slug the whole assembled name, not just the substituted tokens, so a
	// custom template's own characters can't carry shell metacharacters into
	// the `export AWS_PROFILE=…` line the shell hook evals.
	return slug(r.Replace(tmpl))
}
