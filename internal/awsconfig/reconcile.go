package awsconfig

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dbaggott/aws-use/internal/atomicfile"
	"gopkg.in/ini.v1"
)

// SessionRoles is what one session of a sync wants in the catalog: a profile
// for every account/role the session grants, named already.
type SessionRoles struct {
	Session  SSOSession
	Profiles []Profile
	// Add has Reconcile write the session's [sso-session] block from Session,
	// for a portal being added. No block of that name, in any case, may exist.
	Add bool
}

// Diff is what a reconcile changed in one session's managed profiles.
type Diff struct {
	Session string
	Added   []string
	Removed []string
	Renamed []Rename
	// Updated names the managed profiles whose keys changed under the same name.
	Updated []string
	// PortalRemoved reports that the session's [sso-session] block was deleted.
	PortalRemoved bool
}

// Rename is a managed profile whose computed name changed.
type Rename struct{ From, To string }

// Empty reports whether the reconcile changed none of the session's profiles.
func (d Diff) Empty() bool {
	return len(d.Added)+len(d.Removed)+len(d.Renamed)+len(d.Updated) == 0 && !d.PortalRemoved
}

// Skip is a role a reconcile left out because another role already has its
// profile name: Owner is the role written under that name, or the managed block
// of a session outside this sync that holds it.
type Skip struct {
	Wanted Profile
	Owner  Profile
}

// Result is what Reconcile did: one Diff per synced session, in the order given,
// then one per removed session whose orphaned blocks were deleted, and the roles
// it skipped.
type Result struct {
	Diffs   []Diff
	Skipped []Skip
}

// Reconcile makes the managed profiles of every session in want match its
// desired set, in one load-modify-write of the config file, and stamps each of
// those sessions' [sso-session] blocks with aws_use_synced = now, deleting any
// aws_use_declined there. It stamps the [sso-session] block of each session in
// declined with aws_use_declined = now. It first
// writes the [sso-session] block of each session marked Add, and fails,
// writing nothing, if a block of that name is already there. It deletes
// the [sso-session] block of each session in remove, and with it that
// session's managed profiles. It:
//   - adds a profile for each wanted role, taking over an unmarked block that
//     already has the wanted name;
//   - renames a session's managed block for an account/role whose name changed;
//   - updates the keys of a managed block that changed;
//   - deletes the session's managed blocks for roles no longer wanted;
//   - deletes managed blocks whose sso_session names no [sso-session] block.
//
// Unmarked blocks are otherwise never touched, and neither are the managed
// blocks of sessions not in want. A role is skipped when its name belongs to
// another session's managed block (of a session outside this sync, or of one
// that still computes the name), or when an earlier role in SortProfiles order
// took a name nobody held.
func Reconcile(want []SessionRoles, remove, declined []string, now time.Time) (Result, error) {
	f, err := load()
	if err != nil {
		return Result{}, err
	}
	if err := addSessions(f, want); err != nil {
		return Result{}, err
	}
	res := reconcile(f, want, remove, declined, now)
	return res, save(f)
}

// save writes f to the config file.
func save(f *ini.File) error {
	path := Path()
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	var buf bytes.Buffer
	if _, err := f.WriteTo(&buf); err != nil {
		return err
	}
	return atomicfile.Write(path, emptyValueRe.ReplaceAll(buf.Bytes(), []byte(" =")), 0o600)
}

// Write keys as "key = value", the form `aws configure` writes, rather than
// go-ini's default of aligning every "=" in a section. The whole file is
// rewritten, so blocks a sync doesn't own keep their keys and values, and keep
// their bytes too when already in this form; any other layout is normalized to
// it once.
func init() {
	ini.PrettyFormat = false
	ini.PrettyEqual = true
}

// emptyValueRe matches the space go-ini leaves after the "=" of a key with no
// value, such as the "s3 =" that heads nested settings; the AWS CLI writes none.
var emptyValueRe = regexp.MustCompile(`(?m) = $`)

func profileHeader(name string) string { return "profile " + name }

