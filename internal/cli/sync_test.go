package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ssoapi "github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/aws/smithy-go"
	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
)

// twoPortals has two sessions, each in its own region so the stub SSO client
// can tell them apart.
const twoPortals = `[sso-session acme]
sso_start_url = https://acme.awsapps.com/start
sso_region = us-east-1

[sso-session beta]
sso_start_url = https://beta.awsapps.com/start
sso_region = us-west-2
`

// tracker counts what the stub SSO clients were asked to do.
type tracker struct {
	mu           sync.Mutex
	clients      int
	listAccounts int
	listRoles    int // discovery's ListAccountRoles calls
	roleChecks   int // the role check's ListAccountRoles calls
	inflight     map[string]int
	maxInflight  map[string]int
	overlapped   bool // ListAccountRoles calls of two sessions ran at once
}

func (tr *tracker) calls() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.clients + tr.listAccounts + tr.listRoles + tr.roleChecks
}

// stubSSO is one session's SSO API: accounts, by ID, with their roles.
type stubSSO struct {
	session  string
	accounts []ssotypes.AccountInfo
	roles    map[string][]string
	fail     error
	tr       *tracker
	// checks records each role check's ListAccountRoles call. check, when
	// set, answers them with the roles to list or an error; otherwise they
	// list the roles granted, as discovery's do.
	checks []*ssoapi.ListAccountRolesInput
	check  func(s *stubSSO, in *ssoapi.ListAccountRolesInput) ([]string, error)
	hang   bool // the role check's listing waits for its context to end
	// logouts records the access token of each Logout call; logoutErr answers
	// them.
	logouts   []string
	logoutErr error
}

func (s *stubSSO) Logout(_ context.Context, in *ssoapi.LogoutInput, _ ...func(*ssoapi.Options)) (*ssoapi.LogoutOutput, error) {
	s.tr.mu.Lock()
	defer s.tr.mu.Unlock()
	s.logouts = append(s.logouts, aws.ToString(in.AccessToken))
	return &ssoapi.LogoutOutput{}, s.logoutErr
}

// errAccountGone is an answer the portal may give a listing of an account the
// user has lost every role in: an error the SSO API does not model, so it
// arrives as a generic API error.
var errAccountGone = &smithy.GenericAPIError{Code: "ForbiddenException", Message: "No access"}

var errTokenRefused = &ssotypes.UnauthorizedException{Message: aws.String("Session token not found or invalid")}

// ssoClient is one client newSSOClient hands out over a stub. Discovery lists
// the accounts before their roles and the role check lists one account's roles
// alone, so a ListAccountRoles call on a client that has not listed accounts
// is a role check.
type ssoClient struct {
	*stubSSO
	discovering atomic.Bool
}

func (c *ssoClient) ListAccounts(ctx context.Context, in *ssoapi.ListAccountsInput, opts ...func(*ssoapi.Options)) (*ssoapi.ListAccountsOutput, error) {
	c.discovering.Store(true)
	return c.stubSSO.ListAccounts(ctx, in, opts...)
}

func (c *ssoClient) ListAccountRoles(ctx context.Context, in *ssoapi.ListAccountRolesInput, opts ...func(*ssoapi.Options)) (*ssoapi.ListAccountRolesOutput, error) {
	if c.discovering.Load() {
		return c.stubSSO.ListAccountRoles(ctx, in, opts...)
	}
	return c.checkRoles(ctx, in)
}

// checkRoles answers the role check's ListAccountRoles call.
func (s *stubSSO) checkRoles(ctx context.Context, in *ssoapi.ListAccountRolesInput) (*ssoapi.ListAccountRolesOutput, error) {
	s.tr.mu.Lock()
	s.tr.roleChecks++
	s.checks = append(s.checks, in)
	s.tr.mu.Unlock()
	if s.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	roles := s.roles[aws.ToString(in.AccountId)]
	if s.check != nil {
		var err error
		if roles, err = s.check(s, in); err != nil {
			return nil, err
		}
	}
	return roleList(in.AccountId, roles), nil
}

// checkAnswers returns a check that gives errs in order, then lists the roles
// granted.
func checkAnswers(errs ...error) func(*stubSSO, *ssoapi.ListAccountRolesInput) ([]string, error) {
	return func(s *stubSSO, in *ssoapi.ListAccountRolesInput) ([]string, error) {
		if len(errs) == 0 {
			return s.roles[aws.ToString(in.AccountId)], nil
		}
		err := errs[0]
		errs = errs[1:]
		return nil, err
	}
}

// revoke removes a role from an account the stub grants.
func (s *stubSSO) revoke(id, role string) {
	s.roles[id] = slices.DeleteFunc(slices.Clone(s.roles[id]), func(r string) bool { return r == role })
}

