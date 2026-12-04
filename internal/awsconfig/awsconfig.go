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
	// Declined is the block's aws_use_declined value: when the session's
	// sign-in was declined, and its portal kept, before it had ever synced, as
	// an RFC3339 UTC time, or empty. A sync that succeeds clears it.
	Declined string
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
	keyDeclined    = "aws_use_declined"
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

// loadOptions read the file the way the AWS CLI does, so writing it back keeps
// what it holds: "#" and ";" inside a value are part of it, an indented line
// under a key such as "s3 =" is a nested setting of that key, and quotes are
// the value's own.
var loadOptions = ini.LoadOptions{
	IgnoreInlineComment:     true,
	AllowNestedValues:       true,
	PreserveSurroundedQuote: true,
}

func load() (*ini.File, error) {
	path := Path()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return ini.Empty(), nil
	}
	f, err := ini.LoadSources(loadOptions, path)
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
		name, ok := ssoSessionName(sec)
		if !ok {
			continue
		}
		out = append(out, SSOSession{
			Name:     name,
			StartURL: value(sec, "sso_start_url"),
			Region:   value(sec, "sso_region"),
			Synced:   value(sec, keySynced),
			Declined: value(sec, keyDeclined),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ssoSessionName returns the session name of an [sso-session NAME] block,
// trimmed of the whitespace the header may pad it with, and whether sec is one.
func ssoSessionName(sec *ini.Section) (string, bool) {
	name, ok := strings.CutPrefix(sec.Name(), "sso-session ")
	return strings.TrimSpace(name), ok
}

// ssoSessionSections returns the [sso-session] blocks whose session name is
// name, however their headers are padded.
func ssoSessionSections(f *ini.File, name string) []*ini.Section {
	var out []*ini.Section
	for _, sec := range f.Sections() {
		if n, ok := ssoSessionName(sec); ok && n == name {
			out = append(out, sec)
		}
	}
	return out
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
		SSOSession:  value(sec, "sso_session"),
		AccountID:   value(sec, "sso_account_id"),
		RoleName:    value(sec, "sso_role_name"),
		Region:      value(sec, "region"),
		Managed:     strings.EqualFold(value(sec, keyManaged), "true"),
		AccountName: value(sec, keyAccountName),
	}
}

// value reads a key without adding it: ini's Section.Key creates a missing key,
// which a later write of the file would then carry with an empty value.
func value(sec *ini.Section, key string) string {
	k, err := sec.GetKey(key)
	if err != nil {
		return ""
	}
	return k.String()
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

// SSOProfiles returns every profile block backed by an [sso-session], managed
// or not, [default] included, in file order.
func SSOProfiles() ([]Profile, error) {
	f, err := load()
	if err != nil {
		return nil, err
	}
	var out []Profile
	if sec, err := f.GetSection("default"); err == nil {
		if p := profileFrom("default", sec); p.SSOSession != "" {
			out = append(out, p)
		}
	}
	for _, p := range profiles(f) {
		if p.SSOSession != "" {
			out = append(out, p)
		}
	}
	return out, nil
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
