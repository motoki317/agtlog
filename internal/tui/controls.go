package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/motoki317/agtlog/internal/model"
)

// control is something that a click on it runs. Without run it is only a label.
type control struct {
	text   string
	styled string
	gap    int  // Blank cells before it, except in a border.
	hidden bool // Keeps its place in a border, so that a second click there hits nothing else.
	run    func(*Model) tea.Cmd
}

func (c control) hide() control { return control{text: c.text, hidden: true} }

func (c control) width() int { return c.gap + cells.StringWidth(c.text) }

type controlRow []control

const controlGap = 2

func pinned(controls ...control) controlRow {
	controls[0].gap = 1
	return controls
}

func act(run func(*Model)) func(*Model) tea.Cmd {
	return func(m *Model) tea.Cmd { run(m); return nil }
}

func newControl(text string, style lipgloss.Style, run func(*Model)) control {
	return control{text: text, styled: style.Render(text), gap: controlGap, run: act(run)}
}

func (s styles) heading(text string) control {
	return control{text: text, styled: s.title.Render(text), gap: controlGap}
}

func (s styles) button(text string, run func(*Model)) control {
	return newControl(text, s.keyHint, run)
}

func (s styles) checkbox(name string, checked bool, run func(*Model)) control {
	if checked {
		return newControl("[x] "+name, s.row, run)
	}
	return newControl("[ ] "+name, s.row, run)
}

func (s styles) tabs(active int, names ...string) controlRow {
	row := make(controlRow, len(names))
	for i, name := range names {
		text, style := name, s.row
		if i == active {
			text, style = "["+name+"]", s.title
		}
		row[i] = newControl(text, style, func(m *Model) { m.openTab(i) })
	}
	return row
}

func (row controlRow) wrap(width int) []controlRow {
	var lines []controlRow
	x := 0
	for i, c := range row {
		need := c.width()
		if i == 0 || x+need > width {
			lines = append(lines, nil)
			x = row[0].gap - c.gap
		}
		lines[len(lines)-1] = append(lines[len(lines)-1], c)
		x += need
	}
	return lines
}

type viewState struct {
	scroll
	tab    int
	saved  [4]anchor // By tab.
	typing bool
	by     model.Dimensions
	groups folds // Of the Cost table.
	sort   sortState
}

func (v *viewState) focusRow(index int) {
	v.typing = false
	v.place(index)
}
