package sso

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	oidctypes "github.com/aws/aws-sdk-go-v2/service/ssooidc/types"
)

// fakeOIDC answers CreateToken with a new token or err, and counts the calls.
// With hang set it waits for the context instead.
type fakeOIDC struct {
	calls int
	err   error
	hang  bool
}

func (f *fakeOIDC) CreateToken(ctx context.Context, in *ssooidc.CreateTokenInput, _ ...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error) {
	f.calls++
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	if aws.ToString(in.RefreshToken) != "refresh" || aws.ToString(in.GrantType) != "refresh_token" {
		return nil, errors.New("unexpected CreateToken input")
	}
	return &ssooidc.CreateTokenOutput{AccessToken: aws.String("new"), ExpiresIn: 3600}, nil
}

// fakeAWS fixes the clock, replaces the OIDC client with oidc and the browser
// sign-in with one that counts its calls and returns loginErr, and empties
// HOME so no real token cache is read.
func fakeAWS(t *testing.T, oidc *fakeOIDC, loginErr error) (clock time.Time, logins *int) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	clock = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	oldNow, oldCreator, oldFlow, oldTimeout, oldExpiredTimeout := now, newTokenCreator, loginFlow, refreshTimeout, expiredRefreshTimeout
	t.Cleanup(func() {
		now, newTokenCreator, loginFlow, refreshTimeout, expiredRefreshTimeout = oldNow, oldCreator, oldFlow, oldTimeout, oldExpiredTimeout
	})
	now = func() time.Time { return clock }
	newTokenCreator = func(aws.Config) tokenCreator { return oidc }
	n := 0
	loginFlow = func(context.Context, string, string, string, []string) (string, error) {
		n++
		if loginErr != nil {
			return "", loginErr
		}
		return "signed-in", nil
	}
	return clock, &n
}

// cacheToken writes a token for session acme expiring left from clock, with a
// refresh token and a client registration.
func cacheToken(t *testing.T, clock time.Time, left time.Duration, edit func(*cachedToken)) {
	t.Helper()
	ct := cachedToken{
		StartURL:     "https://acme.awsapps.com/start",
		Region:       "us-east-1",
		AccessToken:  "old",
		ExpiresAt:    clock.Add(left).Format(time.RFC3339),
		ClientID:     "client",
		ClientSecret: "secret",
		RefreshToken: "refresh",
	}
	if edit != nil {
		edit(&ct)
	}
	if err := writeToken("acme", ct); err != nil {
		t.Fatal(err)
	}
}

func TestSilentToken(t *testing.T) {
	down := errors.New("network down")
	noRefreshToken := func(ct *cachedToken) { ct.RefreshToken = "" }
	noClient := func(ct *cachedToken) { ct.ClientID, ct.ClientSecret = "", "" }
	cases := []struct {
		name      string
		left      time.Duration
		edit      func(*cachedToken)
		oidc      fakeOIDC
		wantToken string
		wantSrc   TokenSource
		wantCalls int
	}{
		{name: "15 minutes left is used as it is", left: 15 * time.Minute, wantToken: "old", wantSrc: Cached},
		{name: "an hour left is used as it is", left: time.Hour, wantToken: "old", wantSrc: Cached},
		{name: "under 15 minutes left is refreshed", left: 14 * time.Minute, wantToken: "new", wantSrc: Refreshed, wantCalls: 1},
		{name: "invalid grant leaves it unrenewable", left: 10 * time.Minute, oidc: fakeOIDC{err: &oidctypes.InvalidGrantException{}}, wantToken: "old", wantSrc: Unrenewable, wantCalls: 1},
		{name: "expired refresh token leaves it unrenewable", left: 10 * time.Minute, oidc: fakeOIDC{err: &oidctypes.ExpiredTokenException{}}, wantToken: "old", wantSrc: Unrenewable, wantCalls: 1},
		{name: "invalid client leaves it unrenewable", left: 10 * time.Minute, oidc: fakeOIDC{err: &oidctypes.InvalidClientException{}}, wantToken: "old", wantSrc: Unrenewable, wantCalls: 1},
		{name: "no refresh token leaves it unrenewable", left: 10 * time.Minute, edit: noRefreshToken, wantToken: "old", wantSrc: Unrenewable},
		{name: "no client registration leaves it unrenewable", left: 10 * time.Minute, edit: noClient, wantToken: "old", wantSrc: Unrenewable},
		{name: "an expired registration leaves it unrenewable", left: 10 * time.Minute, edit: func(ct *cachedToken) {
			ct.RegistrationExpiresAt = time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC).Format(time.RFC3339)
		}, wantToken: "old", wantSrc: Unrenewable},
		{name: "a network error keeps it cached", left: 10 * time.Minute, oidc: fakeOIDC{err: down}, wantToken: "old", wantSrc: Cached, wantCalls: 1},
		{name: "an unrefused AWS error keeps it cached", left: 10 * time.Minute, oidc: fakeOIDC{err: &oidctypes.InternalServerException{}}, wantToken: "old", wantSrc: Cached, wantCalls: 1},
		{name: "a hung refresh keeps it cached", left: 10 * time.Minute, oidc: fakeOIDC{hang: true}, wantToken: "old", wantSrc: Cached, wantCalls: 1},
		{name: "under a minute left is refreshed", left: 30 * time.Second, wantToken: "new", wantSrc: Refreshed, wantCalls: 1},
		{name: "under a minute left and refused is no token", left: 30 * time.Second, oidc: fakeOIDC{err: &oidctypes.InvalidGrantException{}}, wantSrc: NoToken, wantCalls: 1},
		{name: "under a minute left and no refresh token is no token", left: 30 * time.Second, edit: noRefreshToken, wantSrc: NoToken},
		{name: "under a minute left and a hung refresh is no token", left: 30 * time.Second, oidc: fakeOIDC{hang: true}, wantSrc: NoToken, wantCalls: 1},
		{name: "expired and refreshed", left: -time.Hour, wantToken: "new", wantSrc: Refreshed, wantCalls: 1},
		{name: "expired and a hung refresh is no token", left: -time.Hour, oidc: fakeOIDC{hang: true}, wantSrc: NoToken, wantCalls: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			oidc := c.oidc
			clock, _ := fakeAWS(t, &oidc, nil)
			// The deadline this case's path doesn't use is an hour, so a path
			// that took the wrong one hangs instead of passing.
			refreshTimeout, expiredRefreshTimeout = 20*time.Millisecond, time.Hour
			if c.left < expiryBuffer {
				refreshTimeout, expiredRefreshTimeout = time.Hour, 20*time.Millisecond
			}
			cacheToken(t, clock, c.left, c.edit)

			tok, src := SilentToken(context.Background(), "acme", "https://acme.awsapps.com/start", "us-east-1")
			if tok != c.wantToken || src != c.wantSrc || oidc.calls != c.wantCalls {
				t.Errorf("SilentToken = %q, %v after %d CreateToken calls; want %q, %v after %d",
					tok, src, oidc.calls, c.wantToken, c.wantSrc, c.wantCalls)
			}
			cached, _ := loadToken("acme")
			if c.wantSrc == Refreshed {
				if cached.AccessToken != "new" || cached.ExpiresAt != clock.Add(time.Hour).Format(time.RFC3339) {
					t.Errorf("cache holds %q expiring %s, want the refreshed token", cached.AccessToken, cached.ExpiresAt)
				}
			} else if cached.AccessToken != "old" {
				t.Errorf("cache holds %q, want the old token", cached.AccessToken)
			}
		})
	}
}

