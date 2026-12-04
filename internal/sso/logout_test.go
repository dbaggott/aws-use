package sso

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	oidctypes "github.com/aws/aws-sdk-go-v2/service/ssooidc/types"
)

// The expected names are sha1 of the key botocore's SSOCredentialFetcher
// builds, computed with Python's json.dumps(sort_keys=True,
// separators=(",", ":")), so non-ASCII and escaped characters are covered.
func TestRoleCredentialsPathMatchesAWSCLIScheme(t *testing.T) {
	cases := []struct {
		session string
		role    Role
		want    string
	}{
		{"dnbg", Role{"111111111111", "AdministratorAccess"}, "f653229faa68c4bd3ec136e02e192314776cec2f.json"},
		{"café-☃-😀", Role{"222222222222", "ReadOnly"}, "e1dd1dcf198ee85db71b789fe569900b142cc629.json"},
		{"tab\there\"q", Role{"333333333333", "Ops"}, "90431f6ce93386970481a7b31a18c7c9dc170a8e.json"},
	}
	for _, c := range cases {
		if got := filepath.Base(roleCredentialsPath(c.session, c.role)); got != c.want {
			t.Errorf("roleCredentialsPath(%q, %v) = %q, want %q", c.session, c.role, got, c.want)
		}
	}
}

type stubLogout struct {
	region string
	tokens []string
	err    error
}

func (s *stubLogout) Logout(_ context.Context, in *sso.LogoutInput, _ ...func(*sso.Options)) (*sso.LogoutOutput, error) {
	s.tokens = append(s.tokens, aws.ToString(in.AccessToken))
	return &sso.LogoutOutput{}, s.err
}

func (s *stubLogout) newClient(region string) (LogoutClient, error) {
	s.region = region
	return s, nil
}

func writeRoleCredentials(t *testing.T, session string, r Role) string {
	t.Helper()
	path := roleCredentialsPath(session, r)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"ProviderType":"sso"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestLogout(t *testing.T) {
	admin, ops := Role{"111111111111", "Admin"}, Role{"222222222222", "Ops"}
	live := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	expired := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	down := errors.New("network down")
	liveToken := &cachedToken{AccessToken: "tok", Region: "eu-west-1", ExpiresAt: live}
	staleToken := &cachedToken{AccessToken: "old", Region: "eu-west-1", ExpiresAt: expired, RefreshToken: "r"}

	cases := []struct {
		name        string
		token       *cachedToken
		roleCreds   bool
		refreshed   string // the token refresh mints; "" with refreshErr
		refreshErr  error
		apiErr      error
		wantCall    string // the token Logout is called with, if any
		wantRegion  string
		wantRemoved bool
		wantEndErr  error
	}{
		{name: "live token", token: liveToken, roleCreds: true, wantCall: "tok", wantRegion: "eu-west-1", wantRemoved: true},
		{name: "token without a region uses the session's", token: &cachedToken{AccessToken: "tok", ExpiresAt: live}, wantCall: "tok", wantRegion: "us-east-1", wantRemoved: true},
		{name: "expired token is refreshed to end the session", token: staleToken, refreshed: "new", wantCall: "new", wantRegion: "eu-west-1", wantRemoved: true},
		{name: "expired token with no refresh token", token: &cachedToken{AccessToken: "old", ExpiresAt: expired}, refreshErr: errNoRefreshToken, wantRemoved: true},
		{name: "refused refresh: the session is over", token: staleToken, refreshErr: &oidctypes.InvalidGrantException{}, wantRemoved: true},
		{name: "failed refresh still deletes", token: staleToken, refreshErr: down, wantRemoved: true, wantEndErr: down},
		{name: "refused token: the session is over", token: liveToken, apiErr: &ssotypes.UnauthorizedException{}, wantCall: "tok", wantRegion: "eu-west-1", wantRemoved: true},
		{name: "failed call still deletes", token: liveToken, roleCreds: true, apiErr: down, wantCall: "tok", wantRegion: "eu-west-1", wantRemoved: true, wantEndErr: down},
		{name: "role credentials alone", roleCreds: true, wantRemoved: true},
		{name: "nothing cached"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			oldRefresh := refresh
			t.Cleanup(func() { refresh = oldRefresh })
			refresh = func(context.Context, string, string) (string, error) { return c.refreshed, c.refreshErr }
			if c.token != nil {
				if err := writeToken("dnbg", *c.token); err != nil {
					t.Fatal(err)
				}
			}
			var creds []string
			if c.roleCreds {
				creds = append(creds, writeRoleCredentials(t, "dnbg", admin), writeRoleCredentials(t, "dnbg", ops))
			}
			if err := writeToken("acme", cachedToken{AccessToken: "other", ExpiresAt: live}); err != nil {
				t.Fatal(err)
			}
			otherCreds := writeRoleCredentials(t, "acme", admin)

			api := &stubLogout{err: c.apiErr}
			res, err := Logout(context.Background(), api.newClient, "dnbg", "us-east-1", []Role{admin, ops})
			if err != nil {
				t.Fatal(err)
			}
			if res.Removed != c.wantRemoved || !errors.Is(res.EndErr, c.wantEndErr) {
				t.Errorf("result %+v, want Removed %v, EndErr %v", res, c.wantRemoved, c.wantEndErr)
			}
			var want []string
			if c.wantCall != "" {
				want = []string{c.wantCall}
			}
			if !slices.Equal(api.tokens, want) || api.region != c.wantRegion {
				t.Errorf("Logout calls %v in %q, want %v in %q", api.tokens, api.region, want, c.wantRegion)
			}
			for _, p := range append(creds, cachePath("dnbg")) {
				if exists(p) {
					t.Errorf("%s left behind", p)
				}
			}
			if !exists(cachePath("acme")) || !exists(otherCreds) {
				t.Error("another session's cache was touched")
			}
		})
	}
}
