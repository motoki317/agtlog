package tui

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/motoki317/agtlog/internal/model"
)

// dimensions names what CostTree can split by, in its nesting order.
var dimensions = []struct {
	by   model.Dimensions
	name string
}{
	{model.ByMonth, "month"}, {model.ByDay, "day"}, {model.ByAgent, "agent"},
	{model.ByActivity, "own/subagents"}, {model.BySession, "session"}, {model.ByModel, "model"},
}

const (
	topDimensions    = model.ByMonth | model.ByDay | model.ByAgent | model.BySession | model.ByModel
	detailDimensions = model.ByMonth | model.ByDay | model.ByActivity | model.ByModel
	dateDimensions   = model.ByMonth | model.ByDay
)

func (s styles) dimensions(view *viewState, offered model.Dimensions) controlRow {
	const label = "group by"
	row := pinned(control{text: label, styled: s.muted.Render(label)})
	for _, dimension := range dimensions {
		if offered&dimension.by != 0 {
			row = append(row, s.checkbox(dimension.name, view.by&dimension.by != 0, func(m *Model) {
				if dimension.by&dateDimensions != 0 { // A day already names its month.
					view.by &^= dateDimensions &^ dimension.by
				}
				view.by ^= dimension.by
				view.groups = newFolds(true) // The keys name rows of the old outline.
				m.rebuild()
				view.place(0)
			}))
		}
	}
	return row
}

// costRow is a cost group that no folded group hides.
type costRow struct {
	model.CostGroup
	fold  foldMark
	group float64 // The cost of the group that it is in.
}

type costTable struct {
	by        model.Dimensions
	label     int     // Counts hidden rows too, so that a fold moves no column.
	costliest float64 // Of the top-level groups.
	rows      []costRow
}

func newCostTable(roots []*model.Session, by model.Dimensions, folds folds) costTable {
	table := costTable{by: by}
	groups := model.CostTree(roots, by, time.Local)
	var path []float64
	hidden := math.MaxInt
	for i, g := range groups {
		table.label = max(table.label, 2*g.Level+cells.StringWidth(costLabel(g)))
		if g.Level == 1 {
			table.costliest = max(table.costliest, g.Cost.USD)
		}
		if g.Level >= hidden {
			continue
		}
		hidden = math.MaxInt
		path = append(path[:g.Level], g.Cost.USD)
		parent := g.Level > 0 && i+1 < len(groups) && groups[i+1].Level > g.Level
		row := costRow{g, folds.mark(g.Key, parent), path[max(0, g.Level-1)]}
		if parent && !row.fold.expanded {
			hidden = g.Level + 1
		}
		table.rows = append(table.rows, row)
	}
	return table
}

func (t costTable) columns(width int, top bool) []listColumn {
	var names []string
	for _, dimension := range dimensions {
		if t.by&dimension.by != 0 {
			names = append(names, strings.ToUpper(dimension.name))
		}
	}
	heading := strings.Join(names, " › ")
	share := listColumn{kind: columnShare, title: "SHARE", width: 5, right: true}
	if len(names) > 1 {
		share.title, share.width = "OF GROUP", 8
	}
	label := max(t.label, cells.StringWidth(heading))
	columns := []listColumn{
		{kind: columnGroup, title: heading, width: min(label, 40)},
		{kind: columnCost, title: "COST", width: listCostWidth, right: true},
		{kind: columnBar, width: 7},
		share,
	}
	if top {
		columns = append(columns, listColumn{kind: columnSessions, title: "SESSIONS", width: 8, right: true})
	}
	columns = append(columns,
		listColumn{kind: columnRead, title: "CACHE R", width: 7, right: true},
		listColumn{kind: columnWrite, title: "CACHE W", width: 7, right: true},
		listColumn{kind: columnInput, title: "INPUT", width: 5, right: true},
		listColumn{kind: columnOutput, title: "OUTPUT", width: 6, right: true})
	return fitColumns(width, columns, []columnLimit{
		{columnSessions, dropped}, {columnGroup, 27 + 2*len(names)}, {columnRead, dropped}, {columnWrite, dropped}, {columnInput, dropped},
		{columnOutput, dropped}, {columnBar, dropped}, {columnGroup, 12}, {columnShare, dropped}, {columnGroup, 1},
	}, []columnLimit{
		{columnGroup, min(label, 40)}, {columnBar, 12}, {columnGroup, min(label, 60)}, {columnBar, 24}, {columnGroup, label},
	})
}

func costLabel(g model.CostGroup) string {
	if g.Dimension == model.BySession {
		return sessionLabel(g.Session)
	}
	return displayModelName(g.Label)
}

// mark puts the marker into the indentation, which gives way to the name in a
// narrow column.
func (r costRow) mark(columns []listColumn) foldMark {
	mark := r.fold
	mark.cell = min(2*r.Level, columns[0].width/2&^1) - 2
	return mark
}

