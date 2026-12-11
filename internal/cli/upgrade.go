package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dbaggott/aws-use/internal/atomicfile"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

// Upgrade offer. A run never waits on the network: it reads the latest release
// from a cache file, and when that check is a day old, or older than the
// running version (an upgrade since), starts a detached refresh whose answer
// the next run sees. The offer comes after the command has done its work, so
// the switch is never held up by it. Declining a version holds off asking
// until a newer one is released or 30 days pass.

const (
	repoURL        = "https://github.com/dbaggott/aws-use"
	refreshCmdName = "__refresh-latest-release"
	checkInterval  = 24 * time.Hour
	declineHold    = 30 * 24 * time.Hour
)

// Swapped out by tests.
var (
	// latestReleaseURL redirects to /releases/tag/v<version>. Unlike the API,
	// the redirect is not rate-limited.
	latestReleaseURL = repoURL + "/releases/latest"
	installerURL     = "https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh"
)

// version is a MAJOR.MINOR.PATCH release number.
type version [3]int

func parseVersion(s string) (version, bool) {
	var v version
	parts := strings.Split(s, ".")
	if len(parts) != len(v) {
		return v, false
	}
	for i, p := range parts {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return v, false
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (v version) newerThan(o version) bool { return slices.Compare(v[:], o[:]) > 0 }

func (v version) String() string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

// record is a version and when it was noted: the latest release and when it
// was looked up, or the release declined and when.
type record struct {
	at time.Time
	v  version
}

// readRecord reads "<unix seconds> <version>"; ok is false when the file is
// missing or malformed.
func readRecord(path string) (record, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return record{}, false
	}
	at, ver, found := strings.Cut(strings.TrimSpace(string(data)), " ")
	secs, err := strconv.ParseInt(at, 10, 64)
	v, ok := parseVersion(ver)
	if !found || err != nil || !ok {
		return record{}, false
	}
	return record{time.Unix(secs, 0), v}, true
}

func writeRecord(path string, r record) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, fmt.Appendf(nil, "%d %s\n", r.at.Unix(), r.v), 0o600)
}

// upgradeCacheDir is $XDG_CACHE_HOME/aws-use, or ~/.cache/aws-use when it is
// unset or relative, on every platform, as usage.Path does for state.
func upgradeCacheDir() (string, error) {
	dir := os.Getenv("XDG_CACHE_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".cache")
	}
	return filepath.Join(dir, "aws-use"), nil
}

// installation is a copy of aws-use an upgrade can replace in place: Homebrew's,
// upgraded through brew, or one in <prefix>/bin, which install.sh replaces.
type installation struct {
	brew   bool
	prefix string
}

// thisInstallation describes the running copy. ok is false for a copy an
// upgrade would not replace: one outside a bin directory, such as a build in a
// checkout, which would go on running the old version, or one in a directory
// this user can't write, such as a sudo install. Swapped out by tests.
var thisInstallation = func() (installation, bool) {
	exe, err := os.Executable()
	if err != nil {
		return installation{}, false
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	if unix.Access(dir, unix.W_OK) != nil {
		return installation{}, false
	}
	if strings.Contains(exe, "/Cellar/aws-use/") {
		return installation{brew: true}, true
	}
	if filepath.Base(dir) != "bin" {
		return installation{}, false
	}
	return installation{prefix: filepath.Dir(dir)}, true
}

// startRefresh runs `aws-use __refresh-latest-release` detached: in a session
// of its own, so it outlives a terminal closed right after the run, and with
// no stdout, so the shell hook's command substitution doesn't wait for it.
// Swapped out by tests.
var startRefresh = func() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, refreshCmdName)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}

// updateCheckOff reports whether AWS_USE_UPDATE_CHECK turns the offer off.
func updateCheckOff() bool {
	switch strings.ToLower(os.Getenv("AWS_USE_UPDATE_CHECK")) {
	case "0", "false":
		return true
	}
	return false
}

// offersUpgrade reports whether cmd, having succeeded, is followed by the
// upgrade offer: the commands someone runs by hand at a terminal. ls, current
// and the rest are left out, being what scripts and prompts run.
func offersUpgrade(cmd *cobra.Command) bool {
	switch cmd.Name() {
	case "aws-use", "use", "sync", "console":
		return true
	}
	return false
}

