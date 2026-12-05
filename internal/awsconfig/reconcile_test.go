package awsconfig

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/ini.v1"
)

const twoSessions = `[sso-session acme]
sso_start_url = https://acme.awsapps.com/start
sso_region = us-east-1

[sso-session beta]
sso_start_url = https://beta.awsapps.com/start
sso_region = us-west-2
`

var syncTime = time.Date(2026, 12, 4, 17, 30, 0, 0, time.FixedZone("EST", -5*3600))

var acme = SSOSession{Name: "acme", Region: "us-east-1"}
var beta = SSOSession{Name: "beta", Region: "us-west-2"}

// acmeEU is acme with an aws_use_default_region.
var acmeEU = SSOSession{Name: "acme", Region: "us-east-1", DefaultRegion: "eu-central-1"}

func role(name, accountID, accountName, roleName string) Profile {
	return Profile{Name: name, AccountID: accountID, AccountName: accountName, RoleName: roleName}
}

// managed renders a managed block the way Reconcile writes one.
func managed(name, session, accountID, roleName, region, accountName string) string {
	return "\n[profile " + name + "]\n" +
		"sso_session = " + session + "\n" +
		"sso_account_id = " + accountID + "\n" +
		"sso_role_name = " + roleName + "\n" +
		"region = " + region + "\n" +
		"aws_use_managed = true\n" +
		"aws_use_account_name = " + accountName + "\n"
}

func reconcileFile(t *testing.T, want ...SessionRoles) Result {
	t.Helper()
	res, err := Reconcile(want, nil, nil, syncTime)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func loadFile(t *testing.T, path string) *ini.File {
	t.Helper()
	f, err := ini.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func profileNames(t *testing.T, path string) []string {
	t.Helper()
	var out []string
	for _, p := range profiles(loadFile(t, path)) {
		out = append(out, p.Name)
	}
	return out
}

func diffOf(t *testing.T, res Result, session string) Diff {
	t.Helper()
	for _, d := range res.Diffs {
		if d.Session == session {
			return d
		}
	}
	t.Fatalf("no diff for %s in %+v", session, res.Diffs)
	return Diff{}
}

func TestReconcileWritesCatalog(t *testing.T) {
	path := writeConfig(t, twoSessions)
	res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
		role("prod-Admin", "111111111111", "prod", "Admin"),
		role("prod-ReadOnly", "111111111111", "prod", "ReadOnly"),
		role("dev-Admin", "222222222222", "dev", "Admin"),
	}})

	f := loadFile(t, path)
	for _, name := range []string{"prod-Admin", "prod-ReadOnly", "dev-Admin"} {
		sec, err := f.GetSection("profile " + name)
		if err != nil {
			t.Fatalf("%s not written", name)
		}
		want := []string{"sso_session", "sso_account_id", "sso_role_name", "region", "aws_use_managed", "aws_use_account_name"}
		if got := sec.KeyStrings(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s keys = %v, want %v", name, got, want)
		}
		if sec.Key("sso_session").String() != "acme" || sec.Key("region").String() != "us-east-1" ||
			sec.Key("aws_use_managed").String() != "true" {
			t.Errorf("%s written wrong: %v", name, sec.KeysHash())
		}
	}
	if got := f.Section("profile dev-Admin").Key("aws_use_account_name").String(); got != "dev" {
		t.Errorf("account name = %q", got)
	}

	stamp := f.Section("sso-session acme").Key("aws_use_synced").String()
	if stamp != "2026-12-04T22:30:00Z" {
		t.Errorf("aws_use_synced = %q, want the sync time in RFC3339 UTC", stamp)
	}
	if f.Section("sso-session beta").HasKey("aws_use_synced") {
		t.Error("a session outside the sync was stamped")
	}

	d := diffOf(t, res, "acme")
	if !reflect.DeepEqual(d.Added, []string{"dev-Admin", "prod-Admin", "prod-ReadOnly"}) || len(d.Removed)+len(d.Renamed)+len(d.Updated) != 0 {
		t.Errorf("diff = %+v", d)
	}
}

