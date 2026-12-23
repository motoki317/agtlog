package tui

import "slices"

func helpLines() []detailLine {
	keys := []field{
		{label: "↑ ↓", value: "Move. ↑ on the first row goes to the controls above it."},
		{label: "← →", value: "Fold or unfold a row, or move along the controls. ← on another row goes to the control used last."},
		{label: "tab", value: "Next tab. shift+tab goes to the previous one."},
		{label: "enter", value: "Do what a click on the focused thing does."},
		{label: "esc", value: "One step back. On the first screen, clear the filter, then quit."},
		{label: "?", value: "Open or close this help."},
	}
	pointer := []field{
		{label: "wheel", value: "Move one row."},
		{label: "click", value: "Use a control, or focus a row."},
		{label: "click again", value: "Open the focused row, or fold it."},
		{label: "shift+drag", value: "Select text. In iTerm2, option+drag."},
	}
	lines := fieldLines(keys, pointer)
	lines = slices.Insert(lines, len(keys)+1, detailLine{text: "Pointer", role: detailHeader})
	return slices.Insert(lines, 0, detailLine{text: "Keys", role: detailHeader})
}

func (m *Model) helpRows() []renderedRow { return layoutLines(helpLines(), contentWidth(m.width)) }

func (m *Model) helpFrame() frame {
	st, rows := m.styles, m.helpRows()
	return frame{
		width: m.width, height: m.height, styles: st, view: &m.help, back: true,
		tabs: controlRow{st.heading("Help")},
		line: func(i int) panelLine { return st.line(rows[i]) },
	}.fit()
}