func (s styles) costLine(t costTable, columns []listColumn, width, index int) panelLine {
	row := t.rows[index]
	name, bar := s.row, s.muted
	if row.Agent != "" {
		bar = s.agentStyle(row.Agent)
		if row.Dimension&(model.ByAgent|model.ByModel) != 0 {
			name = bar
		}
	}
	return s.tableLine(columns, width, func(c listColumn) (string, lipgloss.Style) {
		switch c.kind {
		case columnGroup:
			indent, label := "", costLabel(row.CostGroup)
			if mark := row.mark(columns); mark.cell >= 0 {
				indent = strings.Repeat(" ", mark.cell) + mark.glyph() + " "
			}
			if row.Dimension == model.ByModel {
				label = cutMiddle(label, c.width-cells.StringWidth(indent))
			}
			return indent + label, name
		case columnCost:
			return formatCostWidth(row.Cost, c.width), s.cell(c.kind, row.Agent, row.Cost)
		case columnBar:
			if row.Level == 0 {
				return "", s.row
			}
			units := int(math.Round(part(row.Cost.USD, t.costliest) * float64(c.width*8)))
			cells := strings.Repeat("█", units/8)
			if fraction := units % 8; fraction != 0 {
				cells += string([]rune(" ▏▎▍▌▋▊▉")[fraction])
			}
			return cells, bar
		case columnShare:
			if row.group <= 0 || row.Cost.USD == 0 && len(row.Cost.MissingPricingModels) > 0 {
				return "—", s.row
			}
			share := part(row.Cost.USD, row.group)
			percent := fmt.Sprintf("%.0f%%", share*100)
			if share > 0 && percent == "0%" {
				return "<1%", s.row
			}
			return percent, s.row
		case columnSessions:
			if row.Session != nil {
				return "", s.row
			}
			return compactCount(int64(row.Sessions), c.width), s.row
		case columnRead:
			return humanTokens(row.Usage.CacheReadTokens), s.row
		case columnWrite:
			return humanTokens(row.Usage.CacheWriteTokens()), s.row
		case columnInput:
			return humanTokens(row.Usage.InputTokens), s.row
		case columnOutput:
			return humanTokens(row.Usage.OutputTokens), s.row
		}
		return "", s.row
	})
}

func part(usd, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return min(1, normalizedUSD(usd/whole))
}

// cutMiddle keeps both ends of a name, because related models differ in either.
func cutMiddle(name string, width int) string {
	n := cells.StringWidth(name)
	if n <= width || width < 3 {
		return name
	}
	half := (width - 1) / 2
	return truncate(name, half, "") + "…" + cells.TruncateLeft(name, n-(width-1-half), "")
}

func (d *detailState) costLines() []detailLine {
	width := contentWidth(d.width)
	table := newCostTable([]*model.Session{d.session}, d.by, d.groups)
	d.columns = table.columns(width, false)
	var lines []detailLine
	var rateOf map[string]model.ModelRates
	if d.by == model.ByModel {
		rateOf = d.session.ModelRates()
	}
	for i, row := range table.rows {
		table.rows[i].Agent = d.session.Agent
		text := d.styles.costLine(table, d.columns, width, i)
		lines = append(lines, detailLine{key: row.Key, text: text.plain, styled: text.styled, nowrap: true, fold: row.mark(d.columns)})
		if rateOf != nil && row.Dimension == model.ByModel {
			lines = append(lines, rateLines(row.CostGroup, rateOf[row.Label])...)
		}
	}
	terms, amount := 0, 0
	for _, line := range lines {
		if line.label != "" {
			terms = max(terms, cells.StringWidth(line.text))
			amount = max(amount, cells.StringWidth(line.label))
		}
	}
	terms = min(terms, max(0, width-amount-3))
	for i, line := range lines {
		if line.label != "" {
			lines[i].text = fmt.Sprintf("%-*s ≈ %*s", terms, line.text, amount, line.label)
		}
	}
	lines = append(lines, attributionLines(d.session)...)
	if len(table.rows[0].Cost.EstimatedRates) > 0 {
		lines = append(lines, attributionLine("estimate", "~ means the applied rate is not the logged model's own published rate.", detailSecondary))
	}
	return lines
}

