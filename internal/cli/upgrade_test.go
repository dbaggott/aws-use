package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestParseVersion(t *testing.T) {
	if v, ok := parseVersion("1.20.3"); !ok || v != (version{1, 20, 3}) {
		t.Errorf("1.20.3: %v %v", v, ok)
	}
	for _, bad := range []string{"", "dev", "1.2", "1.2.3.4", "v1.2.3", "1.2.x", "1.+2.3", "1.-2.3", "1..3"} {
		if _, ok := parseVersion(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	if !(version{1, 10, 0}).newerThan(version{1, 9, 9}) || (version{1, 9, 9}).newerThan(version{1, 10, 0}) {
		t.Error("versions compare as text, not numbers")
	}
}

func TestOffersUpgradeAfterInteractiveCommands(t *testing.T) {
	for args, want := range map[string]bool{
		"": true, "prod admin": true, "use prod": true, "sync": true, "console": true, "open": true,
		"ls": false, "current": false, "logout": false, "shellenv": false, "version": false,
		"self-upgrade": false, refreshCmdName: false,
	} {
		cmd, _, err := newRoot().Find(strings.Fields(args))
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if got := offersUpgrade(cmd); got != want {
			t.Errorf("%q offers an upgrade: %v, want %v", args, got, want)
		}
	}
}

func TestNoOfferAfterHelpOrVersion(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"--help"}, {"-h"}, {"sync", "--help"}, {"console", "-h"}, {"use", "--help"}} {
		root := newRoot()
		root.SetArgs(args)
		var cmd *cobra.Command
		if _, _, err := capture(t, func() (err error) { cmd, err = root.ExecuteC(); return err }); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if offersUpgrade(cmd) {
			t.Errorf("%q offers an upgrade", args)
		}
	}
}

// offerEnv is a terminal session running release 1.0.0 from an installed copy
// under prefix, with the cache in a temporary directory.
type offerEnv struct {
	cache, prefix string
	refreshes     int
	questions     []string
	answer        bool
}

func stubOffer(t *testing.T) *offerEnv {
	t.Helper()
	stopClock(t)
	e := &offerEnv{cache: t.TempDir(), prefix: t.TempDir()}
	t.Setenv("XDG_CACHE_HOME", e.cache)
	t.Setenv("AWS_USE_UPDATE_CHECK", "")
	oldVersion, oldInteractive, oldAsk, oldInst, oldRefresh := Version, interactive, ask, thisInstallation, startRefresh
	Version = "1.0.0"
	interactive = func() bool { return true }
	ask = func(q string, _ bool) (bool, bool) { e.questions = append(e.questions, q); return e.answer, true }
	thisInstallation = func() (installation, bool) { return installation{prefix: e.prefix}, true }
	startRefresh = func() { e.refreshes++ }
	t.Cleanup(func() {
		Version, interactive, ask, thisInstallation, startRefresh = oldVersion, oldInteractive, oldAsk, oldInst, oldRefresh
	})
	return e
}

func (e *offerEnv) file(name string) string { return filepath.Join(e.cache, "aws-use", name) }

// put writes a latest-release record, of a check the running version made
// unless by says otherwise.
func (e *offerEnv) put(t *testing.T, at time.Time, v string, by ...string) {
	t.Helper()
	ver, ok := parseVersion(v)
	if !ok {
		t.Fatalf("bad version %q", v)
	}
	r := record{at: at, v: ver, by: Version}
	if len(by) > 0 {
		r.by = by[0]
	}
	if err := writeRecord(e.file("latest-release"), r); err != nil {
		t.Fatal(err)
	}
}

func (e *offerEnv) offer(t *testing.T) (stdout, stderr string) {
	t.Helper()
	e.questions, e.refreshes = nil, 0
	stdout, stderr, _ = capture(t, func() error {
		if o, ok := pendingUpgrade(true); ok {
			o.ask(context.Background())
		}
		return nil
	})
	return stdout, stderr
}

func TestOfferWaitsForACachedRelease(t *testing.T) {
	e := stubOffer(t)
	e.offer(t)
	if e.refreshes != 1 || len(e.questions) != 0 {
		t.Errorf("no cache: %d refreshes, asked %q", e.refreshes, e.questions)
	}
}

