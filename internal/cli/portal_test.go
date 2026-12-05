package cli

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ssoapi "github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
	"gopkg.in/ini.v1"
)

// prompt is one askText call a test saw.
type prompt struct {
	title, value string
	rejected     []string // answers validate turned down, in order
}

// prompts stubs askText and makes the terminal interactive. Each title takes
// its answers in order; an answer validate rejects is recorded and the next
// one tried, as the form re-asks. An empty answer takes the field's value.
func prompts(t *testing.T, answers map[string][]string) *[]prompt {
	t.Helper()
	interactive = func() bool { return true }
	var seen []prompt
	askText = func(title, value, _ string, validate func(string) error) (string, error) {
		p := prompt{title: title, value: value}
		defer func() { seen = append(seen, p) }()
		queue := answers[title]
		for len(queue) > 0 {
			a := queue[0]
			queue = queue[1:]
			answers[title] = queue
			if a == "" {
				a = value
			}
			if err := validate(a); err != nil {
				p.rejected = append(p.rejected, a)
				continue
			}
			return a, nil
		}
		t.Errorf("prompt %q ran out of answers (value %q, rejected %q)", title, value, p.rejected)
		return "", errors.New("no answer")
	}
	return &seen
}

func titles(ps []prompt) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.title)
	}
	return out
}

