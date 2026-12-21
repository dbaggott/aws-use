package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ssoapi "github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/charmbracelet/huh"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
)

// picked is one pickRole call a test saw: the profiles offered, the search and
// whether sessions are matched.
type picked struct {
	names       []string
	search      string
	withSession bool
	hint        syncHint
}

// stubPicker replaces pickRole: it records each call and chooses the profile
// named choose, or cancels when choose is empty.
func stubPicker(t *testing.T, choose string) *[]picked {
	t.Helper()
	old := pickRole
	t.Cleanup(func() { pickRole = old })
	var seen []picked
	pickRole = func(roles []awsconfig.Profile, search string, withSession bool, hint syncHint) (awsconfig.Profile, error) {
		c := picked{search: search, withSession: withSession, hint: hint}
		for _, r := range roles {
			c.names = append(c.names, r.Name)
		}
		seen = append(seen, c)
		for _, r := range roles {
			if r.Name == choose {
				return r, nil
			}
		}
		return awsconfig.Profile{}, huh.ErrUserAborted
	}
	return &seen
}

// countLogins replaces login with one that succeeds, and counts its calls.
func countLogins(t *testing.T) *int {
	t.Helper()
	n := 0
	login = func(context.Context, string, string, string, []string) (string, error) { n++; return "fresh", nil }
	return &n
}

func TestSwitchMakesOneSSOCall(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if tr.listAccounts != 0 || tr.listRoles != 0 || tr.roleChecks != 1 {
		t.Errorf("made %d ListAccounts, %d discovery ListAccountRoles and %d role-check ListAccountRoles calls, want only 1 role check",
			tr.listAccounts, tr.listRoles, tr.roleChecks)
	}
	in := acmeAPI.checks[0]
	if aws.ToString(in.AccessToken) != "token" || aws.ToString(in.AccountId) != "111111111111" {
		t.Errorf("checked %+v", in)
	}
}

