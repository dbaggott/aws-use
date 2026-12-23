// Package awsconfig reads SSO sessions from and writes profiles to the shared
// AWS config file (~/.aws/config), the same file the AWS CLI and SDKs use.
package awsconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dbaggott/aws-use/internal/credsd"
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
	// DefaultRegion is the block's aws_use_default_region value, or empty when
	// the key is missing or empty. ProfileRegion is the region it decides.
	DefaultRegion string
	// Storage is the block's credential_storage value, the AWS CLI's setting
	// for where the session's sign-in goes: StorageDaemon, StorageFile or
	// empty.
	Storage string
	// Credential names the credsd credential that holds the session's sign-in,
	// from the credential_daemon key of its profiles, or is empty when the
	// sign-in is in files.
	Credential string
	// CredentialInferred is whether Credential is only the default name, on a
	// session left with no profile to name one. credsd may not have it.
	CredentialInferred bool
	// PartlyInCredsd is whether some of the session's profiles name a
	// Credential and others that could don't.
	PartlyInCredsd bool
	// KeptCredsd is whether the user chose to stay with credsd when it was
	// unavailable (aws_use_kept_credsd = true).
	KeptCredsd bool
	// FitsCredsd is whether credsd can hold the session's sign-in: it has a
	// profile that can get its role there, none that reads the token itself for
	// want of an account and role, and only the default scope.
	FitsCredsd bool
}

// ProfileRegion is the region `aws-use sync` gives a profile of this session
// that has none: the session's aws_use_default_region, or its sso_region when
// that is unset.
func (s SSOSession) ProfileRegion() string {
	if s.DefaultRegion != "" {
		return s.DefaultRegion
	}
	return s.Region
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
	// Credential is the profile's credential_daemon value: the credsd
	// credential it gets its role from, or empty.
	Credential string
	// otherSource is whether the profile gets its credentials some other way,
	// despite its SSO keys. The AWS CLI refuses credential_daemon beside it.
	otherSource bool
}

// FitsCredsd is whether the profile can get its role from credsd.
func (p Profile) FitsCredsd() bool {
	return p.SSOSession != "" && p.AccountID != "" && p.RoleName != "" && !p.otherSource
}

const (
	keyManaged     = "aws_use_managed"
	keyAccountName = "aws_use_account_name"
	keySynced      = "aws_use_synced"
	keyDeclined    = "aws_use_declined"
	// KeyDefaultRegion is the [sso-session] key holding the region new
	// profiles of the session get.
	KeyDefaultRegion = "aws_use_default_region"

	keyKeptCredsd = "aws_use_kept_credsd"

	// The AWS CLI's keys for credsd.
	keyCredential = "credential_daemon"
	// KeyStorage is the [sso-session] key that says where its sign-in goes.
	KeyStorage = "credential_storage"

	// Values of KeyStorage.
	StorageDaemon = "daemon"
	StorageFile   = "file"

	defaultScope = "sso:account:access"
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
	ps := profiles(f)
	for _, b := range blocks(f, ssoSessionBlock) {
		s := SSOSession{
			Name:          b.name,
			StartURL:      value(b.sec, "sso_start_url"),
			Region:        value(b.sec, "sso_region"),
			Synced:        value(b.sec, keySynced),
			Declined:      value(b.sec, keyDeclined),
			DefaultRegion: value(b.sec, KeyDefaultRegion),
			Storage:       strings.ToLower(value(b.sec, KeyStorage)),
			KeptCredsd:    strings.EqualFold(value(b.sec, keyKeptCredsd), "true"),
		}
		scopes := value(b.sec, "sso_registration_scopes")
		fits, any := scopes == "" || scopes == defaultScope, false
		bare := false
		for _, p := range ps {
			if p.SSOSession != s.Name {
				continue
			}
			switch {
			case p.otherSource:
			case !p.FitsCredsd():
				fits = false
			default:
				any = true
				bare = bare || p.Credential == ""
				if s.Credential == "" {
					s.Credential = p.Credential
				}
			}
		}
		s.PartlyInCredsd = s.Credential != "" && bare
		s.FitsCredsd = fits && any
		if fits && !any && s.Storage == StorageDaemon && s.Synced != "" {
			// A sync removed the last profile, and credsd still holds the sign-in.
			s.Credential, s.CredentialInferred = credsd.CredentialName(s.Name), true
		}
		out = append(out, s)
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
	sec := lookup(f, profileBlock, profile)
	if sec == nil {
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
		Managed:     isManaged(sec),
		AccountName: value(sec, keyAccountName),
		Credential:  value(sec, keyCredential),
		otherSource: sec.HasKey("role_arn") || sec.HasKey("web_identity_token_file"),
	}
}

func isManaged(sec *ini.Section) bool {
	return strings.EqualFold(value(sec, keyManaged), "true")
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

// profiles returns every profile block in f, [default] included, in file order.
func profiles(f *ini.File) []Profile {
	var out []Profile
	for _, b := range blocks(f, profileBlock) {
		out = append(out, profileFrom(b.name, b.sec))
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
