package tui

import (
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/motoki317/agtlog/internal/model"
)

type detailLine struct {
	text            string
	label           string
	metrics         string
	key             string // Marks a line that can have the focus.
	hang            int    // Wraps by word, under the cell where the text starts.
	nowrap          bool
	fold            foldMark
	subagent        bool
	subagentSession *model.Session
	styled          string // The rendered text of a table row.
	role            detailRole
	agent           model.AgentKind
	event           *model.Event
}

type detailRole int

// noteIndent sets off the wrapped rest of a sentence.
const noteIndent = 2

const (
	detailRow detailRole = iota
	detailField
	detailHeader
	detailAccent
	detailAssistant
	detailUserPrompt
	detailSystemPrompt
	detailTool
	detailSecondary
	detailWarning
	detailDiffAdd
	detailDiffRemove
	detailDiffContext
)

// renderedRow is one screen row of a line. owner is the first row of the line that
// has the focus with it.
type renderedRow struct {
	line  *detailLine
	owner int
	text  string
	first bool
}

func layoutLines(lines []detailLine, width int) []renderedRow {
	rows := make([]renderedRow, 0, len(lines))
	owner := 0
	for i := range lines {
		line := &lines[i]
		if line.key != "" {
			owner = len(rows)
		}
		for part, text := range line.wrap(max(1, width)) {
			rows = append(rows, renderedRow{line, owner, text, part == 0})
		}
	}
	return rows
}

func (l *detailLine) wrap(width int) []string {
	switch {
	case l.metrics != "" || l.nowrap || cells.StringWidth(l.text) <= width:
		return []string{l.text}
	case l.hang == 0:
		return strings.Split(cells.Hardwrap(l.text, width, true), "\n")
	case l.hang > width/2:
		return wordWrapRows(l.text, width)
	}
	rows := wordWrapRows(cells.TruncateLeft(l.text, l.hang, ""), width-l.hang)
	head := truncate(l.text, l.hang, "")
	for i := range rows {
		rows[i] = head + rows[i]
		head = strings.Repeat(" ", l.hang)
	}
	return rows
}

func wordWrapRows(value string, width int) []string {
	var rows []string
	protected := strings.ReplaceAll(value, " × $", "\u00a0×\u00a0$")
	for _, row := range strings.Split(cells.Wordwrap(protected, width, ""), "\n") {
		if cells.StringWidth(row) <= width {
			rows = append(rows, strings.ReplaceAll(row, "\u00a0", " "))
			continue
		}
		for _, hardwrapped := range strings.Split(cells.Hardwrap(row, width, true), "\n") {
			rows = append(rows, strings.ReplaceAll(hardwrapped, "\u00a0", " "))
		}
	}
	return rows
}

type field struct {
	label, value string
	agent        model.AgentKind // Colors the value.
}

// fieldLines aligns the values of every group in one column. An empty value has
// no line, and a blank line separates the groups.
func fieldLines(groups ...[]field) []detailLine {
	hang := 0
	for _, group := range groups {
		for _, f := range group {
			if f.value != "" {
				hang = max(hang, cells.StringWidth(f.label)+2)
			}
		}
	}
	var lines []detailLine
	for _, group := range groups {
		blank := len(lines) > 0
		for _, f := range group {
			if f.value == "" {
				continue
			}
			if blank {
				lines = append(lines, detailLine{})
				blank = false
			}
			text := fitPlain(f.label, hang, false) + model.TerminalLine(f.value, 0)
			lines = append(lines, detailLine{text: text, hang: hang, role: detailField, agent: f.agent})
		}
	}
	return lines
}

type styleCell struct {
	start int
	end   int
	style lipgloss.Style
}

// renderStyleCells renders each cell with its own style and every gap with base.
// Cells hold byte offsets into line and must be sorted by start. A cell that
// overlaps an earlier cell or ends past the line is skipped.
func renderStyleCells(line string, base lipgloss.Style, cells []styleCell) string {
	var styled strings.Builder
	position := 0
	for _, item := range cells {
		if item.start < position || item.end > len(line) {
			continue
		}
		styled.WriteString(base.Render(line[position:item.start]))
		styled.WriteString(item.style.Render(line[item.start:item.end]))
		position = item.end
	}
	styled.WriteString(base.Render(line[position:]))
	return styled.String()
}

// line fits the row here and not in layoutLines, because a long timeline draws
// only a few of its rows.
func (s styles) line(row renderedRow, width int) panelLine {
	row.text = composeMetricRow(row.text, row.line.metrics, width)
	return panelLine{plain: row.text, styled: s.renderLine(row)}
}

// renderLine colors only the label and mutes the metrics. The rest of the row
// keeps the role's base style, so a long timeline does not become one color.
func (s styles) renderLine(row renderedRow) string {
	line, text := row.line, row.text
	base := s.role(line.role)
	if line.styled != "" && text == line.text {
		return line.styled
	}
	if line.role == detailField {
		value := base
		if line.agent != "" {
			value = s.agentStyle(line.agent)
		}
		label := truncate(text, line.hang, "")
		return s.muted.Render(label) + value.Render(strings.TrimPrefix(text, label))
	}
	if line.role == detailSecondary && line.label != "" {
		if start := strings.LastIndex(text, line.label); start >= 0 {
			return renderStyleCells(text, base, []styleCell{{start, start + len(line.label), s.row}})
		}
	}
	if !row.first {
		return base.Render(text)
	}
	var cells []styleCell
	if line.label != "" {
		if start := strings.Index(text, line.label); start >= 0 {
			cells = append(cells, styleCell{start, start + len(line.label), s.labelStyle(line)})
		}
	}
	if line.metrics != "" {
		if start := strings.LastIndex(text, line.metrics); start >= 0 {
			cells = append(cells, styleCell{start, start + len(line.metrics), base.Foreground(s.muted.GetForeground())})
		}
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].start < cells[j].start })
	return renderStyleCells(text, base, cells)
}

// role gives tool and Task rows the plain row style, so only their label carries
// color.
func (s styles) role(role detailRole) lipgloss.Style {
	switch role {
	case detailHeader:
		return s.header
	case detailUserPrompt:
		return s.userPrompt
	case detailSystemPrompt:
		return s.systemPrompt
	case detailSecondary, detailDiffContext:
		return s.muted
	case detailWarning:
		return s.warning
	case detailDiffAdd:
		return s.diffAdd
	case detailDiffRemove:
		return s.diffRemove
	default:
		return s.row
	}
}

// labelStyle reuses the key-hint and header hues for prompt and tool labels
// instead of adding two theme colors.
func (s styles) labelStyle(line *detailLine) lipgloss.Style {
	base := s.role(line.role)
	switch line.role {
	case detailAssistant:
		return s.agentStyle(line.agent)
	case detailUserPrompt:
		return base.Foreground(s.keyHint.GetForeground()).Bold(true)
	case detailSystemPrompt:
		return base.Foreground(s.muted.GetForeground())
	case detailTool:
		return base.Foreground(s.header.GetForeground()).Bold(true)
	default:
		return s.accent
	}
}
