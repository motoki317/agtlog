package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// frame is what one screen shows and offers. render draws it, and the keys run
// the same actions that a click hits.
type frame struct {
	width, height int
	styles        styles
	view          *viewState
	back          bool
	tabs          controlRow   // One label without an action on a screen without tabs.
	title         controlRow   // The way back and the tabs, as far as fit found room.
	jumps         controlRow   // Set by fit, like title.
	rows          []controlRow // Pinned above the content.
	path          []string     // Where the reader is, outermost first.
	line          func(index int) panelLine
	open          func(*Model) tea.Cmd
	fold          func(index int) foldMark
	toggleFold    func() // Of the focused row.
}

// panelLine pairs a line's plain text with its styled rendering. The frame uses
// styled only when plain already fills the width exactly. Otherwise it renders
// the fitted plain text.
type panelLine struct {
	plain, styled string
	muted         int // Leading cells that stay muted under the focus.
}

const cursorWidth = 2

func contentWidth(frameWidth int) int { return max(0, frameWidth-2-cursorWidth) }

// fit drops what the size cannot hold, so that one content line always stays:
// the column headers go first and the filter last.
func (f frame) fit() frame {
	for len(f.rows) > 0 && f.page() < 1 {
		f.rows = f.rows[:len(f.rows)-1]
	}
	back := f.styles.button("‹ back", (*Model).back)
	if !f.back {
		back = back.hide()
	}
	f.title, f.jumps = append(controlRow{back}, f.tabs...), f.view.jumps(f.styles)
	crowded := func() bool { return ruleWidth(f.title)+ruleWidth(f.jumps) > f.width-2 }
	if crowded() {
		f.jumps = nil
	}
	if crowded() && len(f.tabs) > 1 {
		next := f.styles.button("›", nil)
		next.run = f.tabs[(f.view.tab+1)%len(f.tabs)].run
		f.title = append(f.title[:len(f.title)-len(f.tabs)], f.tabs[f.view.tab], next)
	}
	return f
}

func (f frame) page() int {
	page := f.height - 2
	for _, row := range f.rows {
		page -= len(row.wrap(f.width - 2))
	}
	return page
}

func (f frame) help() control {
	for _, text := range []string{"? help", "?"} {
		c := newControl("help", text, f.styles.keyHint, (*Model).toggleHelp)
		if ruleWidth(controlRow{c}) <= f.width-2 {
			return c
		}
	}
	return control{}
}

// hit is the cell of a click. Drawing the frame finds the action under it.
type hit struct {
	x, y int
	run  func(*Model) tea.Cmd
}

func (h *hit) bind(x, y, width int, run func(*Model) tea.Cmd) {
	if h != nil && run != nil && h.y == y && h.x >= x && h.x < x+width {
		h.run = run
	}
}

// strip draws one line from left to right in at most room cells.
type strip struct {
	hit        *hit
	x, y, room int
	out        strings.Builder
}

func (s *strip) add(text, styled string, run func(*Model) tea.Cmd) {
	if cells.StringWidth(text) > s.room {
		text, styled = truncate(text, s.room, "…"), truncate(styled, s.room, "…")
	}
	width := cells.StringWidth(text)
	s.hit.bind(s.x, s.y, width, run)
	s.x += width
	s.room -= width
	s.out.WriteString(styled)
}

func (s *strip) fill(cell string, style lipgloss.Style) {
	fill := strings.Repeat(cell, max(0, s.room))
	s.add(fill, style.Render(fill), nil)
}

func (f frame) control(s *strip, c control) {
	styled := c.styled
	if c.run != nil && f.view.focuses(c.name) && c.name != filterField {
		styled = f.styles.selected.Render(c.text)
	}
	s.add(c.text, styled, c.run)
}

func (f frame) render(h *hit) string {
	if f.width < 2 {
		return strings.TrimSuffix(strings.Repeat("|\n", f.height), "\n")
	}
	border, st := widthSafeBorder(lipgloss.RoundedBorder()), f.styles
	lines := make([]string, 0, f.height)
	add := func(left, middle, right string) {
		lines = append(lines, st.border.Render(left)+middle+st.border.Render(right))
	}
	add(border.TopLeft, f.rule(border.Top, f.title, f.jumps, h, 0), border.TopRight)
	for _, row := range f.rows {
		for _, line := range row.wrap(f.width - 2) {
			s := strip{hit: h, x: 1, y: len(lines), room: f.width - 2}
			for i, c := range line {
				if i == 0 {
					c.gap = row[0].gap
				}
				space := strings.Repeat(" ", c.gap)
				s.add(space, st.row.Render(space), nil)
				f.control(&s, c)
			}
			s.fill(" ", st.row)
			add(border.Left, s.out.String(), border.Right)
		}
	}
	for i := f.view.offset; len(lines) < f.height-1; i++ {
		s := strip{hit: h, x: 1, y: len(lines), room: f.width - 2}
		if i < f.view.count {
			f.content(&s, i)
		}
		s.fill(" ", st.row)
		add(border.Left, s.out.String(), border.Right)
	}
	if len(lines) < f.height {
		add(border.BottomLeft, f.bottomRule(border.Bottom, h), border.BottomRight)
	}
	return strings.Join(lines, "\n")
}

