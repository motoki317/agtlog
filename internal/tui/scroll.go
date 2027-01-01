package tui

// scroll is a window over count lines. A passive one has no focused line, so its
// cursor is the first visible line.
type scroll struct {
	cursor, offset, page, count int
	passive                     bool
	newestLast                  bool // New lines come in at the end, so reading starts there.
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

func (s *scroll) toStart() {
	if s.newestLast {
		s.place(s.count - 1)
	} else {
		s.place(0)
	}
}

func (s *scroll) startOffset() int {
	if s.newestLast {
		return max(0, s.count-s.page)
	}
	return 0
}

// restore brings back the focus of a, whose line is now at row.
func (s *scroll) restore(a anchor, row, count, page int) {
	s.cursor, s.offset = row, row-a.screenRow
	s.bound(count, page)
	switch {
	case s.passive:
	case a.key == "":
		s.toStart()
	case a.atStart:
		s.offset = s.startOffset()
		s.place(row)
	}
}

func (s *scroll) bound(count, page int) {
	s.count, s.page = count, max(1, page)
	s.place(s.cursor)
}

func (v *viewState) move(by int) { v.focusRow(v.cursor + by) }

// anchor is a place to come back to. Without a key, reading a list starts anew.
type anchor struct {
	key                    string
	within, row, screenRow int
	atStart                bool // The window stays where new lines come in, so that they show.
	tail                   bool // The focus follows the last line.
}

func (s *scroll) anchor(key string) anchor {
	return anchor{key: key, row: s.cursor, screenRow: s.cursor - s.offset, atStart: s.offset == s.startOffset()}
}

// jumps offers a way to each end of the content that is a page or more away.
func (v *viewState) jumps(st styles) controlRow {
	jump := func(name string, rows, to int) control {
		c := st.button(name, func(*Model) { v.focusRow(to) })
		if rows < v.page {
			return c.hide()
		}
		return c
	}
	return controlRow{jump("↑ top", v.offset, 0), jump("↓ bottom", v.count-v.offset-v.page, v.count-1)}
}