func (s *stubSSO) ListAccounts(context.Context, *ssoapi.ListAccountsInput, ...func(*ssoapi.Options)) (*ssoapi.ListAccountsOutput, error) {
	s.tr.mu.Lock()
	s.tr.listAccounts++
	s.tr.mu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	return &ssoapi.ListAccountsOutput{AccountList: s.accounts}, nil
}

func (s *stubSSO) ListAccountRoles(_ context.Context, in *ssoapi.ListAccountRolesInput, _ ...func(*ssoapi.Options)) (*ssoapi.ListAccountRolesOutput, error) {
	tr := s.tr
	tr.mu.Lock()
	tr.listRoles++
	tr.inflight[s.session]++
	tr.maxInflight[s.session] = max(tr.maxInflight[s.session], tr.inflight[s.session])
	for other, n := range tr.inflight {
		if other != s.session && n > 0 {
			tr.overlapped = true
		}
	}
	tr.mu.Unlock()

	time.Sleep(5 * time.Millisecond)

	tr.mu.Lock()
	tr.inflight[s.session]--
	tr.mu.Unlock()
	return roleList(in.AccountId, s.roles[aws.ToString(in.AccountId)]), nil
}

// roleList is a one-page ListAccountRoles answer listing roles in an account.
func roleList(accountID *string, roles []string) *ssoapi.ListAccountRolesOutput {
	var out ssoapi.ListAccountRolesOutput
	for _, r := range roles {
		out.RoleList = append(out.RoleList, ssotypes.RoleInfo{RoleName: aws.String(r), AccountId: accountID})
	}
	return &out
}

// grant adds an account and its roles to the stub.
func (s *stubSSO) grant(id, name string, roles ...string) *stubSSO {
	s.accounts = append(s.accounts, ssotypes.AccountInfo{AccountId: aws.String(id), AccountName: aws.String(name)})
	if s.roles == nil {
		s.roles = map[string][]string{}
	}
	s.roles[id] = roles
	return s
}

// stubAWS replaces the SSO client and token source for one test: acme gets
// the us-east-1 stub and beta the us-west-2 one. Tokens are handed out without
// a login, and HOME and XDG_STATE_HOME are emptied so no real token cache or
// usage history is read. Profiles are named {account}-{role}, leaving the
// session out, so names can collide.
func stubAWS(t *testing.T) (acmeAPI, betaAPI *stubSSO, tr *tracker) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AWS_CREDENTIAL_DAEMON_SOCKET", "") // so any credsd is looked for under HOME
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "{account}-{role}")
	tr = &tracker{inflight: map[string]int{}, maxInflight: map[string]int{}}
	acmeAPI = &stubSSO{session: "acme", tr: tr}
	betaAPI = &stubSSO{session: "beta", tr: tr}
	byRegion := map[string]*stubSSO{"us-east-1": acmeAPI, "us-west-2": betaAPI}

	oldClient, oldToken, oldSilent, oldLogin, oldAsk := newSSOClient, acquireToken, silentToken, login, ask
	oldInteractive, oldAskText := interactive, askText
	interactive = func() bool { return false }
	askText = func(title, _, _ string, _ func(string) error) (string, error) {
		t.Errorf("unexpected prompt %q", title)
		return "", errors.New("no prompts in tests")
	}
	newSSOClient = func(region string) (sso.Client, error) {
		tr.mu.Lock()
		tr.clients++
		tr.mu.Unlock()
		return &ssoClient{stubSSO: byRegion[region]}, nil
	}
	acquireToken = func(context.Context, string, string, string, func() (string, error)) (string, error) {
		return "token", nil
	}
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "token", sso.Cached }
	login = func(_ context.Context, session, _, _ string, _ []string) (string, error) {
		t.Errorf("unexpected browser sign-in to %s", session)
		return "", errors.New("no browser in tests")
	}
	ask = func(question string, _ bool) (bool, bool) {
		t.Errorf("unexpected question %q", question)
		return false, true
	}
	t.Cleanup(func() {
		newSSOClient, acquireToken, silentToken, login, ask = oldClient, oldToken, oldSilent, oldLogin, oldAsk
		interactive, askText = oldInteractive, oldAskText
	})
	return acmeAPI, betaAPI, tr
}

// capture runs fn with stdout and stderr going to pipes, and returns what each
// received.
func capture(t *testing.T, fn func() error) (stdout, stderr string, err error) {
	t.Helper()
	read := func(f **os.File) (func() string, func()) {
		r, w, perr := os.Pipe()
		if perr != nil {
			t.Fatal(perr)
		}
		old := *f
		*f = w
		done := make(chan string)
		go func() {
			b, _ := io.ReadAll(r)
			done <- string(b)
		}()
		return func() string { return <-done }, func() { _ = w.Close(); *f = old }
	}
	outText, restoreOut := read(&os.Stdout)
	errText, restoreErr := read(&os.Stderr)
	err = fn()
	restoreOut()
	restoreErr()
	return outText(), errText(), err
}

