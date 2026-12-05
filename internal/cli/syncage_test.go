package cli

import (
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/dbaggott/aws-use/internal/awsconfig"
)

// syncedAt is the clock the tests with fixed stamps read ages against.
var syncedAt = time.Date(2026, 1, 13, 0, 0, 0, 0, time.UTC)

// fixClock sets now to syncedAt for the test.
func fixClock(t *testing.T) {
	t.Helper()
	old := now
	t.Cleanup(func() { now = old })
	now = func() time.Time { return syncedAt }
}

func TestSyncAge(t *testing.T) {
	cases := map[time.Duration]string{
		0:                              "just now",
		59 * time.Second:               "just now",
		-time.Hour:                     "just now", // a stamp in the future
		time.Minute:                    "1 minute ago",
		59 * time.Minute:               "59 minutes ago",
		time.Hour:                      "1 hour ago",
		3*time.Hour + 59*time.Minute:   "3 hours ago",
		24 * time.Hour:                 "1 day ago",
		12*24*time.Hour + 23*time.Hour: "12 days ago",
	}
	for d, want := range cases {
		stamp := syncedAt.Add(-d).Format(time.RFC3339)
		if got, ok := syncAge(stamp, syncedAt); !ok || got != want {
			t.Errorf("syncAge %s before = %q, %v, want %q", d, got, ok, want)
		}
	}
	for _, stamp := range []string{"", "yesterday", "2026-01-01"} {
		if got, ok := syncAge(stamp, syncedAt); ok {
			t.Errorf("syncAge(%q) = %q, want no age", stamp, got)
		}
	}
}

// syncedFor is a session synced d before syncedAt.
func syncedFor(name string, d time.Duration) awsconfig.SSOSession {
	return awsconfig.SSOSession{Name: name, Synced: syncedAt.Add(-d).Format(time.RFC3339)}
}

const day = 24 * time.Hour