func TestReconcileNewProfilesGetTheDefaultRegion(t *testing.T) {
	writeConfig(t, twoSessions)
	reconcileFile(t,
		SessionRoles{Session: acmeEU, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}},
		SessionRoles{Session: beta, Profiles: []Profile{role("beta-Admin", "222222222222", "beta", "Admin")}},
	)
	for name, want := range map[string]string{"prod-Admin": "eu-central-1", "beta-Admin": "us-west-2"} {
		if p, _ := ProfileInfo(name); p.Region != want {
			t.Errorf("%s region = %q, want %q", name, p.Region, want)
		}
	}
}

func TestReconcileSecondSyncChangesOnlyTheStamp(t *testing.T) {
	path := writeConfig(t, twoSessions)
	want := SessionRoles{Session: acme, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}}
	reconcileFile(t, want)
	first, _ := os.ReadFile(path)

	res, err := Reconcile([]SessionRoles{want}, nil, nil, syncTime.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if d := diffOf(t, res, "acme"); !d.Empty() {
		t.Errorf("identical sync reported changes: %+v", d)
	}
	second, _ := os.ReadFile(path)
	a, b := strings.Split(string(first), "\n"), strings.Split(string(second), "\n")
	if len(a) != len(b) {
		t.Fatalf("line count changed:\n%s\n---\n%s", first, second)
	}
	for i := range a {
		if a[i] != b[i] && !strings.HasPrefix(a[i], "aws_use_synced") {
			t.Errorf("line %d changed: %q -> %q", i, a[i], b[i])
		}
	}
	if string(first) == string(second) {
		t.Error("aws_use_synced was not restamped")
	}
}

