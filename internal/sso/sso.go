// Package sso handles AWS IAM Identity Center: reusing/writing the CLI-compatible
// token cache, logging in (authorization-code + PKCE, or a device code on a
// remote or headless machine), refreshing tokens, and discovering the accounts
// and roles a session can assume.
package sso

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/ratelimit"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	oidctypes "github.com/aws/aws-sdk-go-v2/service/ssooidc/types"
	"github.com/aws/smithy-go"
	"github.com/dbaggott/aws-use/internal/atomicfile"
	"github.com/dbaggott/aws-use/internal/browser"
	"github.com/dbaggott/aws-use/internal/region"
)

const scope = "sso:account:access"

// AccountRole is one assumable (account, role) pair surfaced by discovery.
type AccountRole struct {
	Session     string
	AccountID   string
	AccountName string
	RoleName    string
}

// cachedToken mirrors the JSON the AWS CLI writes to ~/.aws/sso/cache. Writing
// the same shape (keyed by sha1(sessionName)) means the CLI, the SDKs, and
// Terraform all reuse the token this tool obtains, and vice versa.
type cachedToken struct {
	StartURL              string `json:"startUrl"`
	Region                string `json:"region"`
	AccessToken           string `json:"accessToken"`
	ExpiresAt             string `json:"expiresAt"`
	ClientID              string `json:"clientId,omitempty"`
	ClientSecret          string `json:"clientSecret,omitempty"`
	RegistrationExpiresAt string `json:"registrationExpiresAt,omitempty"`
	RefreshToken          string `json:"refreshToken,omitempty"`
}

func cacheDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".aws", "sso", "cache")
	}
	return filepath.Join(home, ".aws", "sso", "cache")
}

// cachePath is ~/.aws/sso/cache/<sha1hex(sessionName)>.json — the exact path the
// AWS CLI uses for sso-session based config.
func cachePath(sessionName string) string {
	sum := sha1.Sum([]byte(sessionName))
	return filepath.Join(cacheDir(), hex.EncodeToString(sum[:])+".json")
}

// loadToken reads the session's token cache, if it has one.
func loadToken(sessionName string) (cachedToken, bool) {
	b, err := os.ReadFile(cachePath(sessionName))
	if err != nil {
		return cachedToken{}, false
	}
	var t cachedToken
	if err := json.Unmarshal(b, &t); err != nil {
		return cachedToken{}, false
	}
	return t, true
}

// ValidToken returns a non-expired cached access token for the session, if one
// exists (left by this tool, the AWS CLI, or anything else).
func ValidToken(sessionName string) (string, bool) {
	t, ok := loadToken(sessionName)
	if !ok || !usable(t) {
		return "", false
	}
	return t.AccessToken, true
}

// expiryBuffer is how much life a token needs left to be handed out, so it
// doesn't expire mid-operation.
const expiryBuffer = 1 * time.Minute

// refreshWindow is how close to expiry a cached token is refreshed early, the
// AWS CLI's own window. A refresh refused this early is an ended portal
// session, found while the token still works.
const refreshWindow = 15 * time.Minute

// refreshTimeout bounds an early refresh, so a hung network delays a command by
// this much at most before it goes on with the cached token.
// expiredRefreshTimeout bounds the refresh of an expired token, or one within
// expiryBuffer of expiry, and is longer because giving up there leaves no
// working token and costs a browser sign-in. Both are swapped out by tests.
var (
	refreshTimeout        = 10 * time.Second
	expiredRefreshTimeout = 30 * time.Second
)

// now is time.Now, swapped out by tests.
var now = time.Now

// expiresWithin reports whether t has an access token that expires within d,
// or none that can be read.
func expiresWithin(t cachedToken, d time.Duration) bool {
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	return t.AccessToken == "" || err != nil || now().Add(d).After(exp)
}

// usable is whether t can be handed out: it has expiryBuffer or more left.
func usable(t cachedToken) bool {
	return !expiresWithin(t, expiryBuffer)
}

// TokenExpiry returns the cached token's expiry for a session and whether a
// parseable token cache file exists (regardless of whether it's still valid).
func TokenExpiry(sessionName string) (time.Time, bool) {
	t, ok := loadToken(sessionName)
	if !ok || t.ExpiresAt == "" {
		return time.Time{}, false
	}
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	if err != nil {
		return time.Time{}, false
	}
	return exp, true
}