func TestSwitchChecksTheProfileBlock(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	interactive = func() bool { return true }
	// The picker hands back a row whose IDs differ from its block's.
	old := pickRole
	t.Cleanup(func() { pickRole = old })
	pickRole = func([]awsconfig.Profile, string, bool, syncHint) (awsconfig.Profile, error) {
		return awsconfig.Profile{Name: "acme-prod-Admin", SSOSession: "acme", AccountID: "999999999999", RoleName: "Other"}, nil
	}
	out, stderr, err := capture(t, use("acme", "prod"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if in := acmeAPI.checks[0]; aws.ToString(in.AccountId) != "111111111111" {
		t.Errorf("checked account %s, want the block's 111111111111", aws.ToString(in.AccountId))
	}
	// Looking for the row's role, Other, would have found it gone and re-synced.
	if tr.roleChecks != 1 || tr.listAccounts != 0 {
		t.Errorf("%d checks, %d re-syncs; want 1 and 0, the block's Admin found", tr.roleChecks, tr.listAccounts)
	}
}

func TestSwitchToAGoneRole(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	interactive = func() bool { return true }
	acmeAPI.revoke("111111111111", "ReadOnly")
	seen := stubPicker(t, "acme-prod-Admin")

	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if !strings.Contains(stderr, "aws-use: ReadOnly in acme-prod (111111111111) is no longer assigned to you; re-syncing acme") {
		t.Errorf("stderr doesn't say the role is gone:\n%s", stderr)
	}
	if !strings.Contains(stderr, "removed  acme-prod-ReadOnly") {
		t.Errorf("stderr doesn't report the re-sync:\n%s", stderr)
	}
	if _, ok := awsconfig.ProfileInfo("acme-prod-ReadOnly"); ok {
		t.Error("the gone role's block is still there")
	}
	if len(*seen) != 1 || (*seen)[0].search != "prod readonly" || strings.Join((*seen)[0].names, ",") != "acme-prod-Admin" {
		t.Errorf("picker calls %+v", *seen)
	}
	if tr.listAccounts != 1 {
		t.Errorf("re-synced %d sessions, want acme only", tr.listAccounts)
	}
	// The reopened picker's choice comes from a fresh catalog: no second check.
	if tr.roleChecks != 1 {
		t.Errorf("%d checks, want 1", tr.roleChecks)
	}
}

func TestSwitchToARefusedRoleStillListed(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	// The check's listing omits the role, but the re-sync's still lists it.
	acmeAPI.check = func(*stubSSO, *ssoapi.ListAccountRolesInput) ([]string, error) { return []string{"Admin"}, nil }
	seen := stubPicker(t, "acme-prod-Admin")

	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err == nil || !strings.Contains(err.Error(), "ReadOnly in acme-prod (111111111111) is still in the catalog after re-syncing acme") || out != "" {
		t.Errorf("switch: %q, %v\n%s", out, err, stderr)
	}
	if len(*seen) != 0 {
		t.Errorf("a picker opened: %+v", *seen)
	}
}

func TestSwitchToALostAccount(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	// Every role in the account is gone, and the portal refuses its listing.
	acmeAPI.revoke("111111111111", "Admin")
	acmeAPI.revoke("111111111111", "ReadOnly")
	acmeAPI.check = checkAnswers(errAccountGone)
	seen := stubPicker(t, "")

	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err == nil || !strings.Contains(err.Error(), "no account/role left in acme") || out != "" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if !strings.Contains(stderr, "aws-use: ReadOnly in acme-prod (111111111111) is no longer assigned to you; re-syncing acme") {
		t.Errorf("stderr doesn't say the role is gone:\n%s", stderr)
	}
	if tr.roleChecks != 1 || tr.listAccounts != 1 {
		t.Errorf("%d checks, %d re-syncs; want 1 and 1", tr.roleChecks, tr.listAccounts)
	}
	if len(*seen) != 0 {
		t.Errorf("a picker opened on a session left with no role: %+v", *seen)
	}
}

func TestSwitchToAGoneRoleCancelled(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	interactive = func() bool { return true }
	acmeAPI.revoke("111111111111", "ReadOnly")
	stubPicker(t, "")
	out, _, err := capture(t, use("acme", "prod", "readonly"))
	if !errors.Is(err, huh.ErrUserAborted) || out != "" {
		t.Errorf("cancelled pick: %q, %v", out, err)
	}
}

func TestSwitchToAGoneRoleKeepsAnotherSessionsProfile(t *testing.T) {
	_, betaAPI, _ := syncedAPIs(t)
	// beta loses its role and gains one whose profile name acme's block holds.
	betaAPI.revoke("333333333333", "Admin")
	betaAPI.grant("444444444444", "acme-prod", "ReadOnly")
	seen := stubPicker(t, "")

	out, stderr, err := capture(t, use("beta", "admin"))
	if err == nil || !strings.Contains(err.Error(), "no account/role left in beta") || out != "" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if p := mustProfile(t, "acme-prod-ReadOnly"); p.SSOSession != "acme" || p.AccountID != "111111111111" {
		t.Errorf("acme's block was rewritten: %+v", p)
	}
	if !strings.Contains(stderr, "skipped beta acme-prod (444444444444) ReadOnly: profile acme-prod-ReadOnly already belongs to acme acme-prod (111111111111) ReadOnly") {
		t.Errorf("no collision warning:\n%s", stderr)
	}
	if len(*seen) != 0 {
		t.Errorf("a picker opened on a session left with no role: %+v", *seen)
	}
}

func TestSwitchToAGoneRoleWhenTheResyncFails(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	acmeAPI.revoke("111111111111", "ReadOnly")
	acmeAPI.fail = errors.New("throttled")
	seen := stubPicker(t, "acme-prod-Admin")

	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err == nil || !strings.Contains(err.Error(), "sync failed for acme") || out != "" {
		t.Errorf("switch: %q, %v\n%s", out, err, stderr)
	}
	if len(*seen) != 0 {
		t.Errorf("a picker opened: %+v", *seen)
	}
}

func TestSwitchWithARefusedToken(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []error
		warns   bool
	}{
		"once":  {[]error{errTokenRefused}, false},
		"twice": {[]error{errTokenRefused, errTokenRefused}, true},
	} {
		t.Run(name, func(t *testing.T) {
			acmeAPI, _, tr := syncedAPIs(t)
			acmeAPI.check = checkAnswers(tc.answers...)
			logins := countLogins(t)

			out, stderr, err := capture(t, use("acme", "prod", "readonly"))
			if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
				t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
			}
			if *logins != 1 || tr.roleChecks != 2 || tr.listAccounts != 0 {
				t.Errorf("%d logins, %d checks, %d discoveries; want 1, 2 and 0", *logins, tr.roleChecks, tr.listAccounts)
			}
			if aws.ToString(acmeAPI.checks[1].AccessToken) != "fresh" {
				t.Errorf("the second check used token %q", aws.ToString(acmeAPI.checks[1].AccessToken))
			}
			if warned := strings.Contains(stderr, "could not check ReadOnly"); warned != tc.warns {
				t.Errorf("warned %v, want %v:\n%s", warned, tc.warns, stderr)
			}
			if !strings.Contains(stderr, "acme: AWS rejected the SSO token\n") {
				t.Errorf("stderr doesn't say the token was rejected:\n%s", stderr)
			}
		})
	}
}

