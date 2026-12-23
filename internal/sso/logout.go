package sso

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
)

// LogoutClient is the part of the SSO API logout uses.
type LogoutClient interface {
	Logout(context.Context, *sso.LogoutInput, ...func(*sso.Options)) (*sso.LogoutOutput, error)
}

// Role names one account/role of a session, whose credentials the AWS CLI may
// have cached.
type Role struct {
	AccountID string
	RoleName  string
}

// LogoutResult is what Logout found and did.
type LogoutResult struct {
	// Removed is whether anything was cached for the session: its token or a
	// role's credentials.
	Removed bool
	// EndErr is why AWS was not told to end a session the cache could still
	// reach. The local files are removed regardless.
	EndErr error
}

// Logout signs a session out the way `aws sso logout` does, for this session
// alone: it ends the session on AWS, then deletes the token cache and the
// credentials the AWS CLI cached for the session's roles. An expired access
// token is first refreshed, since its refresh token keeps the session alive.
// Role credentials already handed out stay valid on AWS until they expire; the
// SSO API can't revoke them. region is the session's sso_region, used when the
// token cache doesn't name one.
func Logout(ctx context.Context, newClient func(region string) (LogoutClient, error), sessionName, region string, roles []Role) (LogoutResult, error) {
	var res LogoutResult
	if t, ok := loadToken(sessionName); ok {
		if t.Region != "" {
			region = t.Region
		}
		res.EndErr = endSession(ctx, newClient, sessionName, region, t)
	}
	var err error
	res.Removed, err = forget(sessionName, roles)
	return res, err
}

// Forget deletes the session's token cache and the credentials the AWS CLI
// cached for its roles, without ending the session on AWS.
func Forget(sessionName string, roles []Role) error {
	_, err := forget(sessionName, roles)
	return err
}

// forget is Forget, and reports whether there was anything to delete.
func forget(sessionName string, roles []Role) (bool, error) {
	any, err := remove(cachePath(sessionName))
	if err != nil {
		return any, fmt.Errorf("removing token cache: %w", err)
	}
	for _, r := range roles {
		removed, err := remove(roleCredentialsPath(sessionName, r))
		if err != nil {
			return any, fmt.Errorf("removing cached credentials for %s/%s: %w", r.AccountID, r.RoleName, err)
		}
		any = any || removed
	}
	return any, nil
}

// unexpired is whether AWS would still accept t. Unlike ValidToken it keeps no
// margin: a token with seconds left still holds a session to end.
func unexpired(t cachedToken) bool {
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	return t.AccessToken != "" && err == nil && now().Before(exp)
}

// refresh is Refresh, swapped out by tests.
var refresh = Refresh

// endSession ends the session t belongs to on AWS. A token or refresh token AWS
// refuses means the session is already over, which is not an error.
func endSession(ctx context.Context, newClient func(region string) (LogoutClient, error), sessionName, region string, t cachedToken) error {
	token := t.AccessToken
	if !unexpired(t) {
		var err error
		token, err = refresh(ctx, sessionName, region)
		switch {
		case refused(err):
			return nil
		case err != nil:
			return err
		}
	}
	client, err := newClient(region)
	if err != nil {
		return err
	}
	_, err = client.Logout(ctx, &sso.LogoutInput{AccessToken: aws.String(token)})
	var unauthorized *ssotypes.UnauthorizedException
	if errors.As(err, &unauthorized) {
		return nil
	}
	return err
}

// remove deletes a file and reports whether it was there.
func remove(path string) (bool, error) {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// roleCredentialsPath is where the AWS CLI caches a role's credentials for an
// sso-session profile: ~/.aws/cli/cache/<sha1hex(key)>.json, where key is the
// compact, key-sorted JSON botocore's SSOCredentialFetcher hashes.
func roleCredentialsPath(sessionName string, r Role) string {
	key := `{"accountId":` + pyJSONString(r.AccountID) +
		`,"roleName":` + pyJSONString(r.RoleName) +
		`,"sessionName":` + pyJSONString(sessionName) + `}`
	sum := sha1.Sum([]byte(key))
	return filepath.Join(cliCacheDir(), hex.EncodeToString(sum[:])+".json")
}

func cliCacheDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".aws", "cli", "cache")
	}
	return filepath.Join(home, ".aws", "cli", "cache")
}

// pyJSONString quotes s as Python's json.dumps does by default: ASCII only,
// with every other character as a lowercase \uXXXX escape (a surrogate pair
// beyond the BMP).
func pyJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || (r >= 0x7f && r <= 0xffff):
			fmt.Fprintf(&b, `\u%04x`, r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
