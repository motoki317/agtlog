package tui

import "slices"

func helpLines() []detailLine {
	keys := []field{
		{label: "↑ ↓", value: "Select a row. home and end go to the first and the last one."},
		{label: "← →", value: "Fold or unfold the selected row."},
		{label: "tab", value: "Next tab. shift+tab goes to the previous one."},
		{label: "enter", value: "Open the selected row, or fold it."},
		{label: "/", value: "Filter the first screen. enter returns to the rows."},
		{label: "esc", value: "Clear the filter, step back, or quit from the first screen."},
		{label: "?", value: "Open or close this help."},
	}
	pointer := []field{
		{label: "wheel", value: "Select a row, as ↑ and ↓ do."},
		{label: "click", value: "Use a control, or select a row."},
		{label: "click again", value: "Open the selected row, or fold it."},
		{label: "shift+drag", value: "Select text. In iTerm2, option+drag."},
	}
	numbers := []field{
		{label: "$1.20!", value: "Partial: a model has no known price."},
		{label: "~$1.20", value: "Estimated: not at the published rate of the model."},
		{label: "COST", value: "Includes subagents."},
		{label: "OF GROUP", value: "Share of the group that the row is in."},
		{label: "↑1/2/3 ↓4", value: "Tokens: cache read / cache write / other input, then output."},
		{label: "ctx", value: "Context tokens after the request, or before it on a prompt."},
	}
	lines, at := fieldLines(keys, pointer, numbers), 0
	for _, section := range []struct {
		title  string
		fields []field
	}{{"Keys", keys}, {"Pointer", pointer}, {"Numbers", numbers}} {
		lines = slices.Insert(lines, at, detailLine{text: section.title, role: detailHeader})
		at += len(section.fields) + 2 // The title and the blank line.
	}
	return lines
}

func (m *Model) helpRows() []renderedRow { return layoutLines(helpLines(), contentWidth(m.width)) }

func (m *Model) helpFrame() frame {
	st, rows := m.styles, m.helpRows()
	return frame{
		width: m.width, height: m.height, styles: st, view: &m.help, back: true,
		tabs: controlRow{st.heading("Help")},
		line: func(i int) panelLine { return st.line(rows[i], contentWidth(m.width)) },
	}.fit()
}
