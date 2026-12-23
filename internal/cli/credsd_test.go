package cli

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/credsd"
	"github.com/dbaggott/aws-use/internal/credsd/credsdtest"
	"github.com/dbaggott/aws-use/internal/sso"
)

const admin1 = "acme-prod-Admin"

// credsdPortals is syncedAPIs with a fake credsd that knows acme's roles, and
// acme's sign-in in files run out. It records the URLs a browser opened.
func credsdPortals(t *testing.T) (*credsdtest.Daemon, *[]string) {
	t.Helper()
	syncedAPIs(t)
	t.Setenv("AWS_USE_DEVICE_AUTH", "0")
	t.Setenv("AWS_CREDENTIAL_STORAGE", "")
	d := credsdtest.Start(t)
	d.Assigned["111111111111"] = []string{"Admin", "ReadOnly"}
	acquireToken = func(_ context.Context, _, _, _ string, signIn func() (string, error)) (string, error) {
		return signIn()
	}
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
	var opened []string
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(url string) error { opened = append(opened, url); return nil }
	return d, &opened
}

// movedPortals is credsdPortals with acme moved into credsd by a switch.
func movedPortals(t *testing.T) (*credsdtest.Daemon, *[]string) {
	t.Helper()
	d, opened := credsdPortals(t)
	switchAdmin(t)
	if session(t, "acme").Credential != "sso.acme" {
		t.Fatal("acme did not move into credsd")
	}
	d.Calls, *opened = nil, nil
	return d, opened
}

func switchAdmin(t *testing.T) (stderr string) {
	t.Helper()
	out, stderr, err := capture(t, use("acme", "prod", "admin"))
	if err != nil || out != "export AWS_PROFILE="+admin1+"\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	return stderr
}

func mustContain(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func TestBrowserSignInMovesIntoCredsd(t *testing.T) {
	d, opened := credsdPortals(t)
	token, creds := seedCache(t, "acme", "us-east-1", "111111111111", "Admin")
	stderr := switchAdmin(t)
	mustContain(t, stderr, "now kept in credsd", "credential_storage = file", "(logged in)")
	if len(*opened) != 1 {
		t.Errorf("opened %q, want one sign-in", *opened)
	}
	for _, p := range []string{token, creds} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left behind", p)
		}
	}
	if s := session(t, "acme"); s.Storage != awsconfig.StorageDaemon {
		t.Errorf("credential_storage = %q", s.Storage)
	}
	for _, name := range []string{admin1, "acme-prod-ReadOnly"} {
		if p := mustProfile(t, name); p.Credential != "sso.acme" || p.SSOSession != "acme" {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if p := mustProfile(t, "beta-prod-Admin"); p.Credential != "" {
		t.Errorf("beta's profile got %q", p.Credential)
	}
	if got := d.Credentials["sso.acme"].Serves; !slices.Contains(got, credsd.Role{AccountID: "111111111111", RoleName: "ReadOnly"}) {
		t.Errorf("credsd serves %v", got)
	}
}

func TestSignInStaysInFiles(t *testing.T) {
	cases := map[string]func(t *testing.T, d *credsdtest.Daemon){
		"credsd is not running": func(_ *testing.T, d *credsdtest.Daemon) { d.Stop() },
		"another protocol":      func(_ *testing.T, d *credsdtest.Daemon) { d.Protocol = 2 },
		"the portal says file": func(t *testing.T, _ *credsdtest.Daemon) {
			editConfig(t, "[sso-session acme]", "[sso-session acme]\ncredential_storage = file")
		},
		"the environment says file": func(t *testing.T, _ *credsdtest.Daemon) { t.Setenv("AWS_CREDENTIAL_STORAGE", "file") },
		"a profile reads the token file": func(t *testing.T, _ *credsdtest.Daemon) {
			editConfig(t, "[sso-session acme]", "[profile bare]\nsso_session = acme\n\n[sso-session acme]")
		},
		"wider scopes": func(t *testing.T, _ *credsdtest.Daemon) {
			editConfig(t, "[sso-session acme]", "[sso-session acme]\nsso_registration_scopes = sso:account:access,x")
		},
		"credsd won't serve a role":    func(_ *testing.T, d *credsdtest.Daemon) { d.GetError = "PROVIDER_UNAVAILABLE" },
		"it holds other roles already": func(_ *testing.T, d *credsdtest.Daemon) { d.Credentials["sso.acme"] = &credsdtest.Credential{} },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			d, _ := credsdPortals(t)
			set(t, d)
			logins := countLogins(t)
			switchAdmin(t)
			if *logins != 1 || mustProfile(t, admin1).Credential != "" {
				t.Errorf("%d file sign-ins, profile %+v", *logins, mustProfile(t, admin1))
			}
			if c := d.Credentials["sso.acme"]; c != nil && c.SignedIn {
				t.Error("left signed in to credsd")
			}
		})
	}
}