// addSessions writes the [sso-session] block of each session in want marked
// Add, with the keys `aws configure sso` writes for a session.
func addSessions(f *ini.File, want []SessionRoles) error {
	for _, w := range want {
		if !w.Add {
			continue
		}
		for _, b := range blocks(f, ssoSessionBlock) {
			if strings.EqualFold(b.name, w.Session.Name) {
				return fmt.Errorf("%s already has an [sso-session %s] block", Path(), b.name)
			}
		}
		sec, err := f.NewSection("sso-session " + w.Session.Name)
		if err != nil {
			return err
		}
		for _, kv := range [][2]string{
			{"sso_start_url", w.Session.StartURL},
			{"sso_region", w.Session.Region},
			{"sso_registration_scopes", defaultScope},
			{KeyDefaultRegion, w.Session.ProfileRegion()},
		} {
			sec.Key(kv[0]).SetValue(kv[1])
		}
	}
	return nil
}

func reconcile(f *ini.File, want []SessionRoles, remove, declined []string, now time.Time) Result {
	removed := map[string]bool{}
	for _, name := range remove {
		if deleteBlock(f, ssoSessionBlock, name) {
			removed[name] = true
		}
	}
	configured := map[string]bool{}
	for _, b := range blocks(f, ssoSessionBlock) {
		configured[b.name] = true
	}
	// A session whose block is gone has nothing to sync into: its blocks are
	// orphans like any other removed session's.
	var present []SessionRoles
	for _, w := range want {
		if configured[w.Session.Name] {
			present = append(present, w)
		}
	}
	want = present

	syncing := map[string]bool{}
	diffs := map[string]*Diff{}
	var order []string
	diffFor := func(session string) *Diff {
		if d, ok := diffs[session]; ok {
			return d
		}
		d := &Diff{Session: session}
		diffs[session] = d
		order = append(order, session)
		return d
	}
	for _, w := range want {
		syncing[w.Session.Name] = true
		diffFor(w.Session.Name)
	}
	for _, name := range remove {
		if removed[name] {
			diffFor(name).PortalRemoved = true
		}
	}

	existing := map[string]Profile{}
	for _, p := range profiles(f) {
		existing[p.Name] = p
	}

	// Managed blocks of sessions that are no longer configured.
	for _, p := range profiles(f) {
		if p.Managed && !configured[p.SSOSession] {
			deleteBlock(f, managedProfileBlock, p.Name)
			delete(existing, p.Name)
			d := diffFor(p.SSOSession)
			d.Removed = append(d.Removed, p.Name)
		}
	}

	var desired []Profile
	for _, w := range want {
		for _, p := range w.Profiles {
			p.SSOSession = w.Session.Name
			p.Region = w.Session.ProfileRegion()
			p.Managed = true
			p.Credential = w.Session.Credential
			desired = append(desired, p)
		}
	}
	SortProfiles(desired)

	// Settle who gets each name. A managed block's name is never given to
	// another session while its session still wants it: a synced session that
	// still computes the name keeps it, preferring the role the block already
	// points at, and a session outside this sync keeps it regardless.
	// SortProfiles order decides only the names no session holds.
	final := map[string]Profile{}
	claim := func(pick func(p Profile, e Profile, held bool) bool) {
		for _, p := range desired {
			if _, taken := final[p.Name]; taken {
				continue
			}
			e, ok := existing[p.Name]
			if pick(p, e, ok && e.Managed) {
				final[p.Name] = p
			}
		}
	}
	claim(func(p, e Profile, held bool) bool {
		return held && e.SSOSession == p.SSOSession && e.AccountID == p.AccountID && e.RoleName == p.RoleName
	})
	claim(func(p, e Profile, held bool) bool { return held && e.SSOSession == p.SSOSession })
	// A name a synced session's block holds but that session no longer computes
	// is free: the block is renamed or deleted.
	claim(func(p, e Profile, held bool) bool { return !held || syncing[e.SSOSession] })

	var res Result
	var written []Profile
	for _, p := range desired {
		owner, ok := final[p.Name]
		if ok && owner == p {
			written = append(written, p)
			continue
		}
		if !ok {
			// Held by a managed block of a session outside this sync.
			owner = existing[p.Name]
		}
		res.Skipped = append(res.Skipped, Skip{Wanted: p, Owner: owner})
	}

	// The synced sessions' managed blocks whose names nobody keeps: each is the
	// rename source for its account/role, or else is deleted.
	type roleKey struct{ session, account, role string }
	freed := map[roleKey][]string{}
	for _, e := range profiles(f) {
		if e.Managed && syncing[e.SSOSession] {
			if _, kept := final[e.Name]; !kept {
				k := roleKey{e.SSOSession, e.AccountID, e.RoleName}
				freed[k] = append(freed[k], e.Name)
			}
		}
	}

	for _, p := range written {
		d := diffFor(p.SSOSession)
		e, exists := existing[p.Name]
		switch {
		case !exists:
			k := roleKey{p.SSOSession, p.AccountID, p.RoleName}
			if olds := freed[k]; len(olds) > 0 {
				moveProfile(f, olds[0], p.Name)
				freed[k] = olds[1:]
				d.Renamed = append(d.Renamed, Rename{From: olds[0], To: p.Name})
			} else {
				d.Added = append(d.Added, p.Name)
			}
		case !e.Managed:
			d.Added = append(d.Added, p.Name) // D3: taken over
		case e.SSOSession != p.SSOSession:
			// Another synced session's block, which that session no longer wants
			// under this name or lost to this role.
			o := diffFor(e.SSOSession)
			o.Removed = append(o.Removed, p.Name)
			d.Added = append(d.Added, p.Name)
		case e.AccountID != p.AccountID || e.RoleName != p.RoleName ||
			e.Region == "" || e.AccountName != p.AccountName:
			d.Updated = append(d.Updated, p.Name)
		}
		writeProfile(f, p)
	}
	for _, olds := range freed {
		for _, name := range olds {
			deleteBlock(f, managedProfileBlock, name)
			d := diffFor(existing[name].SSOSession)
			d.Removed = append(d.Removed, name)
		}
	}

	stamp := now.UTC().Format(time.RFC3339)
	for _, w := range want {
		sec := lookup(f, ssoSessionBlock, w.Session.Name)
		sec.Key(keySynced).SetValue(stamp)
		sec.DeleteKey(keyDeclined)
	}
	for _, name := range declined {
		if sec := lookup(f, ssoSessionBlock, name); sec != nil {
			sec.Key(keyDeclined).SetValue(stamp)
		}
	}

	for _, s := range order {
		d := diffs[s]
		sort.Strings(d.Added)
		sort.Strings(d.Removed)
		sort.Strings(d.Updated)
		sort.Slice(d.Renamed, func(i, j int) bool { return d.Renamed[i].To < d.Renamed[j].To })
		res.Diffs = append(res.Diffs, *d)
	}
	return res
}

