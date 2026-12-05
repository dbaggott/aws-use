package sso

import (
	"bytes"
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
	headless := map[string]string{"SSH_TTY": "/dev/pts/0"}
	cases := []struct {
		name       string
		deviceAuth string
		env        map[string]string
		want       bool
		wantNotice bool
	}{
		{"unset, not headless", "", nil, false, false},
		{"unset, headless", "", headless, true, true},
		{"0, headless", "0", headless, false, false},
		{"false, headless", "false", headless, false, false},
		{"1, not headless", "1", nil, true, false},
		{"1, headless", "1", headless, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{"AWS_USE_DEVICE_AUTH": c.deviceAuth}
			for k, v := range c.env {
				env[k] = v
			}
			var stderr bytes.Buffer
			if got := useDeviceCode(envOf(env), "darwin", &stderr); got != c.want {
				t.Errorf("useDeviceCode = %v, want %v", got, c.want)
			}
			if gotNotice := stderr.Len() > 0; gotNotice != c.wantNotice {
				t.Errorf("notice printed = %v (%q), want %v", gotNotice, stderr.String(), c.wantNotice)
			}
		})
	}
}
