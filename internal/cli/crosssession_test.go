package cli

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
)

// tokensFor replaces acquireToken with one that records the session of each
// call.
func tokensFor(t *testing.T) *[]string {
	t.Helper()
	var sessions []string
	acquireToken = func(_ context.Context, session, _, _ string, _ func() (string, error)) (string, error) {
		sessions = append(sessions, session)
		return "token", nil
	}
	return &sessions
}

func TestSwitchListsEverySession(t *testing.T) {
	acmeAPI, betaAPI, tr := syncedAPIs(t)
	interactive = func() bool { return true }
	// Listing needs no token: only the chosen role's session gets one.
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		t.Errorf("asked %s for a token before the pick", session)
		return "", sso.NoToken
	}
	tokens := tokensFor(t)
	seen := stubPicker(t, "beta-prod-Admin")

	out, stderr, err := capture(t, use())
	if err != nil || out != "export AWS_PROFILE=beta-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	want := []string{"acme-prod-Admin", "acme-prod-ReadOnly", "beta-prod-Admin"}
	if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, want) {
		t.Errorf("picker calls %+v, want one with %v", *seen, want)
	}
	if !reflect.DeepEqual(*tokens, []string{"beta"}) {
		t.Errorf("tokens for %v, want beta only", *tokens)
	}
	if len(acmeAPI.checks) != 0 || len(betaAPI.checks) != 1 || tr.listAccounts != 0 {
		t.Errorf("%d acme checks, %d beta checks, %d discoveries; want 0, 1 and 0",
			len(acmeAPI.checks), len(betaAPI.checks), tr.listAccounts)
	}
}

func TestSwitchWordsAcrossSessions(t *testing.T) {
	syncedAPIs(t)
	interactive = func() bool { return true }
	seen := stubPicker(t, "")
	if _, _, err := capture(t, use("prod")); err == nil {
		t.Error("cancelled picker: no error")
	}
	want := []string{"acme-prod-Admin", "acme-prod-ReadOnly", "beta-prod-Admin"}
	if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, want) || (*seen)[0].search != "prod" {
		t.Errorf("picker calls %+v, want one with %v", *seen, want)
	}

	// A unique match switches without the picker, whichever session it is in.
	seen = stubPicker(t, "")
	out, stderr, err := capture(t, use("bet", "admin"))
	if err != nil || out != "export AWS_PROFILE=beta-prod-Admin\n" || len(*seen) != 0 {
		t.Errorf("switch: %q, %v, %d pickers\n%s", out, err, len(*seen), stderr)
	}

	// So does an abbreviation that is the only match: "rdo" for ReadOnly.
	seen = stubPicker(t, "")
	out, stderr, err = capture(t, use("rdo"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" || len(*seen) != 0 {
		t.Errorf("abbreviation: %q, %v, %d pickers\n%s", out, err, len(*seen), stderr)
	}

	// The best of several abbreviations opens the picker: "apd" abbreviates
	// acme-prod, which has two roles.
	seen = stubPicker(t, "")
	if _, _, err := capture(t, use("apd")); err == nil {
		t.Error("cancelled picker: no error")
	}
	if len(*seen) != 1 || (*seen)[0].search != "apd" {
		t.Errorf("picker calls %+v, want one searching %q", *seen, "apd")
	}
}

func TestRoleLabels(t *testing.T) {
	two := []awsconfig.Profile{
		{SSOSession: "acme", AccountName: "acme-prod", AccountID: "111111111111", RoleName: "Admin"},
		{SSOSession: "beta", AccountName: "beta-prod", AccountID: "333333333333", RoleName: "Admin"},
	}
	for i, l := range roleLabels(two, true) {
		if !strings.HasPrefix(l, two[i].SSOSession+" ") {
			t.Errorf("two sessions: row %q doesn't lead with its session", l)
		}
	}
	if l := roleLabels(two[:1], false)[0]; strings.HasPrefix(l, "acme ") || !strings.HasPrefix(l, "acme-prod ") {
		t.Errorf("one session: row %q", l)
	}
}

