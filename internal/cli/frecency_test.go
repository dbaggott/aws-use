package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/usage"
)

// TestMain keeps every test off the real usage history, including those that
// don't call stubAWS, which gives each its own.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "aws-use-state-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("XDG_STATE_HOME", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

var clock = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// stopClock fixes now at clock for one test.
func stopClock(t *testing.T) {
	t.Helper()
	old := now
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = old })
}

// uses is the usage history's count for each role used, by key.
func uses() map[string]int {
	out := map[string]int{}
	for k, e := range usage.Load().Roles {
		out[k] = e.Count
	}
	return out
}

// switchTo runs a switch that must succeed and print only the export line.
func switchTo(t *testing.T, want string, query ...string) {
	t.Helper()
	out, stderr, err := capture(t, use(query...))
	if err != nil || out != "export AWS_PROFILE="+want+"\n" {
		t.Fatalf("switch %v: %q, %v\n%s", query, out, err, stderr)
	}
}

func TestPickerOrderFollowsFrecency(t *testing.T) {
	syncedAPIs(t)
	interactive = func() bool { return true }
	stopClock(t)
	switchTo(t, "beta-prod-Admin", "beta", "admin")
	switchTo(t, "beta-prod-Admin", "beta", "admin")
	switchTo(t, "acme-prod-ReadOnly", "acme", "readonly")
	if got, want := uses(), map[string]int{"beta/333333333333/Admin": 2, "acme/111111111111/ReadOnly": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("uses %v, want %v", got, want)
	}

	seen := stubPicker(t, "")
	_, _, _ = capture(t, use())
	// The catalog's own order is acme-prod-Admin, acme-prod-ReadOnly, beta-prod-Admin.
	want := []string{"beta-prod-Admin", "acme-prod-ReadOnly", "acme-prod-Admin"}
	if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, want) {
		t.Errorf("picker calls %+v, want %v", *seen, want)
	}

	// The active role stays first.
	t.Setenv("AWS_PROFILE", "acme-prod-Admin")
	*seen = nil
	_, _, _ = capture(t, use())
	want = []string{"acme-prod-Admin", "beta-prod-Admin", "acme-prod-ReadOnly"}
	if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, want) {
		t.Errorf("picker calls %+v, want %v", *seen, want)
	}
}

func TestFrecencyBreaksTiesOnly(t *testing.T) {
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stopClock(t)
	sandbox := readmeRoles[2]
	for range 5 {
		recordUse(sandbox)
	}
	ordered := func() []awsconfig.Profile {
		roles := append([]awsconfig.Profile{}, readmeRoles...)
		orderRoles(roles)
		return roles
	}

	// Two AdministratorAccess roles match "admin" equally: the frecent one
	// comes first.
	_, ok, picks := lookup(ordered(), "admin")
	if want := []string{"acme-sandbox/AdministratorAccess", "acme-production/AdministratorAccess"}; ok || !reflect.DeepEqual(picks, want) {
		t.Errorf("admin: %v, want the picker with %v", picks, want)
	}

	// "prod" matches only acme-production's roles, frecency or not.
	_, ok, picks = lookup(ordered(), "prod")
	if want := []string{"acme-production/AdministratorAccess", "acme-production/ReadOnlyAccess"}; ok || !reflect.DeepEqual(picks, want) {
		t.Errorf("prod: %v, want the picker with %v", picks, want)
	}

	// A command line that switched still does, to the same role.
	got, ok, _ := lookup(ordered(), "prod admin")
	if !ok || got.Name != "acme-production-AdministratorAccess" {
		t.Errorf("prod admin: switched %v to %s", ok, got.Name)
	}
}

func TestOrderRolesWithoutHistory(t *testing.T) {
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	roles := append([]awsconfig.Profile{}, readmeRoles...)
	orderRoles(roles)
	if !reflect.DeepEqual(roles, readmeRoles) {
		t.Errorf("reordered with no history: %v", roles)
	}
}

func TestGoneRoleRepickOrderAndUse(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	interactive = func() bool { return true }
	stopClock(t)
	// The re-sync brings in acme-dev, which sorts ahead of acme-prod.
	acmeAPI.grant("222222222222", "acme-dev", "Dev")
	acmeAPI.revoke("111111111111", "ReadOnly")
	recordUse(awsconfig.Profile{SSOSession: "acme", AccountID: "111111111111", RoleName: "Admin"})
	seen := stubPicker(t, "acme-prod-Admin")

	switchTo(t, "acme-prod-Admin", "acme", "prod", "readonly")
	want := []string{"acme-prod-Admin", "acme-dev-Dev"}
	if len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, want) {
		t.Errorf("reopened picker %+v, want %v", *seen, want)
	}
	if got, want := uses(), map[string]int{"acme/111111111111/Admin": 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("uses %v, want %v: only the re-picked role", got, want)
	}
}

func TestConsoleRecordsAUse(t *testing.T) {
	syncedAPIs(t)
	stopClock(t)
	out, stderr, err := capture(t, consoleCmd("beta", "prod"))
	if err != nil || !strings.Contains(out, "333333333333") {
		t.Fatalf("console: %q, %v\n%s", out, err, stderr)
	}
	if got, want := uses(), map[string]int{"beta/333333333333/Admin": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("uses %v, want %v", got, want)
	}
}

func TestBadHistoryNeverBlocksASwitch(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, path string){
		"corrupt": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		// A directory in the file's place can be neither read nor replaced.
		"unwritable": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			syncedAPIs(t)
			interactive = func() bool { return true }
			stopClock(t)
			path, err := usage.Path()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			setup(t, path)

			seen := stubPicker(t, "beta-prod-Admin")
			out, stderr, err := capture(t, use())
			if err != nil || out != "export AWS_PROFILE=beta-prod-Admin\n" {
				t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
			}
			if want := []string{"acme-prod-Admin", "acme-prod-ReadOnly", "beta-prod-Admin"}; len(*seen) != 1 || !reflect.DeepEqual((*seen)[0].names, want) {
				t.Errorf("picker calls %+v, want the catalog's order %v", *seen, want)
			}
			wrote := strings.Contains(stderr, "aws-use: could not record the use of beta-prod-Admin")
			if wrote != (name == "unwritable") {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}
