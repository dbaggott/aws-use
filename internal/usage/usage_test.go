package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// stateDir points XDG_STATE_HOME at a temp directory and returns the state
// file's path in it.
func stateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	return filepath.Join(dir, "aws-use", "usage.json")
}

func TestPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for xdg, want := range map[string]string{
		"/state":   "/state/aws-use/usage.json",
		"":         filepath.Join(home, ".local", "state", "aws-use", "usage.json"),
		"relative": filepath.Join(home, ".local", "state", "aws-use", "usage.json"),
	} {
		t.Setenv("XDG_STATE_HOME", xdg)
		if got, err := Path(); err != nil || got != want {
			t.Errorf("XDG_STATE_HOME=%q: %q, %v, want %q", xdg, got, err, want)
		}
	}
}

func TestRecencyWeight(t *testing.T) {
	const day = 24 * time.Hour
	for age, want := range map[time.Duration]float64{
		-time.Minute:         4,
		0:                    4,
		59 * time.Minute:     4,
		time.Hour:            2,
		23 * time.Hour:       2,
		day:                  1,
		7*day - time.Second:  1,
		7 * day:              0.5,
		30*day - time.Second: 0.5,
		30 * day:             0.25,
		365 * day:            0.25,
	} {
		if got := recencyWeight(age); got != want {
			t.Errorf("recencyWeight(%v) = %v, want %v", age, got, want)
		}
	}
}

func TestFrecency(t *testing.T) {
	h := History{Roles: map[string]Entry{
		"a": {Count: 3, Last: t0.Add(-2 * time.Hour)},
		"b": {Count: 1, Last: t0.Add(-time.Minute)},
	}}
	for key, want := range map[string]float64{"a": 6, "b": 4, "never": 0} {
		if got := h.Frecency(key, t0); got != want {
			t.Errorf("Frecency(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestRecord(t *testing.T) {
	path := stateDir(t)
	key := Key("acme", "111111111111", "Admin")
	if got := Key("acme", "111111111111", "Admin"); got != "acme/111111111111/Admin" {
		t.Errorf("Key = %q", got)
	}
	for i := range 2 {
		if err := Record(key, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := Record("other", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	h := Load()
	if e := h.Roles[key]; e.Count != 2 || !e.Last.Equal(t0.Add(time.Minute)) {
		t.Errorf("entry %+v, want 2 uses, last at %v", e, t0.Add(time.Minute))
	}
	if h.Roles["other"].Count != 1 {
		t.Errorf("other: %+v", h.Roles["other"])
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", info.Mode().Perm())
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dir.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, want 0700", dir.Mode().Perm())
	}

	var raw map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &raw); err != nil || raw["version"] != float64(1) {
		t.Errorf("file %s: %v", data, err)
	}
}

func TestRecordPrunes(t *testing.T) {
	stateDir(t)
	if err := Record("old", t0); err != nil {
		t.Fatal(err)
	}
	if err := Record("kept", t0.Add(80*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := Record("new", t0.Add(91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h := Load()
	if _, ok := h.Roles["old"]; ok {
		t.Error("an entry last used over 90 days ago was kept")
	}
	if _, ok := h.Roles["kept"]; !ok {
		t.Error("an entry used 11 days ago was dropped")
	}
}

func TestLoadReadsAsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"corrupt":       "{not json",
		"older version": `{"version": 0, "roles": {"a": {"count": 9, "last": "2026-12-04T12:00:00Z"}}}`,
		"no roles":      `{"version": 1}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := stateDir(t)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if h := Load(); len(h.Roles) != 0 {
				t.Errorf("roles %v, want none", h.Roles)
			}
			// It's replaced on the next use.
			if err := Record("a", t0); err != nil {
				t.Fatal(err)
			}
			if h := Load(); h.Roles["a"].Count != 1 {
				t.Errorf("after Record: %v", h.Roles)
			}
		})
	}

	t.Run("missing", func(t *testing.T) {
		stateDir(t)
		if h := Load(); len(h.Roles) != 0 {
			t.Errorf("roles %v, want none", h.Roles)
		}
	})
}

func TestUnreadableFile(t *testing.T) {
	path := stateDir(t)
	// A directory where the file should be: unreadable as a file, and not
	// replaceable by a rename.
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if h := Load(); len(h.Roles) != 0 {
		t.Errorf("roles %v, want none", h.Roles)
	}
	if err := Record("a", t0); err == nil {
		t.Error("Record over an unreadable file succeeded")
	}
}

func TestNewerVersionIsLeftAlone(t *testing.T) {
	path := stateDir(t)
	body := `{"version": 2, "roles": {"a": {"count": 9, "last": "2026-12-04T12:00:00Z"}}}`
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := Load(); len(h.Roles) != 0 {
		t.Errorf("roles %v, want none", h.Roles)
	}
	if err := Record("a", t0); err == nil {
		t.Error("Record over a newer format succeeded")
	}
	if data, _ := os.ReadFile(path); string(data) != body {
		t.Errorf("file rewritten: %s", data)
	}
}

func TestRecordMovesAFutureUseToNow(t *testing.T) {
	stateDir(t)
	if err := Record("ahead", t0.Add(365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := Record("other", t0); err != nil {
		t.Fatal(err)
	}
	if e := Load().Roles["ahead"]; e.Count != 1 || !e.Last.Equal(t0) {
		t.Errorf("ahead: %+v, want 1 use at %v", e, t0)
	}
}