// credsd would serve only the roles written by hand, before the first sync has
// found the rest.
func TestFirstSyncStaysInFiles(t *testing.T) {
	d, _ := credsdPortals(t)
	editConfig(t, "aws_use_synced", "was_synced")
	answers(t, map[string]bool{"acme: sign-in needed": true})
	logins := countLogins(t)
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if *logins != 1 || len(d.Credentials) != 0 {
		t.Errorf("%d file sign-ins, credsd holds %v", *logins, d.Credentials)
	}
}

func editConfig(t *testing.T, old, new string) {
	t.Helper()
	body := readConfig(t)
	if !strings.Contains(body, old) {
		t.Fatalf("no %q in config", old)
	}
	if err := os.WriteFile(awsconfig.Path(), []byte(strings.Replace(body, old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A sign-in that fails once the user was asked for it fails the switch, as in
// files, rather than start a second one there.
func TestFailedSignInIsNotRepeated(t *testing.T) {
	for _, code := range []string{credsd.CodeAuthTimeout, credsd.CodeProviderRefused} {
		for name, portals := range map[string]func(*testing.T) (*credsdtest.Daemon, *[]string){"moving in": credsdPortals, "in credsd": movedPortals} {
			t.Run(name+" "+code, func(t *testing.T) {
				d, opened := portals(t)
				if c := d.Credentials["sso.acme"]; c != nil {
					c.SignedIn = false
				}
				before := mustProfile(t, admin1)
				d.SignInError = code
				logins := countLogins(t)
				out, _, err := capture(t, use("acme", "prod", "admin"))
				if !credsd.HasCode(err, code) || out != "" {
					t.Errorf("switch: %q, %v", out, err)
				}
				if *logins != 0 || len(*opened) != 1 || mustProfile(t, admin1) != before {
					t.Errorf("%d file sign-ins, opened %q, profile %+v", *logins, *opened, mustProfile(t, admin1))
				}
			})
		}
	}
}

// A credential the AWS CLI made is joined as it is.
func TestMoveKeepsAnExistingCredential(t *testing.T) {
	d, opened := credsdPortals(t)
	other := credsd.Role{AccountID: "999999999999", RoleName: "Other"}
	serves := []credsd.Role{other, {AccountID: "111111111111", RoleName: "Admin"}}
	d.Credentials["sso.acme"] = &credsdtest.Credential{SignedIn: true, Serves: serves}
	switchAdmin(t)
	if len(*opened) != 0 || mustProfile(t, admin1).Credential != "sso.acme" || !slices.Equal(d.Credentials["sso.acme"].Serves, serves) {
		t.Errorf("opened %q, serves %v", *opened, d.Credentials["sso.acme"].Serves)
	}
}

func TestSwitchJoinsTheOtherProfiles(t *testing.T) {
	movedPortals(t)
	editConfig(t, "credential_daemon = sso.acme\n", "")
	if s := session(t, "acme"); !s.PartlyInCredsd {
		t.Fatalf("not partly in credsd: %+v", s)
	}
	switchAdmin(t)
	if s := session(t, "acme"); s.PartlyInCredsd {
		t.Error("a profile still reads the token file")
	}
}

func TestMoveSkipsProfilesWithAnotherSource(t *testing.T) {
	credsdPortals(t)
	editConfig(t, "[sso-session acme]", "[profile chained]\nrole_arn = arn:aws:iam::1:role/x\nsso_session = acme\nsso_account_id = 111111111111\nsso_role_name = Admin\n\n[sso-session acme]")
	switchAdmin(t)
	if mustProfile(t, admin1).Credential == "" || mustProfile(t, "chained").Credential != "" {
		t.Errorf("chained: %+v", mustProfile(t, "chained"))
	}
}

// Without profiles credsd can't be given a new credential, so files must do.
func TestSyncFindsRolesAgainAfterCredsdLostThePortal(t *testing.T) {
	d, _ := movedPortals(t)
	assigned := d.Assigned
	d.Assigned = map[string][]string{}
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	d.Assigned = assigned
	delete(d.Credentials, "sso.acme")
	answers(t, map[string]bool{"acme: sign-in needed": true})
	logins := countLogins(t)
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if roles, _ := catalog("acme"); *logins != 1 || len(roles) == 0 {
		t.Errorf("%d file sign-ins, catalog %+v", *logins, roles)
	}
	if s := session(t, "acme"); s.Credential != "" || s.Storage != "" {
		t.Errorf("still recorded in credsd: %+v", s)
	}
}

func TestSyncSkipsProfilesWithAnotherSource(t *testing.T) {
	credsdPortals(t)
	editConfig(t, "[profile "+admin1+"]", "[profile "+admin1+"]\nrole_arn = arn:aws:iam::1:role/x")
	switchAdmin(t)
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	roles, _ := catalog("acme")
	if len(roles) != 2 {
		t.Errorf("catalog: %+v", roles)
	}
	for _, p := range roles {
		if inCredsd := p.Credential != ""; inCredsd != (p.RoleName == "ReadOnly") {
			t.Errorf("after the sync: %+v", p)
		}
	}
}

// credsd still holds the sign-in of a portal whose last role was taken away.
func TestPortalWithoutProfilesSignsOutOfCredsd(t *testing.T) {
	d, _ := movedPortals(t)
	d.Assigned = map[string][]string{}
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if _, _, err := capture(t, func() error { return runLogout(context.Background(), []string{"acme"}) }); err != nil || d.Credentials["sso.acme"].SignedIn {
		t.Errorf("logout: %v, credsd %+v", err, d.Credentials["sso.acme"])
	}
}

func TestSwitchInCredsd(t *testing.T) {
	t.Run("signed in", func(t *testing.T) {
		d, opened := movedPortals(t)
		switchAdmin(t)
		// The list is for the row's note.
		if want := []string{"credential/roles", "credential/list"}; !slices.Equal(d.Calls, want) || len(*opened) != 0 {
			t.Errorf("called %q and opened %q, want %q and no browser", d.Calls, *opened, want)
		}
	})
	t.Run("signed out", func(t *testing.T) {
		d, opened := movedPortals(t)
		d.Credentials["sso.acme"].SignedIn = false
		switchAdmin(t)
		if len(*opened) != 1 || !d.Credentials["sso.acme"].SignedIn {
			t.Errorf("opened %q", *opened)
		}
	})
	t.Run("role taken away", func(t *testing.T) {
		d, _ := movedPortals(t)
		d.Assigned["111111111111"] = []string{"ReadOnly"}
		out, stderr, err := capture(t, use("acme", "prod", "admin"))
		if err == nil || out != "" {
			t.Errorf("switch: %q, %v", out, err)
		}
		mustContain(t, stderr, "no longer assigned to you", "removed  "+admin1)
	})
	t.Run("role not approved", func(t *testing.T) {
		d, _ := movedPortals(t)
		d.Credentials["sso.acme"].Serves = nil
		mustContain(t, switchAdmin(t), "credsd won't serve Admin", "aws-use sync acme")
	})
	t.Run("device code", func(t *testing.T) {
		d, _ := movedPortals(t)
		t.Setenv("AWS_USE_DEVICE_AUTH", "1")
		d.Credentials["sso.acme"].SignedIn = false
		mustContain(t, switchAdmin(t), "ABCD-EFGH")
		if !d.Remote[len(d.Remote)-1] {
			t.Error("credsd was not asked for a device code")
		}
	})
}

func TestCredsdGone(t *testing.T) {
	const question = "acme: credsd is no longer available"
	t.Run("stop using it", func(t *testing.T) {
		d, _ := movedPortals(t)
		d.Stop()
		answers(t, map[string]bool{question: true})
		logins := countLogins(t)
		mustContain(t, switchAdmin(t), "no longer using credsd", "creds logout --credential sso.acme")
		if s := session(t, "acme"); *logins != 1 || s.Storage != awsconfig.StorageFile || mustProfile(t, admin1).Credential != "" {
			t.Errorf("%d sign-ins, %+v", *logins, s)
		}
	})
	t.Run("stay with it", func(t *testing.T) {
		d, _ := movedPortals(t)
		d.Stop()
		asked := answers(t, map[string]bool{question: false})
		for range 2 {
			mustContain(t, switchAdmin(t), "credsd is not available", "switching anyway")
		}
		if len(*asked) != 1 {
			t.Errorf("asked %q, want one question", *asked)
		}
	})
	t.Run("asks again after it came back", func(t *testing.T) {
		movedPortals(t)
		if err := awsconfig.KeepCredsd("acme", true); err != nil {
			t.Fatal(err)
		}
		switchAdmin(t)
		if session(t, "acme").KeptCredsd {
			t.Error("still marked as kept with credsd back")
		}
	})
	t.Run("no terminal", func(t *testing.T) {
		d, _ := movedPortals(t)
		d.Stop()
		ask = func(string, bool) (bool, bool) { return false, false }
		switchAdmin(t)
		if s := session(t, "acme"); s.KeptCredsd || s.Credential == "" {
			t.Errorf("a script changed %+v", s)
		}
		if stderr, err := syncAll(t, "acme"); err == nil || strings.Contains(stderr, "if this portal is gone") {
			t.Errorf("sync: %v\n%s", err, stderr)
		}
	})
}

// The way back while credsd still runs.
func TestStorageFileLeavesCredsd(t *testing.T) {
	d, _ := movedPortals(t)
	editConfig(t, "credential_storage = daemon", "credential_storage = file")
	logins := countLogins(t)
	switchAdmin(t)
	if *logins != 1 || mustProfile(t, admin1).Credential != "" || d.Credentials["sso.acme"].SignedIn {
		t.Errorf("%d file sign-ins, profile %+v, credsd %+v", *logins, mustProfile(t, admin1), d.Credentials["sso.acme"])
	}
}

func TestSyncAsksToApproveNewRoles(t *testing.T) {
	d, opened := movedPortals(t)
	d.Assigned["111111111111"] = append(d.Assigned["111111111111"], "Billing")
	stderr, err := syncAll(t, "acme")
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	mustContain(t, stderr, "Billing", "needs your approval to serve 1 new role", "fix APPROVAL_REQUIRED", "aws-use sync acme")
	if len(*opened) != 0 {
		t.Errorf("opened %q before the approval", *opened)
	}
	d.Approved = true
	if stderr, err = syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	mustContain(t, stderr, "credsd now serves 1 new role")
	if len(*opened) != 1 || len(d.Credentials["sso.acme"].Serves) != 3 {
		t.Errorf("opened %q, serves %v", *opened, d.Credentials["sso.acme"].Serves)
	}
	var billing bool
	profiles, _ := awsconfig.SSOProfiles()
	for _, p := range profiles {
		billing = billing || p.RoleName == "Billing" && p.Credential == "sso.acme"
	}
	if !billing {
		t.Errorf("no Billing profile in credsd: %+v", profiles)
	}
}

func TestLogoutFromCredsd(t *testing.T) {
	d, _ := movedPortals(t)
	logout := func() (string, error) {
		_, stderr, err := capture(t, func() error { return runLogout(context.Background(), []string{"acme"}) })
		return stderr, err
	}
	if stderr, err := logout(); err != nil || stderr != "acme: signed out\n" {
		t.Errorf("logout: %q, %v", stderr, err)
	}
	if stderr, err := logout(); err != nil || stderr != "acme: not signed in\n" {
		t.Errorf("second logout: %q, %v", stderr, err)
	}
	d.Credentials["sso.acme"].SignedIn, d.LogoutProvider = true, credsd.ProviderFailed
	if _, err := logout(); err == nil || !strings.Contains(err.Error(), "AWS didn't end the session") {
		t.Errorf("AWS kept the session: %v", err)
	}
	d.Stop()
	token, creds := seedCache(t, "acme", "us-east-1", "111111111111", "Admin")
	if _, err := logout(); !errors.Is(err, credsd.ErrUnavailable) {
		t.Errorf("credsd gone: %v", err)
	}
	for _, p := range []string{token, creds} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left behind", p)
		}
	}
}

func TestStatusAndConsoleInCredsd(t *testing.T) {
	d, opened := movedPortals(t)
	t.Setenv("AWS_PROFILE", admin1)
	current := func() string { out, _, _ := capture(t, runCurrent); return out }
	mustContain(t, current(), "(logged in)")
	d.Credentials["sso.acme"].SignedIn = false
	mustContain(t, current(), "(not logged in)")
	if out, stderr, err := capture(t, func() error { return runConsole(context.Background(), nil, consoleOpts{printOnly: true}) }); err != nil || !strings.Contains(out, "111111111111") || stderr != "" {
		t.Errorf("console signed out: %q, %v\n%s", out, err, stderr)
	}
	d.Stop()
	mustContain(t, current(), "(credsd not available)")
	if len(*opened) != 0 {
		t.Errorf("opened %q", *opened)
	}
}