// moveProfile renames a profile block by recreating it under the new name with
// every key, nested value and comment, so a renamed profile keeps the user's own
// settings, then deleting the old one.
func moveProfile(f *ini.File, from, to string) {
	old := lookup(f, profileBlock, from)
	sec, err := f.NewSection(profileHeader(to))
	if err != nil {
		return // only an empty name fails, and a profile name never is empty
	}
	sec.Comment = old.Comment
	for _, k := range old.Keys() {
		nk, err := sec.NewKey(k.Name(), k.Value())
		if err != nil {
			continue // only an empty key name fails, and a parsed key has one
		}
		nk.Comment = k.Comment
		for _, v := range k.NestedValues() {
			_ = nk.AddNestedValue(v) // fails only without AllowNestedValues, which load sets
		}
	}
	deleteBlock(f, managedProfileBlock, from)
}

// writeProfile sets p's keys on its block, creating the block if needed. A key
// already holding its value is left as it is, so an unchanged block is written
// back byte for byte. region is the user's once set: it is written only on a
// block with no region, missing or empty, as profileFrom reads it.
// credential_daemon belongs to the session, so a block that changes session
// drops the old one's.
func writeProfile(f *ini.File, p Profile) {
	sec := lookup(f, profileBlock, p.Name)
	if sec == nil {
		// NewSection fails only on an empty name, and a profile name never is.
		sec, _ = f.NewSection(profileHeader(p.Name))
	}
	if value(sec, "sso_session") != p.SSOSession {
		sec.DeleteKey(keyCredential)
	}
	if p.Credential != "" && value(sec, keyCredential) == "" {
		sec.Key(keyCredential).SetValue(p.Credential)
	}
	for _, kv := range [][2]string{
		{"sso_session", p.SSOSession},
		{"sso_account_id", p.AccountID},
		{"sso_role_name", p.RoleName},
		{"region", p.Region},
		{keyManaged, "true"},
		{keyAccountName, p.AccountName},
	} {
		have := value(sec, kv[0])
		if kv[0] == "region" && have != "" {
			continue
		}
		if !sec.HasKey(kv[0]) || have != kv[1] {
			sec.Key(kv[0]).SetValue(kv[1])
		}
	}
}