func readConfig(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(awsconfig.Path())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

const (
	titleURL     = "AWS access portal start URL"
	titleRegion  = "SSO region"
	titleDefault = "Default region for new profiles"
	titleName    = "Session name"
)

func TestSyncStartURLAddsThePortal(t *testing.T) {
	writeConfig(t, "")
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	seen := prompts(t, map[string][]string{titleRegion: {"us-east-1"}, titleDefault: {"eu-west-1"}, titleName: {""}})

	stderr, err := syncAll(t, "https://acme.awsapps.com/start/#/")
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if got := titles(*seen); !reflect.DeepEqual(got, []string{titleRegion, titleDefault, titleName}) {
		t.Errorf("prompted %q", got)
	}
	if (*seen)[1].value != "us-east-1" {
		t.Errorf("default region pre-filled with %q, want the SSO region", (*seen)[1].value)
	}
	if (*seen)[2].value != "acme" {
		t.Errorf("session name defaulted to %q, want acme", (*seen)[2].value)
	}

	f, err := ini.Load(awsconfig.Path())
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for _, sec := range f.Sections() {
		if strings.HasPrefix(sec.Name(), "sso-session ") {
			blocks = append(blocks, sec.Name())
		}
	}
	if !reflect.DeepEqual(blocks, []string{"sso-session acme"}) {
		t.Fatalf("session blocks %q", blocks)
	}
	sec := f.Section("sso-session acme")
	want := []string{"sso_start_url", "sso_region", "sso_registration_scopes", "aws_use_default_region", "aws_use_synced"}
	if got := sec.KeyStrings(); !reflect.DeepEqual(got, want) {
		t.Errorf("keys %q, want %q", got, want)
	}
	if sec.Key("sso_start_url").String() != "https://acme.awsapps.com/start" ||
		sec.Key("sso_region").String() != "us-east-1" ||
		sec.Key("sso_registration_scopes").String() != "sso:account:access" ||
		sec.Key("aws_use_default_region").String() != "eu-west-1" {
		t.Errorf("block %v", sec.KeysHash())
	}
	if p := mustProfile(t, "acme-prod-Admin"); p.SSOSession != "acme" || !p.Managed || p.Region != "eu-west-1" {
		t.Errorf("profile %+v", p)
	}
}

func TestValidateDefaultRegion(t *testing.T) {
	if err := validateDefaultRegion(""); err == nil || !strings.Contains(err.Error(), "region new profiles get") {
		t.Errorf("empty answer: %v", err)
	}
	if err := validateDefaultRegion("US East"); err == nil {
		t.Error("a value that isn't a region code was accepted")
	}
	if err := validateDefaultRegion("eu-west-1"); err != nil {
		t.Errorf("eu-west-1: %v", err)
	}
}

func TestSyncStartURLOfAConfiguredSession(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, _, tr := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	seen := prompts(t, map[string][]string{})

	if stderr, err := syncAll(t, "HTTPS://Acme.awsapps.com/start/#/"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if len(*seen) != 0 {
		t.Errorf("prompted %q", titles(*seen))
	}
	sessions, _ := awsconfig.SSOSessions()
	if len(sessions) != 2 || sessions[0].Synced == "" || sessions[1].Synced != "" ||
		sessions[0].StartURL != "https://acme.awsapps.com/start" {
		t.Errorf("sessions %+v", sessions)
	}
	if tr.listAccounts != 1 {
		t.Errorf("synced %d sessions, want acme only", tr.listAccounts)
	}
}

func TestSyncStartURLNameTaken(t *testing.T) {
	writeConfig(t, twoPortals)
	_, betaAPI, _ := stubAWS(t)
	betaAPI.grant("333333333333", "other-prod", "Admin")
	before := readConfig(t)
	seen := prompts(t, map[string][]string{
		titleRegion:  {""},
		titleDefault: {""},
		titleName:    {"", "Acme", "other"},
	})

	stderr, err := syncAll(t, "https://acme.portal.us-west-2.app.aws/start")
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	name := (*seen)[2]
	if name.value != "acme" || !reflect.DeepEqual(name.rejected, []string{"acme", "Acme"}) {
		t.Errorf("name prompt %+v", name)
	}
	if err := validateSessionName("ACME", []awsconfig.SSOSession{{Name: "acme", StartURL: "https://acme.awsapps.com/start"}}); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Errorf("taken name: %v", err)
	}
	after := readConfig(t)
	acmeBlock := before[:strings.Index(before, "[sso-session beta]")]
	if !strings.HasPrefix(after, acmeBlock) {
		t.Errorf("acme's block changed:\n%s", after)
	}
	sessions, _ := awsconfig.SSOSessions()
	if len(sessions) != 3 || sessions[2].Name != "other" || sessions[2].Region != "us-west-2" {
		t.Errorf("sessions %+v", sessions)
	}
}

func TestPortalRegion(t *testing.T) {
	for in, want := range map[string]string{
		"https://d-1234567890.portal.us-east-2.app.aws":       "us-east-2",
		"https://d-1234567890.portal.eu-west-1.app.aws/start": "eu-west-1",
		"https://acme.awsapps.com/start":                      "",
		"https://portal.us-east-2.app.aws":                    "",
	} {
		u, _ := url.Parse(in)
		if got := portalRegion(u); got != want {
			t.Errorf("portalRegion(%s) = %q, want %q", in, got, want)
		}
	}
	if validateRegion("") == nil {
		t.Error("an empty region was accepted")
	}
	for _, bad := range []string{"-dev", ".dev", "my dev", ""} {
		if validateSessionName(bad, nil) == nil {
			t.Errorf("session name %q was accepted", bad)
		}
	}
}

func TestSessionNameRejectsCommandWords(t *testing.T) {
	words := commandWords()
	for _, w := range []string{"help", "completion", "open"} {
		if !words[w] {
			t.Errorf("%s is not a command word", w)
		}
	}
	for w := range words {
		for _, name := range []string{w, strings.ToUpper(w)} {
			if err := validateSessionName(name, nil); err == nil || !strings.Contains(err.Error(), "`aws-use "+w+"`") {
				t.Errorf("session name %q: %v", name, err)
			}
		}
	}
	if err := validateSessionName("prod", nil); err != nil {
		t.Errorf("session name prod: %v", err)
	}
}

func TestSyncStartURLNameIsACommand(t *testing.T) {
	writeConfig(t, twoPortals)
	_, betaAPI, _ := stubAWS(t)
	betaAPI.grant("333333333333", "other-prod", "Admin")
	seen := prompts(t, map[string][]string{
		titleRegion:  {""},
		titleDefault: {""},
		titleName:    {"LS", "other"},
	})

	if stderr, err := syncAll(t, "https://acme.portal.us-west-2.app.aws/start"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if name := (*seen)[2]; !reflect.DeepEqual(name.rejected, []string{"LS"}) {
		t.Errorf("name prompt %+v", name)
	}
	sessions, _ := awsconfig.SSOSessions()
	if len(sessions) != 3 || sessions[2].Name != "other" {
		t.Errorf("sessions %+v", sessions)
	}
}

func TestSyncStartURLCollisionWarns(t *testing.T) {
	writeConfig(t, `[sso-session acme]
sso_start_url = https://acme.awsapps.com/start
sso_region = us-east-1
`)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "prod", "Admin")
	betaAPI.grant("333333333333", "prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	prompts(t, map[string][]string{titleRegion: {"us-west-2"}, titleDefault: {""}, titleName: {""}})

	stderr, err := syncAll(t, "https://beta.awsapps.com/start")
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if p := mustProfile(t, "prod-Admin"); p.SSOSession != "acme" || p.AccountID != "111111111111" {
		t.Errorf("acme's block changed: %+v", p)
	}
	if !strings.Contains(stderr, "warning: skipped beta prod (333333333333) Admin") ||
		!strings.Contains(stderr, "add {session} to AWS_USE_PROFILE_TEMPLATE") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

func use(args ...string) func() error {
	return func() error { return runUse(context.Background(), args) }
}

func consoleCmd(args ...string) func() error {
	return func() error { return runConsole(context.Background(), args, consoleOpts{printOnly: true}) }
}

func TestFirstUseOnboards(t *testing.T) {
	for name, cmd := range map[string]func() error{"switch": use(), "ls": ls, "console": consoleCmd("prod")} {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, "")
			acmeAPI, _, _ := stubAWS(t)
			acmeAPI.grant("111111111111", "acme-prod", "Admin")
			seen := prompts(t, map[string][]string{
				titleURL: {"https://acme.awsapps.com/start"}, titleRegion: {"us-east-1"}, titleDefault: {""}, titleName: {""},
			})
			out, stderr, err := capture(t, cmd)
			if err != nil {
				t.Fatalf("%v\n%s", err, stderr)
			}
			if got := titles(*seen); !reflect.DeepEqual(got, []string{titleURL, titleRegion, titleDefault, titleName}) {
				t.Errorf("prompted %q", got)
			}
			if !strings.Contains(out, map[string]string{
				"switch":  "export AWS_PROFILE=acme-prod-Admin\n",
				"ls":      "acme-prod (111111111111)",
				"console": "111111111111",
			}[name]) {
				t.Errorf("stdout %q", out)
			}
			if name == "switch" && out != "export AWS_PROFILE=acme-prod-Admin\n" {
				t.Errorf("stdout holds more than the export: %q", out)
			}
		})
	}
}

