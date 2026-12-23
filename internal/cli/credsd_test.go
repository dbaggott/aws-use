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
		"credsd refuses the sign-in":   func(_ *testing.T, d *credsdtest.Daemon) { d.SignInError = credsd.CodeProviderRefused },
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

// A sign-in the user walked away from fails, as in files, rather than start a
// second one.
func TestAbandonedSignInIsNotRepeated(t *testing.T) {
	d, _ := credsdPortals(t)
	d.SignInError = credsd.CodeAuthTimeout
	if _, _, err := capture(t, use("acme", "prod", "admin")); !credsd.HasCode(err, credsd.CodeAuthTimeout) {
		t.Errorf("switch: %v", err)
	}
	if mustProfile(t, admin1).Credential != "" {
		t.Error("the profile moved")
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
		mustContain(t, switchAdmin(t), "no longer using credsd")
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
	if _, err := logout(); !errors.Is(err, credsd.ErrUnavailable) {
		t.Errorf("credsd gone: %v", err)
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