func TestNewSyncHint(t *testing.T) {
	garbled := awsconfig.SSOSession{Name: "gamma", Synced: "garbled"}
	cases := map[string]struct {
		searched   []awsconfig.SSOSession
		configured int
		want       syncHint
	}{
		"the only session": {
			[]awsconfig.SSOSession{syncedFor("acme", 12*day)}, 1,
			syncHint{"acme synced 12 days ago", "acme last synced 12 days ago; run `aws-use sync` to discover new roles"},
		},
		"one of several": {
			[]awsconfig.SSOSession{syncedFor("beta", 12*day)}, 3,
			syncHint{"beta synced 12 days ago", "beta last synced 12 days ago; run `aws-use sync beta` to discover new roles"},
		},
		"several": {
			[]awsconfig.SSOSession{syncedFor("acme", 3*time.Hour), syncedFor("beta", 12*day), syncedFor("gamma", day)}, 3,
			syncHint{"beta synced 12 days ago (oldest of 3)", "beta last synced 12 days ago (oldest of 3); run `aws-use sync [session]` to discover new roles"},
		},
		"an unparseable stamp still counts": {
			[]awsconfig.SSOSession{syncedFor("acme", 3*time.Hour), garbled}, 2,
			syncHint{"acme synced 3 hours ago (oldest of 2)", "acme last synced 3 hours ago (oldest of 2); run `aws-use sync [session]` to discover new roles"},
		},
		"no stamp parses":        {[]awsconfig.SSOSession{garbled, {Name: "delta"}}, 2, syncHint{}},
		"one, which won't parse": {[]awsconfig.SSOSession{garbled}, 1, syncHint{}},
	}
	for name, c := range cases {
		if got := newSyncHint(c.searched, c.configured, syncedAt); got != c.want {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

// visible is s without its ANSI styling.
func visible(s string) string {
	return regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(s, "")
}

func TestPickerShowsTheSyncHint(t *testing.T) {
	for _, c := range []struct {
		searched   []awsconfig.SSOSession
		configured int
	}{
		{[]awsconfig.SSOSession{syncedFor("acme", 12*day)}, 1},
		{[]awsconfig.SSOSession{syncedFor("beta", 12*day)}, 3},
		{[]awsconfig.SSOSession{syncedFor("acme", time.Hour), syncedFor("beta", 12*day), syncedFor("gamma", day)}, 3},
	} {
		hint := newSyncHint(c.searched, c.configured, syncedAt)
		p := newPicker(roleTitle(hint), []string{"acme-prod Admin"}, [][]string{{"acme-prod", "Admin"}},
			"zzz", hint.line, lipgloss.NewRenderer(io.Discard))
		view := visible(p.View())
		want := "account / role · " + hint.title + "\n"
		if !strings.HasPrefix(view, want) {
			t.Errorf("view doesn't start with %q:\n%s", want, view)
		}
		want = "  no matches: change the search, or esc to cancel\n  " + hint.line + "\n"
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
		// With a match, the hint line is not shown.
		p, _ = press(p, backspace, backspace, backspace)
		if strings.Contains(visible(p.View()), hint.line) {
			t.Errorf("hint shown with matches:\n%s", p.View())
		}
	}
	if got := roleTitle(syncHint{}); got != "account / role" {
		t.Errorf("title with no hint = %q", got)
	}
}

// stampedPortals is twoPortals with acme synced 12 days before syncedAt and
// beta's stamp betaSynced, each session with one role.
func stampedPortals(t *testing.T, betaSynced string) {
	t.Helper()
	stubAWS(t)
	fixClock(t)
	cfg := strings.Replace(twoPortals, "sso_region = us-east-1\n",
		"sso_region = us-east-1\naws_use_synced = "+syncedAt.Add(-12*day).Format(time.RFC3339)+"\n", 1)
	if betaSynced != "" {
		cfg += "aws_use_synced = " + betaSynced + "\n"
	}
	cfg += managedProfile("acme-prod-Admin", "acme", "111111111111", "acme-prod", "Admin") +
		managedProfile("beta-prod-Admin", "beta", "333333333333", "beta-prod", "Admin")
	writeConfig(t, cfg)
}

func TestPickerWrapsTheSyncHint(t *testing.T) {
	hint := newSyncHint([]awsconfig.SSOSession{syncedFor("acme", time.Hour), syncedFor("beta", 12*day)}, 2, syncedAt)
	p := newPicker(roleTitle(hint), []string{"acme-prod Admin"}, [][]string{{"acme-prod", "Admin"}},
		"zzz", hint.line, lipgloss.NewRenderer(io.Discard))
	m, _ := p.Update(tea.WindowSizeMsg{Width: 40, Height: 20})
	view := visible(m.(picker).View())
	start := strings.Index(view, "  beta last synced")
	if start < 0 {
		t.Fatalf("no hint in view:\n%s", view)
	}
	var words []string
	for _, line := range strings.Split(view[start:], "\n")[:3] {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("line %q is %d wide, over 40", line, w)
		}
		if !strings.HasPrefix(line, "  ") {
			t.Errorf("line %q is not indented", line)
		}
		words = append(words, strings.Fields(line)...)
	}
	if got := strings.Join(words, " "); got != hint.line {
		t.Errorf("wrapped hint reads %q, want %q", got, hint.line)
	}
}

func TestNoMatchErrorCarriesTheHint(t *testing.T) {
	threeHours := syncedAt.Add(-3 * time.Hour).Format(time.RFC3339)
	cases := map[string]struct {
		betaSynced string
		query      []string
		want       string
	}{
		"several searched": {threeHours, []string{"zzz"},
			"no account/role in acme, beta matches \"zzz\"\n  acme last synced 12 days ago (oldest of 2); run `aws-use sync [session]` to discover new roles"},
		"narrowed by a session word": {threeHours, []string{"beta", "zzz"},
			"no account/role in beta matches \"zzz\"\n  beta last synced 3 hours ago; run `aws-use sync beta` to discover new roles"},
		"one of several synced": {"", []string{"zzz"},
			"no account/role in acme matches \"zzz\"\n  acme last synced 12 days ago; run `aws-use sync acme` to discover new roles"},
		"an unparseable stamp": {"garbled", []string{"zzz"},
			"no account/role in acme, beta matches \"zzz\"\n  acme last synced 12 days ago (oldest of 2); run `aws-use sync [session]` to discover new roles"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			stampedPortals(t, c.betaSynced)
			_, _, err := capture(t, use(c.query...))
			if err == nil || err.Error() != c.want {
				t.Errorf("err %v, want %q", err, c.want)
			}
		})
	}
}

func TestNoMatchErrorWithNoStampThatParses(t *testing.T) {
	stampedPortals(t, "garbled")
	_, _, err := capture(t, use("beta", "zzz"))
	if want := `no account/role in beta matches "zzz"`; err == nil || err.Error() != want {
		t.Errorf("err %v, want %q", err, want)
	}
}

func TestSessionWithNoRolesHint(t *testing.T) {
	for name, tty := range map[string]bool{"terminal": true, "no terminal": false} {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, twoPortals)
			acmeAPI, _, _ := stubAWS(t)
			acmeAPI.grant("111111111111", "acme-prod", "Admin")
			if stderr, err := syncAll(t); err != nil {
				t.Fatalf("sync: %v\n%s", err, stderr)
			}
			interactive = func() bool { return tty }
			seen := stubPicker(t, "")
			_, _, err := capture(t, use("beta"))
			want := "no account/role in beta matches \"\"\n  beta last synced just now; run `aws-use sync beta` to discover new roles"
			if err == nil || err.Error() != want {
				t.Errorf("err %v, want %q", err, want)
			}
			if len(*seen) != 0 {
				t.Errorf("a picker opened: %+v", *seen)
			}
		})
	}
}