func TestOfferRefreshesOnlyAStaleCheck(t *testing.T) {
	e := stubOffer(t)
	for _, c := range []struct {
		name    string
		at      time.Time
		latest  string
		by      string
		refresh bool
	}{
		{"checked an hour ago", clock.Add(-time.Hour), "1.0.0", "1.0.0", false},
		{"checked a day ago", clock.Add(-checkInterval), "1.0.0", "1.0.0", true},
		{"checked in the future", clock.Add(time.Hour), "1.0.0", "1.0.0", true},
		// However the upgrade was done: the offer, self-upgrade, or brew or
		// install.sh by hand, to the cached release or past it.
		{"checked before an upgrade", clock.Add(-time.Hour), "1.0.0", "0.9.0", true},
		{"checked before an upgrade past it", clock.Add(-time.Hour), "0.9.5", "0.9.0", true},
		{"checked before the record named its version", clock.Add(-time.Hour), "1.0.0", "", true},
	} {
		if c.by == "" {
			if err := writeRecord(e.file("latest-release"), record{at: c.at, v: version{1, 0, 0}}); err != nil {
				t.Fatal(err)
			}
		} else {
			e.put(t, c.at, c.latest, c.by)
		}
		if e.offer(t); (e.refreshes == 1) != c.refresh {
			t.Errorf("%s: %d refreshes, want refresh %v", c.name, e.refreshes, c.refresh)
		}
	}
}

func TestOfferAsksUntilDeclined(t *testing.T) {
	e := stubOffer(t)
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	_, stderr := e.offer(t)
	if len(e.questions) != 1 || !strings.Contains(stderr, "aws-use upgrade from 1.0.0 -> 1.1.0 is available") {
		t.Fatalf("asked %q, stderr:\n%s", e.questions, stderr)
	}
	if r, ok := readRecord(e.file("declined-upgrade")); !ok || r.v != (version{1, 1, 0}) || !r.at.Equal(clock) {
		t.Errorf("declined record %+v %v", r, ok)
	}
	if e.offer(t); len(e.questions) != 0 {
		t.Error("a declined release was offered again")
	}

	for name, declined := range map[string]record{
		"after 30 days":           {at: clock.Add(-declineHold), v: version{1, 1, 0}},
		"a newer release":         {at: clock, v: version{1, 0, 5}},
		"a decline in the future": {at: clock.Add(time.Hour), v: version{1, 1, 0}},
	} {
		if err := writeRecord(e.file("declined-upgrade"), declined); err != nil {
			t.Fatal(err)
		}
		if e.offer(t); len(e.questions) != 1 {
			t.Errorf("%s: not offered", name)
		}
	}
}

func TestOfferNeedsATerminalAnInstallAndARelease(t *testing.T) {
	for name, set := range map[string]func(){
		"no terminal":                func() { interactive = func() bool { return false } },
		"AWS_USE_UPDATE_CHECK=0":     func() { _ = os.Setenv("AWS_USE_UPDATE_CHECK", "0") },
		"AWS_USE_UPDATE_CHECK=false": func() { _ = os.Setenv("AWS_USE_UPDATE_CHECK", "FALSE") },
		"a copy not installed":       func() { thisInstallation = func() (installation, bool) { return installation{}, false } },
		"a development build":        func() { Version = "dev" },
	} {
		t.Run(name, func(t *testing.T) {
			e := stubOffer(t)
			e.put(t, clock.Add(-2*checkInterval), "1.1.0")
			set()
			if e.offer(t); e.refreshes != 0 || len(e.questions) != 0 {
				t.Errorf("%d refreshes, asked %q", e.refreshes, e.questions)
			}
		})
	}
}

// serveInstaller points installerURL at a script that writes a copy of
// aws-use reporting installs, and prints on stdout what it was run with.
func serveInstaller(t *testing.T, installs string) {
	t.Helper()
	script := fmt.Sprintf(`echo "installer stdout PREFIX=$PREFIX AWS_USE_VERSION=${AWS_USE_VERSION:-}"
mkdir -p "$PREFIX/bin"
printf '#!/bin/sh\necho %s\n' >"$PREFIX/bin/aws-use"
chmod +x "$PREFIX/bin/aws-use"
`, installs)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, script) }))
	t.Cleanup(srv.Close)
	old := installerURL
	installerURL = srv.URL
	t.Cleanup(func() { installerURL = old })
}

func TestAcceptingRunsTheInstallerOnStderr(t *testing.T) {
	e := stubOffer(t)
	e.answer = true
	t.Setenv("AWS_USE_VERSION", "v0.1.0")
	serveInstaller(t, "1.1.0")
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	stdout, stderr := e.offer(t)
	if stdout != "" {
		t.Errorf("stdout, which the shell hook evals: %q", stdout)
	}
	if !strings.Contains(stderr, "installer stdout PREFIX="+e.prefix+" AWS_USE_VERSION=\n") ||
		!strings.Contains(stderr, "aws-use: upgraded to 1.1.0") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if _, err := os.Stat(e.file("declined-upgrade")); err == nil {
		t.Error("accepting recorded a decline")
	}
}