func writeToken(sessionName string, t cachedToken) error {
	dir := cacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(cachePath(sessionName), b, 0o600)
}

// AcquireToken returns a usable access token for a session: a cached or
// silently refreshed one, else the one signIn gets. A token that still works
// but can't be renewed signs in too, since the user is at the keyboard now and
// would otherwise hit the ended session in the middle of their work.
func AcquireToken(ctx context.Context, sessionName, startURL, region string, signIn func() (string, error)) (string, error) {
	switch tok, src := SilentToken(ctx, sessionName, startURL, region); src {
	case Cached, Refreshed:
		return tok, nil
	}
	return signIn()
}

// TokenSource is where SilentToken found a token.
type TokenSource int

const (
	NoToken     TokenSource = iota // none without a browser sign-in
	Cached                         // a still-valid cached token
	Refreshed                      // minted from the cached refresh token
	Unrenewable                    // a still-valid cached token whose portal session has ended
)

// SilentToken returns a usable access token for a session without a browser.
// A cached token with refreshWindow or more left is used as it is. With less,
// it is refreshed with the cached refresh token, within refreshTimeout; a
// refresh AWS refuses leaves the token Unrenewable, and any other failure
// leaves it Cached. An expired token, or one within expiryBuffer of expiry, is
// refreshed within expiredRefreshTimeout or there is NoToken.
// The cache is keyed by session name alone, so a cached token for another
// start URL, left by a portal that once had the session's name, is not used.
func SilentToken(ctx context.Context, sessionName, startURL, region string) (string, TokenSource) {
	t, ok := loadToken(sessionName)
	if ok && t.StartURL != "" && !SameStartURL(t.StartURL, startURL) {
		return "", NoToken
	}
	if ok && !expiresWithin(t, refreshWindow) {
		return t.AccessToken, Cached
	}
	if ok && usable(t) {
		ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
		defer cancel()
		tok, err := Refresh(ctx, sessionName, region)
		switch {
		case err == nil && tok != "":
			return tok, Refreshed
		case refused(err):
			return t.AccessToken, Unrenewable
		}
		return t.AccessToken, Cached
	}
	ctx, cancel := context.WithTimeout(ctx, expiredRefreshTimeout)
	defer cancel()
	if tok, err := Refresh(ctx, sessionName, region); err == nil && tok != "" {
		return tok, Refreshed
	}
	return "", NoToken
}

// Login signs in interactively. It uses the authorization-code + PKCE flow (a
// local browser + 127.0.0.1 callback), or the device-authorization flow on a
// remote or headless machine, where that callback is out of the browser's
// reach. AWS_USE_DEVICE_AUTH overrides the choice: 0 or false forces the
// browser flow, and any other non-empty value forces the device code.
//
// rerun is the aws-use command, without the program name, that signs in to the
// same session again and goes on to what the user asked for. The browser flow
// offers it with AWS_USE_DEVICE_AUTH=1 in front, for when the browser opened
// where the user can't reach it, such as a remote machine the headless check
// took for a local one.
func Login(ctx context.Context, sessionName, startURL, region string, rerun []string) (string, error) {
	// The browser comes up over the terminal, so say which portal it is for,
	// and why, before it does.
	fmt.Fprintf(os.Stderr, "%s: no valid SSO session; signing in (%s)\n", sessionName, startURL)
	return loginFlow(ctx, sessionName, startURL, region, rerun)
}

// loginFlow runs the interactive sign-in Login announces. Swapped out by tests.
var loginFlow = func(ctx context.Context, sessionName, startURL, region string, rerun []string) (string, error) {
	if device, detected := UseDeviceCode(); device {
		return loginDeviceCode(ctx, sessionName, startURL, region, !detected)
	}
	return loginPKCE(ctx, sessionName, startURL, region, rerun)
}

// deviceCodeRerun is the command that runs rerun with device-code sign-in,
// quoted for a POSIX shell.
func deviceCodeRerun(rerun []string) string {
	words := []string{"AWS_USE_DEVICE_AUTH=1", "aws-use"}
	for _, w := range rerun {
		words = append(words, shellQuote(w))
	}
	return strings.Join(words, " ")
}