func syncAll(t *testing.T, args ...string) (stderr string, err error) {
	t.Helper()
	_, stderr, err = capture(t, func() error { return runSync(context.Background(), args) })
	return stderr, err
}

func mustProfile(t *testing.T, name string) awsconfig.Profile {
	t.Helper()
	p, ok := awsconfig.ProfileInfo(name)
	if !ok {
		t.Fatalf("profile %s missing", name)
	}
	return p
}

func TestSyncWritesTheCatalog(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin", "ReadOnly").grant("222222222222", "acme-dev", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")

	stderr, err := syncAll(t)
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	all, _ := awsconfig.ManagedProfiles()
	if len(all) != 4 {
		t.Fatalf("want 4 managed profiles, got %+v", all)
	}
	p := mustProfile(t, "acme-prod-ReadOnly")
	if p.SSOSession != "acme" || p.AccountID != "111111111111" || p.RoleName != "ReadOnly" ||
		p.Region != "us-east-1" || p.AccountName != "acme-prod" || !p.Managed {
		t.Errorf("acme-prod-ReadOnly = %+v", p)
	}
	sessions, _ := awsconfig.SSOSessions()
	for _, s := range sessions {
		if _, err := time.Parse(time.RFC3339, s.Synced); err != nil || !strings.HasSuffix(s.Synced, "Z") {
			t.Errorf("%s aws_use_synced = %q, want RFC3339 UTC", s.Name, s.Synced)
		}
	}
	for _, line := range []string{"acme:\n", "  added    acme-prod-Admin\n", "beta:\n", "  added    beta-prod-Admin\n"} {
		if !strings.Contains(stderr, line) {
			t.Errorf("stderr lacks %q:\n%s", line, stderr)
		}
	}
}

func TestSyncReportsChanges(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin").grant("222222222222", "acme-dev", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}

	stderr, err := syncAll(t)
	if err != nil {
		t.Fatal(err)
	}
	if want := "acme: signed in (cached token)\nacme: synced (no changes needed)\nbeta: signed in (cached token)\nbeta: synced (no changes needed)\n"; stderr != want {
		t.Errorf("second sync stderr = %q, want %q", stderr, want)
	}

	// An account renamed, one removed, one added.
	acmeAPI.accounts, acmeAPI.roles = nil, nil
	acmeAPI.grant("111111111111", "acme-production", "Admin").grant("444444444444", "acme-new", "Admin")
	stderr, err = syncAll(t, "acme")
	if err != nil {
		t.Fatal(err)
	}
	want := "acme: signed in (cached token)\n" +
		"acme:\n" +
		"  added    acme-new-Admin\n" +
		"  renamed  acme-prod-Admin → acme-production-Admin\n" +
		"  removed  acme-dev-Admin\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestSyncDiscoversConcurrently(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, tr := stubAWS(t)
	for i := range 30 {
		acmeAPI.grant(fmt.Sprintf("1%011d", i), fmt.Sprintf("a%02d", i), "Admin")
		betaAPI.grant(fmt.Sprintf("2%011d", i), fmt.Sprintf("b%02d", i), "Admin")
	}
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	for _, s := range []string{"acme", "beta"} {
		if n := tr.maxInflight[s]; n < 2 || n > 8 {
			t.Errorf("%s: %d ListAccountRoles calls at once at most, want 2..8", s, n)
		}
	}
	if !tr.overlapped {
		t.Error("the two sessions' discoveries never overlapped")
	}
}

func TestSyncFailureLeavesTheSessionAlone(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	before, _ := awsconfig.SSOSessions()

	acmeAPI.grant("222222222222", "acme-dev", "Admin")
	betaAPI.fail = errors.New("throttled")
	betaAPI.grant("444444444444", "beta-dev", "Admin")
	stderr, err := syncAll(t)
	if err == nil {
		t.Fatal("sync should fail when a session does")
	}
	if !strings.Contains(stderr, "beta: sync failed: listing accounts: throttled") {
		t.Errorf("stderr doesn't name the failure:\n%s", stderr)
	}
	if !strings.Contains(stderr, "delete its [sso-session beta] block") {
		t.Errorf("stderr doesn't say how to retire a dead portal:\n%s", stderr)
	}
	if _, ok := awsconfig.ProfileInfo("acme-dev-Admin"); !ok {
		t.Error("the healthy session's change wasn't written")
	}
	if _, ok := awsconfig.ProfileInfo("beta-dev-Admin"); ok {
		t.Error("the failed session was changed")
	}
	if p := mustProfile(t, "beta-prod-Admin"); !p.Managed {
		t.Error("the failed session's profile was touched")
	}
	after, _ := awsconfig.SSOSessions()
	if after[1].Synced != before[1].Synced {
		t.Errorf("beta aws_use_synced moved: %q -> %q", before[1].Synced, after[1].Synced)
	}
}

