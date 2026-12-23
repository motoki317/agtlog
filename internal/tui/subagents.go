package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/motoki317/agtlog/internal/model"
)

func (d *detailState) subagentLines() []detailLine {
	width := contentWidth(d.width)
	subagents := flattenSubagents(d.session, d.sort)
	if len(subagents) == 0 {
		return []detailLine{{text: "No subagents", role: detailSecondary}}
	}
	d.columns = subagentColumns(width)
	lines := make([]detailLine, 0, len(subagents))
	for _, item := range subagents {
		session, cost := item.s, item.s.TotalCost()
		p := sessionPresentation{subagent: &item, cost: cost, model: selectedModelLabel(session, cost), steps: session.TotalSteps()}
		row := d.styles.tableLine(d.columns, width, func(c listColumn) (string, lipgloss.Style) {
			return sessionCell(session, p, d.now, c), d.styles.cell(c.kind, session.Agent, cost)
		})
		lines = append(lines, detailLine{key: session.Identity(), text: row.plain, styled: row.styled, nowrap: true, subagent: true, subagentSession: session})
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

func subagentColumns(width int) []listColumn {
	return fitColumns(width, columnSpecs(subagentColumnOrder), []columnLimit{
		{columnAge, 0}, {columnSteps, 0}, {columnTitle, 4}, {columnModel, 9}, {columnModel, 0},
		{columnTitle, 1}, {columnAgent, 1}, {columnCost, 1}, {columnCost, 0}, {columnTitle, 0},
	}, []columnLimit{{columnTitle, width}})
}

var subagentColumnOrder = []listColumnKind{
	columnAgent,
	columnTitle,
	columnModel,
	columnSteps,
	columnCost,
	columnAge,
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