// shellQuote quotes w as one word for a POSIX shell, leaving it bare when
// nothing in it is special to the shell.
func shellQuote(w string) string {
	if w != "" && strings.Trim(w, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./_-") == "" {
		return w
	}
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}

// UseDeviceCode is whether an interactive sign-in here should use a device
// code, and whether that was detected rather than asked for.
func UseDeviceCode() (device, detected bool) {
	return useDeviceCode(os.Getenv, runtime.GOOS, os.Stderr)
}

// useDeviceCode is whether to sign in with a device code, and whether the
// headless check rather than AWS_USE_DEVICE_AUTH decided it. AWS_USE_DEVICE_AUTH
// decides when set; otherwise a headless session does, and then a line on
// stderr says so, since the user did not ask for the change of flow.
func useDeviceCode(getenv func(string) string, goos string, stderr io.Writer) (device, detected bool) {
	if v := getenv("AWS_USE_DEVICE_AUTH"); v != "" {
		return v != "0" && v != "false", false
	}
	if !isHeadless(getenv, goos) {
		return false, false
	}
	_, _ = fmt.Fprintln(stderr, "remote or headless session detected, using device-code sign-in (set AWS_USE_DEVICE_AUTH=0 to use the browser)")
	return true, true
}

// isHeadless is whether a browser opened here is likely out of the user's
// reach: an SSH session, or Linux with no display server. macOS and Windows
// have no DISPLAY to check.
func isHeadless(getenv func(string) string, goos string) bool {
	for _, v := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if getenv(v) != "" {
			return true
		}
	}
	return goos == "linux" && getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == ""
}