func TestSyncFailsAPortalWithABadDefaultRegion(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, tr := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	config := strings.Replace(readConfig(t), "sso_region = us-west-2\n", "sso_region = us-west-2\naws_use_default_region = US West\n", 1)
	writeConfig(t, config)
	betaAPI.grant("444444444444", "beta-dev", "Admin")
	acmeAPI.grant("222222222222", "acme-dev", "Admin")
	var signedIn []string
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		signedIn = append(signedIn, session)
		return "token", sso.Cached
	}
	listed := tr.listAccounts

	stderr, err := syncAll(t)
	if err == nil {
		t.Fatal("sync should fail when a portal's default region is bad")
	}
	if want := `beta: sync failed: [sso-session beta] in ` + awsconfig.Path() + ` has aws_use_default_region = US West: "US West" is not a region code`; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
	if strings.Contains(stderr, "delete its [sso-session beta] block") {
		t.Errorf("stderr says to delete the portal for a bad value:\n%s", stderr)
	}
	if !reflect.DeepEqual(signedIn, []string{"acme"}) || tr.listAccounts != listed+1 {
		t.Errorf("signed in to %q, listed accounts %d times; want acme only", signedIn, tr.listAccounts-listed)
	}
	if _, ok := awsconfig.ProfileInfo("beta-dev-Admin"); ok {
		t.Error("the failed portal's profiles changed")
	}
	if _, ok := awsconfig.ProfileInfo("acme-dev-Admin"); !ok {
		t.Error("the other portal wasn't synced")
	}
}

// answers stubs ask: each question gets the answer of the first prefix it
// starts with, and every question is recorded.
func answers(t *testing.T, byPrefix map[string]bool) *[]string {
	t.Helper()
	var asked []string
	ask = func(question string, _ bool) (bool, bool) {
		asked = append(asked, question)
		for prefix, yes := range byPrefix {
			if strings.HasPrefix(question, prefix) {
				return yes, true
			}
		}
		t.Errorf("unexpected question %q", question)
		return false, true
	}
	return &asked
}

func TestSyncAsksBeforeABrowserSignIn(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")

	// acme has a cached token; beta needs the browser.
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		if session == "acme" {
			return "token", sso.Cached
		}
		return "", sso.NoToken
	}
	var signedIn []string
	login = func(_ context.Context, session, _, _ string, _ []string) (string, error) {
		signedIn = append(signedIn, session)
		return "token", nil
	}

	asked := answers(t, map[string]bool{"beta: sign-in needed": false, "Remove portal beta": false})
	stderr, err := syncAll(t)
	if err != nil {
		t.Errorf("a declined sign-in should not fail the sync: %v", err)
	}
	want := []string{
		"beta: sign-in needed (https://beta.awsapps.com/start). Sign in now? [Y/n] ",
		"Remove portal beta and its 0 profiles managed by aws-use? [y/N] ",
	}
	if !reflect.DeepEqual(*asked, want) {
		t.Errorf("asked %q, want %q", *asked, want)
	}
	if !strings.Contains(stderr, "acme: signed in (cached token)\nacme:\n  added    acme-prod-Admin\n") ||
		!strings.Contains(stderr, declinedAndKept("beta")) {
		t.Errorf("stderr:\n%s", stderr)
	}
	if strings.Contains(stderr, "failed") || strings.Contains(stderr, "delete its [sso-session") {
		t.Errorf("a decline is reported as a failure:\n%s", stderr)
	}
	if len(signedIn) != 0 {
		t.Errorf("a declined sign-in opened the browser: %v", signedIn)
	}
	if _, ok := awsconfig.ProfileInfo("beta-prod-Admin"); ok {
		t.Error("the declined session was synced")
	}
	if session(t, "beta").Declined == "" {
		t.Error("the decline was not recorded")
	}

	answers(t, map[string]bool{"beta: sign-in needed": true})
	stderr, err = syncAll(t)
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if len(signedIn) != 1 || signedIn[0] != "beta" || !strings.Contains(stderr, "beta: signed in via browser\n") {
		t.Errorf("signed in to %v; stderr:\n%s", signedIn, stderr)
	}
	if _, ok := awsconfig.ProfileInfo("beta-prod-Admin"); !ok {
		t.Error("the accepted session wasn't synced")
	}
	if session(t, "beta").Declined != "" {
		t.Error("the sync left aws_use_declined")
	}
}