func TestReconcileR2(t *testing.T) {
	t.Run("adds a missing block", func(t *testing.T) {
		path := writeConfig(t, twoSessions+managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod"))
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
			role("dev-Admin", "222222222222", "dev", "Admin"),
		}})
		if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Added, []string{"dev-Admin"}) || len(d.Updated) != 0 {
			t.Errorf("diff = %+v", d)
		}
		if got := profileNames(t, path); !reflect.DeepEqual(got, []string{"prod-Admin", "dev-Admin"}) {
			t.Errorf("profiles = %v", got)
		}
	})

	t.Run("an account rename renames the block", func(t *testing.T) {
		path := writeConfig(t, twoSessions+managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod"))
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("production-Admin", "111111111111", "production", "Admin"),
		}})
		d := diffOf(t, res, "acme")
		if !reflect.DeepEqual(d.Renamed, []Rename{{From: "prod-Admin", To: "production-Admin"}}) || len(d.Added)+len(d.Removed) != 0 {
			t.Errorf("diff = %+v", d)
		}
		if got := profileNames(t, path); !reflect.DeepEqual(got, []string{"production-Admin"}) {
			t.Errorf("profiles = %v", got)
		}
		p, _ := ProfileInfo("production-Admin")
		if p.AccountName != "production" {
			t.Errorf("renamed block's account name = %q", p.AccountName)
		}
	})

	t.Run("a renamed block keeps the user's own settings", func(t *testing.T) {
		path := writeConfig(t, twoSessions+managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod")+
			"output = json\ns3 =\n  addressing_style = path\n")
		reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("production-Admin", "111111111111", "production", "Admin"),
		}})
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), "[profile production-Admin]\n") ||
			!strings.Contains(string(got), "output = json\ns3 =\n  addressing_style = path\n") {
			t.Errorf("renamed block lost settings:\n%s", got)
		}
		if p, _ := ProfileInfo("production-Admin"); p.AccountName != "production" || !p.Managed {
			t.Errorf("renamed block = %+v", p)
		}
	})

	t.Run("a template change renames the block", func(t *testing.T) {
		path := writeConfig(t, twoSessions+managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod"))
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("acme-prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Renamed, []Rename{{From: "prod-Admin", To: "acme-prod-Admin"}}) {
			t.Errorf("diff = %+v", d)
		}
		if got := profileNames(t, path); !reflect.DeepEqual(got, []string{"acme-prod-Admin"}) {
			t.Errorf("profiles = %v", got)
		}
	})

	t.Run("a changed key is updated", func(t *testing.T) {
		writeConfig(t, twoSessions+managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "old-prod"))
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Updated, []string{"prod-Admin"}) || len(d.Added)+len(d.Removed)+len(d.Renamed) != 0 {
			t.Errorf("diff = %+v", d)
		}
		if p, _ := ProfileInfo("prod-Admin"); p.AccountName != "prod" {
			t.Errorf("account name = %q", p.AccountName)
		}
	})

	t.Run("a hand-set region is kept", func(t *testing.T) {
		block := managed("prod-Admin", "acme", "111111111111", "Admin", "eu-west-1", "prod")
		path := writeConfig(t, twoSessions+block)
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if d := diffOf(t, res, "acme"); !d.Empty() {
			t.Errorf("a hand-set region was reported as a change: %+v", d)
		}
		if got, _ := os.ReadFile(path); !strings.Contains(string(got), block) {
			t.Errorf("the block changed:\n%s", got)
		}
	})

	for name, region := range map[string]string{"missing": "", "empty": "region =\n"} {
		t.Run("a "+name+" region is filled in with the default", func(t *testing.T) {
			block := "\n[profile prod-Admin]\nsso_session = acme\nsso_account_id = 111111111111\nsso_role_name = Admin\n" +
				region + "aws_use_managed = true\naws_use_account_name = prod\n"
			path := writeConfig(t, twoSessions+block)
			want := SessionRoles{Session: acmeEU, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}}
			res := reconcileFile(t, want)
			if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Updated, []string{"prod-Admin"}) || len(d.Added)+len(d.Removed)+len(d.Renamed) != 0 {
				t.Errorf("diff = %+v", d)
			}
			if got := loadFile(t, path).Section("profile prod-Admin").Key("region").String(); got != "eu-central-1" {
				t.Errorf("region = %q, want the default", got)
			}
			if d := diffOf(t, reconcileFile(t, want), "acme"); !d.Empty() {
				t.Errorf("the sync after the fill reported changes: %+v", d)
			}
		})
	}

	t.Run("a role no longer granted is deleted", func(t *testing.T) {
		path := writeConfig(t, twoSessions+
			managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod")+
			managed("dev-Admin", "acme", "222222222222", "Admin", "us-east-1", "dev"))
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Removed, []string{"dev-Admin"}) {
			t.Errorf("diff = %+v", d)
		}
		if got := profileNames(t, path); !reflect.DeepEqual(got, []string{"prod-Admin"}) {
			t.Errorf("profiles = %v", got)
		}
	})

	t.Run("a block of a deleted session is deleted", func(t *testing.T) {
		path := writeConfig(t, twoSessions+managed("old-Admin", "gone", "333333333333", "Admin", "us-east-1", "old"))
		res := reconcileFile(t, SessionRoles{Session: acme})
		if d := diffOf(t, res, "gone"); !reflect.DeepEqual(d.Removed, []string{"old-Admin"}) {
			t.Errorf("diff = %+v", d)
		}
		if got := profileNames(t, path); len(got) != 0 {
			t.Errorf("profiles = %v", got)
		}
	})

	t.Run("an unmarked block with another name is untouched", func(t *testing.T) {
		hand := "\n[profile mine]\nsso_session = acme\nsso_account_id = 111111111111\nsso_role_name = Admin\nregion = us-east-1\noutput = json\n"
		path := writeConfig(t, twoSessions+hand)
		reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		// The block is the file's last before the sync, and the sync adds its
		// own block after it, so it must be followed by exactly that one.
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), hand+"\n[profile prod-Admin]\n") {
			t.Errorf("unmarked block changed:\n%s", got)
		}
	})

	t.Run("an unmarked block in another layout keeps its keys and values", func(t *testing.T) {
		// Aligned "=", as earlier aws-use versions wrote, and a bare "key=value".
		path := writeConfig(t, twoSessions+"\n# my own profile\n[profile mine]\nsso_session    = acme\nregion=us-east-1\noutput         = json\n")
		reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		got, _ := os.ReadFile(path)
		// Normalized once to the AWS CLI's "key = value", comment kept.
		want := "# my own profile\n[profile mine]\nsso_session = acme\nregion = us-east-1\noutput = json\n\n[profile prod-Admin]\n"
		if !strings.Contains(string(got), want) {
			t.Errorf("unmarked block's content changed:\n%s", got)
		}
	})

	t.Run("an unmarked block's settings survive the rewrite", func(t *testing.T) {
		hand := "\n[profile tools]\n" +
			"credential_process = op read item#field --flag;x\n" +
			"s3 =\n" +
			"  max_concurrent_requests = 20\n" +
			"  addressing_style = path\n" +
			"cli_pager = \"less -R\"\n" +
			"region = us-east-1\n"
		path := writeConfig(t, twoSessions+hand)
		reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), hand+"\n[profile prod-Admin]\n") {
			t.Errorf("unmarked block changed:\n%s", got)
		}
	})

	t.Run("an unmarked block with a wanted name is taken over", func(t *testing.T) {
		path := writeConfig(t, twoSessions+"\n[profile prod-Admin]\nsso_session = acme\nsso_account_id = 111111111111\nsso_role_name = Admin\nregion = us-west-2\noutput = json\n")
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Added, []string{"prod-Admin"}) {
			t.Errorf("a takeover should count as added: %+v", d)
		}
		p, _ := ProfileInfo("prod-Admin")
		if !p.Managed || p.AccountName != "prod" || p.Region != "us-west-2" {
			t.Errorf("not taken over with its own region: %+v", p)
		}
		if got := loadFile(t, path).Section("profile prod-Admin").Key("output").String(); got != "json" {
			t.Errorf("the takeover dropped the block's own keys: output = %q", got)
		}
	})

	t.Run("a taken-over block with no region gets the default", func(t *testing.T) {
		writeConfig(t, twoSessions+"\n[profile prod-Admin]\nsso_session = acme\nsso_account_id = 111111111111\nsso_role_name = Admin\noutput = json\n")
		reconcileFile(t, SessionRoles{Session: acmeEU, Profiles: []Profile{
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if p, _ := ProfileInfo("prod-Admin"); !p.Managed || p.Region != "eu-central-1" {
			t.Errorf("taken over = %+v", p)
		}
	})
}

func TestReconcileCollisions(t *testing.T) {
	t.Run("two roles of one session", func(t *testing.T) {
		writeConfig(t, twoSessions)
		res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{
			role("prod-Admin", "999999999999", "prod", "Admin"),
			role("prod-Admin", "111111111111", "prod", "Admin"),
		}})
		if len(res.Skipped) != 1 {
			t.Fatalf("skipped = %+v", res.Skipped)
		}
		// SortProfiles is stable, so the first of two equal roles wins.
		if p, _ := ProfileInfo("prod-Admin"); p.AccountID != "999999999999" {
			t.Errorf("written %s, want the first role's", p.AccountID)
		}
		if sk := res.Skipped[0]; sk.Wanted.AccountID != "111111111111" || sk.Owner.AccountID != "999999999999" {
			t.Errorf("skip = %+v", sk)
		}
	})

	t.Run("two sessions in one sync, neither holding the name", func(t *testing.T) {
		writeConfig(t, twoSessions)
		res := reconcileFile(t,
			SessionRoles{Session: beta, Profiles: []Profile{role("prod-Admin", "222222222222", "prod", "Admin")}},
			SessionRoles{Session: acme, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}},
		)
		if p, _ := ProfileInfo("prod-Admin"); p.SSOSession != "acme" {
			t.Errorf("written for %s, want acme (first in sort order)", p.SSOSession)
		}
		if len(res.Skipped) != 1 || res.Skipped[0].Wanted.SSOSession != "beta" || res.Skipped[0].Owner.SSOSession != "acme" {
			t.Errorf("skipped = %+v", res.Skipped)
		}
	})

	t.Run("the session holding a name keeps it", func(t *testing.T) {
		// beta holds prod-Admin; acme sorts first and wants it too.
		block := managed("prod-Admin", "beta", "222222222222", "Admin", "us-west-2", "prod")
		path := writeConfig(t, twoSessions+block)
		res := reconcileFile(t,
			SessionRoles{Session: acme, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}},
			SessionRoles{Session: beta, Profiles: []Profile{role("prod-Admin", "222222222222", "prod", "Admin")}},
		)
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), block) {
			t.Errorf("beta's block was rewritten:\n%s", got)
		}
		if len(res.Skipped) != 1 || res.Skipped[0].Wanted.SSOSession != "acme" || res.Skipped[0].Owner.SSOSession != "beta" {
			t.Errorf("skipped = %+v", res.Skipped)
		}
		if d := diffOf(t, res, "beta"); !d.Empty() {
			t.Errorf("beta diff = %+v", d)
		}
	})

	t.Run("a name its holder no longer computes is free", func(t *testing.T) {
		// beta's account was renamed, so its block moves to production-Admin,
		// and prod-Admin goes to acme.
		writeConfig(t, twoSessions+managed("prod-Admin", "beta", "222222222222", "Admin", "us-west-2", "prod"))
		res := reconcileFile(t,
			SessionRoles{Session: acme, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}},
			SessionRoles{Session: beta, Profiles: []Profile{role("production-Admin", "222222222222", "production", "Admin")}},
		)
		if len(res.Skipped) != 0 {
			t.Errorf("skipped = %+v", res.Skipped)
		}
		if p, _ := ProfileInfo("prod-Admin"); p.SSOSession != "acme" {
			t.Errorf("prod-Admin = %+v", p)
		}
		if p, _ := ProfileInfo("production-Admin"); p.SSOSession != "beta" {
			t.Errorf("production-Admin = %+v", p)
		}
	})

	t.Run("a name managed by a session outside the sync", func(t *testing.T) {
		block := managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod")
		path := writeConfig(t, twoSessions+block)
		res := reconcileFile(t, SessionRoles{Session: beta, Profiles: []Profile{
			role("prod-Admin", "222222222222", "prod", "Admin"),
		}})
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), block) {
			t.Errorf("acme's block was rewritten:\n%s", got)
		}
		if len(res.Skipped) != 1 || res.Skipped[0].Owner.SSOSession != "acme" || res.Skipped[0].Owner.AccountID != "111111111111" {
			t.Errorf("skipped = %+v", res.Skipped)
		}
		if d := diffOf(t, res, "beta"); !d.Empty() {
			t.Errorf("beta diff = %+v", d)
		}
	})
}