func attributionLines(session *model.Session) []detailLine {
	var lines []detailLine
	var count int
	var usd float64
	var owners []model.DuplicateOwner
	for node := range session.Tree() {
		count += node.DuplicatedCount
		usd += node.DuplicatedUSD
		owners = append(owners, node.DuplicatedOwners...)
	}
	if count > 0 {
		gross := session.TotalCost()
		lines = append(lines,
			attributionLine("owned", infoCostLine("owned", session.OwnedCost()), detailRow),
			attributionLine("gross", infoCostLine("gross", gross), detailRow),
			attributionLine("replayed", fmt.Sprintf("replayed total: %s, %s", formatReplayedCost(usd, gross.Estimated), plural(count, "request")), detailRow),
		)
		for _, owner := range owners {
			lines = append(lines, attributionLine("owner:"+owner.SessionID, fmt.Sprintf("  replayed %s, %s, from %s",
				formatReplayedCost(owner.USD, gross.Estimated), plural(owner.Count, "request"), duplicateOwnerLabel(owner)), detailRow))
		}
		lines = append(lines, attributionLine("tokens", "gross tokens: "+formatTokenFlow(sessionFlowUsage(session)), detailRow))
	}
	var unattributedModels []string
	unattributedUsage := make(map[string]model.Usage)
	unattributedUSD := make(map[string]float64)
	for _, request := range session.Requests {
		if request.Offset >= 0 {
			continue
		}
		name := request.Usage.Model
		if _, exists := unattributedUsage[name]; !exists {
			unattributedModels = append(unattributedModels, name)
		}
		unattributedUsage[name] = unattributedUsage[name].Add(request.Usage)
		unattributedUSD[name] += request.USD
	}
	if len(unattributedModels) > 0 {
		missing, estimatedRates := modelCostMarkers(session.Cost)
		for _, name := range unattributedModels {
			_, estimated := estimatedRates[name]
			cost := model.Cost{USD: unattributedUSD[name], Estimated: estimated || missing[name]}
			if missing[name] {
				cost.MissingPricingModels = []string{name}
			}
			lines = append(lines, attributionLine("unattributed:"+name, fmt.Sprintf("unattributed: %s · %s · %s",
				displayModelName(name), formatTokenFlow(unattributedUsage[name]), formatCost(cost)), detailRow))
		}
		lines = append(lines, attributionLine("explanation", "Codex's cumulative total did not reconcile with per-request usage for that span, so its usage rows carry no cost.", detailSecondary))
	}
	return lines
}

func infoCostLine(label string, cost model.Cost) string {
	line := label + ": " + formatCost(cost)
	if len(cost.MissingPricingModels) == 0 {
		return line
	}
	missing := append([]string(nil), cost.MissingPricingModels...)
	sort.Strings(missing)
	for index := range missing {
		missing[index] = displayModelName(missing[index])
	}
	return line + " · missing pricing: " + strings.Join(missing, ", ")
}

func formatReplayedCost(usd float64, estimated bool) string {
	return "−" + formatCost(model.Cost{USD: usd, Estimated: estimated})
}

func duplicateOwnerLabel(owner model.DuplicateOwner) string {
	title := model.TerminalLine(owner.Title, 160)
	id := model.TerminalLine(owner.SessionID, 96)
	if title == "" {
		if id != "" {
			return id
		}
		return "unknown session"
	}
	if id == "" || id == title {
		return title
	}
	return title + " (" + id + ")"
}

func attributionLine(key, text string, role detailRole) detailLine {
	return detailLine{key: key, text: model.TerminalText(text), hang: noteIndent, role: role}
}

func sessionFlowUsage(session *model.Session) model.Usage {
	var total model.Usage
	for _, request := range session.Requests {
		total = total.Add(request.Usage.WithUncachedInput())
	}
	for _, child := range session.Subagents {
		total = total.Add(sessionFlowUsage(child))
	}
	return total
}

func rateLines(g model.CostGroup, rates model.ModelRates) []detailLine {
	usage, modelUSD := g.Usage, g.Cost.USD
	if r := rates.Replayed; r != nil {
		usage = usage.Add(r.Usage)
		modelUSD += r.USD
	}
	breakdown := rates.Breakdown
	priced := len(g.Cost.MissingPricingModels) == 0 && validCostBreakdown(breakdown)
	modelEstimated := g.Cost.Estimated
	var lines []detailLine
	add := func(text, amount string) {
		lines = append(lines, detailLine{text: "  " + text, hang: 2 + noteIndent, label: amount, role: detailSecondary})
	}
	for _, rate := range g.Cost.EstimatedRates {
		add("  priced as "+displayModelName(rate.PricingModel), "")
	}
	groups := costRateGroups(breakdown)
	groupTokens := []int64{usage.CacheReadTokens, usage.CacheWriteTokens(), usage.InputTokens, usage.OutputTokens}
	if priced {
		for index, group := range groups {
			if group.buckets.TotalTokens() != groupTokens[index] {
				priced = false
				break
			}
		}
	}
	if priced {
		groups, _ = formatCostRateGroups(groups)
	}
	for index, group := range groups {
		tokens := groupTokens[index]
		if tokens <= 0 {
			continue
		}
		if !priced {
			add(fmt.Sprintf("  %-12s %s · price unavailable", group.label, humanTokens(tokens)), "")
			continue
		}
		groupCost := model.Cost{USD: group.buckets.Cost(), Estimated: modelEstimated}
		add(fmt.Sprintf("  %-12s %s", group.label, group.terms), formatCost(groupCost))
	}
	if priced && math.Abs(modelUSD-breakdown.Total()) > 1e-9 {
		label := "model cost"
		if rates.Logged {
			label = "logged cost"
		}
		add("  "+label, formatCost(model.Cost{USD: modelUSD, Estimated: modelEstimated}))
	}
	if r := rates.Replayed; r != nil {
		add(fmt.Sprintf("  %-12s %s", "replayed", formatTokenFlow(r.Usage)), formatReplayedCost(r.USD, modelEstimated))
	}
	return lines
}
