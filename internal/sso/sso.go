// Package sso handles AWS IAM Identity Center: reusing/writing the CLI-compatible
// token cache, logging in (authorization-code + PKCE, with a device-code
// fallback), refreshing tokens, and discovering the accounts and roles a session
// can assume.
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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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

// ValidToken returns a non-expired cached access token for the session, if one
// exists (left by this tool, the AWS CLI, or anything else).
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

func ValidToken(sessionName string) (string, bool) {
	t, ok := loadToken(sessionName)
	if !ok || t.AccessToken == "" {
		return "", false
	}
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	if err != nil {
		return "", false
	}
	// Small buffer so we don't hand back a token about to expire mid-operation.
	if time.Now().Add(1 * time.Minute).After(exp) {
		return "", false
	}
	return t.AccessToken, true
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

// Login runs the device-authorization flow against the session's start URL,
// opens the browser for the user to approve, and writes the token cache. It
// returns the fresh access token.
// AcquireToken returns a usable access token for a session: a still-valid cached
// token, else a silent refresh with the cached refresh token, else an
// interactive login.
func AcquireToken(ctx context.Context, sessionName, startURL, region string) (string, error) {
	if tok, src := SilentToken(ctx, sessionName, startURL, region); src != NoToken {
		return tok, nil
	}
	return Login(ctx, sessionName, startURL, region)
}

// TokenSource is where SilentToken found a token.
type TokenSource int

const (
	NoToken   TokenSource = iota // none without a browser sign-in
	Cached                       // a still-valid cached token
	Refreshed                    // minted from the cached refresh token
)

// SilentToken returns a usable access token for a session without a browser:
// a still-valid cached token, else a refresh with the cached refresh token.
// The cache is keyed by session name alone, so a cached token for another
// start URL, left by a portal that once had the session's name, is not used.
func SilentToken(ctx context.Context, sessionName, startURL, region string) (string, TokenSource) {
	if t, ok := loadToken(sessionName); ok && t.StartURL != "" && !SameStartURL(t.StartURL, startURL) {
		return "", NoToken
	}
	if tok, ok := ValidToken(sessionName); ok {
		return tok, Cached
	}
	if tok, err := Refresh(ctx, sessionName, region); err == nil && tok != "" {
		return tok, Refreshed
	}
	return "", NoToken
}

// Login signs in interactively. It uses the authorization-code + PKCE flow (a
// local browser + 127.0.0.1 callback) by default; set AWS_USE_DEVICE_AUTH to use
// the device-authorization flow instead, which suits headless/remote shells.
func Login(ctx context.Context, sessionName, startURL, region string) (string, error) {
	// The browser comes up over the terminal, so say which portal it is for
	// before it does.
	fmt.Fprintf(os.Stderr, "%s: signing in (%s)\n", sessionName, startURL)
	if os.Getenv("AWS_USE_DEVICE_AUTH") != "" {
		return loginDeviceCode(ctx, sessionName, startURL, region)
	}
	return loginPKCE(ctx, sessionName, startURL, region)
}

func loginDeviceCode(ctx context.Context, sessionName, startURL, region string) (string, error) {
	cfg, err := clientConfig(region)
	if err != nil {
		return "", err
	}
	oidc := ssooidc.NewFromConfig(cfg)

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

	url := aws.ToString(auth.VerificationUriComplete)
	fmt.Fprintf(os.Stderr, "Opening %s\n", url)
	fmt.Fprintf(os.Stderr, "If the browser does not open, visit it manually. Verification code: %s\n",
		aws.ToString(auth.UserCode))
	_ = browser.Open(url)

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
				ExpiresAt:    time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339),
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
	return sso.NewFromConfig(cfg), nil
}

// discoverConcurrency bounds the ListAccountRoles calls in flight at once. The
// SDK's default retryer backs off on TooManyRequestsException.
const discoverConcurrency = 8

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
func loginPKCE(ctx context.Context, sessionName, startURL, region string) (string, error) {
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
	oidc := ssooidc.NewFromConfig(cfg)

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

	fmt.Fprintf(os.Stderr, "Opening %s\n", authURL)
	fmt.Fprintln(os.Stderr, "Complete the sign-in in your browser…")
	_ = browser.Open(authURL)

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
		return "", errors.New("timed out waiting for browser sign-in")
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
		ExpiresAt:    time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339),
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
// or no client registration to use one with.
var errNoRefreshToken = errors.New("no refresh token")

// Refresh mints a new access token from the cached refresh token (no browser)
// and updates the cache. Errors if there's no usable refresh token.
func Refresh(ctx context.Context, sessionName, region string) (string, error) {
	ct, ok := loadToken(sessionName)
	if !ok || ct.RefreshToken == "" || ct.ClientID == "" || ct.ClientSecret == "" {
		return "", errNoRefreshToken
	}
	cfg, err := clientConfig(region)
	if err != nil {
		return "", err
	}
	oidc := ssooidc.NewFromConfig(cfg)
	tok, err := oidc.CreateToken(ctx, &ssooidc.CreateTokenInput{
		ClientId:     aws.String(ct.ClientID),
		ClientSecret: aws.String(ct.ClientSecret),
		GrantType:    aws.String("refresh_token"),
		RefreshToken: aws.String(ct.RefreshToken),
	})
	if err != nil {
		return "", err
	}
	ct.AccessToken = aws.ToString(tok.AccessToken)
	ct.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	if rt := aws.ToString(tok.RefreshToken); rt != "" {
		ct.RefreshToken = rt
	}
	if err := writeToken(sessionName, ct); err != nil {
		return "", fmt.Errorf("writing token cache: %w", err)
	}
	return ct.AccessToken, nil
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
			http.Error(w, "aws-use: sign-in failed: "+qs.Get("error"), http.StatusBadRequest)
			res.err = fmt.Errorf("authorization failed: %s", qs.Get("error"))
		case got != state:
			http.Error(w, "aws-use: state mismatch", http.StatusBadRequest)
			return
		case qs.Get("code") == "":
			http.Error(w, "aws-use: no authorization code", http.StatusBadRequest)
			res.err = errors.New("no authorization code in callback")
		default:
			// Plain text, so a session name can't become markup.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprintf(w, "aws-use: signed in to %s — you can close this window.\n", sessionName)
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