// loginDeviceCode signs in with a device code. With openBrowser false it only
// prints the URL: on a headless machine a browser would open where the user
// can't see it, or as a text browser over the terminal. Swapped out by tests.
var loginDeviceCode = func(ctx context.Context, sessionName, startURL, region string, openBrowser bool) (string, error) {
	cfg, err := clientConfig(region)
	if err != nil {
		return "", err
	}
	oidc := newOIDCClient(cfg)

	reg, err := oidc.RegisterClient(ctx, &ssooidc.RegisterClientInput{
		ClientName: aws.String("aws-use"),
		ClientType: aws.String("public"),
		Scopes:     []string{scope},
		GrantTypes: []string{"urn:ietf:params:oauth:grant-type:device_code", "refresh_token"},
	})
	if err != nil {
		return "", fmt.Errorf("registering oidc client: %w", err)
	}

	auth, err := oidc.StartDeviceAuthorization(ctx, &ssooidc.StartDeviceAuthorizationInput{
		ClientId:     reg.ClientId,
		ClientSecret: reg.ClientSecret,
		StartUrl:     aws.String(startURL),
	})
	if err != nil {
		return "", fmt.Errorf("starting device authorization: %w", err)
	}

	PromptDeviceCode(os.Stderr, browser.Open, aws.ToString(auth.VerificationUriComplete),
		aws.ToString(auth.UserCode), openBrowser)

	interval := time.Duration(auth.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	deadline := time.Now().Add(time.Duration(auth.ExpiresIn) * time.Second)

	for {
		if time.Now().After(deadline) {
			return "", errors.New("device authorization expired before approval")
		}
		tok, err := oidc.CreateToken(ctx, &ssooidc.CreateTokenInput{
			ClientId:     reg.ClientId,
			ClientSecret: reg.ClientSecret,
			GrantType:    aws.String("urn:ietf:params:oauth:grant-type:device_code"),
			DeviceCode:   auth.DeviceCode,
		})
		if err == nil {
			ct := cachedToken{
				StartURL:     startURL,
				Region:       region,
				AccessToken:  aws.ToString(tok.AccessToken),
				ExpiresAt:    now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339),
				ClientID:     aws.ToString(reg.ClientId),
				ClientSecret: aws.ToString(reg.ClientSecret),
				RefreshToken: aws.ToString(tok.RefreshToken),
			}
			if reg.ClientSecretExpiresAt != 0 {
				ct.RegistrationExpiresAt = time.Unix(reg.ClientSecretExpiresAt, 0).UTC().Format(time.RFC3339)
			}
			if err := writeToken(sessionName, ct); err != nil {
				return "", fmt.Errorf("writing token cache: %w", err)
			}
			return ct.AccessToken, nil
		}

		var pending *oidctypes.AuthorizationPendingException
		var slow *oidctypes.SlowDownException
		switch {
		case errors.As(err, &pending):
		case errors.As(err, &slow):
			interval += 5 * time.Second
		default:
			return "", fmt.Errorf("creating token: %w", err)
		}
		select {
		case <-time.After(interval):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// PromptDeviceCode tells the user where to approve the sign-in and with which
// code, and with openBrowser opens that URL with open as well.
func PromptDeviceCode(w io.Writer, open func(string) error, url, code string, openBrowser bool) {
	if !openBrowser {
		_, _ = fmt.Fprintf(w, "Visit %s in a browser to sign in. Verification code: %s\n", url, code)
		return
	}
	_, _ = fmt.Fprintf(w, "Opening %s\n", url)
	_, _ = fmt.Fprintf(w, "If the browser does not open, visit it manually. Verification code: %s\n", code)
	_ = open(url)
}

// PromptBrowser opens the sign-in page at url with open, and tells the user so.
// rerun is as for Login.
func PromptBrowser(w io.Writer, open func(string) error, url string, rerun []string) {
	_, _ = fmt.Fprintf(w, "Opening %s\n", url)
	_, _ = fmt.Fprintln(w, "Complete the sign-in in your browser…")
	_, _ = fmt.Fprintf(w, "Not at this machine's screen? Press Ctrl-C and run: %s\n", deviceCodeRerun(rerun))
	_ = open(url)
}

// Client is the part of the SSO API aws-use uses: discovery, the role check
// and logout.
type Client interface {
	DiscoveryClient
	LogoutClient
}

// DiscoveryClient is the part of the SSO API discovery uses.
type DiscoveryClient interface {
	sso.ListAccountsAPIClient
	sso.ListAccountRolesAPIClient
}

// RoleStatus is what a role check found.
type RoleStatus int

const (
	RoleOK       RoleStatus = iota // the role is in the account's role listing
	RoleGone                       // the role is no longer assigned to the user
	TokenInvalid                   // the access token was refused
	CheckFailed                    // anything else: throttling, the network, an unknown error
)

// CheckRole lists the user's roles in one account, to learn whether roleName is
// still assigned to them, reading page by page until it finds the role. It
// creates no credentials. A role missing from every page is RoleGone with a nil
// error; any other status but RoleOK carries the error the listing returned.
func CheckRole(ctx context.Context, client sso.ListAccountRolesAPIClient, accessToken, accountID, roleName string) (RoleStatus, error) {
	pages := sso.NewListAccountRolesPaginator(client, &sso.ListAccountRolesInput{
		AccessToken: aws.String(accessToken),
		AccountId:   aws.String(accountID),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return listingStatus(err), err
		}
		for _, r := range page.RoleList {
			if aws.ToString(r.RoleName) == roleName {
				return RoleOK, nil
			}
		}
	}
	return RoleGone, nil
}

// listingStatus is the RoleStatus of a failed ListAccountRoles call.
func listingStatus(err error) RoleStatus {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return CheckFailed
	}
	switch apiErr.ErrorCode() {
	// The answers ListAccountRoles may give for an account the user has lost
	// every role in: ResourceNotFoundException is documented, and
	// ForbiddenException, which the SSO API does not model, arrives as a
	// generic API error.
	case "ResourceNotFoundException", "ForbiddenException":
		return RoleGone
	case "UnauthorizedException":
		return TokenInvalid
	}
	return CheckFailed
}

// NewClient returns the SSO API client for a session's region.
func NewClient(region string) (Client, error) {
	cfg, err := clientConfig(region)
	if err != nil {
		return nil, err
	}
	return sso.NewFromConfig(cfg, func(o *sso.Options) { o.Retryer = ssoRetryer() }), nil
}

// discoverConcurrency bounds the ListAccountRoles calls in flight at once. The
// client's ssoRetryer retries the TooManyRequestsException this can provoke.
const discoverConcurrency = 8

// ssoMaxAttempts bounds each SSO call's attempts: enough to ride out a
// sustained throttle in a large org, while a call failing for any other reason
// backs off from a far shorter base delay and so still fails in well under a
// minute.
const ssoMaxAttempts = 10

// ssoRetryer is the retryer of the client NewClient returns. Adaptive mode
// lowers the client's send rate once it sees throttling, which suits Discover's
// burst of ListAccountRoles calls. The retry quota is off (ratelimit.None): its
// token bucket is per client, and sustained throttling drains it faster than
// successful calls refill it, after which every remaining call fails at once.
// The attempt limit and the adaptive send rate still bound the retries.
func ssoRetryer() aws.Retryer {
	return retry.NewAdaptiveMode(func(ao *retry.AdaptiveModeOptions) {
		ao.StandardOptions = append(ao.StandardOptions, func(so *retry.StandardOptions) {
			so.MaxAttempts = ssoMaxAttempts
			so.RateLimiter = ratelimit.None
		})
	})
}

// Discover lists every (account, role) the access token can assume in a
// session: one ListAccounts listing, then each account's ListAccountRoles
// listing, discoverConcurrency accounts at a time. Roles come back grouped by
// account, in ListAccounts order.
func Discover(ctx context.Context, client DiscoveryClient, sessionName, accessToken string) ([]AccountRole, error) {
	var accounts []AccountRole
	accts := sso.NewListAccountsPaginator(client, &sso.ListAccountsInput{AccessToken: aws.String(accessToken)})
	for accts.HasMorePages() {
		page, err := accts.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing accounts: %w", err)
		}
		for _, a := range page.AccountList {
			accounts = append(accounts, AccountRole{
				Session:     sessionName,
				AccountID:   aws.ToString(a.AccountId),
				AccountName: aws.ToString(a.AccountName),
			})
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	perAccount := make([][]AccountRole, len(accounts))
	errs := make([]error, len(accounts))
	sem := make(chan struct{}, discoverConcurrency)
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			perAccount[i], errs[i] = accountRoles(ctx, client, a, accessToken)
			if errs[i] != nil {
				cancel()
			}
		}()
	}
	wg.Wait()

	var out []AccountRole
	for i := range accounts {
		if errs[i] != nil {
			return nil, firstCause(errs)
		}
		out = append(out, perAccount[i]...)
	}
	return out, nil
}

// accountRoles lists the roles of one account.
func accountRoles(ctx context.Context, client DiscoveryClient, a AccountRole, accessToken string) ([]AccountRole, error) {
	var out []AccountRole
	roles := sso.NewListAccountRolesPaginator(client, &sso.ListAccountRolesInput{
		AccessToken: aws.String(accessToken),
		AccountId:   aws.String(a.AccountID),
	})
	for roles.HasMorePages() {
		rp, err := roles.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing roles for %s: %w", a.AccountID, err)
		}
		for _, r := range rp.RoleList {
			ar := a
			ar.RoleName = aws.ToString(r.RoleName)
			out = append(out, ar)
		}
	}
	return out, nil
}

