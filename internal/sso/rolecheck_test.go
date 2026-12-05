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

// pagedRolesAPI answers ListAccountRoles with pages, one per call, each page
// but the last pointing to the next, or with err. It records each input.
type pagedRolesAPI struct {
	pages [][]string
	err   error
	in    []*sso.ListAccountRolesInput
}

func (a *pagedRolesAPI) ListAccountRoles(_ context.Context, in *sso.ListAccountRolesInput, _ ...func(*sso.Options)) (*sso.ListAccountRolesOutput, error) {
	a.in = append(a.in, in)
	if a.err != nil {
		return nil, a.err
	}
	i := len(a.in) - 1
	var out sso.ListAccountRolesOutput
	if i < len(a.pages) {
		for _, r := range a.pages[i] {
			out.RoleList = append(out.RoleList, ssotypes.RoleInfo{RoleName: aws.String(r), AccountId: in.AccountId})
		}
	}
	if i+1 < len(a.pages) {
		out.NextToken = aws.String(fmt.Sprintf("page-%d", i+1))
	}
	return &out, nil
}

func TestCheckRole(t *testing.T) {
	for name, tc := range map[string]struct {
		pages   [][]string
		err     error
		want    RoleStatus
		calls   int
		wantErr bool
	}{
		"listed":              {pages: [][]string{{"ReadOnly", "Admin"}}, want: RoleOK, calls: 1},
		"listed, second page": {pages: [][]string{{"ReadOnly"}, {"Admin"}, {"Billing"}}, want: RoleOK, calls: 2},
		"not listed":          {pages: [][]string{{"ReadOnly"}, {"Billing"}}, want: RoleGone, calls: 2},
		"case differs":        {pages: [][]string{{"admin"}}, want: RoleGone, calls: 1},
		"empty":               {pages: nil, want: RoleGone, calls: 1},
		// Unmodelled, so it arrives as a generic API error.
		"forbidden": {err: &smithy.GenericAPIError{Code: "ForbiddenException", Message: "No access"}, want: RoleGone, calls: 1, wantErr: true},
		"wrapped":   {err: fmt.Errorf("op: %w", &smithy.GenericAPIError{Code: "ForbiddenException"}), want: RoleGone, calls: 1, wantErr: true},
		"not found": {err: &ssotypes.ResourceNotFoundException{}, want: RoleGone, calls: 1, wantErr: true},
		"token":     {err: &ssotypes.UnauthorizedException{Message: aws.String("Session token not found or invalid")}, want: TokenInvalid, calls: 1, wantErr: true},
		"throttled": {err: &ssotypes.TooManyRequestsException{}, want: CheckFailed, calls: 1, wantErr: true},
		"bad input": {err: &ssotypes.InvalidRequestException{}, want: CheckFailed, calls: 1, wantErr: true},
		"network":   {err: errors.New("dial tcp: no route to host"), want: CheckFailed, calls: 1, wantErr: true},
		"unknown":   {err: &smithy.GenericAPIError{Code: "InternalServerException"}, want: CheckFailed, calls: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			api := &pagedRolesAPI{pages: tc.pages, err: tc.err}
			got, err := CheckRole(context.Background(), api, "tok", "111111111111", "Admin")
			if got != tc.want {
				t.Errorf("status %d, want %d", got, tc.want)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("error %v, want one: %v", err, tc.wantErr)
			}
			if len(api.in) != tc.calls {
				t.Fatalf("%d ListAccountRoles calls, want %d", len(api.in), tc.calls)
			}
			for i, in := range api.in {
				if aws.ToString(in.AccessToken) != "tok" || aws.ToString(in.AccountId) != "111111111111" {
					t.Errorf("input %d %+v", i, in)
				}
				want := ""
				if i > 0 {
					want = fmt.Sprintf("page-%d", i)
				}
				if aws.ToString(in.NextToken) != want {
					t.Errorf("input %d asked for page %q, want %q", i, aws.ToString(in.NextToken), want)
				}
			}
		})
	}
}
