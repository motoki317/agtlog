package tui

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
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
)

func (s styles) dimensions(view *viewState, offered model.Dimensions) controlRow {
	row := pinned(s.label("group by"))
	for _, dimension := range dimensions {
		if offered&dimension.by != 0 {
			row = append(row, s.checkbox(dimension.name, view.by&dimension.by != 0, func(m *Model) {
				view.by ^= dimension.by
				m.rebuild()
			}))
		}
	}
	return row
}

func costColumns(width int, by model.Dimensions, top bool, rows []model.CostGroup) []listColumn {
	var names []string
	for _, dimension := range dimensions {
		if by&dimension.by != 0 {
			names = append(names, strings.ToUpper(dimension.name))
		}
	}
	heading := strings.Join(names, " › ")
	label := ansi.StringWidth(heading)
	for _, row := range rows {
		label = max(label, 2*row.Level+ansi.StringWidth(costLabel(row)))
	}
	columns := []listColumn{
		{kind: columnGroup, title: heading, width: min(label, 40)},
		{kind: columnBar, width: 7},
		{kind: columnShare, title: "SHARE", width: 5, right: true},
		{kind: columnCost, title: "COST", width: listCostWidth, right: true},
	}
	if top {
		columns = append(columns, listColumn{kind: columnSessions, title: "SESSIONS", width: 8, right: true})
	}
	columns = append(columns,
		listColumn{kind: columnRead, title: "CACHE R", width: 7, right: true},
		listColumn{kind: columnWrite, title: "CACHE W", width: 7, right: true},
		listColumn{kind: columnInput, title: "INPUT", width: 5, right: true},
		listColumn{kind: columnOutput, title: "OUTPUT", width: 6, right: true})
	return fitColumns(width, columns, []columnLimit{{columnSessions, 0}, {columnBar, 0},
		{columnGroup, 28}, {columnRead, 0}, {columnWrite, 0}, {columnInput, 0}, {columnOutput, 0},
		{columnGroup, 1}, {columnShare, 4}})
}

func costLabel(g model.CostGroup) string {
	if g.Dimension == model.BySession {
		return sessionLabel(g.Session)
	}
	return displayModelName(g.Label)
}

func (s styles) costLine(columns []listColumn, width int, g model.CostGroup, total float64) panelLine {
	share := 0.0
	if total > 0 {
		share = min(1, normalizedUSD(g.Cost.USD/total))
	}
	return s.tableLine(columns, width, g.Agent, g.Cost, func(c listColumn) string {
		switch c.kind {
		case columnGroup:
			indent := min(2*g.Level, c.width/2)
			return strings.Repeat(" ", indent) + cutMiddle(costLabel(g), c.width-indent)
		case columnBar:
			units := int(math.Round(share * float64(c.width*8)))
			bar := strings.Repeat("█", units/8)
			if fraction := units % 8; fraction != 0 {
				bar += string([]rune(" ▏▎▍▌▋▊▉")[fraction])
			}
			return bar
		case columnShare:
			if total <= 0 || g.Cost.USD == 0 && len(g.Cost.MissingPricingModels) > 0 {
				return "—"
			}
			percent := fmt.Sprintf("%.0f%%", share*100)
			if share > 0 && percent == "0%" {
				return "<1%"
			}
			return percent
		case columnCost:
			return formatCostWidth(g.Cost, c.width)
		case columnSessions:
			return compactCount(int64(g.Sessions), c.width)
		case columnRead:
			return humanTokens(g.Usage.CacheReadTokens)
		case columnWrite:
			return humanTokens(g.Usage.CacheWriteTokens())
		case columnInput:
			return humanTokens(g.Usage.InputTokens)
		case columnOutput:
			return humanTokens(g.Usage.OutputTokens)
		}
		return ""
	})
}

// cutMiddle keeps both ends of a name, because related models differ in either.
func cutMiddle(name string, width int) string {
	n := ansi.StringWidth(name)
	if n <= width || width < 3 {
		return name
	}
	half := (width - 1) / 2
	return ansi.Cut(name, 0, half) + "…" + ansi.Cut(name, n-(width-1-half), n)
}

func (d *detailState) costLines() []detailLine {
	width := contentWidth(d.width)
	groups := model.CostTree([]*model.Session{d.session}, d.by, time.Local)
	total := groups[0].Cost
	d.columns = costColumns(width, d.by, false, groups)
	var lines []detailLine
	var rateOf map[string]model.ModelRates
	if d.by == model.ByModel {
		rateOf = d.session.ModelRates()
	}
	for _, g := range groups {
		row := d.styles.costLine(d.columns, width, g, total.USD)
		lines = append(lines, detailLine{key: g.Key, text: row.plain, styled: row.styled, nowrap: true})
		if rateOf != nil && g.Dimension == model.ByModel {
			lines = append(lines, rateLines(g, rateOf[g.Label])...)
		}
	}
	terms, amount := 0, 0
	for _, line := range lines {
		if line.label != "" {
			terms = max(terms, ansi.StringWidth(line.text))
			amount = max(amount, ansi.StringWidth(line.label))
		}
	}
	terms = min(terms, max(0, width-amount-3))
	for i, line := range lines {
		if line.label != "" {
			lines[i].text = fmt.Sprintf("%-*s ≈ %*s", terms, line.text, amount, line.label)
		}
	}
	lines = append(lines, attributionLines(d.session)...)
	if len(total.EstimatedRates) > 0 {
		lines = append(lines, attributionLine("estimate", "~ means the applied rate is not the logged model's own published rate.", detailSecondary))
	}
	return lines
}

func attributionLines(session *model.Session) []detailLine {
	var lines []detailLine
	if session.DuplicatedCount > 0 {
		lines = append(lines,
			attributionLine("owned", infoCostLine("owned", session.OwnedCost()), detailRow),
			attributionLine("gross", infoCostLine("gross", session.TotalCost()), detailRow),
			attributionLine("replayed", fmt.Sprintf("replayed total: %s, %s", formatReplayedCost(session.DuplicatedUSD, session.Cost.Estimated), plural(session.DuplicatedCount, "request")), detailRow),
		)
		for _, owner := range session.DuplicatedOwners {
			lines = append(lines, attributionLine("owner:"+owner.SessionID, fmt.Sprintf("  replayed %s, %s, from %s",
				formatReplayedCost(owner.USD, session.Cost.Estimated), plural(owner.Count, "request"), duplicateOwnerLabel(owner)), detailRow))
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
	for _, usage := range session.Usage {
		total = total.Add(usage.WithUncachedInput())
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
