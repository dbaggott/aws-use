// Package awsconfig reads SSO sessions from and writes profiles to the shared
// AWS config file (~/.aws/config), the same file the AWS CLI and SDKs use.
package awsconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/ini.v1"
)

// SSOSession is an [sso-session NAME] block from the AWS config file.
type SSOSession struct {
	Name     string
	StartURL string
	Region   string
	// Synced is the block's aws_use_synced value: when `aws-use sync` last
	// synced the session, as an RFC3339 UTC time, or empty if it never has.
	Synced string
}

// Profile is a [profile NAME] block backed by an SSO session.
type Profile struct {
	Name       string
	SSOSession string
	AccountID  string
	RoleName   string
	Region     string
	// Managed marks a block `aws-use sync` owns (aws_use_managed = true): the
	// account/role catalog is the managed blocks.
	Managed     bool
	AccountName string
}

const (
	keyManaged     = "aws_use_managed"
	keyAccountName = "aws_use_account_name"
	keySynced      = "aws_use_synced"
)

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

// SSOSessions returns every [sso-session NAME] block, sorted by name.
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
		out = append(out, SSOSession{
			Name:     strings.TrimSpace(name),
			StartURL: sec.Key("sso_start_url").String(),
			Region:   sec.Key("sso_region").String(),
			Synced:   sec.Key(keySynced).String(),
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
	p := profileFrom(profile, sec)
	if p.SSOSession == "" {
		return Profile{}, false
	}
	return p, true
}

func profileFrom(name string, sec *ini.Section) Profile {
	return Profile{
		Name:        name,
		SSOSession:  sec.Key("sso_session").String(),
		AccountID:   sec.Key("sso_account_id").String(),
		RoleName:    sec.Key("sso_role_name").String(),
		Region:      sec.Key("region").String(),
		Managed:     strings.EqualFold(sec.Key(keyManaged).String(), "true"),
		AccountName: sec.Key(keyAccountName).String(),
	}
}

// profiles returns every [profile NAME] block in f, in file order.
func profiles(f *ini.File) []Profile {
	var out []Profile
	for _, sec := range f.Sections() {
		if name, ok := strings.CutPrefix(sec.Name(), "profile "); ok {
			out = append(out, profileFrom(strings.TrimSpace(name), sec))
		}
	}
	return out
}

// ManagedProfiles returns the account/role catalog: every profile block
// `aws-use sync` owns, in SortProfiles order.
func ManagedProfiles() ([]Profile, error) {
	f, err := load()
	if err != nil {
		return nil, err
	}
	var out []Profile
	for _, p := range profiles(f) {
		if p.Managed {
			out = append(out, p)
		}
	}
	SortProfiles(out)
	return out, nil
}

// SortProfiles orders profiles by session, then account name, then role: the
// order of `ls` and the picker, and the order in which a sync settles two roles
// wanting one profile name.
func SortProfiles(ps []Profile) {
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].SSOSession != ps[j].SSOSession {
			return ps[i].SSOSession < ps[j].SSOSession
		}
		if ps[i].AccountName != ps[j].AccountName {
			return ps[i].AccountName < ps[j].AccountName
		}
		return ps[i].RoleName < ps[j].RoleName
	})
}