// firstCause returns the first error that is not the cancellation one failed
// listing caused in the others.
func firstCause(errs []error) error {
	var first error
	for _, err := range errs {
		if err == nil {
			continue
		}
		if !errors.Is(err, context.Canceled) {
			return err
		}
		if first == nil {
			first = err
		}
	}
	return first
}

// loginPKCE runs the OAuth 2.0 authorization-code flow with PKCE: register a
// client with a loopback redirect, open the browser to the SSO /authorize page,
// receive the code on a local 127.0.0.1 callback, and exchange it (with the PKCE
// verifier) for an access + refresh token. Mirrors `aws sso login`, and the
// refresh token is what enables silent renewal.
func loginPKCE(ctx context.Context, sessionName, startURL, region string, rerun []string) (string, error) {
	// Bind the loopback callback first so we know the redirect URI to register.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("opening callback listener: %w", err)
	}
	defer func() { _ = ln.Close() }()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/oauth/callback", ln.Addr().(*net.TCPAddr).Port)

	cfg, err := clientConfig(region)
	if err != nil {
		return "", err
	}
	oidc := newOIDCClient(cfg)

	reg, err := oidc.RegisterClient(ctx, &ssooidc.RegisterClientInput{
		ClientName:   aws.String("aws-use"),
		ClientType:   aws.String("public"),
		Scopes:       []string{scope},
		GrantTypes:   []string{"authorization_code", "refresh_token"},
		RedirectUris: []string{redirect},
		// Required for the authorization-code flow (unlike device-code): the SSO
		// instance's issuer URL, which is the session's start URL.
		IssuerUrl: aws.String(startURL),
	})
	if err != nil {
		return "", fmt.Errorf("registering oidc client: %w", err)
	}

	verifier, err := randURLToken(32)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	state, err := randURLToken(16)
	if err != nil {
		return "", err
	}

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", aws.ToString(reg.ClientId))
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	q.Set("scopes", scope)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL := fmt.Sprintf("https://oidc.%s.amazonaws.com/authorize?%s", region, q.Encode())

	results := make(chan callbackResult, 1)
	mux := http.NewServeMux()
	mux.Handle("/oauth/callback", callbackHandler(sessionName, state, results))
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	PromptBrowser(os.Stderr, browser.Open, authURL, rerun)

	var code string
	select {
	case res := <-results:
		if res.err != nil {
			return "", res.err
		}
		code = res.code
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(5 * time.Minute):
		return "", fmt.Errorf("timed out waiting for browser sign-in; to sign in from another device, run: %s", deviceCodeRerun(rerun))
	}

	tok, err := oidc.CreateToken(ctx, &ssooidc.CreateTokenInput{
		ClientId:     reg.ClientId,
		ClientSecret: reg.ClientSecret,
		GrantType:    aws.String("authorization_code"),
		Code:         aws.String(code),
		RedirectUri:  aws.String(redirect),
		CodeVerifier: aws.String(verifier),
	})
	if err != nil {
		return "", fmt.Errorf("exchanging code for token: %w", err)
	}

	ct := cachedToken{
		StartURL:     startURL,
		Region:       region,
		AccessToken:  aws.ToString(tok.AccessToken),
		ExpiresAt:    now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339),
		ClientID:     aws.ToString(reg.ClientId),
		ClientSecret: aws.ToString(reg.ClientSecret),
		RefreshToken: aws.ToString(tok.RefreshToken),
	}
	if reg.ClientSecretExpiresAt != 0 {
		ct.RegistrationExpiresAt = time.Unix(reg.ClientSecretExpiresAt, 0).UTC().Format(time.RFC3339)
	}
	if err := writeToken(sessionName, ct); err != nil {
		return "", fmt.Errorf("writing token cache: %w", err)
	}
	return ct.AccessToken, nil
}