func TestSwitchWhenTheCheckFails(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	acmeAPI.check = checkAnswers(&ssotypes.TooManyRequestsException{Message: aws.String("Rate exceeded")})
	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if !strings.Contains(stderr, "aws-use: could not check ReadOnly in acme-prod (111111111111)") ||
		!strings.Contains(stderr, "switching anyway") {
		t.Errorf("no warning:\n%s", stderr)
	}
	if tr.listAccounts != 0 {
		t.Error("a failed check re-synced")
	}
}

func TestSwitchWhenTheSignInFails(t *testing.T) {
	acmeAPI, _, tr := syncedAPIs(t)
	acmeAPI.check = checkAnswers(errTokenRefused)
	n := 0
	login = func(context.Context, string, string, string, []string) (string, error) {
		n++
		return "", errors.New("sign-in declined")
	}

	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if n != 1 || tr.roleChecks != 1 || !strings.Contains(stderr, "could not check ReadOnly") {
		t.Errorf("%d logins, %d checks; stderr:\n%s", n, tr.roleChecks, stderr)
	}
}

func TestSwitchWhenTheCheckHangs(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	old := roleCheckTimeout
	roleCheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { roleCheckTimeout = old })
	acmeAPI.hang = true
	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" ||
		!strings.Contains(stderr, "deadline exceeded") || !strings.Contains(stderr, "switching anyway") {
		t.Errorf("switch: %q, %v\n%s", out, err, stderr)
	}
}

func TestConsoleChecksOnlyWithASilentToken(t *testing.T) {
	for name, tc := range map[string]struct {
		src    sso.TokenSource
		checks int
	}{
		"expired":     {sso.NoToken, 0},
		"cached":      {sso.Cached, 1},
		"refreshed":   {sso.Refreshed, 1},
		"unrenewable": {sso.Unrenewable, 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, tr := syncedAPIs(t)
			silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) {
				if tc.src == sso.NoToken {
					return "", sso.NoToken
				}
				return "token", tc.src
			}
			// stubAWS fails the test on a browser sign-in.
			out, stderr, err := capture(t, consoleCmd("beta", "prod"))
			if err != nil || !strings.Contains(out, "333333333333") {
				t.Fatalf("console: %q, %v\n%s", out, err, stderr)
			}
			if tr.roleChecks != tc.checks {
				t.Errorf("%d checks, want %d", tr.roleChecks, tc.checks)
			}
			if strings.Contains(stderr, "SSO") {
				t.Errorf("stderr reports on the SSO session:\n%s", stderr)
			}
		})
	}
}

func TestConsoleOnAGoneRole(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	interactive = func() bool { return true }
	acmeAPI.revoke("111111111111", "ReadOnly")
	seen := stubPicker(t, "acme-prod-Admin")
	t.Setenv("AWS_PROFILE", "acme-prod-ReadOnly")

	out, stderr, err := capture(t, consoleCmd())
	if err != nil || !strings.Contains(out, "role_name=Admin") {
		t.Fatalf("console: %q, %v\n%s", out, err, stderr)
	}
	if !strings.Contains(stderr, "no longer assigned to you") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if _, ok := awsconfig.ProfileInfo("acme-prod-ReadOnly"); ok {
		t.Error("the gone role's block is still there")
	}
	if len(*seen) != 1 || (*seen)[0].search != "" {
		t.Errorf("picker calls %+v", *seen)
	}
}

func TestSearchMatchingNothing(t *testing.T) {
	for name, cmd := range map[string]func() error{"switch": use("prdo"), "console": consoleCmd("prdo")} {
		t.Run(name, func(t *testing.T) {
			t.Run("terminal", func(t *testing.T) {
				syncedAPIs(t)
				interactive = func() bool { return true }
				seen := stubPicker(t, "acme-prod-Admin")
				if _, stderr, err := capture(t, cmd); err != nil {
					t.Fatalf("%v\n%s", err, stderr)
				}
				if len(*seen) != 1 || (*seen)[0].search != "prdo" || len((*seen)[0].names) != 3 {
					t.Errorf("picker calls %+v, want one with every role and the search typed", *seen)
				}
			})
			t.Run("no terminal", func(t *testing.T) {
				syncedAPIs(t)
				seen := stubPicker(t, "acme-prod-Admin")
				_, _, err := capture(t, cmd)
				if err == nil || !strings.Contains(err.Error(), `matches "prdo"`) {
					t.Errorf("err %v, want no match", err)
				}
				if len(*seen) != 0 {
					t.Errorf("a picker opened: %+v", *seen)
				}
			})
		})
	}
}

