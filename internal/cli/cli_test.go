package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/match"
	"github.com/dbaggott/aws-use/internal/sso"
	"github.com/spf13/cobra"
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

// managedProfile renders a managed profile block the way `sync` writes one.
func managedProfile(name, session, accountID, accountName, roleName string) string {
	return "\n[profile " + name + "]\nsso_session = " + session +
		"\nsso_account_id = " + accountID + "\nsso_role_name = " + roleName +
		"\naws_use_managed = true\naws_use_account_name = " + accountName + "\n"
}

const completionSessions = "[sso-session dnbg]\nsso_start_url = https://d.example/start\n\n" +
	"[sso-session qhcorp]\nsso_start_url = https://q.example/start\n"

// alignmentRows has an account name of 40 characters, a session name longer
// than 10, and names of double-width characters among short ones.
var alignmentRows = []awsconfig.Profile{
	{SSOSession: "acme", AccountName: "prod", AccountID: "111111111111", RoleName: "Admin"},
	{SSOSession: "acme", AccountName: strings.Repeat("n", 40), AccountID: "222222222222", RoleName: "ReadOnly"},
	{SSOSession: "a-very-long-session", AccountName: "dev", AccountID: "333333333333", RoleName: "Admin"},
	{SSOSession: "acme", AccountID: "444444444444", RoleName: "Admin"}, // no name: the cell is the id alone
	{SSOSession: "本番", AccountName: "本番環境", AccountID: "555555555555", RoleName: "Admin"},
}

// columnStart is the terminal-cell offset at which the column holding cell starts in
// line, or -1.
func columnStart(line, cell string) int {
	i := strings.Index(line, "  "+cell)
	if i < 0 {
		return -1
	}
	return lipgloss.Width(line[:i]) + 2
}

func TestRowLayoutAligns(t *testing.T) {
	cases := map[string][]awsconfig.Profile{
		"long names":  alignmentRows,
		"one row":     alignmentRows[2:3],
		"short names": alignmentRows[:1],
		"multibyte":   {{SSOSession: "acmé", AccountName: "prød", AccountID: "111111111111", RoleName: "Admin"}, alignmentRows[0]},
	}
	for name, rows := range cases {
		layout := newRowLayout(rows...)
		header := layout.header()
		role := columnStart(header, "ROLE")
		for _, r := range rows {
			line := layout.line(false, r)
			if !strings.HasPrefix(line, "  "+r.SSOSession+" ") {
				t.Errorf("%s: row %q doesn't lead with its session", name, line)
			}
			if got := columnStart(line, accountCell(r.AccountName, r.AccountID)); got != columnStart(header, "ACCOUNT") {
				t.Errorf("%s: account column at %d in %q, header's at %d", name, got, line, columnStart(header, "ACCOUNT"))
			}
			if got := columnStart(line, r.RoleName); got != role {
				t.Errorf("%s: role column at %d in %q, header's at %d", name, got, line, role)
			}
		}
	}
}

func TestCompleteFilter(t *testing.T) {
	writeConfig(t, completionSessions+
		managedProfile("dnbg-Acme-Production-Admin", "dnbg", "111111111111", "Acme Production", "AdministratorAccess")+
		managedProfile("dnbg-Acme-Production-ReadOnly", "dnbg", "111111111111", "Acme Production", "ReadOnlyAccess")+
		managedProfile("dnbg-Acme-Staging-ReadOnly", "dnbg", "444444444444", "Acme Staging", "ReadOnlyAccess")+
		managedProfile("qhcorp-qh-dev-Admin", "qhcorp", "222222222222", "qh-dev", "AdministratorAccess")+
		managedProfile("qhcorp-qh-dev-Deploy", "qhcorp", "222222222222", "qh-dev", "Deployer")+
		// left behind by a session no longer configured: not offered
		managedProfile("old-legacy-Admin", "old", "333333333333", "legacy", "Auditor"))

	cases := []struct {
		name       string
		args       []string
		toComplete string
		want       []string
	}{
		{"everything", nil, "", []string{"dnbg", "qhcorp", "Acme", "Production", "Staging", "AdministratorAccess", "ReadOnlyAccess", "qh-dev", "Deployer"}},
		{"session prefix", nil, "dn", []string{"dnbg"}},
		{"mixed-case name, lower-case prefix", nil, "ad", []string{"administratorAccess"}},
		{"mixed-case name, upper-case prefix", nil, "RE", []string{"REadOnlyAccess"}},
		{"first word of names containing a space", nil, "ac", []string{"acme"}},
		{"sessions narrowed by an earlier word", []string{"deploy"}, "", []string{"qhcorp", "qh-dev", "Deployer"}},
		{"narrowed by an earlier word", []string{"acme"}, "", []string{"dnbg", "Production", "Staging", "AdministratorAccess", "ReadOnlyAccess"}},
		{"second word of a name containing a space", []string{"acme"}, "Pr", []string{"Production"}},
		{"narrowed by earlier words, typed words left out", []string{"acme", "staging"}, "", []string{"dnbg", "ReadOnlyAccess"}},
		{"after a session word, only its names", []string{"QHCORP"}, "", []string{"qh-dev", "AdministratorAccess", "Deployer"}},
		{"after a session word and a term", []string{"dnbg", "prod"}, "a", []string{"acme", "administratorAccess"}},
		{"no match", nil, "zz", nil},
	}
	for _, c := range cases {
		got, dir := completeFilter(nil, c.args, c.toComplete)
		if !reflect.DeepEqual(sorted(got), sorted(c.want)) {
			t.Errorf("%s: completeFilter(%q, %q) = %q, want %q", c.name, c.args, c.toComplete, got, c.want)
		}
		if dir != cobra.ShellCompDirectiveNoFileComp {
			t.Errorf("%s: directive %v, want NoFileComp", c.name, dir)
		}
		for _, g := range got {
			if !strings.HasPrefix(g, c.toComplete) {
				t.Errorf("%s: candidate %q does not start with %q", c.name, g, c.toComplete)
			}
		}
	}
}