// declinedAndKept is a sync's report on a never-synced session whose sign-in
// was declined and its portal kept.
func declinedAndKept(name string) string {
	return name + ": skipped (sign-in declined); switch, console and ls will skip it until you run `aws-use sync " + name + "`\n"
}

// session returns the configured session named name.
func session(t *testing.T, name string) awsconfig.SSOSession {
	t.Helper()
	sessions, err := awsconfig.SSOSessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no session %s in %+v", name, sessions)
	return awsconfig.SSOSession{}
}

func TestSyncReportsHowEachSessionSignedIn(t *testing.T) {
	writeConfig(t, twoPortals)
	stubAWS(t)
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		if session == "acme" {
			return "token", sso.Cached
		}
		return "token", sso.Refreshed
	}
	stderr, err := syncAll(t)
	if err != nil {
		t.Fatal(err)
	}
	if want := "acme: signed in (cached token)\nacme: synced (no changes needed)\nbeta: signed in (token refreshed)\nbeta: synced (no changes needed)\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestSyncUsesAnUnrenewableToken(t *testing.T) {
	writeConfig(t, twoPortals)
	stubAWS(t)
	// stubAWS fails the test on a browser sign-in or a question.
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) {
		return "token", sso.Unrenewable
	}
	stderr, err := syncAll(t)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "acme: signed in (cached token)\n") || !strings.Contains(stderr, "beta: signed in (cached token)\n") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestSyncDeclineCanRemoveThePortal(t *testing.T) {
	writeConfig(t, twoPortals+
		"\n[profile beta-prod-Admin]\nsso_session = beta\nsso_account_id = 333333333333\nsso_role_name = Admin\nregion = us-west-2\naws_use_managed = true\naws_use_account_name = beta-prod\n"+
		"\n[profile mine]\nsso_session = beta\nsso_account_id = 333333333333\nsso_role_name = Admin\n")
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	silentToken = func(_ context.Context, session, _, _ string) (string, sso.TokenSource) {
		if session == "acme" {
			return "token", sso.Cached
		}
		return "", sso.NoToken
	}
	asked := answers(t, map[string]bool{"beta: sign-in needed": false, "Remove portal beta": true})

	stderr, err := syncAll(t)
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if (*asked)[1] != "Remove portal beta and its 1 profiles managed by aws-use? [y/N] " {
		t.Errorf("asked %q", *asked)
	}
	sessions, _ := awsconfig.SSOSessions()
	if len(sessions) != 1 || sessions[0].Name != "acme" {
		t.Errorf("beta's [sso-session] block remains: %+v", sessions)
	}
	if _, ok := awsconfig.ProfileInfo("beta-prod-Admin"); ok {
		t.Error("beta's managed profile remains")
	}
	if p, ok := awsconfig.ProfileInfo("mine"); !ok || p.Managed {
		t.Error("an unmarked block was touched")
	}
	if _, ok := awsconfig.ProfileInfo("acme-prod-Admin"); !ok {
		t.Error("acme wasn't synced")
	}
	want := "beta: skipped (sign-in declined)\nbeta:\n  removed  beta-prod-Admin\n  removed  [sso-session beta]\n"
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}

func TestSyncWithoutATerminalSignsInWithoutAsking(t *testing.T) {
	writeConfig(t, twoPortals)
	stubAWS(t)
	silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
	ask = func(string, bool) (bool, bool) { return false, false }
	var signedIn []string
	login = func(_ context.Context, session, _, _ string, _ []string) (string, error) {
		signedIn = append(signedIn, session)
		return "token", nil
	}
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if !reflect.DeepEqual(signedIn, []string{"acme", "beta"}) {
		t.Errorf("signed in to %v", signedIn)
	}
}

func TestAskYesNo(t *testing.T) {
	cases := []struct {
		in           string
		yesByDefault bool
		want         bool
	}{
		{"\n", true, true},
		{"\n", false, false},
		{"y\n", false, true},
		{"YES\n", false, true},
		{"n\n", true, false},
		{" No \n", true, false},
		{"maybe\nn\n", true, false}, // asks again
		{"maybe\ny\n", false, true},
		{"", true, false},  // end of input
		{"y", false, true}, // a last answer without a newline
	}
	for _, c := range cases {
		var out strings.Builder
		if got := askYesNo(strings.NewReader(c.in), &out, "Sign in now? ", c.yesByDefault); got != c.want {
			t.Errorf("answers %q (default yes %v): got %v, want %v", c.in, c.yesByDefault, got, c.want)
		}
		if !strings.HasPrefix(out.String(), "Sign in now? ") {
			t.Errorf("answers %q: wrote %q", c.in, out.String())
		}
	}
}