func TestAnUpgradeThatInstalledNothingHoldsOff(t *testing.T) {
	e := stubOffer(t)
	e.answer = true
	serveInstaller(t, "1.0.0")
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	_, stderr := e.offer(t)
	if !strings.Contains(stderr, "the upgrade did not install 1.1.0") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if r, ok := readRecord(e.file("declined-upgrade")); !ok || r.v != (version{1, 1, 0}) {
		t.Errorf("declined record %+v %v", r, ok)
	}
}

func TestAHomebrewCopyUpgradesThroughBrew(t *testing.T) {
	e := stubOffer(t)
	e.answer = true
	thisInstallation = func() (installation, bool) { return installation{brew: true}, true }
	stubs, opt := t.TempDir(), t.TempDir()
	brew := fmt.Sprintf(`#!/bin/sh
case "$1" in
  info) echo '{"formulae":[{"tap":"dbaggott/tap"}]}' ;;
  --repository) echo "%[1]s/tap" ;;
  --prefix) echo "%[1]s" ;;
  upgrade)
    echo "brew stdout: $* no-ask=${HOMEBREW_NO_ASK:-}"
    mkdir -p "%[1]s/bin"
    printf '#!/bin/sh\necho 1.1.0\n' >"%[1]s/bin/aws-use"
    chmod +x "%[1]s/bin/aws-use" ;;
esac
`, opt)
	if err := os.WriteFile(filepath.Join(stubs, "brew"), []byte(brew), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	stdout, stderr := e.offer(t)
	if stdout != "" {
		t.Errorf("stdout, which the shell hook evals: %q", stdout)
	}
	if !strings.Contains(stderr, "brew stdout: upgrade aws-use no-ask=1") || !strings.Contains(stderr, "aws-use: upgraded to 1.1.0") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

func TestRefreshRecordsTheLatestRelease(t *testing.T) {
	e := stubOffer(t)
	missing := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" && !missing {
			http.Redirect(w, r, "/releases/tag/v3.1.4", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	old := latestReleaseURL
	latestReleaseURL = srv.URL + "/releases/latest"
	t.Cleanup(func() { latestReleaseURL = old })

	check := func(name, want string) {
		t.Helper()
		if err := refreshLatestRelease(context.Background()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r, ok := readRecord(e.file("latest-release"))
		if !ok || r.v.String() != want || !r.at.Equal(clock) || r.by != Version {
			t.Errorf("%s: recorded %+v %v, want %s now by %s", name, r, ok, want, Version)
		}
	}
	check("found", "3.1.4")
	missing = true
	e.put(t, clock.Add(-2*checkInterval), "2.0.0")
	check("a failed lookup keeps the last known version", "2.0.0")
	if err := os.Remove(e.file("latest-release")); err != nil {
		t.Fatal(err)
	}
	check("a failed lookup with nothing known records the running version", "1.0.0")
}

func TestUnderTheHookTheOfferRunsAfterTheSwitch(t *testing.T) {
	e := stubOffer(t)
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	use, _, err := newRoot().Find([]string{"use"})
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, _ := capture(t, func() error { offerAfter(context.Background(), use); return nil })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if want := "command " + shellQuote(exe) + " " + offerCmdName + "\n"; stdout != want {
		t.Errorf("stdout %q, want %q", stdout, want)
	}
	if len(e.questions) != 0 {
		t.Errorf("asked inside the hook's command substitution: %q", e.questions)
	}

	console, _, err := newRoot().Find([]string{"console"})
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, _ = capture(t, func() error { offerAfter(context.Background(), console); return nil })
	if stdout != "" || len(e.questions) != 1 {
		t.Errorf("console: stdout %q, asked %q", stdout, e.questions)
	}
}

func TestTheHooksOfferDoesNotRefreshAgain(t *testing.T) {
	e := stubOffer(t)
	e.put(t, clock.Add(-2*checkInterval), "1.1.0")
	if _, ok := pendingUpgrade(false); !ok || e.refreshes != 0 {
		t.Errorf("offered %v, %d refreshes", ok, e.refreshes)
	}
}

func TestAFailedUpgradeHoldsOff(t *testing.T) {
	e := stubOffer(t)
	e.answer = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	old := installerURL
	installerURL = srv.URL
	t.Cleanup(func() { installerURL = old })
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	_, stderr := e.offer(t)
	if !strings.Contains(stderr, "aws-use: upgrade failed") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if e.offer(t); len(e.questions) != 0 {
		t.Error("a failed upgrade was offered again at once")
	}
}

func TestAnUpgradePastTheCachedReleaseSucceeds(t *testing.T) {
	e := stubOffer(t)
	e.answer = true
	serveInstaller(t, "1.2.0")
	e.put(t, clock.Add(-time.Hour), "1.1.0")
	if _, stderr := e.offer(t); !strings.Contains(stderr, "aws-use: upgraded to 1.2.0") {
		t.Errorf("stderr:\n%s", stderr)
	}
}
