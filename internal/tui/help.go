package tui

func (m *Model) helpLines() []command {
	list := m.commands()
	list = append(list, command{label: "wheel moves one row"})
	if _, item := m.detail.(*itemView); !item {
		list = append(list, command{label: "click to focus, again to open"})
	}
	return append(list, command{label: "shift+drag to select text"}, command{label: "option+drag in iTerm2"})
}

func (m *Model) scrollHelp(key string) {
	m.helpScroll.restore(m.helpScroll.offset, 0, len(m.helpLines()), m.height-2)
	m.helpScroll.move(key, true)
}

func (m *Model) helpView(h *hit) string {
	list := m.helpLines()
	width := max(0, m.width-2)
	start := min(m.helpScroll.offset, max(0, len(list)-m.height+2))
	var lines []panelLine
	for _, c := range list[start:min(len(list), start+m.height-2)] {
		text := c.text()
		style := m.styles.keyHint
		if c.key == "" {
			text = c.label
			style = m.styles.muted
		} else {
			h.bind(1, len(lines)+1, width, c.key, 0)
		}
		plain := fitPlain(text, width, false)
		lines = append(lines, panelLine{plain: plain, styled: style.Render(plain)})
	}
	return renderPanel("Help", "esc close", lines, m.width, m.height, m.styles)
}