func TestCompleteSessions(t *testing.T) {
	writeConfig(t, twoPortals)
	one, many := completeSessions(1), completeSessions(-1)
	if got, _ := one(nil, nil, "a"); !reflect.DeepEqual(got, []string{"acme"}) {
		t.Errorf("completions for a: %v", got)
	}
	if got, _ := one(nil, []string{"acme"}, ""); len(got) != 0 {
		t.Errorf("a second argument was offered %v", got)
	}
	if got, _ := many(nil, []string{"acme"}, ""); !reflect.DeepEqual(got, []string{"beta"}) {
		t.Errorf("after acme: %v, want only beta", got)
	}
}

func TestCompleteSessionsMixedCase(t *testing.T) {
	writeConfig(t, mixedCaseSessions)
	many := completeSessions(-1)
	for toComplete, want := range map[string][]string{"ac": {"acme"}, "AC": {"ACme"}, "Ac": {"Acme"}} {
		if got, _ := many(nil, nil, toComplete); !reflect.DeepEqual(got, want) {
			t.Errorf("completeSessions(%q) = %q, want %q", toComplete, got, want)
		}
	}
	if got, _ := many(nil, []string{"ACME"}, ""); !reflect.DeepEqual(got, []string{"beta"}) {
		t.Errorf("after ACME: %q, want only beta", got)
	}
}

func TestSessionCompletionCaseOnlyDifference(t *testing.T) {
	writeConfig(t, mixedCaseSessions+"\n[sso-session acme]\nsso_start_url = https://a2.example/start\n")
	if got, _ := completeSessions(-1)(nil, nil, "ac"); !reflect.DeepEqual(got, []string{"acme"}) {
		t.Errorf("Acme and acme for ac: %q, want acme once", got)
	}
	if got, _ := completeFilter(nil, nil, "ac"); !reflect.DeepEqual(got, []string{"acme"}) {
		t.Errorf("completeFilter, Acme and acme for ac: %q, want acme once", got)
	}
}

func TestSyncArguments(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")

	if stderr, err := syncAll(t, "ACME"); err != nil {
		t.Fatalf("sync ACME: %v\n%s", err, stderr)
	}
	sessions, _ := awsconfig.SSOSessions()
	if sessions[0].Synced == "" || sessions[1].Synced != "" {
		t.Errorf("sync ACME synced %+v", sessions)
	}

	_, err := syncAll(t, "https://new.awsapps.com/start")
	if err == nil || !strings.Contains(err.Error(), "in a terminal") {
		t.Errorf("new start URL without a terminal: err = %v", err)
	}

	_, err = syncAll(t, "nope")
	if err == nil || !strings.Contains(err.Error(), "acme, beta") {
		t.Errorf("unknown session: err = %v", err)
	}

	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	sessions, _ = awsconfig.SSOSessions()
	if sessions[1].Synced == "" {
		t.Error("no argument didn't sync every session")
	}
}

func TestSyncCollisionWarnings(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	// Two acme accounts named alike: {session} can't tell them apart.
	acmeAPI.grant("111111111111", "prod", "Admin").grant("999999999999", "prod", "Admin")
	stderr, err := syncAll(t, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "skipped acme prod (999999999999) Admin: profile prod-Admin already belongs to acme prod (111111111111) Admin") {
		t.Errorf("no warning for the clash within acme:\n%s", stderr)
	}
	if strings.Contains(stderr, "{session}") {
		t.Errorf("a clash within one session shouldn't suggest {session}:\n%s", stderr)
	}

	// beta's prod-Admin belongs to acme, which this sync leaves alone.
	betaAPI.grant("333333333333", "prod", "Admin")
	stderr, err = syncAll(t, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if p := mustProfile(t, "prod-Admin"); p.SSOSession != "acme" || p.AccountID != "111111111111" {
		t.Errorf("acme's block was rewritten: %+v", p)
	}
	if !strings.Contains(stderr, "skipped beta prod (333333333333) Admin: profile prod-Admin already belongs to acme prod (111111111111) Admin") ||
		!strings.Contains(stderr, "{session}") {
		t.Errorf("no cross-session warning with the {session} hint:\n%s", stderr)
	}
}

func TestSyncDefaultTemplateNamesBySession(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "")
	acmeAPI.grant("111111111111", "prod", "Admin")
	betaAPI.grant("333333333333", "prod", "Admin")
	stderr, err := syncAll(t)
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if strings.Contains(stderr, "skipped") {
		t.Errorf("the default template let two sessions clash:\n%s", stderr)
	}
	for name, session := range map[string]string{"acme-prod-Admin": "acme", "beta-prod-Admin": "beta"} {
		if p := mustProfile(t, name); p.SSOSession != session {
			t.Errorf("%s = %+v", name, p)
		}
	}
}