// unsyncedPortals is twoPortals with acme synced and beta never synced.
func unsyncedPortals(t *testing.T) (acmeAPI, betaAPI *stubSSO, tr *tracker) {
	t.Helper()
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, tr = stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	return acmeAPI, betaAPI, tr
}

func TestFirstUseSyncsAnUnsyncedSession(t *testing.T) {
	for name, cmd := range map[string]func() error{"switch": use("beta"), "ls": ls, "console": consoleCmd("beta", "prod")} {
		t.Run(name, func(t *testing.T) {
			unsyncedPortals(t)
			prompts(t, map[string][]string{})
			out, stderr, err := capture(t, cmd)
			if err != nil {
				t.Fatalf("%v\n%s", err, stderr)
			}
			if !strings.Contains(stderr, "beta:\n  added    beta-prod-Admin\n") {
				t.Errorf("beta wasn't synced first:\n%s", stderr)
			}
			if !strings.Contains(out, map[string]string{
				"switch": "export AWS_PROFILE=beta-prod-Admin\n", "ls": "beta-prod (333333333333)", "console": "333333333333",
			}[name]) {
				t.Errorf("stdout %q", out)
			}
			if name == "switch" && out != "export AWS_PROFILE=beta-prod-Admin\n" {
				t.Errorf("stdout holds more than the export: %q", out)
			}
		})
	}

	// ls with a session word syncs that session alone.
	for word, want := range map[string]struct{ synced, out string }{
		"beta": {"beta:\n  added    beta-prod-Admin\n", "beta-prod (333333333333)"},
		"acme": {"", "acme-prod (111111111111)"},
	} {
		t.Run("ls "+word, func(t *testing.T) {
			unsyncedPortals(t)
			prompts(t, map[string][]string{})
			out, stderr, err := capture(t, lsFilter(word))
			if err != nil {
				t.Fatalf("%v\n%s", err, stderr)
			}
			if !strings.Contains(stderr, want.synced) || (want.synced == "" && strings.Contains(stderr, "beta")) {
				t.Errorf("stderr:\n%s", stderr)
			}
			if !strings.Contains(out, want.out) || strings.Count(out, "\n") != 2 {
				t.Errorf("stdout %q", out)
			}
		})
	}

	// Each branch of the role check, after the first-use sync, still leaves
	// only the export on stdout, or nothing when the reopened picker is cancelled.
	gone := func(s *stubSSO, in *ssoapi.ListAccountRolesInput) ([]string, error) {
		s.revoke(aws.ToString(in.AccountId), "Admin")
		return s.roles[aws.ToString(in.AccountId)], nil
	}
	for branch, tc := range map[string]struct {
		check  func(*stubSSO, *ssoapi.ListAccountRolesInput) ([]string, error)
		choose string
		want   string
	}{
		"role gone":           {gone, "beta-prod-ReadOnly", "export AWS_PROFILE=beta-prod-ReadOnly\n"},
		"role gone, cancel":   {gone, "", ""},
		"token refused":       {checkAnswers(errTokenRefused), "", "export AWS_PROFILE=beta-prod-Admin\n"},
		"token refused twice": {checkAnswers(errTokenRefused, errTokenRefused), "", "export AWS_PROFILE=beta-prod-Admin\n"},
		"throttled":           {checkAnswers(&ssotypes.TooManyRequestsException{}), "", "export AWS_PROFILE=beta-prod-Admin\n"},
	} {
		t.Run("switch, "+branch, func(t *testing.T) {
			_, betaAPI, _ := unsyncedPortals(t)
			betaAPI.roles["333333333333"] = []string{"Admin", "ReadOnly"}
			betaAPI.check = tc.check
			prompts(t, map[string][]string{})
			stubPicker(t, tc.choose)
			countLogins(t)
			out, stderr, _ := capture(t, use("beta", "admin"))
			if !strings.Contains(stderr, "beta:\n  added    beta-prod-Admin\n") {
				t.Errorf("beta wasn't synced first:\n%s", stderr)
			}
			if out != tc.want {
				t.Errorf("stdout %q, want %q\n%s", out, tc.want, stderr)
			}
		})
	}
}

