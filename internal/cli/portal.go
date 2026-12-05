package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/huh"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/region"
	"github.com/dbaggott/aws-use/internal/sso"
)

// noPortals is the error when no [sso-session] block is configured and none
// can be added here.
func noPortals() error {
	return fmt.Errorf("no [sso-session] blocks in %s — run `aws-use sync <start-url>` to add your AWS access portal", awsconfig.Path())
}

// errNoPortalAdded ends a command whose first-use onboarding added no portal:
// its sign-in was declined, so nothing was written.
var errNoPortalAdded = errors.New("no portal added (sign-in declined)")

// portals returns the configured sessions. With none configured it onboards
// first: it asks for an access portal's start URL and adds that portal as
// `aws-use sync <start-url>` does. The result is empty when that sign-in is
// declined. Without a terminal it asks nothing and fails naming the command to
// run.
func portals(ctx context.Context) ([]awsconfig.SSOSession, error) {
	sessions, err := awsconfig.SSOSessions()
	if err != nil || len(sessions) > 0 {
		return sessions, err
	}
	if !interactive() {
		return nil, noPortals()
	}
	fmt.Fprintln(os.Stderr, "aws-use: no AWS access portal is set up yet; add yours to get started.")
	startURL, err := askText("AWS access portal start URL", "", "https://…", validateStartURL)
	if err != nil {
		return nil, err
	}
	if _, err := syncStartURL(ctx, nil, startURL); err != nil {
		return nil, err
	}
	return awsconfig.SSOSessions()
}

// ensureSynced returns s once `sync` has synced it, syncing it first if it
// never has been, so a command can read its catalog. Without a terminal it
// doesn't sync, and fails naming the command to run. A declined sign-in fails
// too, after the sync's offer to remove the portal.
func ensureSynced(ctx context.Context, s awsconfig.SSOSession) (awsconfig.SSOSession, error) {
	if s.Synced != "" {
		return s, nil
	}
	if !interactive() {
		return s, notSynced(s)
	}
	if err := syncSessions(ctx, []awsconfig.SSOSession{s}); err != nil {
		return s, err
	}
	// The sync stamped the session's block, or else skipped it and may have
	// removed it, so the copy read before it is stale either way.
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		return s, err
	}
	for _, r := range sessions {
		if r.Name == s.Name && r.Synced != "" {
			return r, nil
		}
	}
	return s, fmt.Errorf("%s was not synced (sign-in declined)", s.Name)
}

// syncStartURL syncs the session whose start URL is startURL, or else adds the
// portal: it asks for the portal's SSO region, the default region for its new
// profiles and a name for its session, and syncs the new session, which writes
// its [sso-session] block only with a successful sync. It returns the session's
// name.
func syncStartURL(ctx context.Context, sessions []awsconfig.SSOSession, startURL string) (string, error) {
	startURL, err := sso.NormalizeStartURL(startURL)
	if err != nil {
		return "", err
	}
	for _, s := range sessions {
		if sso.SameStartURL(s.StartURL, startURL) {
			return s.Name, syncSessions(ctx, []awsconfig.SSOSession{s})
		}
	}
	if !interactive() {
		return "", fmt.Errorf("adding the portal %s asks for its SSO region, a default region and a session name, so run `aws-use sync %s` in a terminal", startURL, startURL)
	}
	u, _ := url.Parse(startURL) // NormalizeStartURL built it
	reg, err := askText("SSO region", portalRegion(u), "us-east-1", validateRegion)
	if err != nil {
		return "", err
	}
	defaultRegion, err := askText("Default region for new profiles", reg, "us-east-1", validateDefaultRegion)
	if err != nil {
		return "", err
	}
	name, err := askText("Session name", sessionName(u), "", func(n string) error { return validateSessionName(n, sessions) })
	if err != nil {
		return "", err
	}
	return name, addPortal(ctx, awsconfig.SSOSession{Name: name, StartURL: startURL, Region: reg, DefaultRegion: defaultRegion})
}

