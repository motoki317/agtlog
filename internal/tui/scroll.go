package tui

// scroll is a window over count lines. A passive one has no focused line, so its
// cursor is the first visible line.
type scroll struct {
	cursor, offset, page, count int
	passive                     bool
}

func (s *scroll) place(row int) {
	if s.passive {
		s.cursor = max(0, min(row, s.count-s.page))
		s.offset = s.cursor
		return
	}
	s.cursor = max(0, min(row, s.count-1))
	first := max(0, s.cursor-s.page+1)
	last := min(s.cursor, s.count-s.page)
	s.offset = max(first, min(s.offset, last))
}

func (s *scroll) restore(row, screenRow, count, page int) {
	s.offset = row - screenRow
	s.cursor = row
	s.bound(count, page)
}

func (s *scroll) bound(count, page int) {
	s.count, s.page = count, max(1, page)
	s.place(s.cursor)
}

func (s *scroll) move(by int) { s.place(s.cursor + by) }

type anchor struct {
	key                    string
	within, row, screenRow int
	tail                   bool
}

func (s scroll) anchor(key string) anchor {
	return anchor{key: key, row: s.cursor, screenRow: s.cursor - s.offset}
}

// listRow is the screen row for a focus that is now at row. A list at its top
// stays there, so that a new first row appears.
func (a anchor) listRow(row int) int {
	if a.row == a.screenRow {
		return row
	}
	return a.screenRow
}

// jumps offers a way to each end of the list that is a page or more away.
func (v *viewState) jumps(st styles, first, last string) controlRow {
	jump := func(name string, rows, to int) control {
		c := st.button(name, func(*Model) { v.place(to) })
		if rows < v.page {
			return c.hide()
		}
		return c
	}
	jumps := controlRow{jump(first, v.offset, 0)}
	if last != "" {
		jumps = append(jumps, jump(last, v.count-v.offset-v.page, v.count-1))
	}
	return jumps
}
