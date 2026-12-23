package cli

import (
	"context"
	"reflect"
	"testing"

	"github.com/dbaggott/aws-use/internal/sso"
)

// runArgs runs args as Execute runs the command line.
func runArgs(args ...string) func() error {
	return func() error { _, err := run(args); return err }
}

// switchRerun switches to the role choose with the picker, through the shell
// hook's "use", and returns the command the switch's sign-in offers to run
// again.
func switchRerun(t *testing.T, choose string) []string {
	t.Helper()
	interactive = func() bool { return true }
	stubPicker(t, choose)
	var rerun []string
	acquireToken = func(_ context.Context, _, _, _ string, signIn func() (string, error)) (string, error) {
		return signIn()
	}
	login = func(_ context.Context, _, _, _ string, r []string) (string, error) {
		rerun = r
		return "token", nil
	}
	if out, stderr, err := capture(t, runArgs("use")); err != nil || out != "export AWS_PROFILE="+choose+"\n" {
		t.Fatalf("switch to %s: %q, %v\n%s", choose, out, err, stderr)
	}
	return rerun
}

// assertRerunSwitches checks that rerun, run as typed without a terminal,
// switches to want: the words name the role outright rather than open the
// picker, and no word is taken for a command or a flag.
func assertRerunSwitches(t *testing.T, rerun []string, want string) {
	t.Helper()
	interactive = func() bool { return false }
	seen := stubPicker(t, "")
	out, stderr, err := capture(t, runArgs(rerun...))
	if err != nil || out != "export AWS_PROFILE="+want+"\n" || len(*seen) != 0 {
		t.Errorf("aws-use %q: %q, %v, %d pickers; want %s\n%s", rerun, out, err, len(*seen), want, stderr)
	}
}

func TestSwitchRerunNamesTheRoleAcrossSessions(t *testing.T) {
	syncedAPIs(t)
	for profile, want := range map[string][]string{
		"acme-prod-Admin":    {"acme", "111111111111", "Admin"},
		"acme-prod-ReadOnly": {"acme", "111111111111", "ReadOnly"},
		"beta-prod-Admin":    {"beta", "333333333333", "Admin"},
	} {
		rerun := switchRerun(t, profile)
		if !reflect.DeepEqual(rerun, want) {
			t.Errorf("%s: rerun %q, want %q", profile, rerun, want)
		}
		assertRerunSwitches(t, rerun, profile)
	}
}

// With one session no word names it, so the rerun leaves the session out; a
// role whose name starts another's still switches, as the exact match.
func TestSwitchRerunWithOneSession(t *testing.T) {
	writeConfig(t, "[sso-session acme]\nsso_start_url = https://acme.awsapps.com/start\nsso_region = us-east-1\n")
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin", "AdminReadOnly")
	acmeAPI.grant("222222222222", "acme-dev", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	rerun := switchRerun(t, "acme-prod-Admin")
	if want := []string{"111111111111", "Admin"}; !reflect.DeepEqual(rerun, want) {
		t.Errorf("rerun %q, want %q", rerun, want)
	}
	assertRerunSwitches(t, rerun, "acme-prod-Admin")
}

// A session named like a command, or a role that looks like a flag, still
// switches when the rerun is run as typed.
func TestSwitchRerunKeepsWordsAsQuery(t *testing.T) {
	writeConfig(t, "[sso-session sync]\nsso_start_url = https://acme.awsapps.com/start\nsso_region = us-east-1\n\n"+
		"[sso-session beta]\nsso_start_url = https://beta.awsapps.com/start\nsso_region = us-west-2\n")
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin", "-ops")
	betaAPI.grant("333333333333", "beta-prod", "Admin", "-ops")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	for profile, want := range map[string][]string{
		"acme-prod-Admin": {"use", "sync", "111111111111", "Admin"},
		"beta-prod--ops":  {"--", "beta", "333333333333", "-ops"},
		"acme-prod--ops":  {"use", "--", "sync", "111111111111", "-ops"},
	} {
		rerun := switchRerun(t, profile)
		if !reflect.DeepEqual(rerun, want) {
			t.Errorf("%s: rerun %q, want %q", profile, rerun, want)
		}
		assertRerunSwitches(t, rerun, profile)
	}
}

// stubLogin replaces the browser sign-in with one that records the command
// each sign-in offers to run again, and makes every session need it.
func stubLogin(t *testing.T) *[][]string {
	t.Helper()
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
	var reruns [][]string
	login = func(_ context.Context, _, _, _ string, r []string) (string, error) {
		reruns = append(reruns, r)
		return "token", nil
	}
	return &reruns
}

// A sync offers itself again as typed: every session's sign-in in a sync of
// them all offers that sync, not the session's own.
func TestSyncRerunIsTheSyncTyped(t *testing.T) {
	writeConfig(t, twoPortals)
	stubAWS(t)
	answers(t, map[string]bool{"acme: sign-in needed": true, "beta: sign-in needed": true})
	reruns := stubLogin(t)
	for _, args := range [][]string{{"sync"}, {"sync", "beta"}} {
		*reruns = nil
		if _, stderr, err := capture(t, runArgs(args...)); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, stderr)
		}
		for _, r := range *reruns {
			if !reflect.DeepEqual(r, args) {
				t.Errorf("%q: rerun %q", args, r)
			}
		}
		if len(*reruns) == 0 {
			t.Errorf("%q: no sign-in", args)
		}
	}
}

// A switch that first syncs a session never synced offers the switch, not the
// sync, so the rerun goes on to switch.
func TestSyncInsideASwitchOffersTheSwitch(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	interactive = func() bool { return true }
	answers(t, map[string]bool{"acme: sign-in needed": true})
	reruns := stubLogin(t)
	if out, stderr, err := capture(t, runArgs("use", "acme", "admin")); err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if want := [][]string{{"acme", "admin"}}; !reflect.DeepEqual(*reruns, want) {
		t.Errorf("reruns %q, want %q", *reruns, want)
	}
}

func TestSwitchArgs(t *testing.T) {
	for _, c := range []struct{ query, want []string }{
		{nil, nil},
		{[]string{"prod", "admin"}, []string{"prod", "admin"}},
		{[]string{"ls", "admin"}, []string{"use", "ls", "admin"}},
		{[]string{"prod", "-ops"}, []string{"--", "prod", "-ops"}},
		{[]string{"Console", "-ops"}, []string{"use", "--", "Console", "-ops"}},
	} {
		if got := switchArgs(c.query); !reflect.DeepEqual(got, c.want) {
			t.Errorf("switchArgs(%q) = %q, want %q", c.query, got, c.want)
		}
	}
}
