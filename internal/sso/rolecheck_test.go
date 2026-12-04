package sso

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/aws/smithy-go"
)

// credsAPI answers GetRoleCredentials with err, recording the input.
type credsAPI struct {
	err error
	in  *sso.GetRoleCredentialsInput
}

func (a *credsAPI) GetRoleCredentials(_ context.Context, in *sso.GetRoleCredentialsInput, _ ...func(*sso.Options)) (*sso.GetRoleCredentialsOutput, error) {
	a.in = in
	if a.err != nil {
		return nil, a.err
	}
	return &sso.GetRoleCredentialsOutput{RoleCredentials: &ssotypes.RoleCredentials{AccessKeyId: aws.String("AKIA")}}, nil
}

func TestCheckRole(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want RoleStatus
	}{
		"ok": {nil, RoleOK},
		// Unmodelled, so it arrives as a generic API error.
		"gone":      {&smithy.GenericAPIError{Code: "ForbiddenException", Message: "No access"}, RoleGone},
		"wrapped":   {fmt.Errorf("op: %w", &smithy.GenericAPIError{Code: "ForbiddenException"}), RoleGone},
		"token":     {&ssotypes.UnauthorizedException{Message: aws.String("Session token not found or invalid")}, TokenInvalid},
		"throttled": {&ssotypes.TooManyRequestsException{}, CheckFailed},
		"not found": {&ssotypes.ResourceNotFoundException{}, CheckFailed},
		"network":   {errors.New("dial tcp: no route to host"), CheckFailed},
	} {
		t.Run(name, func(t *testing.T) {
			api := &credsAPI{err: tc.err}
			got, err := CheckRole(context.Background(), api, "tok", "111111111111", "Admin")
			if got != tc.want {
				t.Errorf("status %d, want %d", got, tc.want)
			}
			if (err == nil) != (tc.err == nil) {
				t.Errorf("error %v, want %v", err, tc.err)
			}
			if aws.ToString(api.in.AccessToken) != "tok" || aws.ToString(api.in.AccountId) != "111111111111" ||
				aws.ToString(api.in.RoleName) != "Admin" {
				t.Errorf("input %+v", api.in)
			}
		})
	}
}