func TestManagedProfiles(t *testing.T) {
	writeConfig(t, twoSessions+
		managed("b", "beta", "1", "Admin", "us-west-2", "zeta")+
		managed("a", "acme", "2", "Admin", "us-east-1", "prod")+
		"\n[profile hand]\nsso_session = acme\nsso_account_id = 3\nsso_role_name = Admin\n")
	got, err := ManagedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || got[0].AccountName != "prod" || !got[0].Managed {
		t.Errorf("ManagedProfiles = %+v", got)
	}
}

func TestReconcileAddsASession(t *testing.T) {
	path := writeConfig(t, "[profile mine]\nregion = us-east-1\n")
	added := SSOSession{Name: "gamma", StartURL: "https://gamma.awsapps.com/start", Region: "eu-west-1", DefaultRegion: "ap-southeast-2"}
	res := reconcileFile(t, SessionRoles{Session: added, Add: true, Profiles: []Profile{role("gamma-prod-Admin", "555555555555", "gamma-prod", "Admin")}})
	if d := diffOf(t, res, "gamma"); !reflect.DeepEqual(d.Added, []string{"gamma-prod-Admin"}) {
		t.Errorf("diff %+v", d)
	}
	b, _ := os.ReadFile(path)
	want := "[profile mine]\nregion = us-east-1\n\n" +
		"[sso-session gamma]\nsso_start_url = https://gamma.awsapps.com/start\nsso_region = eu-west-1\nsso_registration_scopes = sso:account:access\naws_use_default_region = ap-southeast-2\naws_use_synced = 2026-12-04T22:30:00Z\n" +
		managed("gamma-prod-Admin", "gamma", "555555555555", "Admin", "ap-southeast-2", "gamma-prod")
	if string(b) != want {
		t.Errorf("config:\n%s\nwant:\n%s", b, want)
	}
}

