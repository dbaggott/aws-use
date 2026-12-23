package credsd

import (
	"context"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
)

// Listing lists what a credential's sign-in reaches, in the shape of the SSO
// API's own listings, so discovery and the role check work on either. The
// access token in its inputs is ignored: the daemon uses the one it holds.
type Listing struct {
	client     *Client
	credential string

	mu       sync.Mutex
	unserved []Role
}

// Listing returns the listing of the named credential.
func (c *Client) Listing(credential string) *Listing {
	return &Listing{client: c, credential: credential}
}

// Unserved returns the roles listed so far that are assigned to the user but
// that the daemon won't serve until the user approves them.
func (l *Listing) Unserved() []Role {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Role(nil), l.unserved...)
}

// A listing is tried listAttempts times, enough to ride out AWS throttling the
// burst of a large organization's discovery. The wait starts at retryDelay and
// doubles.
const (
	listAttempts = 6
	retryDelay   = 500 * time.Millisecond
)

// list calls a listing method, again while AWS is throttling or out of reach.
func (l *Listing) list(ctx context.Context, method string, params map[string]any, result any) error {
	for try := 1; ; try++ {
		err := l.client.call(ctx, method, params, result, nil)
		if !HasCode(err, CodeUnavailable) || try == listAttempts {
			return err
		}
		select {
		case <-time.After(retryDelay << (try - 1)):
		case <-ctx.Done():
			return err
		}
	}
}

// ListAccounts lists every account in one page.
func (l *Listing) ListAccounts(ctx context.Context, _ *sso.ListAccountsInput, _ ...func(*sso.Options)) (*sso.ListAccountsOutput, error) {
	var res struct {
		Accounts []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"accounts"`
	}
	err := l.list(ctx, "credential/accounts", map[string]any{"credential": l.credential}, &res)
	if err != nil {
		return nil, signedOut(err)
	}
	out := &sso.ListAccountsOutput{}
	for _, a := range res.Accounts {
		out.AccountList = append(out.AccountList, ssotypes.AccountInfo{AccountId: aws.String(a.ID), AccountName: aws.String(a.Name)})
	}
	return out, nil
}

// ListAccountRoles lists every role of an account in one page.
func (l *Listing) ListAccountRoles(ctx context.Context, in *sso.ListAccountRolesInput, _ ...func(*sso.Options)) (*sso.ListAccountRolesOutput, error) {
	var res struct {
		Roles []struct {
			Name     string `json:"name"`
			Servable bool   `json:"servable"`
		} `json:"roles"`
	}
	account := aws.ToString(in.AccountId)
	err := l.list(ctx, "credential/roles", map[string]any{"credential": l.credential, "account_id": account}, &res)
	if HasCode(err, CodeProviderRefused) {
		// The daemon's answer for an account the user has no role in.
		return nil, &ssotypes.ResourceNotFoundException{Message: aws.String(err.Error())}
	}
	if err != nil {
		return nil, signedOut(err)
	}
	out := &sso.ListAccountRolesOutput{}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range res.Roles {
		out.RoleList = append(out.RoleList, ssotypes.RoleInfo{AccountId: in.AccountId, RoleName: aws.String(r.Name)})
		if !r.Servable {
			l.unserved = append(l.unserved, Role{AccountID: account, RoleName: r.Name})
		}
	}
	return out, nil
}

// signedOut turns the daemon's ways of saying there is no sign-in into the SSO
// API's.
func signedOut(err error) error {
	if HasCode(err, CodeReauthRequired) || HasCode(err, CodeNotFound) {
		return &ssotypes.UnauthorizedException{Message: aws.String(err.Error())}
	}
	return err
}
