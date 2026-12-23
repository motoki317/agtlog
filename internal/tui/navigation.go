package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
)

type scroll struct{ cursor, offset, page, count int }

func panelHeight(height int) int { return max(3, height-1) }

func (s *scroll) place(row int) {
	s.cursor = max(0, min(row, s.count-1))
	first := max(0, s.cursor-s.page+1)
	last := min(s.cursor, s.count-s.page)
	s.offset = max(first, min(s.offset, last))
}

func (s *scroll) restore(row, screenRow, count, page int) {
	s.count, s.page = count, max(1, page)
	s.offset = row - screenRow
	s.place(row)
}

func (s *scroll) move(key string, passive bool) {
	row := s.cursor
	if passive {
		row = s.offset
	}
	switch key {
	case "up":
		row--
	case "down":
		row++
	case "pgup":
		row -= s.page
	case "pgdown":
		row += s.page
	case "home":
		row = 0
	case "end":
		row = s.count - 1
	}
	if passive {
		row = min(row, s.count-s.page)
		s.offset = row
	}
	s.place(row)
}

type anchor struct {
	key                    string
	within, row, screenRow int
	tail                   bool
}

func (s scroll) anchor(key string) anchor {
	return anchor{key: key, row: s.cursor, screenRow: s.cursor - s.offset}
}

type viewSpec struct {
	title, dimension string
	by               model.Dimensions
}

const (
	tabSessions = iota
	tabAgents
	tabSessionCosts
	tabModels
)
const (
	tabTimeline = iota
	tabModelCosts
	tabActivity
	tabSubagents
)

var topViews = [...]viewSpec{
	tabSessions:     {title: "Sessions"},
	tabAgents:       {"Cost", "agent", model.ByAgent},
	tabSessionCosts: {"Cost", "session", model.BySession},
	tabModels:       {"Cost", "model", model.ByModel},
}
var detailViews = [...]viewSpec{
	tabTimeline:   {title: "Timeline"},
	tabModelCosts: {"Cost", "model", model.ByModel},
	tabActivity:   {"Cost", "own/subagents", model.ByActivity},
	tabSubagents:  {title: "Subagents"},
}

func (d *detailState) views() []viewSpec {
	views := detailViews
	views[tabSubagents].title += fmt.Sprintf(" (%d)", d.subagentTotal)
	return views[:]
}

type hit struct {
	compact []command
	x, y    int
	key     string
	index   int
}

func (h *hit) bind(x, y, width int, key string, index int) {
	if h != nil && h.y == y && h.x >= x && h.x < x+width {
		h.key, h.index = key, index
	}
}

type pins struct{ dimensions, header bool }

func pinned(available int, v viewSpec, header bool) pins {
	p := pins{header: header && available > 1}
	if p.header {
		available--
	}
	p.dimensions = v.dimension != "" && available > 1
	return p
}

func (p pins) height() int {
	n := 0
	if p.header {
		n++
	}
	if p.dimensions {
		n++
	}
	return n
}

const panelSeparator = " · "

type panelNav struct {
	views  []viewSpec
	active int
	scroll
	pins
	jumpTop, jumpBottom, suffix string
}

func (n panelNav) labels(h *hit, y, x, width int, dimensions bool, st styles) panelLabel {
	var label panelLabel
	active := n.views[n.active]
	if dimensions {
		label = panelLabel{plain: "by", styled: st.header.Render("by")}
	}
	for i, v := range n.views {
		text, selected := v.title, v.title == active.title
		if dimensions {
			if !selected {
				continue
			}
			text, selected = v.dimension, i == n.active
		} else if i > 0 && n.views[i-1].title == v.title {
			continue
		}
		style := st.muted
		if selected {
			text = "[" + text + "]"
			style = st.title
			i = n.active
		}
		if label.plain != "" {
			label.plain += "  "
			label.styled += "  "
		}
		h.bind(x+ansi.StringWidth(label.plain), y, ansi.StringWidth(text), "view", i)
		label.plain += text
		label.styled += style.Render(text)
	}
	if ansi.StringWidth(label.plain) > width {
		if h != nil && h.y == y {
			h.key = ""
		}
		text := active.title
		if dimensions {
			text = active.dimension
		}
		if width >= 2 {
			text = "[" + ansi.Truncate(text, width-2, "…") + "]"
		} else {
			text = ansi.Truncate(text, width, "…")
		}
		return panelLabel{plain: text, styled: st.title.Render(text)}
	}
	return label
}

func (n panelNav) pinnedLines(h *hit, y, width int, columns []listColumn, state sortState, st styles) []panelLine {
	var lines []panelLine
	if n.dimensions {
		label := n.labels(h, y, 1, width, true, st)
		padding := width - ansi.StringWidth(label.plain)
		lines = append(lines, panelLine{plain: fitPlain(label.plain, width, false), styled: label.styled + st.row.Render(strings.Repeat(" ", max(0, padding)))})
		y++
	}
	if n.header {
		if n.views[n.active].dimension != "" {
			h = nil
			state = sortState{}
		}
		lines = append(lines, renderListHeaderLine(columns, width, state, st, h, y))
	}
	return lines
}

func (n panelNav) panel(h *hit, y, width, height int, content []panelLine, st styles) string {
	available := max(0, width-5)
	title := n.labels(h, y, 3, available, false, st)

	bottom := panelLabel{}
	if n.count > n.page {
		bottom.plain = fmt.Sprintf("%d/%d", n.cursor+1, n.count)
	}
	if n.jumpTop != "" && n.offset >= n.page && ansi.StringWidth(title.plain+n.jumpTop)+2 <= available {
		title.jump = n.jumpTop
		available -= ansi.StringWidth(n.jumpTop) + 2
	}
	if room := available - ansi.StringWidth(title.plain+panelSeparator); n.suffix != "" && room > 0 {
		n.suffix = panelSeparator + ansi.Truncate(n.suffix, room, "…")
		title.plain += n.suffix
		title.styled += st.title.Render(n.suffix)
	}
	if n.jumpBottom != "" && n.count-n.offset-n.page >= n.page && ansi.StringWidth(n.jumpBottom+"  "+bottom.plain) <= available {
		bottom.jump = n.jumpBottom
	}
	return renderPanelWithLabel(title, bottom, content, width, height, st, h, y)
}