// askText asks for one line of text on stderr, starting from value and showing
// placeholder while it is empty, until validate accepts the trimmed answer.
// Swapped out by tests.
var askText = func(title, value, placeholder string, validate func(string) error) (string, error) {
	return runTextForm(textForm(title, &value, placeholder, validate), &value)
}

// runTextForm runs form, a textForm writing to value, and returns the trimmed
// answer once it is submitted.
func runTextForm(form *huh.Form, value *string) (string, error) {
	if err := form.Run(); err != nil {
		return "", err
	}
	// An accessible form runs without bubbletea and never sets State. A
	// bubbletea one that quit without a submit, on SIGTERM, still holds the
	// prefilled value: not the user's answer, nor the user's cancel.
	if !accessibleTerm() && form.State != huh.StateCompleted {
		return "", errors.New("prompt: terminated")
	}
	return strings.TrimSpace(*value), nil
}

// textForm is askText's form, writing the answer to value. Esc cancels it as
// Ctrl-C does, the way Esc cancels the picker: Run returns huh.ErrUserAborted.
func textForm(title string, value *string, placeholder string, validate func(string) error) *huh.Form {
	field := huh.NewInput().Title(title).Value(value).Placeholder(placeholder).
		Validate(func(s string) error { return validate(strings.TrimSpace(s)) })
	km := huh.NewDefaultKeyMap()
	km.Quit = key.NewBinding(key.WithKeys("ctrl+c", "esc"))
	return huh.NewForm(huh.NewGroup(field)).WithKeyMap(km).WithOutput(os.Stderr).WithShowHelp(false).
		WithAccessible(accessibleTerm())
}

// accessibleTerm reports whether prompts run in huh's accessible mode, which
// reads plain lines: on a terminal that can't draw bubbletea's UI, the case
// huh itself switches to that mode for.
func accessibleTerm() bool {
	return os.Getenv("TERM") == "dumb"
}

func validateStartURL(s string) error {
	_, err := sso.NormalizeStartURL(s)
	return err
}

// portalHostRe is the host of a start URL that names its region:
// <id>.portal.<region>.app.aws.
var portalHostRe = regexp.MustCompile(`^[^.]+\.portal\.([a-z0-9-]+)\.app\.aws$`)

// portalRegion is the SSO region a start URL's host names, or "" when it names
// none, as an awsapps.com host does.
func portalRegion(u *url.URL) string {
	if m := portalHostRe.FindStringSubmatch(strings.ToLower(u.Hostname())); m != nil {
		return m[1]
	}
	return ""
}

func validateRegion(s string) error {
	if s == "" {
		return errors.New("enter the portal's SSO region")
	}
	return region.Validate(s)
}

func validateDefaultRegion(s string) error {
	if s == "" {
		return errors.New("enter the region new profiles get")
	}
	return region.Validate(s)
}

// sessionName is the default session name for a portal: the first label of
// its start URL's host.
func sessionName(u *url.URL) string {
	label, _, _ := strings.Cut(u.Hostname(), ".")
	return slug(label)
}

// sessionNameRe is a session name that is safe in a profile name, where the
// default AWS_USE_PROFILE_TEMPLATE puts it, and that can't be read as a flag.
var sessionNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validateSessionName accepts a name no configured session has and no command
// takes, ignoring case, as sessions are matched.
func validateSessionName(name string, sessions []awsconfig.SSOSession) error {
	if !sessionNameRe.MatchString(name) {
		return errors.New("start with a letter or digit, and use only letters, digits, '.', '_' and '-'")
	}
	if commandWords()[strings.ToLower(name)] {
		return fmt.Errorf("%s is taken by the command `aws-use %s`; choose another name", name, strings.ToLower(name))
	}
	for _, s := range sessions {
		if strings.EqualFold(s.Name, name) {
			return fmt.Errorf("session %s already exists, for %s; choose another name", s.Name, s.StartURL)
		}
	}
	return nil
}
