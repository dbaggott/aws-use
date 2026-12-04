package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/match"
	"github.com/dbaggott/aws-use/internal/sso"
)

// writeConfig points AWS_CONFIG_FILE at a temp file with the given body.
func writeConfig(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", path)
}

func TestHumanDuration(t *testing.T) {
	cases := map[time.Duration]string{
		3*time.Hour + 42*time.Minute: "3h42m",
		42 * time.Minute:             "42m",
		2 * time.Minute:              "2m",
		time.Hour:                    "1h0m",
		10 * time.Second:             "<1m",
	}
	for d, want := range cases {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestCompleteFilter(t *testing.T) {
	writeConfig(t, "[sso-session dnbg]\nsso_start_url = https://d.example/start\n\n[sso-session qhcorp]\nsso_start_url = https://q.example/start\n")

	all, _ := completeFilter(nil, nil, "")
	if len(all) != 2 {
		t.Fatalf("want 2 completions, got %v", all)
	}
	pref, _ := completeFilter(nil, nil, "dn")
	if len(pref) != 1 || pref[0] != "dnbg" {
		t.Errorf("prefix 'dn': got %v", pref)
	}
	// Once a word names a session, the switch targets it — no more session
	// completions (you can't filter across two sessions).
	after, _ := completeFilter(nil, []string{"dnbg"}, "")
	if len(after) != 0 {
		t.Errorf("session already chosen should yield no completions, got %v", after)
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"AdministratorAccess": "AdministratorAccess",
		"dnbg-management":     "dnbg-management",
		"a b/c":               "a-b-c",
		"  trim--me  ":        "trim--me",
		"weird@#name":         "weird-name",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProfileName(t *testing.T) {
	s := awsconfig.SSOSession{Name: "dnbg"}
	ar := sso.AccountRole{AccountName: "dnbg-management", RoleName: "AdministratorAccess"}

	if got := profileName(s, ar); got != "dnbg-management-AdministratorAccess" {
		t.Errorf("default template: got %q", got)
	}

	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "{session}-{account}-{role}")
	if got := profileName(s, ar); got != "dnbg-dnbg-management-AdministratorAccess" {
		t.Errorf("custom template: got %q", got)
	}
}

func TestResolveSession(t *testing.T) {
	two := []awsconfig.SSOSession{{Name: "dnbg"}, {Name: "qhcorp"}}

	// A query term matching a session name selects it and is consumed.
	s, terms, err := resolveSession(two, []string{"qhcorp", "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "qhcorp" {
		t.Errorf("want session qhcorp, got %q", s.Name)
	}
	if len(terms) != 1 || terms[0] != "admin" {
		t.Errorf("want remaining terms [admin], got %v", terms)
	}

	// A single session is used regardless, with the query passed through intact.
	one := []awsconfig.SSOSession{{Name: "only"}}
	s2, terms2, err := resolveSession(one, []string{"foo", "bar"})
	if err != nil {
		t.Fatal(err)
	}
	if s2.Name != "only" || len(terms2) != 2 {
		t.Errorf("single session: got %q terms=%v", s2.Name, terms2)
	}
}

// readmeRoles is the session the README's examples run against.
var readmeRoles = []awsconfig.Profile{
	{Name: "acme-production-AdministratorAccess", AccountName: "acme-production", AccountID: "123456789012", RoleName: "AdministratorAccess"},
	{Name: "acme-production-ReadOnlyAccess", AccountName: "acme-production", AccountID: "123456789012", RoleName: "ReadOnlyAccess"},
	{Name: "acme-sandbox-AdministratorAccess", AccountName: "acme-sandbox", AccountID: "210987654321", RoleName: "AdministratorAccess"},
	{Name: "acme-staging-PowerUserAccess", AccountName: "acme-staging", AccountID: "555555555555", RoleName: "PowerUserAccess"},
}

// lookup is the command-line half of resolveRole: the role a query names
// outright, or else the ranked roles the picker would open with.
func lookup(roles []awsconfig.Profile, query string) (awsconfig.Profile, bool, []string) {
	results := match.Rank(roleFields(roles), query)
	if i, ok := match.Unambiguous(results); ok {
		return roles[i], true, nil
	}
	var picks []string
	for _, r := range results {
		picks = append(picks, roles[r.Index].AccountName+"/"+roles[r.Index].RoleName)
	}
	return awsconfig.Profile{}, false, picks
}

func TestCommandLineLookupSwitches(t *testing.T) {
	cases := []struct{ query, account, role string }{
		// README: "prod matches acme-production and admin matches
		// AdministratorAccess. A unique match switches immediately."
		{"prod admin", "acme-production", "AdministratorAccess"},
		{"admin prod", "acme-production", "AdministratorAccess"},
		{"staging", "acme-staging", "PowerUserAccess"},
		{"prod readonly", "acme-production", "ReadOnlyAccess"},
		{"210987654321", "acme-sandbox", "AdministratorAccess"},
		{"ACME-STAGING", "acme-staging", "PowerUserAccess"},
		// A unique substring match switches even when the same word abbreviates
		// other roles: "san" is in acme-sandbox and abbreviates acme-staging.
		{"san", "acme-sandbox", "AdministratorAccess"},
	}
	for _, c := range cases {
		got, ok, picks := lookup(readmeRoles, c.query)
		if !ok {
			t.Errorf("%q: opened the picker with %v, want a switch to %s/%s", c.query, picks, c.account, c.role)
			continue
		}
		if got.AccountName != c.account || got.RoleName != c.role {
			t.Errorf("%q: switched to %s/%s, want %s/%s", c.query, got.AccountName, got.RoleName, c.account, c.role)
		}
	}
}

func TestCommandLineLookupPicks(t *testing.T) {
	cases := []struct {
		query string
		picks []string
	}{
		{"prod", []string{"acme-production/AdministratorAccess", "acme-production/ReadOnlyAccess"}},
		{"admin", []string{"acme-production/AdministratorAccess", "acme-sandbox/AdministratorAccess"}},
		// An abbreviation opens the picker to confirm, even when only one role
		// matches.
		{"pua", []string{"acme-staging/PowerUserAccess"}},
		{"stg", []string{"acme-staging/PowerUserAccess"}},
		{"nothing", nil},
	}
	for _, c := range cases {
		got, ok, picks := lookup(readmeRoles, c.query)
		if ok {
			t.Errorf("%q: switched to %s/%s, want the picker with %v", c.query, got.AccountName, got.RoleName, c.picks)
			continue
		}
		if !reflect.DeepEqual(picks, c.picks) {
			t.Errorf("%q: picker with %v, want %v", c.query, picks, c.picks)
		}
	}
}

func TestCurrentFirst(t *testing.T) {
	names := func(rs []awsconfig.Profile) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.AccountName+"/"+r.RoleName)
		}
		return out
	}

	roles := append([]awsconfig.Profile{}, readmeRoles...)
	t.Setenv("AWS_PROFILE", "acme-sandbox-AdministratorAccess")
	currentFirst(roles)
	want := []string{
		"acme-sandbox/AdministratorAccess",
		"acme-production/AdministratorAccess",
		"acme-production/ReadOnlyAccess",
		"acme-staging/PowerUserAccess",
	}
	if got := names(roles); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}

	// The catalog's names are what count, not the template's (R10).
	roles = append([]awsconfig.Profile{}, readmeRoles...)
	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "{session}.{role}.{account}")
	t.Setenv("AWS_PROFILE", "acme-staging-PowerUserAccess")
	currentFirst(roles)
	if got := names(roles)[0]; got != "acme-staging/PowerUserAccess" {
		t.Errorf("changed template: first is %s", got)
	}

	// No active profile, or one not in this session: order unchanged.
	for _, active := range []string{"", "elsewhere"} {
		roles = append([]awsconfig.Profile{}, readmeRoles...)
		t.Setenv("AWS_PROFILE", active)
		currentFirst(roles)
		if !reflect.DeepEqual(roles, readmeRoles) {
			t.Errorf("AWS_PROFILE=%q reordered roles: %v", active, names(roles))
		}
	}
}