// sorted returns a sorted copy of ss, nil for none.
func sorted(ss []string) []string {
	if len(ss) == 0 {
		return nil
	}
	return slices.Sorted(slices.Values(ss))
}

func TestCompleteFilterOneSession(t *testing.T) {
	writeConfig(t, "[sso-session dnbg]\nsso_start_url = https://d.example/start\n"+
		managedProfile("dnbg-Acme-Production-Admin", "dnbg", "111111111111", "Acme Production", "AdministratorAccess"))

	got, _ := completeFilter(nil, nil, "")
	if want := []string{"Acme", "Production", "AdministratorAccess"}; !reflect.DeepEqual(got, want) {
		t.Errorf("one session: got %q, want %q", got, want)
	}
}

// mixedCaseSessions has a session whose name is not all lower case.
const mixedCaseSessions = "[sso-session Acme]\nsso_start_url = https://a.example/start\n\n" +
	"[sso-session beta]\nsso_start_url = https://b.example/start\n"

func TestCompleteFilterMixedCaseSession(t *testing.T) {
	writeConfig(t, mixedCaseSessions+
		managedProfile("Acme-prod-Admin", "Acme", "111111111111", "prod", "Admin")+
		managedProfile("beta-dev-Admin", "beta", "222222222222", "dev", "Admin"))

	for toComplete, want := range map[string][]string{"ac": {"acme"}, "AC": {"ACme"}, "Ac": {"Acme"}} {
		if got, _ := completeFilter(nil, nil, toComplete); !reflect.DeepEqual(got, want) {
			t.Errorf("completeFilter(%q) = %q, want %q", toComplete, got, want)
		}
	}
	if got, _ := completeFilter(nil, []string{"prod"}, "a"); !reflect.DeepEqual(got, []string{"acme", "admin"}) {
		t.Errorf("after prod: %q, want the session holding it and its role", got)
	}
}

