package sso

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
)

func TestNewClientRetriesAdaptively(t *testing.T) {
	c, err := NewClient("us-west-2")
	if err != nil {
		t.Fatal(err)
	}
	r := c.(*sso.Client).Options().Retryer
	if _, ok := r.(*retry.AdaptiveMode); !ok {
		t.Fatalf("retryer is %T, want *retry.AdaptiveMode", r)
	}
	if got := r.MaxAttempts(); got != discoverMaxAttempts {
		t.Errorf("MaxAttempts() = %d, want %d", got, discoverMaxAttempts)
	}
}

// The default retry quota (500 tokens, 5 per throttled retry, refunded only on
// success) would refuse a retry after 100 failed throttled ones.
func TestDiscoverRetryerHasNoRetryQuota(t *testing.T) {
	r := discoverRetryer()
	throttled := &ssotypes.TooManyRequestsException{Message: aws.String("Rate exceeded")}
	for i := range 1000 {
		if _, err := r.GetRetryToken(context.Background(), throttled); err != nil {
			t.Fatalf("GetRetryToken #%d: %v", i+1, err)
		}
	}
}

func TestOIDCClientKeepsDefaultRetries(t *testing.T) {
	cfg, err := clientConfig("us-west-2")
	if err != nil {
		t.Fatal(err)
	}
	r := ssooidc.NewFromConfig(cfg).Options().Retryer
	if _, ok := r.(*retry.Standard); !ok {
		t.Fatalf("retryer is %T, want *retry.Standard", r)
	}
	if got := r.MaxAttempts(); got != retry.DefaultMaxAttempts {
		t.Errorf("MaxAttempts() = %d, want %d", got, retry.DefaultMaxAttempts)
	}
}

// rolesAPI grants every account one role, except failing account bad.
type rolesAPI struct {
	accounts int
	bad      string
}

func (a rolesAPI) ListAccounts(context.Context, *sso.ListAccountsInput, ...func(*sso.Options)) (*sso.ListAccountsOutput, error) {
	var out sso.ListAccountsOutput
	for i := range a.accounts {
		id := fmt.Sprintf("%012d", i)
		out.AccountList = append(out.AccountList, ssotypes.AccountInfo{AccountId: aws.String(id), AccountName: aws.String("n" + id)})
	}
	return &out, nil
}

func (a rolesAPI) ListAccountRoles(_ context.Context, in *sso.ListAccountRolesInput, _ ...func(*sso.Options)) (*sso.ListAccountRolesOutput, error) {
	if aws.ToString(in.AccountId) == a.bad {
		return nil, errors.New("boom")
	}
	return &sso.ListAccountRolesOutput{RoleList: []ssotypes.RoleInfo{{RoleName: aws.String("Admin")}}}, nil
}

func TestDiscoverKeepsAccountOrder(t *testing.T) {
	got, err := Discover(context.Background(), rolesAPI{accounts: 20}, "acme", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 20 {
		t.Fatalf("got %d roles", len(got))
	}
	for i, ar := range got {
		if ar.AccountID != fmt.Sprintf("%012d", i) || ar.Session != "acme" || ar.RoleName != "Admin" || ar.AccountName != "n"+ar.AccountID {
			t.Errorf("role %d = %+v", i, ar)
		}
	}
}

func TestDiscoverReportsTheFailingAccount(t *testing.T) {
	_, err := Discover(context.Background(), rolesAPI{accounts: 20, bad: "000000000013"}, "acme", "tok")
	if err == nil || !strings.Contains(err.Error(), "listing roles for 000000000013: boom") {
		t.Errorf("err = %v", err)
	}
}