func TestAcquireToken(t *testing.T) {
	declined := errors.New("sign-in declined")
	cases := []struct {
		name       string
		left       time.Duration
		oidc       fakeOIDC
		loginErr   error
		wantToken  string
		wantErr    error
		wantLogins int
	}{
		{name: "cached", left: time.Hour, wantToken: "old"},
		{name: "refreshed", left: 10 * time.Minute, wantToken: "new"},
		{name: "a refresh that fails is no sign-in", left: 10 * time.Minute, oidc: fakeOIDC{err: errors.New("network down")}, wantToken: "old"},
		{name: "unrenewable signs in", left: 10 * time.Minute, oidc: fakeOIDC{err: &oidctypes.InvalidGrantException{}}, wantToken: "signed-in", wantLogins: 1},
		{name: "unrenewable and the sign-in fails", left: 10 * time.Minute, oidc: fakeOIDC{err: &oidctypes.InvalidGrantException{}}, loginErr: declined, wantErr: declined, wantLogins: 1},
		{name: "no token signs in", left: 30 * time.Second, oidc: fakeOIDC{err: &oidctypes.InvalidGrantException{}}, wantToken: "signed-in", wantLogins: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			oidc := c.oidc
			clock, logins := fakeAWS(t, &oidc, c.loginErr)
			cacheToken(t, clock, c.left, nil)

			var tok string
			var err error
			_ = stderrOf(t, func() {
				tok, err = AcquireToken(context.Background(), "acme", "https://acme.awsapps.com/start", "us-east-1", func() (string, error) {
					return Login(context.Background(), "acme", "https://acme.awsapps.com/start", "us-east-1", nil)
				})
			})
			if tok != c.wantToken || !errors.Is(err, c.wantErr) || *logins != c.wantLogins {
				t.Errorf("AcquireToken = %q, %v after %d sign-ins; want %q, %v after %d",
					tok, err, *logins, c.wantToken, c.wantErr, c.wantLogins)
			}
		})
	}
}

func TestLoginSaysWhy(t *testing.T) {
	_, logins := fakeAWS(t, &fakeOIDC{}, nil)
	got := stderrOf(t, func() {
		if _, err := Login(context.Background(), "acme", "https://acme.awsapps.com/start", "us-east-1", nil); err != nil {
			t.Error(err)
		}
	})
	if want := "acme: no valid SSO session; signing in (https://acme.awsapps.com/start)\n"; got != want || *logins != 1 {
		t.Errorf("stderr %q after %d sign-ins; want %q after 1", got, *logins, want)
	}
}

// stderrOf runs fn with stderr going to a pipe and returns what it received.
func stderrOf(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		var b strings.Builder
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	func() {
		defer func() { _ = w.Close(); os.Stderr = old }()
		fn()
	}()
	return <-done
}