// errNoRefreshToken is Refresh's error when the cache holds no refresh token,
// or no unexpired client registration to use one with.
var errNoRefreshToken = errors.New("no refresh token")

// refused reports whether a Refresh error means the session is over: there is
// nothing to refresh with, or AWS refused the refresh token or the client.
// Any other error, such as the network's, says nothing about the session.
func refused(err error) bool {
	var invalidGrant *oidctypes.InvalidGrantException
	var expired *oidctypes.ExpiredTokenException
	var invalidClient *oidctypes.InvalidClientException
	return errors.Is(err, errNoRefreshToken) || errors.As(err, &invalidGrant) ||
		errors.As(err, &expired) || errors.As(err, &invalidClient)
}

// tokenCreator is the part of the OIDC API Refresh uses.
type tokenCreator interface {
	CreateToken(context.Context, *ssooidc.CreateTokenInput, ...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error)
}

// newTokenCreator returns the OIDC client Refresh uses. Swapped out by tests.
var newTokenCreator = func(cfg aws.Config) tokenCreator { return newOIDCClient(cfg) }

// newOIDCClient builds every OIDC client, with the SDK's default retryer:
// ssoRetryer is for Discover's burst of SSO calls, which sign-in and refresh
// do not make.
func newOIDCClient(cfg aws.Config) *ssooidc.Client { return ssooidc.NewFromConfig(cfg) }