func TestReconcileNeverOverwritesASession(t *testing.T) {
	path := writeConfig(t, twoSessions)
	for _, name := range []string{"acme", "ACME"} {
		_, err := Reconcile([]SessionRoles{{Session: SSOSession{Name: name, StartURL: "https://other.awsapps.com/start", Region: "us-east-1"}, Add: true}}, nil, nil, syncTime)
		if err == nil || !strings.Contains(err.Error(), "already has an [sso-session acme] block") {
			t.Errorf("adding %s: %v", name, err)
		}
		if b, _ := os.ReadFile(path); string(b) != twoSessions {
			t.Errorf("adding %s changed the config:\n%s", name, b)
		}
	}
}

func TestReconcileDeclined(t *testing.T) {
	t.Run("stamps a declined session with no other change", func(t *testing.T) {
		path := writeConfig(t, twoSessions)
		res, err := Reconcile(nil, nil, []string{"beta"}, syncTime)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Diffs) != 0 {
			t.Errorf("diffs %+v", res.Diffs)
		}
		b, _ := os.ReadFile(path)
		want := strings.Replace(twoSessions, "sso_region = us-west-2\n", "sso_region = us-west-2\naws_use_declined = 2026-12-04T22:30:00Z\n", 1)
		if string(b) != want {
			t.Errorf("config:\n%s\nwant:\n%s", b, want)
		}
		sessions, err := SSOSessions()
		if err != nil || sessions[1].Declined != "2026-12-04T22:30:00Z" || sessions[0].Declined != "" {
			t.Errorf("sessions %+v, %v", sessions, err)
		}
	})
	t.Run("stamps alongside a sync", func(t *testing.T) {
		path := writeConfig(t, twoSessions)
		res, err := Reconcile([]SessionRoles{{Session: acme, Profiles: []Profile{role("prod-Admin", "111111111111", "prod", "Admin")}}}, nil, []string{"beta"}, syncTime)
		if err != nil {
			t.Fatal(err)
		}
		if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Added, []string{"prod-Admin"}) {
			t.Errorf("diff %+v", d)
		}
		f := loadFile(t, path)
		if f.Section("sso-session acme").HasKey("aws_use_declined") ||
			f.Section("sso-session beta").Key("aws_use_declined").String() != "2026-12-04T22:30:00Z" {
			t.Errorf("acme %v, beta %v", f.Section("sso-session acme").KeysHash(), f.Section("sso-session beta").KeysHash())
		}
	})
	t.Run("a sync clears it", func(t *testing.T) {
		path := writeConfig(t, strings.Replace(twoSessions, "sso_region = us-east-1\n", "sso_region = us-east-1\naws_use_declined = 2026-12-01T00:00:00Z\n", 1))
		reconcileFile(t, SessionRoles{Session: acme})
		sec := loadFile(t, path).Section("sso-session acme")
		if sec.HasKey("aws_use_declined") || sec.Key("aws_use_synced").String() != "2026-12-04T22:30:00Z" {
			t.Errorf("acme %v", sec.KeysHash())
		}
	})
}

