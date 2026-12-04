package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ssoapi "github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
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
	listRoles    int
	inflight     map[string]int
	maxInflight  map[string]int
	overlapped   bool // ListAccountRoles calls of two sessions ran at once
}

func (tr *tracker) calls() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.clients + tr.listAccounts + tr.listRoles
}

// stubSSO is one session's SSO API: accounts, by ID, with their roles.
type stubSSO struct {
	session  string
	accounts []ssotypes.AccountInfo
	roles    map[string][]string
	fail     error
	tr       *tracker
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
	var out ssoapi.ListAccountRolesOutput
	for _, r := range s.roles[aws.ToString(in.AccountId)] {
		out.RoleList = append(out.RoleList, ssotypes.RoleInfo{RoleName: aws.String(r), AccountId: in.AccountId})
	}
	return &out, nil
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
// a login, and HOME is emptied so no real token cache is read. Profiles are
// named {account}-{role}, leaving the session out, so names can collide.
func stubAWS(t *testing.T) (acmeAPI, betaAPI *stubSSO, tr *tracker) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_USE_PROFILE_TEMPLATE", "{account}-{role}")
	tr = &tracker{inflight: map[string]int{}, maxInflight: map[string]int{}}
	acmeAPI = &stubSSO{session: "acme", tr: tr}
	betaAPI = &stubSSO{session: "beta", tr: tr}
	byRegion := map[string]*stubSSO{"us-east-1": acmeAPI, "us-west-2": betaAPI}

	oldClient, oldToken, oldKeys := newSSOClient, acquireToken, enterKeys
	enterKeys = func() <-chan struct{} { return nil }
	newSSOClient = func(region string) (sso.Client, error) {
		tr.mu.Lock()
		tr.clients++
		tr.mu.Unlock()
		return byRegion[region], nil
	}
	acquireToken = func(context.Context, string, string, string) (string, error) { return "token", nil }
	t.Cleanup(func() { newSSOClient, acquireToken, enterKeys = oldClient, oldToken, oldKeys })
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
	if want := "acme: no changes\nbeta: no changes\n"; stderr != want {
		t.Errorf("second sync stderr = %q, want %q", stderr, want)
	}

	// An account renamed, one removed, one added.
	acmeAPI.accounts, acmeAPI.roles = nil, nil
	acmeAPI.grant("111111111111", "acme-production", "Admin").grant("444444444444", "acme-new", "Admin")
	stderr, err = syncAll(t, "acme")
	if err != nil {
		t.Fatal(err)
	}
	want := "acme:\n" +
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

func TestSyncEnterSkipsASignIn(t *testing.T) {
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin")
	betaAPI.grant("333333333333", "beta-prod", "Admin")

	keys := make(chan struct{}, 1)
	keys <- struct{}{} // typed before any sign-in: must not skip acme
	enterKeys = func() <-chan struct{} { return keys }
	notes := map[string]string{}
	acquireToken = func(ctx context.Context, session, _, _ string) (string, error) {
		notes[session] = sso.SignInNote(ctx)
		if session == "acme" {
			return "token", nil // cached
		}
		// beta's browser sign-in waits on a dead portal until Enter.
		keys <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}

	stderr, err := syncAll(t)
	if err == nil {
		t.Error("sync should fail when a sign-in is skipped")
	}
	if !strings.Contains(stderr, "beta: sync failed: sign-in skipped") {
		t.Errorf("stderr doesn't report the skip:\n%s", stderr)
	}
	if _, ok := awsconfig.ProfileInfo("acme-prod-Admin"); !ok {
		t.Error("the other session wasn't synced")
	}
	if _, ok := awsconfig.ProfileInfo("beta-prod-Admin"); ok {
		t.Error("the skipped session was synced")
	}
	if notes["beta"] != " — press Enter to skip this session" {
		t.Errorf("sign-in note = %q", notes["beta"])
	}

	// Without a terminal on stdin there is nothing to press, and no note.
	enterKeys = func() <-chan struct{} { return nil }
	acquireToken = func(ctx context.Context, session, _, _ string) (string, error) {
		notes[session] = sso.SignInNote(ctx)
		return "token", nil
	}
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if notes["beta"] != "" {
		t.Errorf("sign-in note without a terminal = %q", notes["beta"])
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
	if err == nil || !strings.Contains(err.Error(), "by hand or with `aws configure sso`") {
		t.Errorf("start URL: err = %v", err)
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
	writeConfig(t, twoPortals)
	acmeAPI, betaAPI, tr := stubAWS(t)
	acmeAPI.grant("111111111111", "acme-prod", "Admin", "ReadOnly")
	betaAPI.grant("333333333333", "beta-prod", "Admin")
	if stderr, err := syncAll(t); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	tr.mu.Lock()
	tr.clients, tr.listAccounts, tr.listRoles = 0, 0, 0
	tr.mu.Unlock()
	return tr
}

func TestLocalReadsMakeNoSSOCalls(t *testing.T) {
	tr := syncedPortals(t)

	out, _, err := capture(t, func() error { return runUse(context.Background(), []string{"acme", "prod", "readonly"}) })
	if err != nil || out != "export AWS_PROFILE=acme-prod-ReadOnly\n" {
		t.Errorf("switch: %q, %v", out, err)
	}
	t.Setenv("AWS_PROFILE", "acme-prod-ReadOnly")
	if _, _, err := capture(t, runLs); err != nil {
		t.Errorf("ls: %v", err)
	}
	if _, _, err := capture(t, runCurrent); err != nil {
		t.Errorf("current: %v", err)
	}
	out, _, err = capture(t, func() error {
		return runConsole([]string{"beta", "prod"}, consoleOpts{printOnly: true})
	})
	if err != nil || !strings.Contains(out, "333333333333") {
		t.Errorf("console: %q, %v", out, err)
	}
	completeFilter(nil, nil, "")

	if n := tr.calls(); n != 0 {
		t.Errorf("local reads made %d SSO client constructions and calls, want 0", n)
	}
}

func TestLsWithoutAToken(t *testing.T) {
	syncedPortals(t)
	out, stderr, err := capture(t, runLs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acme-prod (111111111111)", "ReadOnly", "beta-prod (333333333333)"} {
		if !strings.Contains(out, want) {
			t.Errorf("ls lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(stderr, "not logged in") || stderr != "" {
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
	out, _, _ = capture(t, runLs)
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

	out, stderr, err = capture(t, runLs)
	if err == nil {
		t.Error("ls should exit non-zero with an unsynced session")
	}
	if !strings.Contains(out, "acme-prod (111111111111)") || strings.Contains(out, "beta") {
		t.Errorf("ls stdout:\n%s", out)
	}
	if !strings.Contains(stderr, "`aws-use sync beta`") {
		t.Errorf("ls stderr doesn't name beta:\n%s", stderr)
	}
}
