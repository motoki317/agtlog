package tui

import (
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
)

func (d *detailState) subagentLines() []detailLine {
	width := max(0, d.width-4)
	var lines []detailLine
	d.subagents = flattenSubagents(d.session, d.subagentSort)
	if len(d.subagents) == 0 {
		return []detailLine{{text: "No subagents", role: detailSecondary}}
	}
	columns := subagentColumns(width, d.absoluteTime)
	for _, item := range d.subagents {
		session := item.s
		totalCost := session.TotalCost()
		cost := formatCost(totalCost)
		label := selectedModelLabel(session, totalCost)
		lines = append(lines, detailLine{text: subagentRow(item, d.now, columns, label, session.TotalSteps(), cost), nowrap: true, key: sessionIdentity(session), subagent: true, subagentSession: session, subagentCost: cost, role: detailRow, agent: session.Agent})
	}
	return lines
}

type subagentTreePosition struct {
	parent *subagentTreePosition
	last   bool
}

type flattenedSubagent struct {
	depth  int
	parent *subagentTreePosition
	last   bool
	s      *model.Session
}

func subagentColumns(width int, absoluteTime bool) []listColumn {
	return tableColumns(width, absoluteTime, subagentColumnOrder, []columnLimit{
		{columnAge, 0}, {columnSteps, 0}, {columnTitle, 4}, {columnModel, 9}, {columnModel, 0},
		{columnTitle, 1}, {columnAgent, 1}, {columnCost, 1}, {columnCost, 0}, {columnTitle, 0},
	})
}

var subagentColumnOrder = []listColumnKind{
	columnAgent,
	columnTitle,
	columnModel,
	columnSteps,
	columnCost,
	columnAge,
}

func (d *detailState) visibleSubagentColumns() []listColumn {
	return subagentColumns(max(0, d.width-4), d.absoluteTime)
}

func subagentRow(item flattenedSubagent, now time.Time, columns []listColumn, label modelLabel, steps int, cost string) string {
	presentation := sessionPresentation{subagent: &item, subagentCost: cost, model: label, steps: steps}
	row, _ := sessionRow(item.s, presentation, now, columns)
	return row
}

func subagentTitleCell(item flattenedSubagent, width int) string {
	title := firstLine(item.s.Title)
	if item.depth == 0 {
		return title
	}
	connector := "├─ "
	if item.last {
		connector = "└─ "
	}
	minimumTitleWidth := min(subagentTitleMinVisibleWidth, width/2)
	if item.depth > 1 && item.depth*3+minimumTitleWidth > width {
		return "…" + connector + title
	}
	continuations := make([]bool, max(0, item.depth-1))
	ancestor := item.parent
	for index := len(continuations) - 1; index >= 0; index-- {
		continuations[index] = ancestor != nil && !ancestor.last
		if ancestor != nil {
			ancestor = ancestor.parent
		}
	}
	var guides strings.Builder
	guides.Grow(item.depth * 3)
	for _, continues := range continuations {
		if continues {
			guides.WriteString("│  ")
		} else {
			guides.WriteString("   ")
		}
	}
	guides.WriteString(connector)
	return guides.String() + title
}

func flattenSubagents(session *model.Session, state sortState) []flattenedSubagent {
	if !state.active {
		state = sortState{kind: columnAge, desc: true, active: true}
	}
	var flattened []flattenedSubagent
	var appendChildren func(*model.Session, int, *subagentTreePosition)
	appendChildren = func(parent *model.Session, depth int, parentPosition *subagentTreePosition) {
		children := append([]*model.Session(nil), parent.Subagents...)
		sortSessions(children, state)
		for index, child := range children {
			last := index == len(children)-1
			flattened = append(flattened, flattenedSubagent{
				depth: depth, parent: parentPosition, last: last, s: child,
			})
			position := &subagentTreePosition{parent: parentPosition, last: last}
			appendChildren(child, depth+1, position)
		}
	}
	appendChildren(session, 0, nil)
	return flattened
}

func (d *detailState) styleSubagentLine(line string, detail detailLine) string {
	session := detail.subagentSession
	cost := detail.subagentCost
	var cells []styleCell
	columnOffset := min(2, ansi.StringWidth(line))
	for _, column := range d.visibleSubagentColumns() {
		end := columnOffset + column.width
		if column.kind == columnSteps {
			startByte := len(ansi.Cut(line, 0, columnOffset))
			endByte := startByte + len(ansi.Cut(line, columnOffset, end))
			cells = append(cells, styleCell{start: startByte, end: endByte, style: d.styles.muted})
		}
		columnOffset = end + 1
	}
	agent := model.TerminalLine(string(session.Agent), 32)
	if start := strings.Index(line, agent); start >= 0 {
		cells = append(cells, styleCell{start: start, end: start + len(agent), style: d.styles.agentStyle(session.Agent)})
	}
	if start := strings.LastIndex(line, cost); start >= 0 {
		style := d.styles.row
		if strings.HasPrefix(cost, "~$") {
			style = d.styles.estimated
		}
		cells = append(cells, styleCell{start: start, end: start + len(cost), style: style})
	}
	if len(cells) == 0 {
		return d.styles.row.Render(line)
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].start < cells[j].start })
	return renderStyleCells(line, d.styles.row, cells)
}