func TestReconcilePaddedSessionHeader(t *testing.T) {
	padded := strings.Replace(twoSessions, "[sso-session beta]", "[sso-session  beta ]", 1)
	t.Run("stamps a synced session", func(t *testing.T) {
		writeConfig(t, strings.Replace(padded, "sso_region = us-west-2\n", "sso_region = us-west-2\naws_use_declined = 2026-12-01T00:00:00Z\n", 1))
		reconcileFile(t, SessionRoles{Session: beta})
		sessions, err := SSOSessions()
		if err != nil || sessions[1].Name != "beta" || sessions[1].Synced != "2026-12-04T22:30:00Z" || sessions[1].Declined != "" {
			t.Errorf("sessions %+v, %v", sessions, err)
		}
	})
	t.Run("stamps a declined session", func(t *testing.T) {
		writeConfig(t, padded)
		if _, err := Reconcile(nil, nil, []string{"beta"}, syncTime); err != nil {
			t.Fatal(err)
		}
		sessions, err := SSOSessions()
		if err != nil || sessions[1].Name != "beta" || sessions[1].Declined != "2026-12-04T22:30:00Z" {
			t.Errorf("sessions %+v, %v", sessions, err)
		}
	})
	t.Run("removes a session and its profiles", func(t *testing.T) {
		writeConfig(t, padded+managed("beta-prod-Admin", "beta", "222222222222", "Admin", "us-west-2", "beta-prod"))
		res, err := Reconcile(nil, []string{"beta"}, nil, syncTime)
		if err != nil {
			t.Fatal(err)
		}
		if d := diffOf(t, res, "beta"); !d.PortalRemoved || !reflect.DeepEqual(d.Removed, []string{"beta-prod-Admin"}) {
			t.Errorf("diff %+v", d)
		}
		sessions, err := SSOSessions()
		if err != nil || len(sessions) != 1 || sessions[0].Name != "acme" {
			t.Errorf("sessions %+v, %v", sessions, err)
		}
	})
}

