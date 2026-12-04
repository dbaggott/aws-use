package cli

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// seedCache writes what a signed-in session leaves in the AWS CLI's caches:
// its token, and credentials for one role. It returns both files' paths.
func seedCache(t *testing.T, session, region, accountID, role string) (token, creds string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	sum := sha1.Sum([]byte(session))
	token = filepath.Join(home, ".aws", "sso", "cache", hex.EncodeToString(sum[:])+".json")
	key := `{"accountId":"` + accountID + `","roleName":"` + role + `","sessionName":"` + session + `"}`
	sum = sha1.Sum([]byte(key))
	creds = filepath.Join(home, ".aws", "cli", "cache", hex.EncodeToString(sum[:])+".json")
	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	files := map[string]string{
		token: `{"accessToken":"` + session + `-token","region":"` + region + `","expiresAt":"` + exp + `"}`,
		creds: `{"ProviderType":"sso"}`,
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return token, creds
}

const logoutConfig = twoPortals + `
[profile mine]
sso_session = acme
sso_account_id = 111111111111
sso_role_name = Admin

[profile beta-ops]
sso_session = beta
sso_account_id = 222222222222
sso_role_name = Ops
aws_use_managed = true
`

func TestLogoutNamedSession(t *testing.T) {
	writeConfig(t, logoutConfig)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeToken, acmeCreds := seedCache(t, "acme", "us-east-1", "111111111111", "Admin")
	betaToken, betaCreds := seedCache(t, "beta", "us-west-2", "222222222222", "Ops")

	if err := runLogout(context.Background(), []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(acmeAPI.logouts, []string{"acme-token"}) || len(betaAPI.logouts) != 0 {
		t.Errorf("logouts: acme %v, beta %v", acmeAPI.logouts, betaAPI.logouts)
	}
	// A profile aws-use doesn't manage is on the session too, so its
	// credentials go.
	for _, p := range []string{acmeToken, acmeCreds} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s left behind", p)
		}
	}
	for _, p := range []string{betaToken, betaCreds} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("beta's %s was removed", p)
		}
	}
}

func TestLogoutEverySession(t *testing.T) {
	writeConfig(t, logoutConfig)
	acmeAPI, betaAPI, _ := stubAWS(t)
	seedCache(t, "beta", "us-west-2", "222222222222", "Ops")

	if err := runLogout(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(acmeAPI.logouts) != 0 || !reflect.DeepEqual(betaAPI.logouts, []string{"beta-token"}) {
		t.Errorf("logouts: acme %v, beta %v", acmeAPI.logouts, betaAPI.logouts)
	}
}

func TestLogoutUnknownSession(t *testing.T) {
	writeConfig(t, logoutConfig)
	acmeAPI, _, _ := stubAWS(t)
	seedCache(t, "acme", "us-east-1", "111111111111", "Admin")

	err := runLogout(context.Background(), []string{"acme", "nope"})
	if err == nil || !strings.Contains(err.Error(), `no session named "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if len(acmeAPI.logouts) != 0 {
		t.Error("a session was signed out despite the unknown name")
	}
}

func TestLogoutSessionNamedTwice(t *testing.T) {
	writeConfig(t, logoutConfig)
	acmeAPI, _, _ := stubAWS(t)
	seedCache(t, "acme", "us-east-1", "111111111111", "Admin")

	if err := runLogout(context.Background(), []string{"acme", "ACME"}); err != nil {
		t.Fatal(err)
	}
	if len(acmeAPI.logouts) != 1 {
		t.Errorf("logouts %v, want one", acmeAPI.logouts)
	}
}

// A session AWS didn't end fails the command, though its files are gone and
// the other sessions are still signed out.
func TestLogoutSessionNotEnded(t *testing.T) {
	writeConfig(t, logoutConfig)
	acmeAPI, betaAPI, _ := stubAWS(t)
	acmeAPI.logoutErr = errors.New("network down")
	acmeToken, _ := seedCache(t, "acme", "us-east-1", "111111111111", "Admin")
	seedCache(t, "beta", "us-west-2", "222222222222", "Ops")

	err := runLogout(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "acme: signed out on this machine, but AWS didn't end the session: network down") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(acmeToken); err == nil {
		t.Error("acme's token left behind")
	}
	if len(betaAPI.logouts) != 1 {
		t.Errorf("beta logouts %v, want one", betaAPI.logouts)
	}
}