// offerUpgrade asks to upgrade when the cached latest release is newer than
// this one, and upgrades on a yes. Everything it prints goes to stderr, since
// under the shell hook stdout is eval'd. Nothing it does changes the exit
// status of the command it follows.
func offerUpgrade(ctx context.Context) {
	if !interactive() || updateCheckOff() {
		return
	}
	current, ok := parseVersion(Version)
	if !ok {
		return
	}
	inst, ok := thisInstallation()
	if !ok {
		return
	}
	dir, err := upgradeCacheDir()
	if err != nil {
		return
	}
	// A decline that cannot be saved would be asked again every run.
	if os.MkdirAll(dir, 0o700) != nil || unix.Access(dir, unix.W_OK) != nil {
		return
	}
	latestFile := filepath.Join(dir, "latest-release")
	declinedFile := filepath.Join(dir, "declined-upgrade")

	n := now()
	latest, checked := readRecord(latestFile)
	if !checked || n.Sub(latest.at) >= checkInterval || latest.at.After(n) || current.newerThan(latest.v) {
		startRefresh()
	}
	if !checked || !latest.v.newerThan(current) {
		return
	}
	if d, ok := readRecord(declinedFile); ok && !latest.v.newerThan(d.v) && !d.at.After(n) && n.Sub(d.at) < declineHold {
		return
	}

	// An interrupt at the question or during the upgrade must not kill the
	// process: under the shell hook that would throw away the switch the
	// command already made. The upgrade's own processes still receive it.
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt)
	defer signal.Stop(interrupted)

	fmt.Fprintf(os.Stderr, "aws-use upgrade from %s -> %s is available: %s/blob/main/CHANGELOG.md\n", current, latest.v, repoURL)
	answer, askNow := make(chan bool, 1), ask
	go func() {
		yes, _ := askNow("Upgrade now? [Y/n] ", true)
		answer <- yes
	}()
	var yes bool
	select {
	case yes = <-answer:
	case <-interrupted:
		fmt.Fprintln(os.Stderr)
	}
	if !yes {
		_ = writeRecord(declinedFile, record{n, latest.v})
		return
	}

	if err := selfUpgrade(ctx, inst); err != nil {
		fmt.Fprintf(os.Stderr, "aws-use: upgrade failed: %v; continuing with %s\n", err, current)
		return
	}
	// Homebrew's formula follows a release by a minute or so, and brew reports
	// an upgrade it had nothing for as success.
	if installed, err := installedVersion(ctx, inst); err != nil || installed != latest.v {
		fmt.Fprintf(os.Stderr, "aws-use: the upgrade did not install %s; the release may not have reached your install channel yet. Upgrade later with: aws-use self-upgrade\n", latest.v)
		_ = writeRecord(declinedFile, record{n, latest.v})
		return
	}
	// The check that found this release is due again, so a release that
	// follows soon after is found by the next run rather than a day later.
	_ = writeRecord(latestFile, record{time.Unix(0, 0), latest.v})
	fmt.Fprintf(os.Stderr, "aws-use: upgraded to %s\n", latest.v)
}

// refreshLatestRelease looks up the latest release and records it with the
// time of the lookup. A failed lookup still records the attempt, keeping the
// last known version, so an offline machine tries once a day. The running
// version is itself a release, so the record never goes below it: an older
// record would start a refresh on every run.
func refreshLatestRelease(ctx context.Context) error {
	dir, err := upgradeCacheDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "latest-release")
	latest, ok := lookupLatestRelease(ctx)
	if !ok {
		var prev record
		prev, ok = readRecord(path)
		latest = prev.v
	}
	if current, isRelease := parseVersion(Version); isRelease && (!ok || current.newerThan(latest)) {
		latest, ok = current, true
	}
	if !ok {
		return errors.New("no release found")
	}
	return writeRecord(path, record{now(), latest})
}

// lookupLatestRelease follows the latest-release redirect to the tag it names.
func lookupLatestRelease(ctx context.Context) (version, bool) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, latestReleaseURL, nil)
	if err != nil {
		return version{}, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return version{}, false
	}
	_ = resp.Body.Close()
	_, tag, found := strings.Cut(resp.Request.URL.Path, "/releases/tag/v")
	if !found {
		return version{}, false
	}
	return parseVersion(tag)
}

// selfUpgrade replaces the installed copy with the latest release: through brew
// for Homebrew's, the installer otherwise. Re-running the installer over a
// Homebrew install would leave a second copy in ~/.local/bin, shadowing or
// shadowed by brew's depending on PATH order. Everything it runs writes to
// stderr.
func selfUpgrade(ctx context.Context, inst installation) error {
	if inst.brew {
		return brewUpgrade(ctx)
	}
	return runInstaller(ctx, inst.prefix)
}

