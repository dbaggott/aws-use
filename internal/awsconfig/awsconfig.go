// Package awsconfig reads SSO sessions from and writes profiles to the shared
// AWS config file (~/.aws/config), the same file the AWS CLI and SDKs use.
package awsconfig

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dbaggott/aws-use/internal/atomicfile"
	"github.com/dbaggott/aws-use/internal/region"
	"gopkg.in/ini.v1"
)

// SSOSession is an [sso-session NAME] block from the AWS config file.
type SSOSession struct {
	Name     string
	StartURL string
	Region   string
}

// Profile is a [profile NAME] block backed by an SSO session.
type Profile struct {
	Name       string
	SSOSession string
	AccountID  string
	RoleName   string
	Region     string
}

// Path returns the AWS config file path, honoring AWS_CONFIG_FILE.
func Path() string {
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".aws", "config")
	}
	return filepath.Join(home, ".aws", "config")
}

func load() (*ini.File, error) {
	path := Path()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return ini.Empty(), nil
	}
	f, err := ini.Load(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return f, nil
}

// SSOSessions returns every [sso-session NAME] block, sorted by name. A block
// whose sso_region isn't a region code is an error naming that session.
func SSOSessions() ([]SSOSession, error) {
	f, err := load()
	if err != nil {
		return nil, err
	}
	var out []SSOSession
	for _, sec := range f.Sections() {
		name, ok := strings.CutPrefix(sec.Name(), "sso-session ")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		r := sec.Key("sso_region").String()
		if err := region.Validate(r); err != nil {
			return nil, fmt.Errorf("[sso-session %s] sso_region: %w", name, err)
		}
		out = append(out, SSOSession{
			Name:     name,
			StartURL: sec.Key("sso_start_url").String(),
			Region:   r,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ProfileInfo returns the SSO fields of a profile block, and whether the profile
// exists and is SSO-backed.
func ProfileInfo(profile string) (Profile, bool) {
	f, err := load()
	if err != nil {
		return Profile{}, false
	}
	name := "profile " + profile
	if profile == "default" {
		name = "default"
	}
	sec, err := f.GetSection(name)
	if err != nil {
		return Profile{}, false
	}
	session := sec.Key("sso_session").String()
	if session == "" {
		return Profile{}, false
	}
	return Profile{
		Name:       profile,
		SSOSession: session,
		AccountID:  sec.Key("sso_account_id").String(),
		RoleName:   sec.Key("sso_role_name").String(),
		Region:     sec.Key("region").String(),
	}, true
}

// EnsureProfile creates or updates the [profile p.Name] block so it points at
// the given SSO session/account/role. It is idempotent: an unchanged profile is
// left untouched (and the file is not rewritten).
func EnsureProfile(p Profile) error {
	path := Path()
	f, err := load()
	if err != nil {
		return err
	}

	secName := "profile " + p.Name
	sec, err := f.GetSection(secName)
	if err != nil {
		sec, err = f.NewSection(secName)
		if err != nil {
			return err
		}
	}

	want := map[string]string{
		"sso_session":    p.SSOSession,
		"sso_account_id": p.AccountID,
		"sso_role_name":  p.RoleName,
		"region":         p.Region,
	}
	changed := false
	for k, v := range want {
		if sec.Key(k).String() != v {
			sec.Key(k).SetValue(v)
			changed = true
		}
	}
	if !changed {
		return nil
	}

	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	var buf bytes.Buffer
	if _, err := f.WriteTo(&buf); err != nil {
		return err
	}
	return atomicfile.Write(path, buf.Bytes(), 0o600)
}
