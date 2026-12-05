package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/dbaggott/aws-use/internal/awsconfig"
)

// syncAge renders how long before at a session's aws_use_synced stamp was
// written, as "just now", "N minute(s) ago", "N hour(s) ago" or "N day(s) ago".
// A stamp after at reads "just now". ok is false when the stamp doesn't parse,
// never-synced sessions included.
func syncAge(stamp string, at time.Time) (age string, ok bool) {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return "", false
	}
	d := at.Sub(t)
	switch {
	case d < time.Minute:
		return "just now", true
	case d < time.Hour:
		return ago(int(d/time.Minute), "minute"), true
	case d < 24*time.Hour:
		return ago(int(d/time.Hour), "hour"), true
	default:
		return ago(int(d/(24*time.Hour)), "day"), true
	}
}

func ago(n int, unit string) string {
	if n == 1 {
		return "1 " + unit + " ago"
	}
	return fmt.Sprintf("%d %ss ago", n, unit)
}

// syncHint is what the role picker and the no-match error say about how fresh
// the catalog searched is, so a role granted since the last sync isn't missing
// without a word. The zero value says nothing.
type syncHint struct {
	title string // follows the picker's title, after " · "
	line  string // shown when nothing matches
}

// under is the error msg, with h's line, if any, on a second line.
func (h syncHint) under(msg string) error {
	if h.line != "" {
		msg += "\n  " + h.line
	}
	return errors.New(msg)
}

// newSyncHint describes the sessions searched, out of configured sessions in
// all: the one searched, or the one synced longest ago and how many were
// searched. It names the command that re-syncs the one session searched, and
// otherwise leaves the session to the user, since a plain `aws-use sync` signs
// in to every session. A session whose stamp doesn't parse counts as searched
// but is never the one named; when no stamp parses, the hint is the zero value.
func newSyncHint(searched []awsconfig.SSOSession, configured int, at time.Time) syncHint {
	var oldest awsconfig.SSOSession
	var oldestAt time.Time
	for _, s := range searched {
		t, err := time.Parse(time.RFC3339, s.Synced)
		if err != nil {
			continue
		}
		if oldest.Name == "" || t.Before(oldestAt) {
			oldest, oldestAt = s, t
		}
	}
	if oldest.Name == "" {
		return syncHint{}
	}
	age, _ := syncAge(oldest.Synced, at)
	synced := "synced " + age
	cmd := "aws-use sync"
	switch {
	case len(searched) > 1:
		synced += fmt.Sprintf(" (oldest of %d)", len(searched))
		cmd += " [session]"
	case configured > 1:
		cmd += " " + oldest.Name
	}
	return syncHint{
		title: oldest.Name + " " + synced,
		line:  fmt.Sprintf("%s last %s; run `%s` to discover new roles", oldest.Name, synced, cmd),
	}
}