func brewUpgrade(ctx context.Context) error {
	if _, err := exec.LookPath("brew"); err != nil {
		return errors.New("this copy is Homebrew-managed but brew is not on PATH; upgrade with: brew upgrade aws-use")
	}
	// brew upgrade consults the tap's local clone, and brew's auto-update is
	// throttled, so a release published minutes ago is invisible until
	// something refreshes the tap. Pull just the owning tap; best-effort, so an
	// offline upgrade still does whatever cached state allows.
	if repo := tapRepository(ctx); repo != "" {
		fmt.Fprintln(os.Stderr, "aws-use: refreshing the Homebrew tap...")
		_ = exec.CommandContext(ctx, "git", "-C", repo, "pull", "--ff-only", "--quiet").Run()
	}
	fmt.Fprintln(os.Stderr, "aws-use: running brew upgrade aws-use...")
	return toStderr(exec.CommandContext(ctx, "brew", "upgrade", "aws-use")).Run()
}

// tapRepository is the local clone of the tap aws-use's formula comes from, or
// "" when brew can't say.
func tapRepository(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "brew", "info", "--json=v2", "aws-use").Output()
	if err != nil {
		return ""
	}
	var info struct {
		Formulae []struct {
			Tap string `json:"tap"`
		} `json:"formulae"`
	}
	if json.Unmarshal(out, &info) != nil || len(info.Formulae) == 0 || info.Formulae[0].Tap == "" {
		return ""
	}
	repo, err := exec.CommandContext(ctx, "brew", "--repository", info.Formulae[0].Tap).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(repo))
}

// runInstaller runs the latest install.sh into prefix, so it replaces this
// copy rather than adding a second one.
func runInstaller(ctx context.Context, prefix string) error {
	fmt.Fprintln(os.Stderr, "aws-use: fetching the latest installer...")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, installerURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading the installer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading the installer: %s", resp.Status)
	}
	script, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("downloading the installer: %w", err)
	}
	cmd := toStderr(exec.CommandContext(ctx, "sh", "-c", string(script)))
	// A pinned AWS_USE_VERSION would install that release rather than the latest.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "AWS_USE_VERSION=") || strings.HasPrefix(kv, "PREFIX=")
	}), "PREFIX="+prefix)
	return cmd.Run()
}

// toStderr points cmd's output at stderr and its input at the terminal.
func toStderr(cmd *exec.Cmd) *exec.Cmd {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	return cmd
}

// installedVersion runs the copy an upgrade of inst installs and reads its
// version.
func installedVersion(ctx context.Context, inst installation) (version, error) {
	bin := filepath.Join(inst.prefix, "bin", "aws-use")
	if inst.brew {
		out, err := exec.CommandContext(ctx, "brew", "--prefix", "aws-use").Output()
		if err != nil {
			return version{}, err
		}
		bin = filepath.Join(strings.TrimSpace(string(out)), "bin", "aws-use")
	}
	out, err := exec.CommandContext(ctx, bin, "version").Output()
	if err != nil {
		return version{}, err
	}
	v, ok := parseVersion(strings.TrimSpace(string(out)))
	if !ok {
		return version{}, fmt.Errorf("%s reports version %q", bin, strings.TrimSpace(string(out)))
	}
	return v, nil
}

func newSelfUpgradeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "self-upgrade",
		Short: "Upgrade aws-use to the latest release",
		Long: `Upgrade aws-use to the latest release: through brew for a Homebrew install,
with install.sh otherwise, into the same directory.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			inst, ok := thisInstallation()
			if !ok {
				return errors.New("this copy can't be upgraded in place: it was not installed by Homebrew or install.sh, or its directory isn't writable; reinstall it the way you installed it")
			}
			if err := selfUpgrade(cmd.Context(), inst); err != nil {
				return err
			}
			installed, err := installedVersion(cmd.Context(), inst)
			if err != nil {
				return fmt.Errorf("upgraded, but the installed copy did not run: %w", err)
			}
			fmt.Fprintf(os.Stderr, "aws-use: now %s\n", installed)
			return nil
		},
	}
}

func newRefreshLatestReleaseCmd() *cobra.Command {
	return &cobra.Command{
		Use:    refreshCmdName,
		Short:  "internal: record the latest release for the upgrade offer",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   func(cmd *cobra.Command, args []string) error { return refreshLatestRelease(cmd.Context()) },
	}
}