func TestSyncHolderKeepsItsName(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	// beta holds prod-Admin first; then acme, which sorts first, gains a prod
	// account with an Admin role, and a bare sync runs.
	betaAPI.grant("333333333333", "prod", "Admin")
	if stderr, err := syncAll(t, "beta"); err != nil {
		t.Fatalf("sync beta: %v\n%s", err, stderr)
	}
	acmeAPI.grant("111111111111", "prod", "Admin")
	stderr, err := syncAll(t)
	if err != nil {
		t.Fatal(err)
	}
	if p := mustProfile(t, "prod-Admin"); p.SSOSession != "beta" || p.AccountID != "333333333333" {
		t.Errorf("beta lost prod-Admin: %+v", p)
	}
	if !strings.Contains(stderr, "skipped acme prod (111111111111) Admin: profile prod-Admin already belongs to beta prod (333333333333) Admin") ||
		!strings.Contains(stderr, "{session}") {
		t.Errorf("no warning with the {session} hint:\n%s", stderr)
	}
}

// syncedPortals syncs both sessions and resets the call counts, as the state the
// local reads start from.
func syncedPortals(t *testing.T) *tracker {
	t.Helper()
	_, _, tr := syncedAPIs(t)
	return tr
}

// syncedAPIs is syncedPortals, returning the stubs too.
func syncedAPIs(t *testing.T) (acmeAPI, betaAPI *stubSSO, tr *tracker) {
	t.Helper()
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, tr = stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin", "ReadOnly")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	tr.mu.Lock()
	tr.clients, tr.listAccounts, tr.listRoles, tr.roleChecks = 0, 0, 0, 0
	tr.mu.Unlock()
	return acmeAPI, betaAPI, tr
}

func TestLocalReadsMakeNoDiscoveryCalls(t *testing.T) {
	tr := syncedPortals(t)

	out, _, err := capture(t, func() error { return runUse(context.Background(), []string{"acme", "prod", "readonly"}) })
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Errorf("switch: %q, %v", out, err)
	}
	t.Setenv("AWS_PROFILE", "acme-prod-ReadOnly")
	if _, _, err := capture(t, ls); err != nil {
		t.Errorf("ls: %v", err)
	}
	if _, _, err := capture(t, runCurrent); err != nil {
		t.Errorf("current: %v", err)
	}
	out, _, err = capture(t, func() error {
		return runConsole(context.Background(), []string{"beta", "prod"}, consoleOpts{printOnly: true})
	})
	if err != nil || !strings.Contains(out, "333333333333") {
		t.Errorf("console: %q, %v", out, err)
	}
	before := tr.calls()
	if got, _ := completeFilter(nil, nil, "acme-"); !slices.Equal(got, []string{"acme-prod"}) {
		t.Errorf("completion: got %q, want the synced account name", got)
	}
	if after := tr.calls(); after != before {
		t.Errorf("completion made %d SSO calls, want 0", after-before)
	}

	// The switch and console each check their role, and that is all.
	if tr.listAccounts+tr.listRoles != 0 || tr.roleChecks != 2 {
		t.Errorf("local reads made %d ListAccounts, %d discovery ListAccountRoles and %d role-check ListAccountRoles calls, want 0, 0 and 2",
			tr.listAccounts, tr.listRoles, tr.roleChecks)
	}
}

func TestLsWithoutAToken(t *testing.T) {
	syncedPortals(t)
	out, stderr, err := capture(t, ls)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acme-prod (111111111111)", "ReadOnly", "beta-prod (333333333333)"} {
		if !strings.Contains(out, want) {
			t.Errorf("ls lacks %q:\n%s", want, out)
		}
	}
	if stderr != "acme: synced just now\nbeta: synced just now\n" {
		t.Errorf("ls stderr = %q", stderr)
	}
}

func TestCurrentNamesTheAccountOffline(t *testing.T) {
	tr := syncedPortals(t)
	t.Setenv("AWS_PROFILE", "beta-prod-Admin")
	out, _, err := capture(t, runCurrent)
	if err != nil || !strings.Contains(out, "beta-prod (333333333333)") {
		t.Errorf("current: %q, %v", out, err)
	}
	if tr.calls() != 0 {
		t.Error("current used the SSO client")
	}
}

func TestTemplateChangeWaitsForSync(t *testing.T) {
	syncedPortals(t)
	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "{role}@{account}")

	out, _, err := capture(t, func() error { return runUse(context.Background(), []string{"acme", "prod", "readonly"}) })
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Errorf("switch exported %q, %v; want the catalog's name", out, err)
	}

	t.Setenv("AWS_PROFILE", "acme-prod-ReadOnly")
	out, _, _ = capture(t, ls)
	if !strings.Contains(out, "* acme") {
		t.Errorf("ls marked no active row:\n%s", out)
	}
	roles, _ := catalog("acme")
	currentFirst(roles)
	if roles[0].Name != "acme-prod-ReadOnly" {
		t.Errorf("currentFirst put %s first", roles[0].Name)
	}
}

