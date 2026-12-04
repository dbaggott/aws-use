package sso

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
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
	refused := errors.New("refused")

	cases := []struct {
		name        string
		token       *cachedToken
		roleCreds   bool
		apiErr      error
		wantCall    bool
		wantRemoved bool
		wantEndErr  error
	}{
		{name: "live token", token: &cachedToken{AccessToken: "tok", Region: "eu-west-1", ExpiresAt: live}, roleCreds: true, wantCall: true, wantRemoved: true},
		{name: "expired token is deleted without the call", token: &cachedToken{AccessToken: "tok", ExpiresAt: expired}, wantRemoved: true},
		{name: "role credentials alone", roleCreds: true, wantRemoved: true},
		{name: "refused call still deletes", token: &cachedToken{AccessToken: "tok", Region: "eu-west-1", ExpiresAt: live}, roleCreds: true, apiErr: refused, wantCall: true, wantRemoved: true, wantEndErr: refused},
		{name: "nothing cached"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			if c.token != nil {
				if err := writeToken("dnbg", *c.token); err != nil {
					t.Fatal(err)
				}
			}
			var creds []string
			if c.roleCreds {
				creds = append(creds, writeRoleCredentials(t, "dnbg", admin), writeRoleCredentials(t, "dnbg", ops))
			}
			otherToken := cachedToken{AccessToken: "other", ExpiresAt: live}
			if err := writeToken("acme", otherToken); err != nil {
				t.Fatal(err)
			}
			otherCreds := writeRoleCredentials(t, "acme", admin)

			api := &stubLogout{err: c.apiErr}
			res, err := Logout(context.Background(), api.newClient, "dnbg", []Role{admin, ops})
			if err != nil {
				t.Fatal(err)
			}
			if res.Removed != c.wantRemoved || !errors.Is(res.EndErr, c.wantEndErr) {
				t.Errorf("result %+v, want Removed %v, EndErr %v", res, c.wantRemoved, c.wantEndErr)
			}
			if c.wantCall {
				if len(api.tokens) != 1 || api.tokens[0] != "tok" || api.region != "eu-west-1" {
					t.Errorf("Logout calls %v in %q, want one with the cached token in its region", api.tokens, api.region)
				}
			} else if len(api.tokens) != 0 {
				t.Errorf("unexpected Logout calls %v", api.tokens)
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
