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
	// EndErr is why AWS did not end the session the cached token belonged to.
	// The local files are removed regardless.
	EndErr error
}

// Logout signs a session out the way `aws sso logout` does, for this session
// alone: it ends the session on AWS with its cached access token, then deletes
// the token cache and the credentials the AWS CLI cached for the session's
// roles. An expired token is deleted without the call, since AWS refuses it.
// Role credentials already handed out stay valid on AWS until they expire; the
// SSO API can't revoke them.
func Logout(ctx context.Context, newClient func(region string) (LogoutClient, error), sessionName string, roles []Role) (LogoutResult, error) {
	var res LogoutResult
	if t, ok := loadToken(sessionName); ok && live(t) {
		res.EndErr = endSession(ctx, newClient, t)
	}
	removed, err := remove(cachePath(sessionName))
	if err != nil {
		return res, fmt.Errorf("removing token cache: %w", err)
	}
	res.Removed = removed
	for _, r := range roles {
		removed, err := remove(roleCredentialsPath(sessionName, r))
		if err != nil {
			return res, fmt.Errorf("removing cached credentials for %s/%s: %w", r.AccountID, r.RoleName, err)
		}
		res.Removed = res.Removed || removed
	}
	return res, nil
}

func live(t cachedToken) bool {
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	return t.AccessToken != "" && err == nil && time.Now().Before(exp)
}

func endSession(ctx context.Context, newClient func(region string) (LogoutClient, error), t cachedToken) error {
	client, err := newClient(t.Region)
	if err != nil {
		return err
	}
	_, err = client.Logout(ctx, &sso.LogoutInput{AccessToken: aws.String(t.AccessToken)})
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
// beyond the BMP), so the hash matches the AWS CLI's for any session name.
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