func TestConsoleOnTheActiveProfileNeverSyncs(t *testing.T) {
	writeConfig(t, twoPortals+
		"\n[profile beta-prod-Admin]\nsso_session = beta\nsso_account_id = 333333333333\nsso_role_name = Admin\nregion = us-west-2\naws_use_managed = true\naws_use_account_name = beta-prod\n")
	_, _, tr := stubAWS(t)
	seen := prompts(t, map[string][]string{})
	// Without a token to be had silently, the role check is skipped too.
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
	t.Setenv("AWS_PROFILE", "beta-prod-Admin")

	out, stderr, err := capture(t, consoleCmd())
	if err != nil || !strings.Contains(out, "333333333333") {
		t.Errorf("console: %q, %v\n%s", out, err, stderr)
	}
	if len(*seen) != 0 || tr.calls() != 0 {
		t.Errorf("prompted %q, made %d SSO calls", titles(*seen), tr.calls())
	}
}

func TestFirstUseSyncScope(t *testing.T) {
	t.Run("a switch onto acme leaves beta alone", func(t *testing.T) {
		_, _, tr := unsyncedPortals(t)
		prompts(t, map[string][]string{})
		tr.listAccounts = 0
		silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
			t.Errorf("signed in to %s", session)
			return "", sso.NoToken
		}
		out, _, err := capture(t, use("acme"))
		if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" || tr.listAccounts != 0 {
			t.Errorf("switch: %q, %v, %d discoveries", out, err, tr.listAccounts)
		}
		if sessions, _ := awsconfig.SSOSessions(); sessions[1].Synced != "" {
			t.Error("beta was synced")
		}
	})
	t.Run("a switch onto beta fails with its sync", func(t *testing.T) {
		_, betaAPI, _ := unsyncedPortals(t)
		prompts(t, map[string][]string{})
		betaAPI.fail = errors.New("portal unreachable")
		out, stderr, err := capture(t, use("beta"))
		if err == nil || !strings.Contains(err.Error(), "sync failed for beta") || out != "" {
			t.Errorf("switch: %q, %v", out, err)
		}
		if !strings.Contains(stderr, "beta: sync failed: ") || !strings.Contains(stderr, "portal unreachable") {
			t.Errorf("stderr:\n%s", stderr)
		}
	})
	t.Run("ls lists acme when beta's sync fails", func(t *testing.T) {
		_, betaAPI, _ := unsyncedPortals(t)
		prompts(t, map[string][]string{})
		betaAPI.fail = errors.New("portal unreachable")
		out, stderr, err := capture(t, ls)
		if err == nil {
			t.Error("ls should exit non-zero")
		}
		if !strings.Contains(out, "acme-prod (111111111111)") || strings.Contains(out, "beta") {
			t.Errorf("stdout:\n%s", out)
		}
		if !strings.Contains(stderr, "beta: sync failed") {
			t.Errorf("stderr:\n%s", stderr)
		}
	})
}

