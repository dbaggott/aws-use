package cli

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/dbaggott/aws-use/internal/awsconfig"
	"github.com/dbaggott/aws-use/internal/sso"
)

// skippedEarlier is the line switch, console and ls print for a session they
// leave out because its sign-in was declined earlier.
func skippedEarlier(name string) string {
	return name + ": skipped (sign-in declined earlier; run `aws-use sync " + name + "`)\n"
}

// betaDeclinedEarlier leaves acme synced and beta never synced, its sign-in
// declined and its portal kept by a bare switch. beta still needs a browser
// sign-in, and any question after that fails the test.
func betaDeclinedEarlier(t *testing.T) {
	t.Helper()
	unsyncedPortals(t)
	prompts(t, map[string][]string{})
	declineBeta(t)
	if out, stderr, err := capture(t, use()); err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" {
		t.Fatalf("switch: %q, %v\n%s", out, err, stderr)
	}
	if session(t, "beta").Declined == "" {
		t.Fatal("the decline was not recorded")
	}
	answers(t, map[string]bool{})
}

func TestDeclinedPortalIsSkippedAfterwards(t *testing.T) {
	for name, tc := range map[string]struct {
		cmd  func() error
		want string
	}{
		"switch":         {use(), "export AWS_PROFILE=acme-prod-Admin\n"},
		"switch, words":  {use("prod"), "export AWS_PROFILE=acme-prod-Admin\n"},
		"console":        {consoleCmd(), "111111111111"},
		"console, words": {consoleCmd("prod"), "111111111111"},
		"ls":             {ls, "acme-prod (111111111111)"},
	} {
		t.Run(name, func(t *testing.T) {
			betaDeclinedEarlier(t)
			out, stderr, err := capture(t, tc.cmd)
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "beta") {
				t.Errorf("%q, %v\n%s", out, err, stderr)
			}
			// The skip line names beta twice, and nothing else names it.
			if strings.Count(stderr, skippedEarlier("beta")) != 1 || strings.Count(stderr, "beta") != 2 {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}

func TestDeclinedPortalStillAsksWhenNamed(t *testing.T) {
	for name, cmd := range map[string]func() error{
		"sync":         func() error { return runSync(context.Background(), nil) },
		"sync beta":    func() error { return runSync(context.Background(), []string{"beta"}) },
		"sync <url>":   func() error { return runSync(context.Background(), []string{"https://beta.awsapps.com/start"}) },
		"switch beta":  use("beta"),
		"console beta": consoleCmd("beta"),
	} {
		t.Run(name+", declined again", func(t *testing.T) {
			betaDeclinedEarlier(t)
			// Backdate the stamp, so a second decline within the same second
			// still shows as a new one.
			const before = "2026-01-01T00:00:00Z"
			config := regexp.MustCompile(`aws_use_declined = .*`).ReplaceAllString(readConfig(t), "aws_use_declined = "+before)
			if err := os.WriteFile(awsconfig.Path(), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			asked := declineBeta(t)
			_, stderr, _ := capture(t, cmd)
			if len(*asked) != 2 || !strings.HasPrefix((*asked)[0], "beta: sign-in needed") {
				t.Errorf("asked %q", *asked)
			}
			if after := session(t, "beta").Declined; after <= before {
				t.Errorf("aws_use_declined %q after %q", after, before)
			}
			if !strings.Contains(stderr, declinedAndKept("beta")) {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
		t.Run(name+", signed in", func(t *testing.T) {
			betaDeclinedEarlier(t)
			silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "token", sso.Cached }
			if _, stderr, err := capture(t, cmd); err != nil {
				t.Fatalf("%v\n%s", err, stderr)
			}
			if s := session(t, "beta"); s.Synced == "" || s.Declined != "" {
				t.Errorf("beta %+v", s)
			}
		})
	}
}

func TestDeclineRecordedOnlyForAKeptNeverSyncedPortal(t *testing.T) {
	t.Run("removed", func(t *testing.T) {
		unsyncedPortals(t)
		prompts(t, map[string][]string{})
		declineBeta(t)
		answers(t, map[string]bool{"beta: sign-in needed": false, "Remove portal beta": true})
		if _, stderr, err := capture(t, use()); err != nil {
			t.Fatalf("%v\n%s", err, stderr)
		}
		if strings.Contains(readConfig(t), "beta") {
			t.Errorf("config:\n%s", readConfig(t))
		}
	})
	t.Run("synced before", func(t *testing.T) {
		syncedAPIs(t)
		prompts(t, map[string][]string{})
		declineBeta(t)
		stderr, err := syncAll(t, "beta")
		if err != nil {
			t.Fatalf("%v\n%s", err, stderr)
		}
		if stderr != "beta: skipped (sign-in declined)\n" {
			t.Errorf("stderr %q", stderr)
		}
		if strings.Contains(readConfig(t), "aws_use_declined") {
			t.Errorf("config:\n%s", readConfig(t))
		}
	})
}

func TestNoSessionLeftAfterDeclines(t *testing.T) {
	const want = "no session was synced — run `aws-use sync acme` or `aws-use sync beta`"
	declineBoth := func(t *testing.T) {
		t.Helper()
		writeConfig(t, twoPortals)
		stubAWS(t)
		prompts(t, map[string][]string{})
		silentToken = func(context.Context, string, string, string) (string, sso.TokenSource) { return "", sso.NoToken }
		answers(t, map[string]bool{"acme: sign-in needed": false, "beta: sign-in needed": false, "Remove portal": false})
	}
	t.Run("declined now and earlier", func(t *testing.T) {
		declineBoth(t)
		answers(t, map[string]bool{"beta: sign-in needed": false, "Remove portal": false})
		if _, _, err := capture(t, use("beta")); err == nil {
			t.Fatal("switch onto declined beta: no error")
		}
		answers(t, map[string]bool{"acme: sign-in needed": false, "Remove portal": false})
		_, stderr, err := capture(t, use())
		if err == nil || err.Error() != want {
			t.Errorf("switch: %v", err)
		}
		if !strings.Contains(stderr, declinedAndKept("acme")) || !strings.Contains(stderr, skippedEarlier("beta")) {
			t.Errorf("stderr:\n%s", stderr)
		}
	})
	t.Run("all declined earlier", func(t *testing.T) {
		declineBoth(t)
		if _, _, err := capture(t, use()); err == nil || err.Error() != want {
			t.Fatalf("first switch: %v", err)
		}
		asked := answers(t, map[string]bool{})
		_, stderr, err := capture(t, use())
		if err == nil || err.Error() != want || len(*asked) != 0 {
			t.Errorf("switch: %v, asked %q", err, *asked)
		}
		if stderr != skippedEarlier("acme")+skippedEarlier("beta") {
			t.Errorf("stderr %q", stderr)
		}
		out, _, err := capture(t, ls)
		if err != nil || out != "" {
			t.Errorf("ls: %q, %v", out, err)
		}
	})
	t.Run("every portal removed", func(t *testing.T) {
		declineBoth(t)
		answers(t, map[string]bool{"acme: sign-in needed": false, "beta: sign-in needed": false, "Remove portal": true})
		if _, _, err := capture(t, use()); err == nil || !strings.Contains(err.Error(), "`aws-use sync <start-url>`") {
			t.Errorf("switch: %v", err)
		}
	})
}

func TestDeclinedPortalWithoutATerminal(t *testing.T) {
	betaDeclinedEarlier(t)
	interactive = func() bool { return false }
	out, stderr, err := capture(t, use())
	if err != nil || out != "export AWS_PROFILE=acme-prod-Admin\n" || !strings.Contains(stderr, "beta: not synced (run `aws-use sync beta`)\n") {
		t.Errorf("switch: %q, %v\n%s", out, err, stderr)
	}
	if _, stderr, err := capture(t, ls); err == nil || !strings.Contains(stderr, "beta: not synced (run `aws-use sync beta`)\n") {
		t.Errorf("ls: %v\n%s", err, stderr)
	}
}