// Refresh mints a new access token from the cached refresh token (no browser)
// and updates the cache. Errors if there's no usable refresh token.
func Refresh(ctx context.Context, sessionName, region string) (string, error) {
	ct, ok := loadToken(sessionName)
	if !ok || ct.RefreshToken == "" || ct.ClientID == "" || ct.ClientSecret == "" || registrationExpired(ct) {
		return "", errNoRefreshToken
	}
	cfg, err := clientConfig(region)
	if err != nil {
		return "", err
	}
	tok, err := newTokenCreator(cfg).CreateToken(ctx, &ssooidc.CreateTokenInput{
		ClientId:     aws.String(ct.ClientID),
		ClientSecret: aws.String(ct.ClientSecret),
		GrantType:    aws.String("refresh_token"),
		RefreshToken: aws.String(ct.RefreshToken),
	})
	if err != nil {
		return "", err
	}
	ct.AccessToken = aws.ToString(tok.AccessToken)
	ct.ExpiresAt = now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	if rt := aws.ToString(tok.RefreshToken); rt != "" {
		ct.RefreshToken = rt
	}
	if err := writeToken(sessionName, ct); err != nil {
		return "", fmt.Errorf("writing token cache: %w", err)
	}
	return ct.AccessToken, nil
}

// registrationExpired is whether ct's client registration has a recorded
// expiry that has passed, so AWS would refuse a refresh with it.
func registrationExpired(ct cachedToken) bool {
	if ct.RegistrationExpiresAt == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, ct.RegistrationExpiresAt)
	return err == nil && !now().Before(exp)
}

// callbackResult is the outcome of the browser's redirect to the callback:
// an authorization code or the reason there isn't one.
type callbackResult struct {
	code string
	err  error
}

// callbackHandler receives the browser's redirect back from the /authorize
// page and delivers the first result to results, which must have room for one.
// Any local process can reach it, so a code is accepted only with the matching
// state, and nothing that arrives after the first result can block a handler.
// An error redirect is accepted without a state too, since the user would
// otherwise wait out the timeout; the worst a local process can do with that
// is abort the sign-in.
func callbackHandler(sessionName, state string, results chan<- callbackResult) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		qs := r.URL.Query()
		got := qs.Get("state")
		var res callbackResult
		switch {
		case qs.Get("error") != "" && (got == state || got == ""):
			callbackPage{
				Problem: "AWS reported: " + qs.Get("error"),
				Next:    "Return to your terminal and run the command again.",
			}.write(w)
			res.err = fmt.Errorf("authorization failed: %s", qs.Get("error"))
		case got != state:
			callbackPage{
				Problem: "This page doesn't belong to the sign-in in progress.",
				Next:    "Finish in the tab aws-use opened, or return to your terminal and run the command again.",
			}.write(w)
			return
		case qs.Get("code") == "":
			callbackPage{
				Problem: "AWS didn't send an authorization code.",
				Next:    "Return to your terminal and run the command again.",
			}.write(w)
			res.err = errors.New("no authorization code in callback")
		default:
			callbackPage{Session: sessionName}.write(w)
			res.code = qs.Get("code")
		}
		select {
		case results <- res:
		default:
		}
	}
}

// clientConfig is the anonymous SDK config for the SSO and OIDC APIs in a
// region. The region becomes part of a URL host, here and in the authorize URL
// loginPKCE builds, so it must have a region code's shape.
func clientConfig(r string) (aws.Config, error) {
	if err := region.Validate(r); err != nil {
		return aws.Config{}, fmt.Errorf("SSO region: %w", err)
	}
	return aws.Config{Region: r, Credentials: aws.AnonymousCredentials{}}, nil
}

// randURLToken returns n random bytes as an unpadded base64url string — the PKCE
// verifier and the CSRF state.
func randURLToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NormalizeStartURL returns an access portal's start URL in the form aws-use
// writes and compares: https, a lowercase host, and no query, fragment or
// trailing slash, so the URL copied from a portal's address bar
// (https://acme.awsapps.com/start/#/) is the portal's start URL.
func NormalizeStartURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("%q is not a start URL (expected something like https://acme.awsapps.com/start)", s)
	}
	n := url.URL{Scheme: "https", Host: strings.ToLower(u.Host), Path: strings.TrimRight(u.Path, "/")}
	return n.String(), nil
}

// SameStartURL reports whether two start URLs name the same portal, comparing
// their NormalizeStartURL forms.
func SameStartURL(a, b string) bool {
	na, errA := NormalizeStartURL(a)
	nb, errB := NormalizeStartURL(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return na == nb
}