// noPicker replaces pickRole with one that fails the test if called.
func noPicker(t *testing.T) {
	t.Helper()
	old := pickRole
	t.Cleanup(func() { pickRole = old })
	pickRole = func(_ []awsconfig.Profile, search string, _ bool, _ syncHint) (awsconfig.Profile, error) {
		t.Errorf("a picker opened on %q without a terminal", search)
		return awsconfig.Profile{}, huh.ErrUserAborted
	}
}

func TestSearchMatchingSeveralWithoutATerminal(t *testing.T) {
	for name, tc := range map[string]struct {
		words []string
		want  string
	}{
		"tie": {[]string{"admin"},
			`"admin" matches 2 account/roles; add words to pick one:` + "\n  acme-prod-Admin\n  beta-prod-Admin"},
		// "apd" abbreviates acme-prod, which has two roles.
		"abbreviation": {[]string{"apd"},
			`"apd" matches 2 account/roles; add words to pick one:` + "\n  acme-prod-Admin\n  acme-prod-ReadOnly"},
	} {
		for cmdName, cmd := range map[string]func() error{"switch": use(tc.words...), "console": consoleCmd(tc.words...)} {
			t.Run(name+"/"+cmdName, func(t *testing.T) {
				syncedAPIs(t)
				noPicker(t)
				out, _, err := capture(t, cmd)
				if err == nil || err.Error() != tc.want || out != "" {
					t.Errorf("%q, %v\nwant error:\n%s", out, err, tc.want)
				}
			})
		}
	}
}

func TestSearchMatchingManyWithoutATerminal(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, _, _ := stubAWS(t)
	var roles []string
	for i := range 12 {
		roles = append(roles, fmt.Sprintf("Role%02d", i))
	}
	acmeAPI.grant("111111111111", "acme-prod", roles...)
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	noPicker(t)
	_, _, err := capture(t, use("prod"))
	want := `"prod" matches 12 account/roles; add words to pick one:`
	for _, r := range roles[:10] {
		want += "\n  acme-prod-" + r
	}
	want += "\n  … and 2 more"
	if err == nil || err.Error() != want {
		t.Errorf("err %v\nwant:\n%s", err, want)
	}
}

func TestNoWordsWithoutATerminal(t *testing.T) {
	syncedAPIs(t)
	noPicker(t)
	out, _, err := capture(t, use())
	if err == nil || err.Error() != "choosing an account/role needs a terminal; pass words that name one" || out != "" {
		t.Errorf("switch: %q, %v", out, err)
	}
}

func TestSearchNamingOneWithoutATerminal(t *testing.T) {
	syncedAPIs(t)
	noPicker(t)
	out, stderr, err := capture(t, use("acme", "prod", "readonly"))
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Errorf("switch: %q, %v\n%s", out, err, stderr)
	}
}

func TestGoneRoleWithoutATerminal(t *testing.T) {
	for name, cmd := range map[string]func() error{"switch": use("acme", "prod", "readonly"), "console": consoleCmd("acme", "prod", "readonly")} {
		t.Run(name, func(t *testing.T) {
			acmeAPI, _, tr := syncedAPIs(t)
			acmeAPI.revoke("111111111111", "ReadOnly")
			noPicker(t)
			out, stderr, err := capture(t, cmd)
			want := "ReadOnly in acme-prod (111111111111) is no longer assigned to you; run aws-use in a terminal to pick another"
			if err == nil || err.Error() != want || out != "" {
				t.Errorf("%q, %v, want error %q\n%s", out, err, want, stderr)
			}
			if !strings.Contains(stderr, "aws-use: ReadOnly in acme-prod (111111111111) is no longer assigned to you; re-syncing acme") {
				t.Errorf("stderr doesn't say the role is gone:\n%s", stderr)
			}
			if _, ok := awsconfig.ProfileInfo("acme-prod-ReadOnly"); ok || tr.listAccounts != 1 {
				t.Errorf("re-synced %d sessions, gone role's block removed %v; want acme re-synced", tr.listAccounts, !ok)
			}
		})
	}
}

func TestSessionWithNoRoles(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	interactive = func() bool { return true }
	seen := stubPicker(t, "")
	_, _, err := capture(t, use("beta"))
	if err == nil || !strings.Contains(err.Error(), "no account/role in beta") {
		t.Errorf("err %v, want no account/role", err)
	}
	if len(*seen) != 0 {
		t.Errorf("a picker opened: %+v", *seen)
	}
}