func TestCompleteWord(t *testing.T) {
	cases := []struct {
		name, toComplete, want string
		ok                     bool
	}{
		{"Acme", "ac", "acme", true},
		{"Acme", "AC", "ACme", true},
		{"Acme", "Ac", "Acme", true},
		{"Acme", "", "Acme", true},
		{"Acme", "acmex", "", false},
		{"Acme", "b", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		got, ok := completeWord(c.name, c.toComplete)
		if got != c.want || ok != c.ok {
			t.Errorf("completeWord(%q, %q) = %q, %v, want %q, %v", c.name, c.toComplete, got, ok, c.want, c.ok)
		}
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

	if got := profileName(s, ar); got != "dnbg-dnbg-management-AdministratorAccess" {
		t.Errorf("default template: got %q", got)
	}

	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "{account}-{role}")
	if got := profileName(s, ar); got != "dnbg-management-AdministratorAccess" {
		t.Errorf("custom template: got %q", got)
	}
}

func TestSessionWord(t *testing.T) {
	two := []awsconfig.SSOSession{{Name: "dnbg"}, {Name: "qhcorp"}}

	// A query word equal to a session name, in any case, selects it and is
	// consumed.
	s, terms, ok := sessionWord(two, []string{"admin", "QHCorp", "prod"})
	if !ok || s.Name != "qhcorp" || !reflect.DeepEqual(terms, []string{"admin", "prod"}) {
		t.Errorf("got %q, %v, %v; want qhcorp, [admin prod], true", s.Name, terms, ok)
	}

	// No session word: the query is passed through intact.
	if _, terms, ok := sessionWord(two, []string{"qh", "admin"}); ok || len(terms) != 2 {
		t.Errorf("partial name: terms=%v ok=%v", terms, ok)
	}

	// A single session takes no word, so its name still filters roles.
	one := []awsconfig.SSOSession{{Name: "only"}}
	if _, terms, ok := sessionWord(one, []string{"only", "bar"}); ok || len(terms) != 2 {
		t.Errorf("single session: terms=%v ok=%v", terms, ok)
	}
}

func TestRankingAcrossSessions(t *testing.T) {
	roles := []awsconfig.Profile{
		{Name: "acme-prod-Admin", SSOSession: "acme", AccountName: "acme-prod", AccountID: "111111111111", RoleName: "Admin"},
		{Name: "acme-dev-Admin", SSOSession: "acme", AccountName: "acme-dev", AccountID: "222222222222", RoleName: "Admin"},
		{Name: "beta-prod-Admin", SSOSession: "beta", AccountName: "beta-prod", AccountID: "333333333333", RoleName: "Admin"},
		{Name: "corp-ReadOnly", SSOSession: "beta", AccountName: "corp", AccountID: "444444444444", RoleName: "ReadOnly"},
	}
	switches := map[string]string{
		// The session is a field: a word naming it in part picks among its roles.
		"bet prod":   "beta-prod-Admin",
		"acm prod":   "acme-prod-Admin",
		"bet admin":  "beta-prod-Admin",
		"readonly":   "corp-ReadOnly",
		"acme admin": "", // two roles in acme
	}
	for query, want := range switches {
		got, ok, picks := lookup(roles, query)
		switch {
		case want == "" && ok:
			t.Errorf("%q: switched to %s, want the picker", query, got.Name)
		case want != "" && (!ok || got.Name != want):
			t.Errorf("%q: switched %v to %s (picks %v), want %s", query, ok, got.Name, picks, want)
		}
	}
	// Words matching roles in both sessions open the picker with both.
	if _, ok, picks := lookup(roles, "prod"); ok || !reflect.DeepEqual(picks, []string{"acme-prod/Admin", "beta-prod/Admin"}) {
		t.Errorf("prod: switched %v, picks %v", ok, picks)
	}

	// Within one session the session is no field, so a word equal to its name
	// can't tie every role at the exact tier.
	one := []awsconfig.Profile{
		{SSOSession: "acme", AccountName: "acme", AccountID: "111111111111", RoleName: "Admin"},
		{SSOSession: "acme", AccountName: "acme-production", AccountID: "222222222222", RoleName: "Admin"},
	}
	if got, ok, picks := lookup(one, "acme"); !ok || got.AccountName != "acme" {
		t.Errorf("one session, acme: switched %v to %s, picks %v", ok, got.AccountName, picks)
	}
	for _, f := range roleFields(one, false) {
		if len(f) != 3 {
			t.Errorf("one session: fields %v", f)
		}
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
// outright, or else the ranked roles the picker would open with. Every session
// is a field when roles span more than one.
func lookup(roles []awsconfig.Profile, query string) (awsconfig.Profile, bool, []string) {
	withSession := false
	for _, r := range roles {
		withSession = withSession || r.SSOSession != roles[0].SSOSession
	}
	results := match.Rank(roleFields(roles, withSession), query)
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
		// An abbreviation switches when it is the only match.
		{"pua", "acme-staging", "PowerUserAccess"},
		{"stg", "acme-staging", "PowerUserAccess"},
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
		// The best of several abbreviations opens the picker to confirm.
		{"acsa", []string{"acme-sandbox/AdministratorAccess", "acme-staging/PowerUserAccess"}},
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

func TestExitStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		code   int
		report bool
	}{
		{"success", nil, 0, false},
		{"picker or prompt cancelled", huh.ErrUserAborted, 130, false},
		{"cancel wrapped", fmt.Errorf("repick: %w", huh.ErrUserAborted), 130, false},
		{"picker interrupted", fmt.Errorf("picker: %w", tea.ErrInterrupted), 130, false},
		{"other error", errors.New("no account/role matches"), 1, true},
	} {
		code, report := exitStatus(tc.err)
		if code != tc.code || report != tc.report {
			t.Errorf("%s: exitStatus = (%d, %v), want (%d, %v)", tc.name, code, report, tc.code, tc.report)
		}
	}
}
