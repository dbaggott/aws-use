package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/dbaggott/aws-use/internal/match"
	"github.com/dbaggott/aws-use/internal/sso"
)

// pickOne asks the user to choose one of options, filtering as they type.
func pickOne(title string, options []string) (string, error) {
	fields := make([][]string, len(options))
	for i, o := range options {
		fields[i] = []string{o}
	}
	i, err := runPicker(title, options, fields, "")
	if err != nil {
		return "", err
	}
	return options[i], nil
}

// pickRole asks the user to choose one of roles, with query already typed into
// the search box. roles is in the order to show before anything is typed.
func pickRole(roles []sso.AccountRole, query string) (sso.AccountRole, error) {
	labels := make([]string, len(roles))
	for i, r := range roles {
		labels[i] = fmt.Sprintf("%-24s  %-12s  %s", r.AccountName, r.AccountID, r.RoleName)
	}
	i, err := runPicker("account / role", labels, roleFields(roles), query)
	if err != nil {
		return sso.AccountRole{}, err
	}
	return roles[i], nil
}

// pickMulti shows a multi-select over options and returns the chosen ones. It
// stays on huh: space toggles a choice there, which a search box would take as
// typing, and the list (sessions not logged in) is short enough not to need
// filtering.
func pickMulti(title string, options []string) ([]string, error) {
	var chosen []string
	opts := make([]huh.Option[string], len(options))
	for i, o := range options {
		opts[i] = huh.NewOption(o, o)
	}
	err := huh.NewForm(
		huh.NewGroup(
			huh.NewMultiSelect[string]().Title(title).Options(opts...).Value(&chosen),
		),
	).WithOutput(os.Stderr).Run()
	return chosen, err
}

// runPicker shows the filter-as-you-type picker and returns the index of the
// chosen item. It draws on stderr: the shell hook evals stdout. Cancelling
// returns huh.ErrUserAborted, the same error the huh pickers return.
func runPicker(title string, labels []string, fields [][]string, query string) (int, error) {
	m := newPicker(title, labels, fields, query, lipgloss.NewRenderer(os.Stderr))
	final, err := tea.NewProgram(m, tea.WithOutput(os.Stderr)).Run()
	if err != nil {
		return 0, fmt.Errorf("picker: %w", err)
	}
	p := final.(picker)
	if p.aborted || !p.done {
		// !done: bubbletea quit without a key, on SIGINT or SIGTERM.
		return 0, huh.ErrUserAborted
	}
	return p.chosen, nil
}

// pickerRows is the most items the picker lists at once; it scrolls past that.
const pickerRows = 10

// picker is the filter-as-you-type list: a search box with focus from the start,
// the items matching it ranked below, ↑/↓ to move, Enter to choose and Esc or
// Ctrl-C to cancel.
type picker struct {
	title  string
	labels []string
	fields [][]string
	input  textinput.Model

	matches []int // indexes into labels, best first
	cursor  int   // position in matches
	offset  int   // first position in matches shown
	rows    int   // positions shown at once

	chosen  int
	aborted bool
	done    bool

	dim, highlight lipgloss.Style
}

func newPicker(title string, labels []string, fields [][]string, query string, r *lipgloss.Renderer) picker {
	in := textinput.New()
	in.Prompt = "> "
	in.PromptStyle = r.NewStyle().Bold(true)
	in.TextStyle = r.NewStyle()
	in.Cursor.Style = r.NewStyle().Reverse(true)
	in.Cursor.TextStyle = r.NewStyle()
	in.SetValue(query)
	in.CursorEnd()
	in.Focus()

	p := picker{
		title:     title,
		labels:    labels,
		fields:    fields,
		input:     in,
		rows:      pickerRows,
		dim:       r.NewStyle().Faint(true),
		highlight: r.NewStyle().Bold(true),
	}
	p.refilter()
	return p
}

func (p picker) Init() tea.Cmd { return textinput.Blink }

func (p picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Height <= 0 {
			// The terminal could not report its size; keep the default.
			return p, nil
		}
		// Leave room for the title, the search box and the key hint.
		p.rows = max(1, min(pickerRows, msg.Height-3))
		// A taller window can show rows above the old offset.
		p.offset = max(0, min(p.offset, len(p.matches)-p.rows))
		p.scroll()
		return p, nil
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
			p.aborted, p.done = true, true
			return p, tea.Quit
		case tea.KeyEnter:
			if len(p.matches) == 0 {
				return p, nil
			}
			p.chosen, p.done = p.matches[p.cursor], true
			return p, tea.Quit
		case tea.KeyUp, tea.KeyCtrlP:
			p.move(-1)
			return p, nil
		case tea.KeyDown, tea.KeyCtrlN:
			p.move(1)
			return p, nil
		}
	}
	before := p.input.Value()
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(msg)
	if p.input.Value() != before {
		p.refilter()
	}
	return p, cmd
}

// refilter ranks the items against the search box and puts the cursor on the
// best match.
func (p *picker) refilter() {
	results := match.Rank(p.fields, p.input.Value())
	p.matches = make([]int, len(results))
	for i, r := range results {
		p.matches[i] = r.Index
	}
	p.cursor, p.offset = 0, 0
}

func (p *picker) move(by int) {
	if len(p.matches) == 0 {
		return
	}
	p.cursor = (p.cursor + by + len(p.matches)) % len(p.matches)
	p.scroll()
}

// scroll keeps the cursor inside the shown window.
func (p *picker) scroll() {
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	if p.cursor >= p.offset+p.rows {
		p.offset = p.cursor - p.rows + 1
	}
}

func (p picker) View() string {
	if p.done {
		// The caller reports what was chosen; leave no picker behind.
		return ""
	}
	var b strings.Builder
	b.WriteString(p.highlight.Render(p.title) + "\n")
	b.WriteString(p.input.View() + p.dim.Render("  "+matchCount(len(p.matches))) + "\n")
	if len(p.matches) == 0 {
		b.WriteString(p.dim.Render("  no matches: change the search, or esc to cancel") + "\n")
	}
	end := min(p.offset+p.rows, len(p.matches))
	for pos := p.offset; pos < end; pos++ {
		label := p.labels[p.matches[pos]]
		if pos == p.cursor {
			b.WriteString(p.highlight.Render("› "+label) + "\n")
		} else {
			b.WriteString("  " + label + "\n")
		}
	}
	b.WriteString(p.dim.Render("↑↓ move · enter select · esc cancel"))
	return b.String()
}

func matchCount(n int) string {
	if n == 1 {
		return "(1 match)"
	}
	return fmt.Sprintf("(%d matches)", n)
}