func TestRoleLabelsAlign(t *testing.T) {
	for _, withSession := range []bool{true, false} {
		labels := roleLabels(alignmentRows, withSession)
		// The role is the last column, so it starts where the rest of the row ends.
		roleAt := func(i int) int {
			return lipgloss.Width(strings.TrimSuffix(labels[i], alignmentRows[i].RoleName))
		}
		for i, l := range labels {
			if roleAt(i) != roleAt(0) {
				t.Errorf("withSession=%v: role column at %d in %q, at %d in %q", withSession, roleAt(i), l, roleAt(0), labels[0])
			}
			if got := columnStart(l, alignmentRows[i].AccountID); got != columnStart(labels[0], alignmentRows[0].AccountID) {
				t.Errorf("withSession=%v: id column at %d in %q", withSession, got, l)
			}
		}
	}
}

func TestSwitchSyncsUnsyncedSessionsFirst(t *testing.T) {
	t.Run("interactive", func(t *testing.T) {
		unsyncedPortals(t)
		prompts(t, map[string][]string{})
		seen := stubPicker(t, "beta-prod-Admin")
		out, stderr, err := capture(t, use())
		if err != nil || out != "export AWS_PROFILE=beta-prod-Admin\n" {
			t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
		}
		if !strings.Contains(stderr, "beta:\n  added    beta-prod-Admin\n") {
			t.Errorf("beta wasn't synced first:\n%s", stderr)
		}
		if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, []string{"acme-prod-Admin", "beta-prod-Admin"}) {
			t.Errorf("picker calls %+v", *seen)
		}
	})
	t.Run("non-interactive", func(t *testing.T) {
		_, _, tr := unsyncedPortals(t)
		tr.listAccounts = 0
		out, stderr, err := capture(t, use())
		if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
			t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
		}
		if !strings.Contains(stderr, "beta: not synced (run `aws-use sync beta`)\n") || tr.listAccounts != 0 {
			t.Errorf("%d discoveries; stderr:\n%s", tr.listAccounts, stderr)
		}
	})
	t.Run("non-interactive, none synced", func(t *testing.T) {
		writeConfig(t, twoPortals)
		stubAWS(t)
		out, _, err := capture(t, use())
		if err == nil || !strings.Contains(err.Error(), "acme, beta have not been synced") || out != "" {
			t.Errorf("switch: %q, %v", out, err)
		}
	})
	t.Run("a failed sync is left out", func(t *testing.T) {
		_, betaAPI, _ := unsyncedPortals(t)
		prompts(t, map[string][]string{})
		betaAPI.fail = errors.New("portal unreachable")
		out, stderr, err := capture(t, use())
		if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
			t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
		}
		if !strings.Contains(stderr, "beta: sync failed: ") {
			t.Errorf("stderr:\n%s", stderr)
		}
	})
	t.Run("a declined sign-in is left out", func(t *testing.T) {
		unsyncedPortals(t)
		prompts(t, map[string][]string{})
		declineBeta(t)
		out, stderr, err := capture(t, use())
		if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" || !strings.Contains(stderr, declinedAndKept("beta")) {
			t.Errorf("switch: %q, %v\n%s", out, err, stderr)
		}
	})
	t.Run("none left after the sync fails", func(t *testing.T) {
		writeConfig(t, twoPortals)
		acmeAPI, betaAPI, _ := stubAWS(t)
		prompts(t, map[string][]string{})
		acmeAPI.fail = errors.New("portal unreachable")
		betaAPI.grant("333333333333", "beta-prod", "Admin")
		declineBeta(t)
		out, _, err := capture(t, use())
		if err == nil || !strings.Contains(err.Error(), "sync failed for acme") || out != "" {
			t.Errorf("switch: %q, %v", out, err)
		}
	})
	t.Run("none left after every sign-in is declined", func(t *testing.T) {
		writeConfig(t, twoPortals)
		stubAWS(t)
		prompts(t, map[string][]string{})
		silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
		answers(t, map[string]bool{"acme: sign-in needed": false, "beta: sign-in needed": false, "Remove portal": false})
		out, stderr, err := capture(t, use())
		if err == nil || err.Error() != "no session was synced — run `aws-use sync acme` or `aws-use sync beta`" || out != "" {
			t.Errorf("switch: %q, %v", out, err)
		}
		if !strings.Contains(stderr, declinedAndKept("acme")) || !strings.Contains(stderr, declinedAndKept("beta")) {
			t.Errorf("stderr:\n%s", stderr)
		}
	})
}

