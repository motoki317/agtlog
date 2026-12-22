package tui

import "cmp"

type helpLine struct{ key, name, label string }

func (m *Model) helpLines() []helpLine {
	move := []helpLine{{name: "Move"}}
	commands := []helpLine{{name: "Commands"}}
	for _, c := range m.commands() {
		if c.key == "ctrl+c" {
			continue
		}
		line := helpLine{c.key, c.keyName(), cmp.Or(c.help, c.label)}
		if c.key == "q" {
			line.name = "q, ctrl+c"
		}
		if c.movement() {
			move = append(move, line)
		} else {
			commands = append(commands, line)
		}
	}
	lines := append(move, commands...)
	lines = append(lines, helpLine{name: "Mouse"}, helpLine{name: "wheel", label: "move one row"})
	if _, item := m.detail.(*itemView); !item {
		lines = append(lines, helpLine{name: "click", label: "focus row"})
	}
	if m.canOpen() {
		lines = append(lines, helpLine{name: "click again", label: openSelection})
	}
	if d, ok := m.detail.(*detailState); ok && d.tab == tabTimeline {
		lines = append(lines, helpLine{name: "fold marker", label: foldEvent})
	}
	return append(lines, helpLine{name: "shift+drag", label: "select text"}, helpLine{name: "option+drag", label: "select text in iTerm2"})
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
		style := m.styles.header
		text := c.name
		if c.label != "" {
			text = fitPlain(c.name, 13, false) + c.label
			style = m.styles.muted
			if c.key != "" {
				style = m.styles.keyHint
				h.bind(1, len(lines)+1, width, c.key, 0)
			}
		}
		plain := fitPlain(text, width, false)
		lines = append(lines, panelLine{plain: plain, styled: style.Render(plain)})
	}
	return renderPanel("Help · click a command to run it", "esc close", lines, m.width, m.height, m.styles)
}