// declineBeta has beta need a browser sign-in, which is declined, and keeps
// its portal when asked.
func declineBeta(t *testing.T) *[]string {
	t.Helper()
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		if session == "beta" {
			return "", sso.NoToken
		}
		return "token", sso.Cached
	}
	return answers(t, map[string]bool{"beta: sign-in needed": false, "Remove portal beta": false})
}

func TestDeclinedFirstUseSync(t *testing.T) {
	for name, cmd := range map[string]func() error{"switch": use("beta"), "console": consoleCmd("beta")} {
		t.Run(name, func(t *testing.T) {
			unsyncedPortals(t)
			prompts(t, map[string][]string{})
			asked := declineBeta(t)
			out, stderr, err := capture(t, cmd)
			if err == nil || out != "" {
				t.Errorf("%q, %v; want no stdout and an error", out, err)
			}
			if !strings.Contains(stderr, declinedAndKept("beta")) {
				t.Errorf("stderr:\n%s", stderr)
			}
			if len(*asked) != 2 || !strings.HasPrefix((*asked)[1], "Remove portal beta") {
				t.Errorf("asked %q", *asked)
			}
		})
	}
	t.Run("ls", func(t *testing.T) {
		unsyncedPortals(t)
		prompts(t, map[string][]string{})
		declineBeta(t)
		out, stderr, err := capture(t, ls)
		if err != nil {
			t.Errorf("a declined session made ls fail: %v", err)
		}
		if !strings.Contains(out, "acme-prod (111111111111)") || strings.Contains(out, "beta") ||
			!strings.Contains(stderr, declinedAndKept("beta")) {
			t.Errorf("stdout:\n%s\nstderr:\n%s", out, stderr)
		}
	})
}

// declineNewPortal has every session need a browser sign-in, which is
// declined; any other question fails the test.
func declineNewPortal(t *testing.T) *[]string {
	t.Helper()
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
	return answers(t, map[string]bool{"acme: sign-in needed": false})
}

func TestDeclinedAddWritesNothing(t *testing.T) {
	t.Run("sync <start-url>", func(t *testing.T) {
		writeConfig(t, "# mine\n[profile mine]\nregion = us-east-1\n")
		stubAWS(t)
		before := readConfig(t)
		prompts(t, map[string][]string{titleRegion: {"us-east-1"}, titleDefault: {""}, titleName: {""}})
		asked := declineNewPortal(t)
		stderr, err := syncAll(t, "https://acme.awsapps.com/start")
		if err != nil {
			t.Errorf("sync: %v", err)
		}
		if readConfig(t) != before {
			t.Errorf("config changed:\n%s", readConfig(t))
		}
		if len(*asked) != 1 || !strings.Contains(stderr, "acme: skipped (sign-in declined)\n") {
			t.Errorf("asked %q; stderr:\n%s", *asked, stderr)
		}
	})
	for name, cmd := range map[string]func() error{"switch": use(), "console": consoleCmd(), "ls": ls} {
		t.Run("onboarding "+name, func(t *testing.T) {
			writeConfig(t, "")
			stubAWS(t)
			prompts(t, map[string][]string{
				titleURL: {"https://acme.awsapps.com/start"}, titleRegion: {"us-east-1"}, titleDefault: {""}, titleName: {""},
			})
			declineNewPortal(t)
			out, _, err := capture(t, cmd)
			if readConfig(t) != "" {
				t.Errorf("config written:\n%s", readConfig(t))
			}
			if out != "" {
				t.Errorf("stdout %q", out)
			}
			if name == "ls" && err != nil {
				t.Errorf("ls: %v; want exit 0", err)
			}
			if name != "ls" && !errors.Is(err, errNoPortalAdded) {
				t.Errorf("%s: %v; want %v", name, err, errNoPortalAdded)
			}
		})
	}
}

func TestAddCreatesTheConfigDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".aws", "config")
	t.Setenv("AWS_CONFIG_FILE", path)
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	prompts(t, map[string][]string{titleRegion: {"us-east-1"}, titleDefault: {""}, titleName: {""}})
	if stderr, err := syncAll(t, "https://acme.awsapps.com/start"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", info.Mode().Perm())
	}
}