func TestUnsyncedSession(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, _, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	if stderr, err := syncAll(t, "acme"); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}

	_, _, err := capture(t, func() error { return runUse(context.Background(), []string{"beta"}) })
	if err == nil || !strings.Contains(err.Error(), "`aws-use sync beta`") {
		t.Errorf("switch onto beta: %v", err)
	}

	out, stderr, err := capture(t, func() error { return runUse(context.Background(), []string{"acme", "prod"}) })
	if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" || strings.Contains(stderr, "beta") {
		t.Errorf("switch onto acme: %q, %q, %v", out, stderr, err)
	}

	out, stderr, err = capture(t, ls)
	if err == nil {
		t.Error("ls should exit non-zero with an unsynced session")
	}
	if !strings.Contains(out, "acme-prod (111111111111)") || strings.Contains(out, "beta") {
		t.Errorf("ls stdout:\n%s", out)
	}
	if !strings.Contains(stderr, "`aws-use sync beta`") {
		t.Errorf("ls stderr doesn't name beta:\n%s", stderr)
	}

	// A session word naming the never-synced session fails as the switch does.
	out, _, err = capture(t, lsFilter("beta"))
	if err == nil || err.Error() != notSynced(awsconfig.SSOSession{Name: "beta"}).Error() || out != "" {
		t.Errorf("ls beta: %q, %v", out, err)
	}
	// A session word naming a synced session leaves the never-synced one out
	// of it: no report, no failure, and no match is reported as no match.
	out, stderr, err = capture(t, lsFilter("acme", "prod"))
	if err != nil || !strings.Contains(out, "acme-prod (111111111111)") || strings.Contains(stderr, "beta") {
		t.Errorf("ls acme prod: %q, %q, %v", out, stderr, err)
	}
	out, _, err = capture(t, lsFilter("acme", "zzz"))
	if want := "no account/role matches \"acme zzz\"\n  acme last synced just now; run `aws-use sync acme` to discover new roles"; err == nil || err.Error() != want || out != "" {
		t.Errorf("ls acme zzz: %q, %v", out, err)
	}
	// Without a session word, the never-synced session might have held the
	// match, so its error wins.
	out, _, err = capture(t, lsFilter("zzz"))
	if err == nil || !strings.Contains(err.Error(), "left out sessions never synced: beta") || out != "" {
		t.Errorf("ls zzz: %q, %v", out, err)
	}
}

func ls() error { return runLs(context.Background(), nil) }

// lsFilter runs `ls` with filter words.
func lsFilter(filter ...string) func() error {
	return func() error { return runLs(context.Background(), filter) }
}

func TestLsFilter(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-sandbox", "Admin", "ReadOnly")
	acmeAPI.grant("222222222222", "sbx", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	all, _, err := capture(t, ls)
	if err != nil {
		t.Fatal(err)
	}
	// cells is out's lines split into cells, so a filtered list whose columns
	// are sized to fewer rows compares equal to the same rows of the full one.
	cells := func(out string) [][]string {
		var lines [][]string
		for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			lines = append(lines, strings.Fields(l))
		}
		return lines
	}
	// rowsWith is the unfiltered output's header and its rows holding every
	// one of words, in its order.
	rowsWith := func(words ...string) [][]string {
		lines := cells(all)
		want := lines[:1]
		for _, l := range lines[1:] {
			row := strings.Join(l, " ")
			if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(row, w) }) {
				want = append(want, l)
			}
		}
		return want
	}

	cases := []struct {
		name   string
		filter []string
		want   [][]string
	}{
		{"a word", []string{"admin"}, rowsWith("Admin")},
		// "sbx" matches sbx exactly and abbreviates acme-sandbox, which ranks
		// it lower; ls keeps the catalog's order regardless.
		{"catalog order, not rank", []string{"sbx"}, rowsWith("acme")},
		{"a session word and a word", []string{"beta", "admin"}, rowsWith("beta-prod")},
		{"a session word alone", []string{"BETA"}, rowsWith("beta-prod")},
	}
	for _, c := range cases {
		out, stderr, err := capture(t, lsFilter(c.filter...))
		if err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, stderr)
		}
		if got := cells(out); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: ls %q printed %q, want %q", c.name, c.filter, got, c.want)
		}
	}

	out, _, err := capture(t, lsFilter("acme", "zzz"))
	if want := "no account/role matches \"acme zzz\"\n  acme last synced just now; run `aws-use sync acme` to discover new roles"; err == nil || err.Error() != want || out != "" {
		t.Errorf("no match: %q, %v; want no stdout and the no-match error", out, err)
	}
}
