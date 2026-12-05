package awsconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const sample = `[default]
region = us-west-2

[sso-session dnbg]
sso_start_url = https://d-9267c4ecb7.awsapps.com/start
sso_region = us-west-2
sso_registration_scopes = sso:account:access

[sso-session qhcorp]
sso_start_url = https://d-9267da40f8.awsapps.com/start
sso_region = us-west-2

[profile existing]
sso_session = dnbg
sso_account_id = 111111111111
sso_role_name = AdministratorAccess
region = us-west-2
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", path)
	return path
}

func TestSSOSessions(t *testing.T) {
	writeConfig(t, sample)
	got, err := SSOSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 sessions, got %d: %+v", len(got), got)
	}
	// Sorted by name: dnbg before qhcorp.
	if got[0].Name != "dnbg" || got[0].StartURL != "https://d-9267c4ecb7.awsapps.com/start" || got[0].Region != "us-west-2" {
		t.Errorf("dnbg parsed wrong: %+v", got[0])
	}
	if got[1].Name != "qhcorp" {
		t.Errorf("want qhcorp second, got %q", got[1].Name)
	}
}

func TestProfileInfo(t *testing.T) {
	writeConfig(t, sample)
	p, ok := ProfileInfo("existing")
	if !ok || p.SSOSession != "dnbg" || p.AccountID != "111111111111" || p.RoleName != "AdministratorAccess" {
		t.Errorf("ProfileInfo(existing) = %+v, %v", p, ok)
	}
	if p.Managed || p.AccountName != "" {
		t.Errorf("unmarked profile read as managed: %+v", p)
	}
	if _, ok := ProfileInfo("nope"); ok {
		t.Error("nonexistent profile should not resolve")
	}
}

func TestShellWords(t *testing.T) {
	// Each want is what Python's shlex.split returns for the input; nil where it
	// raises.
	for in, want := range map[string][]string{
		`profile dev`:       {"profile", "dev"},
		"profile  dev ":     {"profile", "dev"},
		"profile\tdev":      {"profile", "dev"},
		`profile "my dev"`:  {"profile", "my dev"},
		`profile 'my dev'`:  {"profile", "my dev"},
		`profile a"b c"d`:   {"profile", "ab cd"},
		`profile a\ b`:      {"profile", "a b"},
		`profile "a\"b"`:    {"profile", `a"b`},
		`profile "a\nb"`:    {"profile", `a\nb`},
		`profile 'a\b'`:     {"profile", `a\b`},
		`profile ''`:        {"profile", ""},
		`profile #x`:        {"profile", "#x"},
		`profile a b`:       {"profile", "a", "b"},
		`profile`:           {"profile"},
		"profile caf\xe9":   {"profile", "caf\xe9"},
		`profile "unclosed`: nil,
		`profile trailing\`: nil,
	} {
		got, ok := shellWords(in)
		if ok != (want != nil) || !reflect.DeepEqual(got, want) {
			t.Errorf("shellWords(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestBlockNames(t *testing.T) {
	writeConfig(t, "[sso-session\tacme]\nsso_start_url = https://acme.awsapps.com/start\n\n"+
		"[sso-session \"beta\"]\nsso_start_url = https://beta.awsapps.com/start\n\n"+
		"[sso-session a b]\nsso_start_url = https://ignored.awsapps.com/start\n\n"+
		"[profile  padded ]\nsso_session = acme\n\n"+
		"[profile\ttabbed]\nsso_session = acme\n\n"+
		"[profile \"quoted\"]\nsso_session = acme\n\n"+
		"[profile]\nsso_session = acme\n")
	sessions, err := SSOSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].Name != "acme" || sessions[1].Name != "beta" {
		t.Errorf("sessions %+v", sessions)
	}
	ps, err := SSOProfiles()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range ps {
		names = append(names, p.Name)
	}
	if !reflect.DeepEqual(names, []string{"padded", "tabbed", "quoted"}) {
		t.Errorf("profiles %q", names)
	}
	if p, ok := ProfileInfo("quoted"); !ok || p.SSOSession != "acme" {
		t.Errorf("ProfileInfo(quoted) = %+v, %v", p, ok)
	}
}

func TestLaterBlockShadowsEarlier(t *testing.T) {
	writeConfig(t, "[sso-session  beta ]\nsso_start_url = https://old.awsapps.com/start\n\n"+
		"[sso-session beta]\nsso_start_url = https://new.awsapps.com/start\n\n"+
		"[profile dev]\nsso_session = old\n\n"+
		"[profile  dev ]\nsso_session = beta\n\n"+
		"[default]\nsso_session = old\n\n"+
		"[profile default]\nsso_session = beta\n")
	sessions, err := SSOSessions()
	if err != nil || len(sessions) != 1 || sessions[0].StartURL != "https://new.awsapps.com/start" {
		t.Errorf("sessions %+v, %v", sessions, err)
	}
	for _, name := range []string{"dev", "default"} {
		if p, ok := ProfileInfo(name); !ok || p.SSOSession != "beta" {
			t.Errorf("ProfileInfo(%s) = %+v, %v", name, p, ok)
		}
	}
	if ps, err := SSOProfiles(); err != nil || len(ps) != 2 {
		t.Errorf("SSOProfiles = %+v, %v", ps, err)
	}
}

func TestSSOSessionsReadTheDefaultRegion(t *testing.T) {
	writeConfig(t, `[sso-session a]
sso_region = us-east-1
aws_use_default_region = eu-west-1

[sso-session b]
sso_region = us-east-1
aws_use_default_region =

[sso-session c]
sso_region = us-east-1
`)
	got, err := SSOSessions()
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"eu-west-1", "us-east-1", "us-east-1"} {
		if r := got[i].ProfileRegion(); r != want {
			t.Errorf("%s: ProfileRegion() = %q, want %q", got[i].Name, r, want)
		}
	}
}
