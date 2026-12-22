package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
)

type command struct {
	key, label string
	run        func() tea.Cmd
}

func (c command) text() string {
	key := c.key
	switch key {
	case " ":
		key = "space"
	case "left":
		key = "←"
	case "right":
		key = "→"
	case "up":
		key = "↑"
	case "down":
		key = "↓"
	case "pgdown":
		key = "pgdn"
	}
	return key + " " + c.label
}

func action(key, label string, run func()) command {
	return command{key, label, func() tea.Cmd { run(); return nil }}
}

func (m *Model) canOpen() bool {
	if m.detail == nil {
		return m.tab == tabSessions || m.tab == tabSessionCosts
	}
	d, ok := m.detail.(*detailState)
	return ok && (d.tab == tabTimeline || d.tab == tabSubagents)
}

func (m *Model) commands() []command {
	d, _ := m.detail.(*detailState)
	item, _ := m.detail.(*itemView)
	move := func(key, label string) command { return action(key, label, func() { m.move(key) }) }
	quit := func() tea.Cmd { return tea.Quit }
	if m.filtering {
		return []command{
			action("esc", "cancel", func() { m.finishFilter(false) }),
			action("enter", "accept", func() { m.finishFilter(true) }),
			move("up", "up"), move("down", "down"), {"ctrl+c", "quit", quit},
		}
	}
	list := make([]command, 0, 24)
	if m.detail != nil {
		list = append(list, action("esc", "back", m.back))
	}
	list = append(list, action("?", "help", func() { m.helpOpen = true; m.helpScroll = scroll{} }))
	if m.canOpen() {
		open := m.openListSelection
		if d != nil {
			open = m.activateDetailSelection
		}
		list = append(list, command{"enter", "open", open})
	}
	if m.detail == nil {
		list = append(list,
			command{"/", "filter", m.startFilter},
			action("a", "agent", func() { m.agent = agents.Next(m.agent); m.rebuildList() }),
		)
	}
	if d != nil && d.tab == tabTimeline {
		label := "expand all"
		if d.defaultExpanded {
			label = "collapse all"
		}
		list = append(list,
			action(" ", "toggle", func() { d.setFocusedExpanded(!d.isExpanded(d.focusKey())) }),
			action("e", label, func() { d.setAllExpanded(!d.defaultExpanded) }),
		)
	}
	if m.detail == nil && m.tab == tabSessions || d != nil && d.tab == tabSubagents {
		list = append(list,
			action("s", "sort", func() { m.sort("next", 0) }),
			action("S", "reverse", func() { m.sort("reverse", 0) }),
		)
	}
	if m.detail != nil {
		wrap := d != nil && d.wrap || item != nil && item.wrap
		label := "wrap"
		if wrap {
			label = "nowrap"
		}
		list = append(list, action("w", label, func() { m.detail.setWrap(!wrap) }))
	}
	if d != nil || m.detail == nil {
		index := m.tab
		if d != nil {
			index = d.tab
		}
		list = append(list,
			action("left", "previous view", func() { m.changeView(index - 1) }),
			action("right", "next view", func() { m.changeView(index + 1) }),
		)
	}
	list = append(list, action("T", "time", m.toggleTimeFormat), command{"q", "quit", quit})
	if m.detail == nil {
		list = append(list, command{"r", "refresh", m.refresh})
	}
	if !m.styles.mono {
		list = append(list, action("t", "theme", m.cycleTheme))
	}
	return append(list,
		move("up", "up"), move("down", "down"),
		move("pgup", "page up"), move("pgdown", "page down"),
		move("home", "first"), move("end", "last"),
		command{"ctrl+c", "quit", quit},
	)
}

func (m *Model) back() {
	if last := len(m.detailStack) - 1; last >= 0 {
		m.detail = m.detailStack[last]
		m.detailStack = m.detailStack[:last]
	} else {
		m.detail = nil
	}
}

func (m *Model) startFilter() tea.Cmd {
	selected := m.listPosition()
	if selected.key != "" {
		m.filterSelection = selected
	}
	m.filtering = true
	m.syncList(selected)
	return m.filter.Focus()
}

func (m *Model) finishFilter(accept bool) {
	m.filtering = false
	m.filter.Blur()
	selected := m.listPosition()
	if !accept {
		m.filter.Reset()
		m.applyFilter()
		selected = m.filterSelection
	}
	m.syncList(selected)
}

func (m *Model) refresh() tea.Cmd {
	if m.discoveryLoading || m.registry == nil {
		return nil
	}
	m.status = refreshingStatus
	m.refreshGeneration++
	return refreshSessions(m.ctx, m.registry, m.refreshGeneration)
}