func TestSyncWithNoPortals(t *testing.T) {
	writeConfig(t, "")
	stubAWS(t)
	_, err := syncAll(t)
	if err == nil || !strings.Contains(err.Error(), "`aws-use sync <start-url>`") || strings.Contains(err.Error(), "aws configure sso") {
		t.Errorf("sync: %v", err)
	}
}

func TestWithoutATerminalNothingPrompts(t *testing.T) {
	// stubAWS leaves the terminal non-interactive, and fails the test on any
	// prompt or question.
	for name, cmd := range map[string]func() error{"switch": use(), "ls": ls, "console": consoleCmd("prod")} {
		t.Run("no sessions "+name, func(t *testing.T) {
			writeConfig(t, "")
			stubAWS(t)
			_, _, err := capture(t, cmd)
			if err == nil || !strings.Contains(err.Error(), "`aws-use sync <start-url>`") {
				t.Errorf("%v", err)
			}
		})
	}
	for name, cmd := range map[string]func() error{"switch": use("beta"), "ls": ls, "console": consoleCmd("beta")} {
		t.Run("unsynced "+name, func(t *testing.T) {
			unsyncedPortals(t)
			_, stderr, err := capture(t, cmd)
			if err == nil || !strings.Contains(err.Error()+stderr, "`aws-use sync beta`") {
				t.Errorf("%v\n%s", err, stderr)
			}
		})
	}
}

func TestTextFormQuitKeys(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		quit        bool // bubbletea quits at the first key, as on SIGTERM
		want        string
		wantErr     func(error) bool
	}{
		{"esc", "\x1b", false, "", func(err error) bool { return errors.Is(err, huh.ErrUserAborted) }},
		{"ctrl+c", "\x03", false, "", func(err error) bool { return errors.Is(err, huh.ErrUserAborted) }},
		{"answer", "b\r", false, "ab", func(err error) bool { return err == nil }},
		{"terminated", "b\r", true, "", func(err error) bool {
			return err != nil && !errors.Is(err, huh.ErrUserAborted) && err.Error() == "prompt: terminated"
		}},
	} {
		value := "a"
		got, err := runTextForm(testTextForm(&value, tc.input, tc.quit), &value)
		if got != tc.want || !tc.wantErr(err) {
			t.Errorf("%s: runTextForm() = %q, %v", tc.name, got, err)
		}
	}
}

func TestTextFormAccessibleSubmit(t *testing.T) {
	t.Setenv("TERM", "dumb")
	value := "a"
	form := textForm("Session name", &value, "", func(string) error { return nil }).
		WithInput(strings.NewReader("acme\n")).WithOutput(io.Discard)
	if got, err := runTextForm(form, &value); got != "acme" || err != nil {
		t.Errorf("runTextForm() = %q, %v; want the answer", got, err)
	}
}

// testTextForm is a textForm writing to value that reads input. With quit,
// bubbletea quits at the first key without a submit, as it does on SIGTERM.
func testTextForm(value *string, input string, quit bool) *huh.Form {
	form := textForm("Session name", value, "", func(string) error { return nil })
	if quit {
		// WithProgramOptions replaces huh's defaults: keep the one the output
		// set below does not restore.
		form = form.WithProgramOptions(tea.WithReportFocus(), tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
			if _, ok := msg.(tea.KeyMsg); ok {
				return tea.QuitMsg{}
			}
			return msg
		}))
	}
	return form.WithInput(strings.NewReader(input)).WithOutput(io.Discard).WithTimeout(5 * time.Second)
}

func TestTerminatedPromptWritesNothing(t *testing.T) {
	writeConfig(t, "# mine\n[profile mine]\nregion = us-east-1\n")
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	before := readConfig(t)
	interactive = func() bool { return true }
	askText = func(title, value, _ string, _ func(string) error) (string, error) {
		if title != titleName {
			return "us-east-1", nil
		}
		return runTextForm(testTextForm(&value, "\r", true), &value)
	}
	if _, err := syncAll(t, "https://acme.awsapps.com/start"); err == nil || err.Error() != "prompt: terminated" {
		t.Errorf("sync: %v", err)
	}
	if readConfig(t) != before {
		t.Errorf("config changed:\n%s", readConfig(t))
	}
}
