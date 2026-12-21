package cli

import (
	"context"
	"reflect"
	"testing"

	"github.com/dbaggott/aws-use/internal/sso"
)

// switchRerun switches to the role choose with the picker, and returns the
// command the switch's sign-in would offer to run again.
func switchRerun(t *testing.T, choose string) []string {
	t.Helper()
	interactive = func() bool { return true }
	stubPicker(t, choose)
	var rerun []string
	acquireToken = func(_ context.Context, _, _, _ string, r []string) (string, error) {
		rerun = r
		return "token", nil
	}
	if out, stderr, err := capture(t, use()); err != nil || out != "export AWS_PROFILE="+choose+"\n" {
		t.Fatalf("switch to %s: %q, %v\n%s", choose, out, err, stderr)
	}
	return rerun
}

// assertRerunSwitches checks that rerun, run without a terminal, switches to
// want: the words name the role outright rather than open the picker.
func assertRerunSwitches(t *testing.T, rerun []string, want string) {
	t.Helper()
	interactive = func() bool { return false }
	seen := stubPicker(t, "")
	out, stderr, err := capture(t, use(rerun...))
	if err != nil || out != "export AWS_PROFILE="+want+"\n" || len(*seen) != 0 {
		t.Errorf("aws-use %v: %q, %v, %d pickers; want %s\n%s", rerun, out, err, len(*seen), want, stderr)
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
			t.Errorf("%s: rerun %v, want %v", profile, rerun, want)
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
		t.Errorf("rerun %v, want %v", rerun, want)
	}
	assertRerunSwitches(t, rerun, "acme-prod-Admin")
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

func TestSyncRerunNamesTheSession(t *testing.T) {
	writeConfig(t, twoPortals)
	stubAWS(t)
	answers(t, map[string]bool{"acme: sign-in needed": true, "beta: sign-in needed": true})
	reruns := stubLogin(t)
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if want := [][]string{{"sync", "acme"}, {"sync", "beta"}}; !reflect.DeepEqual(*reruns, want) {
		t.Errorf("reruns %v, want %v", *reruns, want)
	}
}

// A portal being added isn't in the config yet, so its own sync can't be rerun
// by session name.
func TestAddingSyncRerunNamesTheStartURL(t *testing.T) {
	writeConfig(t, "")
	stubAWS(t)
	prompts(t, map[string][]string{titleRegion: {"us-east-1"}, titleDefault: {""}, titleName: {""}})
	answers(t, map[string]bool{"acme: sign-in needed": true})
	reruns := stubLogin(t)
	if stderr, err := syncAll(t, "https://acme.awsapps.com/start/#/"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if want := [][]string{{"sync", "https://acme.awsapps.com/start"}}; !reflect.DeepEqual(*reruns, want) {
		t.Errorf("reruns %v, want %v", *reruns, want)
	}
}
