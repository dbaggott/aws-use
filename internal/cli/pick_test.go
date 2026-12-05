package cli

import (
	"io"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func newTestPicker(query string) picker {
	labels := make([]string, len(readmeRoles))
	for i, r := range readmeRoles {
		labels[i] = r.AccountName + " " + r.RoleName
	}
	return newPicker("account / role", labels, roleFields(readmeRoles, false), query, "", lipgloss.NewRenderer(io.Discard))
}

// press feeds keys to the picker as the terminal would and returns the model
// and the command from the last one.
func press(p picker, keys ...tea.KeyMsg) (picker, tea.Cmd) {
	var cmd tea.Cmd
	for _, k := range keys {
		var m tea.Model
		m, cmd = p.Update(k)
		p = m.(picker)
	}
	return p, cmd
}

func typed(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

var (
	up        = tea.KeyMsg{Type: tea.KeyUp}
	down      = tea.KeyMsg{Type: tea.KeyDown}
	enter     = tea.KeyMsg{Type: tea.KeyEnter}
	esc       = tea.KeyMsg{Type: tea.KeyEsc}
	ctrlC     = tea.KeyMsg{Type: tea.KeyCtrlC}
	backspace = tea.KeyMsg{Type: tea.KeyBackspace}
)

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func (p picker) shown() []string {
	var out []string
	for _, i := range p.matches {
		out = append(out, p.labels[i])
	}
	return out
}

func TestPickerStartsWithQueryTyped(t *testing.T) {
	p := newTestPicker("admin")
	if p.input.Value() != "admin" || !p.input.Focused() {
		t.Fatalf("search box %q focused=%v, want %q focused", p.input.Value(), p.input.Focused(), "admin")
	}
	want := []string{"acme-production AdministratorAccess", "acme-sandbox AdministratorAccess"}
	if got := p.shown(); !reflect.DeepEqual(got, want) {
		t.Errorf("shown %v, want %v", got, want)
	}
	if !strings.Contains(p.View(), "(2 matches)") {
		t.Errorf("view lacks the match count:\n%s", p.View())
	}
}

func TestPickerFiltersAsYouType(t *testing.T) {
	p := newTestPicker("")
	if len(p.matches) != len(readmeRoles) {
		t.Fatalf("empty search shows %d, want all %d", len(p.matches), len(readmeRoles))
	}
	p, _ = press(p, typed("s"), typed("tag"))
	if want := []string{"acme-staging PowerUserAccess"}; !reflect.DeepEqual(p.shown(), want) {
		t.Errorf("after \"stag\": %v, want %v", p.shown(), want)
	}
	if !strings.Contains(p.View(), "(1 match)") {
		t.Errorf("view lacks the singular count:\n%s", p.View())
	}
	p, _ = press(p, backspace, backspace, backspace, backspace)
	if len(p.matches) != len(readmeRoles) {
		t.Errorf("after clearing the search: %d shown, want %d", len(p.matches), len(readmeRoles))
	}
}

func TestPickerMovesAndChooses(t *testing.T) {
	p := newTestPicker("")
	p, _ = press(p, down, down)
	p, cmd := press(p, enter)
	if !isQuit(cmd) || p.aborted || p.chosen != 2 {
		t.Errorf("down, down, enter: chosen=%d aborted=%v quit=%v, want 2", p.chosen, p.aborted, isQuit(cmd))
	}

	// Up from the top wraps to the bottom.
	p = newTestPicker("")
	p, _ = press(p, up, enter)
	if p.chosen != len(readmeRoles)-1 {
		t.Errorf("up, enter: chosen=%d, want the last", p.chosen)
	}

	// Typing puts the cursor back on the best match.
	p = newTestPicker("")
	p, _ = press(p, down, down, typed("prod"), enter)
	if p.chosen != 0 {
		t.Errorf("down, down, \"prod\", enter: chosen=%d, want 0", p.chosen)
	}
}

func TestPickerCancels(t *testing.T) {
	for name, k := range map[string]tea.KeyMsg{"esc": esc, "ctrl+c": ctrlC} {
		p, cmd := press(newTestPicker("prod"), k)
		if !p.aborted || !isQuit(cmd) {
			t.Errorf("%s: aborted=%v quit=%v, want both", name, p.aborted, isQuit(cmd))
		}
		if p.View() != "" {
			t.Errorf("%s: picker left on screen:\n%s", name, p.View())
		}
	}
}

func TestPickerNoMatches(t *testing.T) {
	p := newTestPicker("nothing")
	if !strings.Contains(p.View(), "(0 matches)") || !strings.Contains(p.View(), "no matches") {
		t.Errorf("empty state not shown:\n%s", p.View())
	}
	// Enter and arrows do nothing with nothing to choose.
	p, cmd := press(p, down, up, enter)
	if cmd != nil || p.done {
		t.Errorf("enter on no matches finished the picker")
	}
	// Editing the search recovers.
	p, _ = press(p, tea.KeyMsg{Type: tea.KeyCtrlU}, typed("sandbox"), enter)
	if !p.done || p.chosen != 2 {
		t.Errorf("after fixing the search: done=%v chosen=%d, want 2", p.done, p.chosen)
	}
}

func TestPickerScrolls(t *testing.T) {
	p := newTestPicker("")
	m, _ := p.Update(tea.WindowSizeMsg{Width: 80, Height: 5}) // two rows of list
	p = m.(picker)
	p, _ = press(p, down, down, down)
	view := p.View()
	if !strings.Contains(view, "› acme-staging PowerUserAccess") || strings.Contains(view, "acme-production AdministratorAccess") {
		t.Errorf("cursor row not scrolled into a two-row window:\n%s", view)
	}
}

func TestPickerIgnoresUnknownSize(t *testing.T) {
	m, _ := newTestPicker("").Update(tea.WindowSizeMsg{})
	if p := m.(picker); p.rows != pickerRows {
		t.Errorf("a 0x0 terminal set rows to %d, want the default %d", p.rows, pickerRows)
	}
}

func TestPickerGrowsBackAfterResize(t *testing.T) {
	p := newTestPicker("")
	m, _ := p.Update(tea.WindowSizeMsg{Width: 80, Height: 5}) // two rows of list
	p, _ = press(m.(picker), up)                              // the last role: offset moves down
	m, _ = p.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	p = m.(picker)
	if p.offset != 0 {
		t.Errorf("after growing the window offset = %d, want 0 so every match shows", p.offset)
	}
	if !strings.Contains(p.View(), "acme-production AdministratorAccess") {
		t.Errorf("first match hidden after growing the window:\n%s", p.View())
	}
}

func TestPickerQuitWithoutKeyIsNotAChoice(t *testing.T) {
	// bubbletea answers SIGINT/SIGTERM with a QuitMsg the model never sees as a
	// key; the model is left neither done nor aborted, which runPicker reads as
	// a cancel.
	p := newTestPicker("prod")
	m, _ := p.Update(tea.QuitMsg{})
	if p = m.(picker); p.done {
		t.Errorf("a QuitMsg marked the picker done (chosen=%d)", p.chosen)
	}
}