func (m *Model) render(h *hit) string {
	if m.helpOpen {
		return m.helpView(h)
	}
	commands := m.commands()
	if m.height == 3 {
		if h == nil {
			h = &hit{x: -1}
		}
		h.compact = commands
	}
	var panel string
	if m.detail != nil {
		panel = m.detail.render(h)
	} else {
		panel = m.listView(h)
	}
	if m.height == 3 {
		return panel
	}
	bar := keyBar(commands, h, 0, m.height-1, m.width)
	return panel + "\n" + m.styles.keyHint.Render(fitPlain(bar, m.width, false))
}

func keyBar(commands []command, h *hit, x, y, width int) string {
	bar, gap := "", "   "
	compact := false
	if commands[0].key == "esc" {
		pair := ansi.StringWidth(commands[0].text() + commands[1].text())
		if pair+len(gap) > width {
			gap = " "
			compact = pair+len(gap) > width
		}
	}
	for i, c := range commands {
		text := c.text()
		if compact && i < 2 || c.key == "?" && width < ansi.StringWidth(text) {
			text = c.key
		}
		prefix := gap
		if i == 0 {
			prefix = ""
		}
		start := ansi.StringWidth(bar + prefix)
		w := ansi.StringWidth(text)
		if start+w > width {
			break
		}
		h.bind(x+start, y, w, c.key, 0)
		bar += prefix + text
	}
	return bar
}

func (m *Model) updateMouse(mouse tea.MouseMsg) tea.Cmd {
	switch mouse.Button {
	case tea.MouseButtonWheelUp:
		return m.updateKey(tea.KeyMsg{Type: tea.KeyUp})
	case tea.MouseButtonWheelDown:
		return m.updateKey(tea.KeyMsg{Type: tea.KeyDown})
	case tea.MouseButtonLeft:
		if mouse.Action != tea.MouseActionRelease {
			return nil
		}
	default:
		return nil
	}
	h := hit{x: mouse.X, y: mouse.Y}
	m.render(&h)
	if m.helpOpen {
		m.helpOpen = false
		if h.key == "?" {
			return nil
		}
	}
	switch h.key {
	case "home":
		if m.filtering {
			m.move(h.key)
			return nil
		}
	case "view":
		if !m.filtering {
			m.changeView(h.index)
		}
		return nil
	case "sort":
		m.sort("header", listColumnKind(h.index))
		return nil
	case "row", "fold":
		s := m.currentScroll()
		same := h.index == s.cursor
		s.place(h.index)
		if h.key == "fold" {
			h.key = " "
		} else if same && !m.filtering {
			h.key = "enter"
		} else {
			return nil
		}
	}
	for _, c := range m.commands() {
		if c.key == h.key {
			return c.run()
		}
	}
	return nil
}

func (m *Model) updateKey(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if m.helpOpen {
		switch key {
		case "esc", "?":
			m.helpOpen = false
		case "q", "ctrl+c":
			return tea.Quit
		default:
			m.scrollHelp(key)
		}
		return nil
	}
	for _, c := range m.commands() {
		if key == c.key && (msg.Type != tea.KeyRunes || len(msg.Runes) == 1) {
			return c.run()
		}
		if c.key == "/" && msg.Type == tea.KeyRunes && len(msg.Runes) > 1 && msg.Runes[0] == '/' {
			return tea.Batch(c.run(), m.editFilter(tea.KeyMsg{Type: tea.KeyRunes, Runes: msg.Runes[1:]}))
		}
	}
	if m.filtering {
		return m.editFilter(msg)
	}
	return nil
}

func (m *Model) move(key string) {
	item, passive := m.detail.(*itemView)
	if passive {
		item.restoreYOffset = nil
	}
	m.currentScroll().move(key, passive)
}

func (m *Model) currentScroll() *scroll {
	switch d := m.detail.(type) {
	case *detailState:
		return &d.scroll
	case *itemView:
		return &d.scroll
	}
	return &m.scroll
}

func (m *Model) changeView(index int) {
	if d, ok := m.detail.(*detailState); ok {
		d.changeView(max(0, min(index, len(detailViews)-1)))
		return
	}
	index = max(0, min(index, len(topViews)-1))
	if m.tab == index {
		return
	}
	m.saved[m.tab] = m.listPosition()
	m.tab = index
	m.syncList(m.saved[index])
}

func (m *Model) sort(key string, kind listColumnKind) {
	state, columns := &m.sortState, m.visibleListColumns()
	d, _ := m.detail.(*detailState)
	if d != nil {
		state, columns = &d.subagentSort, d.visibleSubagentColumns()
	}
	switch key {
	case "next":
		next := sortState{}
		for i, c := range columns {
			if !state.active || i > 0 && columns[i-1].kind == state.kind {
				next = next.press(c.kind)
				break
			}
		}
		*state = next
	case "reverse":
		if !state.active {
			*state = sortState{kind: columnAge, desc: true, active: true}
		}
		state.desc = !state.desc
	default:
		*state = state.press(kind)
	}
	if d != nil {
		d.rebuild()
	} else {
		m.rebuildList()
	}
}
