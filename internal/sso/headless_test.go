package sso

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
)

func envOf(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestIsHeadless(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		goos string
		want bool
	}{
		{"SSH_CONNECTION", map[string]string{"SSH_CONNECTION": "10.0.0.1 5000 10.0.0.2 22", "DISPLAY": ":0"}, "linux", true},
		{"SSH_CLIENT", map[string]string{"SSH_CLIENT": "10.0.0.1 5000 22"}, "darwin", true},
		{"SSH_TTY", map[string]string{"SSH_TTY": "/dev/pts/0"}, "darwin", true},
		{"linux without a display", nil, "linux", true},
		{"linux with DISPLAY", map[string]string{"DISPLAY": ":0"}, "linux", false},
		{"linux with WAYLAND_DISPLAY", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, "linux", false},
		{"darwin without a display", nil, "darwin", false},
		{"windows without a display", nil, "windows", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isHeadless(envOf(c.env), c.goos); got != c.want {
				t.Errorf("isHeadless = %v, want %v", got, c.want)
			}
		})
	}
}

func TestUseDeviceCode(t *testing.T) {
	ssh := map[string]string{"SSH_TTY": "/dev/pts/0"}
	desktop := map[string]string{"DISPLAY": ":0"}
	cases := []struct {
		name       string
		deviceAuth string
		env        map[string]string
		goos       string
		want       bool
		detected   bool
	}{
		{"unset, darwin", "", nil, "darwin", false, false},
		{"unset, linux desktop", "", desktop, "linux", false, false},
		{"unset, ssh", "", ssh, "darwin", true, true},
		{"unset, linux without a display", "", nil, "linux", true, true},
		{"0, ssh", "0", ssh, "darwin", false, false},
		{"false, linux without a display", "false", nil, "linux", false, false},
		{"1, darwin", "1", nil, "darwin", true, false},
		{"1, ssh", "1", ssh, "darwin", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{"AWS_USE_DEVICE_AUTH": c.deviceAuth}
			for k, v := range c.env {
				env[k] = v
			}
			var stderr bytes.Buffer
			got, detected := useDeviceCode(envOf(env), c.goos, &stderr)
			if got != c.want || detected != c.detected {
				t.Errorf("useDeviceCode = %v, %v, want %v, %v", got, detected, c.want, c.detected)
			}
			if notice := stderr.Len() > 0; notice != c.detected {
				t.Errorf("notice printed = %v (%q), want %v", notice, stderr.String(), c.detected)
			}
		})
	}
}

func TestPromptDeviceCode(t *testing.T) {
	const url, code = "https://device.sso.us-east-1.amazonaws.com/?user_code=ABCD-EFGH", "ABCD-EFGH"
	for _, openBrowser := range []bool{false, true} {
		t.Run(fmt.Sprintf("openBrowser=%v", openBrowser), func(t *testing.T) {
			var opened []string
			open := func(u string) error { opened = append(opened, u); return nil }
			var out bytes.Buffer
			promptDeviceCode(&out, open, url, code, openBrowser)

			want := 0
			if openBrowser {
				want = 1
			}
			if len(opened) != want {
				t.Fatalf("opener called %d times (%v), want %d", len(opened), opened, want)
			}
			if openBrowser && opened[0] != url {
				t.Errorf("opened %q, want %q", opened[0], url)
			}
			for _, s := range []string{url, code} {
				if !strings.Contains(out.String(), s) {
					t.Errorf("prompt %q does not contain %q", out.String(), s)
				}
			}
		})
	}
}

func TestLoginFlowOpensBrowserOnlyWhenAsked(t *testing.T) {
	cases := []struct {
		name        string
		env         map[string]string
		openBrowser bool
	}{
		{"headless check chose device code", map[string]string{"AWS_USE_DEVICE_AUTH": "", "SSH_TTY": "/dev/pts/0"}, false},
		{"AWS_USE_DEVICE_AUTH chose device code", map[string]string{"AWS_USE_DEVICE_AUTH": "1"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			old := loginDeviceCode
			t.Cleanup(func() { loginDeviceCode = old })
			var got []bool
			loginDeviceCode = func(_ context.Context, _, _, _ string, openBrowser bool) (string, error) {
				got = append(got, openBrowser)
				return "token", nil
			}
			if _, err := loginFlow(context.Background(), "acme", "https://acme.awsapps.com/start", "us-east-1", nil); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0] != c.openBrowser {
				t.Errorf("loginDeviceCode openBrowser calls = %v, want [%v]", got, c.openBrowser)
			}
		})
	}
}

func TestDeviceCodeRerun(t *testing.T) {
	for _, c := range []struct {
		rerun []string
		want  string
	}{
		{[]string{"acme", "111111111111", "AdministratorAccess"}, "AWS_USE_DEVICE_AUTH=1 aws-use acme 111111111111 AdministratorAccess"},
		{[]string{"sync", "https://acme.awsapps.com/start"}, "AWS_USE_DEVICE_AUTH=1 aws-use sync https://acme.awsapps.com/start"},
		{[]string{"sync", "my portal"}, "AWS_USE_DEVICE_AUTH=1 aws-use sync 'my portal'"},
		{[]string{"sync", "it's"}, `AWS_USE_DEVICE_AUTH=1 aws-use sync 'it'\''s'`},
		{[]string{"sync", "$HOME"}, "AWS_USE_DEVICE_AUTH=1 aws-use sync '$HOME'"},
		{[]string{"sync", ""}, "AWS_USE_DEVICE_AUTH=1 aws-use sync ''"},
		{nil, "AWS_USE_DEVICE_AUTH=1 aws-use"},
	} {
		if got := deviceCodeRerun(c.rerun); got != c.want {
			t.Errorf("deviceCodeRerun(%q) = %s, want %s", c.rerun, got, c.want)
		}
	}
}