func (f frame) content(s *strip, index int) {
	current := !f.view.passive && index == f.view.cursor
	focused := current && !f.view.onControl
	marker, style := "  ", f.styles.row
	if current {
		marker = "› "
	}
	if focused {
		style = f.styles.selected
	}
	if !f.view.passive {
		s.hit.bind(s.x, s.y, s.room, f.clickRow(index))
	}
	s.add(marker, style.Render(marker), nil)
	if f.fold != nil {
		if mark := f.fold(index); mark.expandable && mark.cell >= 0 {
			s.hit.bind(s.x+mark.cell, s.y, 1, act(func(*Model) {
				f.view.focusRow(index)
				f.toggleFold()
			}))
		}
	}
	line := f.line(index)
	plain, styled := fitPlain(line.plain, s.room, false), line.styled
	if focused && line.muted > 0 && !f.styles.mono {
		head := truncate(plain, line.muted, "")
		styled = style.Foreground(f.styles.muted.GetForeground()).Render(head) + style.Render(strings.TrimPrefix(plain, head))
	} else if focused || plain != line.plain {
		styled = style.Render(plain)
	}
	s.add(plain, styled, nil)
}

// clickRow gives a row the focus. If the row already has it, the click opens the
// row, as enter does.
func (f frame) clickRow(index int) func(*Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		if f.open != nil && !f.view.onControl && f.view.cursor == index {
			return f.open(m)
		}
		f.view.focusRow(index)
		return nil
	}
}

// ruleWidth is what controls take at one end of a border: a rule cell, and a space
// on each side of a control.
func ruleWidth(row controlRow) int {
	if len(row) == 0 {
		return 0
	}
	width := 1
	for _, c := range row {
		width += cells.StringWidth(c.text) + 2
	}
	return width
}

func (f frame) rule(cell string, left, right controlRow, h *hit, y int) string {
	s := strip{hit: h, x: 1, y: y, room: f.width - 2}
	add := func(text string) { s.add(text, f.styles.border.Render(text), nil) }
	draw := func(row controlRow) {
		for _, c := range row {
			if c.hidden {
				add(strings.Repeat(cell, cells.StringWidth(c.text)+2))
				continue
			}
			add(" ")
			s.room--
			f.control(&s, c)
			s.room++
			add(" ")
		}
	}
	reserved := ruleWidth(right)
	s.room -= reserved
	if len(left) > 0 && s.room > 3 {
		add(cell)
		draw(left)
	}
	s.fill(cell, f.styles.border)
	s.room = reserved
	if len(right) > 0 {
		draw(right)
		add(cell)
	}
	return s.out.String()
}

func (f frame) bottomRule(cell string, h *hit) string {
	st, room := f.styles, f.width-2
	var right, left controlRow
	if help := f.help(); help.run != nil {
		right = controlRow{help}
	}
	here := ""
	if len(f.path) > 0 {
		here = f.path[len(f.path)-1]
	}
	// The name of the session matters more than the position in it.
	const readable = 20
	if f.view.count > f.view.page || !f.view.passive && f.view.count > 0 {
		counter := fmt.Sprintf("%d/%d", f.view.cursor+1, f.view.count)
		counted := append(controlRow{{text: counter, styled: st.muted.Render(counter)}}, right...)
		if room-ruleWidth(counted)-3 >= min(readable, cells.StringWidth(here)) {
			right = counted
		}
	}
	if pathRoom := room - ruleWidth(right) - 3; here != "" && pathRoom > 0 {
		path := shortenPath(f.path, pathRoom)
		parents, whole := strings.CutSuffix(path, here)
		if !whole {
			parents, here = "", path
		}
		left = controlRow{{text: path, styled: st.muted.Render(parents) + st.emphasis.Render(here)}}
	}
	return f.rule(cell, left, right, h, f.height-1)
}

// shortenPath cuts a path from the left, and its last part only when nothing
// else is left to cut.
func shortenPath(parts []string, width int) string {
	path, last := strings.Join(parts, " › "), parts[len(parts)-1]
	switch over := cells.StringWidth(path) - width; {
	case over <= 0:
		return path
	case cells.StringWidth(last) >= width:
		return truncate(last, width, "…")
	default:
		return cells.TruncateLeft(path, over+1, "…")
	}
}

func widthSafeBorder(candidate lipgloss.Border) lipgloss.Border {
	glyphs := []string{
		candidate.Top, candidate.Bottom, candidate.Left, candidate.Right,
		candidate.TopLeft, candidate.TopRight, candidate.BottomLeft, candidate.BottomRight,
	}
	for _, glyph := range glyphs {
		if cells.StringWidth(glyph) != 1 {
			return lipgloss.Border{
				Top: "-", Bottom: "-", Left: "|", Right: "|",
				TopLeft: "+", TopRight: "+", BottomLeft: "+", BottomRight: "+",
				MiddleLeft: "+", MiddleRight: "+", Middle: "+", MiddleTop: "+", MiddleBottom: "+",
			}
		}
	}
	return candidate
}

// truncate cuts text to a width and keeps the escape sequences behind the cut.
// ansi.WcWidth.Truncate leaves text alone that is too wide only by code point.
func truncate(text string, width int, tail string) string {
	if cells.StringWidth(text) <= width {
		return text
	}
	var cut strings.Builder
	room, full := width-cells.StringWidth(tail), false
	for text != "" {
		var size, n int
		escape := text[0] == ansi.ESC
		if escape {
			_, _, n, _ = cells.DecodeSequenceInString(text, 0, nil)
		} else {
			var cluster string
			cluster, size = ansi.FirstGraphemeCluster(text, cells)
			n = len(cluster)
		}
		if size > room && !full {
			full = true
			if room >= 0 {
				cut.WriteString(tail)
			}
		}
		if escape || !full {
			cut.WriteString(text[:n])
			room -= size
		}
		text = text[n:]
	}
	return cut.String()
}

func fitPlain(value string, width int, right bool) string {
	if width <= 0 {
		return ""
	}
	value = truncate(value, width, "…")
	padding := strings.Repeat(" ", max(0, width-cells.StringWidth(value)))
	if right {
		return padding + value
	}
	return value + padding
}
