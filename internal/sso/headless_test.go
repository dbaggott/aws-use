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