func TestReconcileUnusualProfileHeaders(t *testing.T) {
	for _, header := range []string{"[profile  prod-Admin ]", "[profile\tprod-Admin]", `[profile "prod-Admin"]`} {
		block := strings.Replace(managed("prod-Admin", "acme", "111111111111", "Admin", "us-east-1", "prod"), "[profile prod-Admin]", header, 1)
		t.Run(header+" updates in place", func(t *testing.T) {
			path := writeConfig(t, twoSessions+block)
			res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{role("prod-Admin", "111111111111", "production", "Admin")}})
			if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Updated, []string{"prod-Admin"}) || len(d.Added)+len(d.Removed) != 0 {
				t.Errorf("diff %+v", d)
			}
			b, _ := os.ReadFile(path)
			if !strings.Contains(string(b), header+"\n") || strings.Contains(string(b), "[profile prod-Admin]") {
				t.Errorf("config:\n%s", b)
			}
		})
		t.Run(header+" renames", func(t *testing.T) {
			path := writeConfig(t, twoSessions+block)
			res := reconcileFile(t, SessionRoles{Session: acme, Profiles: []Profile{role("production-Admin", "111111111111", "production", "Admin")}})
			if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Renamed, []Rename{{From: "prod-Admin", To: "production-Admin"}}) {
				t.Errorf("diff %+v", d)
			}
			if got := profileNames(t, path); !reflect.DeepEqual(got, []string{"production-Admin"}) {
				t.Errorf("profiles %v", got)
			}
		})
		t.Run(header+" deletes an unwanted role", func(t *testing.T) {
			path := writeConfig(t, twoSessions+block)
			res := reconcileFile(t, SessionRoles{Session: acme})
			if d := diffOf(t, res, "acme"); !reflect.DeepEqual(d.Removed, []string{"prod-Admin"}) {
				t.Errorf("diff %+v", d)
			}
			if got := profileNames(t, path); len(got) != 0 {
				t.Errorf("profiles %v", got)
			}
		})
		t.Run(header+" deletes an orphan", func(t *testing.T) {
			path := writeConfig(t, strings.ReplaceAll(twoSessions, "acme", "other")+block)
			reconcileFile(t)
			if got := profileNames(t, path); len(got) != 0 {
				t.Errorf("profiles %v", got)
			}
		})
	}
}

func TestReconcileShadowedBlocks(t *testing.T) {
	shadowed := "\n[sso-session  beta ]\nsso_start_url = https://old.awsapps.com/start\n" +
		managed("beta-prod-Admin", "beta", "222222222222", "Admin", "us-west-2", "beta-prod")
	t.Run("stamps only the block the CLI reads", func(t *testing.T) {
		path := writeConfig(t, shadowed+twoSessions)
		reconcileFile(t, SessionRoles{Session: beta, Profiles: []Profile{role("beta-prod-Admin", "222222222222", "beta-prod", "Admin")}})
		f := loadFile(t, path)
		if f.Section("sso-session  beta ").HasKey(keySynced) || !f.Section("sso-session beta").HasKey(keySynced) {
			t.Errorf("config:\n%v", f.Section("sso-session beta").KeysHash())
		}
	})
	t.Run("removing a session or profile deletes what it shadowed", func(t *testing.T) {
		path := writeConfig(t, shadowed+twoSessions+managed("beta-prod-Admin", "beta", "222222222222", "Admin", "us-west-2", "beta-prod"))
		if _, err := Reconcile(nil, []string{"beta"}, nil, syncTime); err != nil {
			t.Fatal(err)
		}
		sessions, err := SSOSessions()
		if err != nil || len(sessions) != 1 || sessions[0].Name != "acme" {
			t.Errorf("sessions %+v, %v", sessions, err)
		}
		if got := profileNames(t, path); len(got) != 0 {
			t.Errorf("profiles %v", got)
		}
	})
	t.Run("a deleted managed block leaves a hand-written one it shadowed", func(t *testing.T) {
		writeConfig(t, twoSessions+"\n[profile  beta-prod-Admin ]\noutput = json\n"+
			managed("beta-prod-Admin", "beta", "222222222222", "Admin", "us-west-2", "beta-prod"))
		reconcileFile(t, SessionRoles{Session: beta})
		f, err := load()
		if err != nil {
			t.Fatal(err)
		}
		sec := lookup(f, profileBlock, "beta-prod-Admin")
		if sec == nil || sec.Key("output").String() != "json" || isManaged(sec) {
			t.Error("hand-written block lost")
		}
	})
}
