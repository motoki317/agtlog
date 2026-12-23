package tui

import (
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
)

// control is something the reader can run: a click on it and enter with the
// focus on it call the same function. Without one it is only a label.
type control struct {
	name   string // Identifies the control while its text shows another state.
	text   string
	styled string
	gap    int  // Blank cells before it, except in a border.
	hidden bool // Keeps its place in a border, so that a second click there hits nothing else.
	run    func(*Model) tea.Cmd
}

func (c control) hide() control { return control{text: c.text, hidden: true} }

type controlRow []control

func (row controlRow) shown() controlRow {
	return slices.DeleteFunc(slices.Clone(row), func(c control) bool { return c.hidden })
}

const controlGap = 2

func pinned(controls ...control) controlRow {
	controls[0].gap = 1
	return controls
}

func act(run func(*Model)) func(*Model) tea.Cmd {
	return func(m *Model) tea.Cmd { run(m); return nil }
}

func newControl(name, text string, style lipgloss.Style, run func(*Model)) control {
	return control{name: name, text: text, styled: style.Render(text), gap: controlGap, run: act(run)}
}

func (s styles) label(text string) control {
	return control{text: text, styled: s.muted.Render(text), gap: controlGap}
}

func (s styles) heading(text string) control {
	return control{text: text, styled: s.title.Render(text), gap: controlGap}
}

func (s styles) button(text string, run func(*Model)) control {
	return newControl(text, text, s.keyHint, run)
}

func (s styles) checkbox(name string, checked bool, run func(*Model)) control {
	if checked {
		return newControl(name, "[x] "+name, s.row, run)
	}
	return newControl(name, "[ ] "+name, s.row, run)
}

func (s styles) choice(name string, chosen bool, run func(*Model)) control {
	if chosen {
		return newControl(name, "["+name+"]", s.title, run)
	}
	return newControl(name, name, s.row, run)
}

func (s styles) tabs(active int, names ...string) controlRow {
	row := make(controlRow, len(names))
	for i, name := range names {
		row[i] = s.choice(name, i == active, func(m *Model) { m.openTab(i) })
	}
	return row
}

// wrap breaks the row into lines of width cells. A label moves to the next line
// together with its controls when they fit there.
func (row controlRow) wrap(width int) []controlRow {
	var lines []controlRow
	x := 0
	for i, c := range row {
		end := i + 1
		for c.run == nil && end < len(row) && row[end].run != nil {
			end++
		}
		need := 0
		for _, c := range row[i:end] {
			need += c.gap + ansi.StringWidth(c.text)
		}
		if row[0].gap-c.gap+need > width {
			need = c.gap + ansi.StringWidth(c.text)
		}
		if i == 0 || x+need > width {
			lines = append(lines, nil)
			x = row[0].gap - c.gap
		}
		lines[len(lines)-1] = append(lines[len(lines)-1], c)
		x += c.gap + ansi.StringWidth(c.text)
	}
	return lines
}

type viewState struct {
	scroll
	tab       int
	saved     [4]anchor // By tab.
	control   string    // The name of the control that had the focus last.
	onControl bool
	by        model.Dimensions
	groups    folds // Of the Cost table.
	sort      sortState
}

func (v *viewState) focuses(control string) bool { return v.onControl && v.control == control }

func (v *viewState) focusRow(index int) {
	v.onControl = false
	v.place(index)
}

// focusable lists the rows of controls that the arrows reach, outermost first.
// Help comes before them, because ↓ from the last content row must not take the
// focus away: a session opens there.
func (f frame) focusable() []controlRow {
	var rows []controlRow
	for _, row := range append([]controlRow{{f.help()}, f.jumps}, f.rows...) {
		row = slices.DeleteFunc(slices.Clone(row), func(c control) bool { return c.run == nil })
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	return rows
}

func (f frame) locate(rows []controlRow) (row, column int, found bool) {
	for i, row := range rows {
		if j := slices.IndexFunc(row, func(c control) bool { return c.name == f.view.control }); j >= 0 {
			return i, j, true
		}
	}
	return min(1, len(rows)-1), 0, false
}

func (f frame) focused() (control, bool) {
	rows := f.focusable()
	row, column, found := f.locate(rows)
	if !f.view.onControl || !found {
		return control{}, false
	}
	return rows[row][column], true
}

func (f frame) arrow(key tea.KeyType) {
	v, rows := f.view, f.focusable()
	row, column, found := f.locate(rows)
	focus := func(row, column int) {
		if row == len(rows) {
			v.onControl = false
			return
		}
		v.control, v.onControl = rows[row][column].name, true
	}
	if v.onControl && found {
		switch key {
		case tea.KeyLeft:
			focus(row, max(0, column-1))
		case tea.KeyRight:
			focus(row, min(column+1, len(rows[row])-1))
		case tea.KeyUp:
			if row > 0 {
				focus(row-1, 0)
			}
		case tea.KeyDown:
			focus(row+1, 0)
		}
		return
	}
	var mark foldMark
	if f.fold != nil {
		mark = f.fold(v.cursor)
	}
	switch {
	case key == tea.KeyDown:
		v.move(1)
	case key == tea.KeyUp && v.cursor > 0:
		v.move(-1)
	case key == tea.KeyRight:
		if mark.expandable && !mark.expanded {
			f.toggleFold()
		}
	case key == tea.KeyLeft && mark.expanded:
		f.toggleFold()
	case len(rows) == 0:
	case key == tea.KeyLeft:
		if found || len(rows) > 1 {
			focus(row, column)
		}
	case found && row == len(rows)-1:
		focus(row, column)
	default:
		focus(len(rows)-1, 0)
	}
}
