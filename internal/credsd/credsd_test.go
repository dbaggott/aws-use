package credsd_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbaggott/aws-use/internal/credsd"
	"github.com/dbaggott/aws-use/internal/credsd/credsdtest"
)

func TestConnect(t *testing.T) {
	ctx := context.Background()
	d := credsdtest.Start(t)
	if _, err := credsd.Connect(ctx); err != nil {
		t.Errorf("running: %v", err)
	}
	d.Protocol = 2
	if _, err := credsd.Connect(ctx); !errors.Is(err, credsd.ErrUnsupported) {
		t.Errorf("another protocol: %v", err)
	}
	d.Stop()
	if _, err := credsd.Connect(ctx); !errors.Is(err, credsd.ErrUnavailable) {
		t.Errorf("stopped: %v", err)
	}
}

func TestConnectRefusesASocketOthersCanReplace(t *testing.T) {
	credsdtest.Start(t)
	dir := filepath.Dir(credsd.SocketPath())
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := credsd.Connect(context.Background()); !errors.Is(err, credsd.ErrUnavailable) || !strings.Contains(err.Error(), "other users can write to") {
		t.Errorf("connect: %v", err)
	}
}

func TestListingRidesOutThrottling(t *testing.T) {
	d := credsdtest.Start(t)
	d.Assigned["111111111111"] = []string{"Admin"}
	d.Credentials["sso.acme"] = &credsdtest.Credential{SignedIn: true}
	d.ListErrors = 1
	c, err := credsd.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := c.Listing("sso.acme").ListAccounts(context.Background(), nil); err != nil || len(out.AccountList) != 1 {
		t.Errorf("accounts: %+v, %v", out, err)
	}
}

// The names the AWS CLI's names.py computes.
func TestCredentialName(t *testing.T) {
	long := strings.Repeat("a", 61)
	for session, want := range map[string]string{
		"acme":                  "sso.acme",
		strings.Repeat("a", 60): "sso." + strings.Repeat("a", 60),
		long:                    "sso." + strings.Repeat("a", 51) + "-612df9e1",
		"my team":               "sso.my-team-8fdb6c9d",
	} {
		if got := credsd.CredentialName(session); got != want {
			t.Errorf("CredentialName(%q) = %q, want %q", session, got, want)
		}
	}
}