func TestConsoleListsEverySessionWithoutSigningIn(t *testing.T) {
	_, _, tr := syncedAPIs(t)
	interactive = func() bool { return true }
	// beta is logged out; stubAWS fails the test on a browser sign-in.
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		if session == "beta" {
			return "", sso.NoToken
		}
		return "token", sso.Cached
	}
	acquireToken = func(_ context.Context, session, _, _ string, _ func() (string, error)) (string, error) {
		t.Errorf("console acquired a token for %s", session)
		return "", errors.New("no tokens")
	}
	seen := stubPicker(t, "beta-prod-Admin")
	out, stderr, err := capture(t, consoleCmd())
	if err != nil || !strings.Contains(out, "333333333333") {
		t.Fatalf("console: %q, %v\n%s", out, err, stderr)
	}
	if len(*seen) != 1 || len((*seen)[0].names) != 3 {
		t.Errorf("picker calls %+v", *seen)
	}
	if tr.roleChecks != 0 {
		t.Errorf("%d role checks with beta logged out, want 0", tr.roleChecks)
	}
}

func TestGoneRoleRepicksInItsSessionOnly(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	interactive = func() bool { return true }
	acmeAPI.revoke("111111111111", "ReadOnly")
	seen := stubPicker(t, "acme-prod-Admin")

	out, stderr, err := capture(t, use("prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, []string{"acme-prod-Admin"}) || (*seen)[0].search != "prod readonly" {
		t.Errorf("picker calls %+v, want one over acme's remaining role", *seen)
	}
	if tr.listAccounts != 1 {
		t.Errorf("re-synced %d sessions, want acme only", tr.listAccounts)
	}
}

// corpInAcme syncs acme with an account whose name doesn't contain "acme", and
// beta with no roles at all, so a word like "acm" matches only acme's session.
func corpInAcme(t *testing.T) (acmeAPI *stubSSO, tr *tracker) {
	t.Helper()
	writeConfig(t, twoPortals)
	acmeAPI, _, tr = stubAWS(t)
	acmeAPI.grant("111111111111", "corp-prod", "Admin", "ReadOnly")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	return acmeAPI, tr
}

func TestSessionFieldWithOneSessionHoldingRoles(t *testing.T) {
	corpInAcme(t)
	out, stderr, err := capture(t, use("acm", "readonly"))
	if err != nil || out != "export AWS_PROFILE=corp-prod-ReadOnly\n" {
		t.Errorf("switch: %q, %v\n%s", out, err, stderr)
	}
}

func TestGoneRoleRepickMatchesSessions(t *testing.T) {
	acmeAPI, _ := corpInAcme(t)
	interactive = func() bool { return true }
	acmeAPI.revoke("111111111111", "ReadOnly")
	seen := stubPicker(t, "corp-prod-Admin")
	out, stderr, err := capture(t, use("acm", "readonly"))
	if err != nil || out != "export AWS_PROFILE=corp-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	// The search "acm readonly" matched through the session field, so the
	// reopened picker matches sessions too.
	if len(*seen) != 1 || !(*seen)[0].withSession || (*seen)[0].search != "acm readonly" {
		t.Errorf("picker calls %+v", *seen)
	}
}
