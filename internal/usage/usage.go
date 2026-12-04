// Package usage keeps the history of the roles a user switches to or opens
// the console for, so the picker can rank them by frecency: how often and how
// recently each was used. It is aws-use's only state of its own, and a hint
// only: anything wrong with the file reads as no history.
package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dbaggott/aws-use/internal/atomicfile"
)

// version is the state file format Load reads and Record writes.
const version = 1

// pruneAfter is how long since its last use an entry is kept.
const pruneAfter = 90 * 24 * time.Hour

// Entry is one role's history.
type Entry struct {
	Count int       `json:"count"`
	Last  time.Time `json:"last"`
}

// History is the state file's contents: each role's Entry, by Key.
type History struct {
	Version int              `json:"version"`
	Roles   map[string]Entry `json:"roles"`
}

// Key identifies a role across profile renames: a profile's name follows
// AWS_USE_PROFILE_TEMPLATE and the account's name, its session, account ID and
// role name don't.
func Key(session, accountID, role string) string {
	return session + "/" + accountID + "/" + role
}

// Path is the state file: $XDG_STATE_HOME/aws-use/usage.json, or
// ~/.local/state/aws-use/usage.json when XDG_STATE_HOME is unset or, against
// the XDG spec, relative. It's the same on every platform, so it sits with
// other dotfiles rather than in macOS's Library.
func Path() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "aws-use", "usage.json"), nil
}

// Load reads the history. A missing, unreadable or corrupt file, or one in
// another format version, reads as empty.
func Load() History {
	h, _ := load()
	return h
}

// load is Load with the reason the history read as empty, for Record to tell
// a missing file, which it creates, from one it can't read, which it leaves.
func load() (History, error) {
	empty := History{Version: version, Roles: map[string]Entry{}}
	path, err := Path()
	if err != nil {
		return empty, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	var h History
	if json.Unmarshal(data, &h) != nil || h.Version < version {
		return empty, nil
	}
	if h.Version > version {
		// A newer aws-use's history: this one reads it as empty but leaves it.
		return empty, fmt.Errorf("%s is format version %d, newer than this aws-use reads", path, h.Version)
	}
	if h.Roles == nil {
		h.Roles = map[string]Entry{}
	}
	return h, nil
}

// Frecency is key's count times its recency weight at now; 0 for a role
// never used.
func (h History) Frecency(key string, now time.Time) float64 {
	e, ok := h.Roles[key]
	if !ok {
		return 0
	}
	return float64(e.Count) * recencyWeight(now.Sub(e.Last))
}

// recencyWeight weighs a use age ago: 4 under an hour, 2 under a day, 1 under
// a week, 0.5 under 30 days and 0.25 after. A use in the future, from a clock
// that moved back, counts as recent.
func recencyWeight(age time.Duration) float64 {
	const day = 24 * time.Hour
	switch {
	case age < time.Hour:
		return 4
	case age < day:
		return 2
	case age < 7*day:
		return 1
	case age < 30*day:
		return 0.5
	default:
		return 0.25
	}
}

// Record counts a use of key at now and writes the history back, dropping
// entries last used more than 90 days before now. Two concurrent Records can
// lose one count, which a ranking hint can afford. A file that can't be read,
// or is in a newer format, is left as it is. A use dated after now, by a clock
// since set back, is moved to now, so it ages and is pruned from there.
func Record(key string, now time.Time) error {
	h, err := load()
	if err != nil {
		return err
	}
	e := h.Roles[key]
	h.Roles[key] = Entry{Count: e.Count + 1, Last: now.UTC()}
	for k, e := range h.Roles {
		switch {
		case now.Sub(e.Last) > pruneAfter:
			delete(h.Roles, k)
		case e.Last.After(now):
			h.Roles[k] = Entry{Count: e.Count, Last: now.UTC()}
		}
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	path, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}