func TestPickerGetsTheHint(t *testing.T) {
	syncedAPIs(t)
	interactive = func() bool { return true }
	seen := stubPicker(t, "acme-prod-Admin")
	if _, stderr, err := capture(t, use("prdo")); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	want := syncHint{"acme synced just now (oldest of 2)",
		"acme last synced just now (oldest of 2); run `aws-use sync [session]` to discover new roles"}
	if len(*seen) != 1 || (*seen)[0].hint != want {
		t.Errorf("picker calls %+v, want hint %+v", *seen, want)
	}
}

// ageStamps sets every aws_use_synced in the config file to long ago.
func ageStamps(t *testing.T) {
	t.Helper()
	path := os.Getenv("AWS_CONFIG_FILE")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := regexp.MustCompile(`(?m)^aws_use_synced = .*$`).ReplaceAll(b, []byte("aws_use_synced = 2020-01-01T00:00:00Z"))
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGoneRoleRepickHintIsFresh(t *testing.T) {
	acmeAPI, _, _ := syncedAPIs(t)
	interactive = func() bool { return true }
	ageStamps(t)
	acmeAPI.revoke("111111111111", "ReadOnly")
	seen := stubPicker(t, "acme-prod-Admin")
	if _, stderr, err := capture(t, use("prod", "readonly")); err != nil {
		t.Fatalf("switch: %v\n%s", err, stderr)
	}
	want := syncHint{"acme synced just now", "acme last synced just now; run `aws-use sync acme` to discover new roles"}
	if len(*seen) != 1 || (*seen)[0].hint != want {
		t.Errorf("picker calls %+v, want hint %+v", *seen, want)
	}
}

func TestLsSyncAges(t *testing.T) {
	stampedPortals(t, "garbled")
	plain, _, err := capture(t, ls)
	if err != nil {
		t.Fatal(err)
	}
	stampedPortals(t, syncedAt.Add(-3*time.Hour).Format(time.RFC3339))
	out, stderr, err := capture(t, ls)
	if err != nil {
		t.Fatal(err)
	}
	if out != plain || !strings.Contains(out, "beta-prod") {
		t.Errorf("stdout changed with the stamps:\n%s\nvs\n%s", out, plain)
	}
	if want := "acme: synced 12 days ago\nbeta: synced 3 hours ago\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}

	stampedPortals(t, "garbled")
	if _, stderr, _ = capture(t, ls); stderr != "acme: synced 12 days ago\n" {
		t.Errorf("with beta's stamp garbled, stderr %q", stderr)
	}
	if _, stderr, _ = capture(t, lsFilter("beta")); stderr != "" {
		t.Errorf("ls beta with its stamp garbled, stderr %q", stderr)
	}
}

func TestLsNoMatchErrorCarriesTheHint(t *testing.T) {
	threeHours := syncedAt.Add(-3 * time.Hour).Format(time.RFC3339)
	cases := map[string]struct {
		betaSynced string
		filter     []string
		want       string
	}{
		"every session": {threeHours, []string{"zzz"},
			"no account/role matches \"zzz\"\n  acme last synced 12 days ago (oldest of 2); run `aws-use sync [session]` to discover new roles"},
		"a session word": {threeHours, []string{"beta", "zzz"},
			"no account/role matches \"beta zzz\"\n  beta last synced 3 hours ago; run `aws-use sync beta` to discover new roles"},
		"no stamp that parses": {"garbled", []string{"beta", "zzz"},
			`no account/role matches "beta zzz"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			stampedPortals(t, c.betaSynced)
			out, stderr, err := capture(t, lsFilter(c.filter...))
			if err == nil || err.Error() != c.want {
				t.Errorf("err %v, want %q", err, c.want)
			}
			if out != "" || stderr != "" {
				t.Errorf("stdout %q, stderr %q, want neither", out, stderr)
			}
		})
	}
}

func TestSyncBracketedSession(t *testing.T) {
	writeConfig(t, twoPortals)
	stubAWS(t)
	_, err := syncAll(t, "[acme]")
	if want := `no session named "[acme]"; drop the brackets: aws-use sync acme`; err == nil || err.Error() != want {
		t.Errorf("err %v, want %q", err, want)
	}
	_, err = syncAll(t, "[nope]")
	if want := `no session named "[nope]"; configured sessions: acme, beta`; err == nil || err.Error() != want {
		t.Errorf("err %v, want %q", err, want)
	}
}
