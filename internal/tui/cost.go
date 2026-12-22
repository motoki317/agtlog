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

func costColumns(width int, view viewSpec, top bool, groups []model.CostGroup) []listColumn {
	var cols []listColumn
	if view.dimension == "session" {
		cols = columnSpecs(false, sessionListColumnOrder[:3])
	} else {
		label := strings.ToUpper(view.dimension)
		if !top && view.dimension != "model" {
			label = "ACTIVITY"
		}
		n := len(label)
		for _, g := range groups {
			n = max(n, ansi.StringWidth(displayModelName(g.Label)))
		}
		cols = []listColumn{{kind: columnGroup, title: label, width: n}}
	}
	cols = append(cols,
		listColumn{kind: columnBar, width: 7},
		listColumn{kind: columnShare, title: "SHARE", width: 5, right: true},
		listColumn{kind: columnCost, title: "COST", width: listCostWidth, right: true})
	if top && view.dimension != "session" {
		cols = append(cols, listColumn{kind: columnSessions, title: "SESSIONS", width: 8, right: true})
	} else if view.dimension != "model" {
		cols = append(cols, listColumn{kind: columnSteps, title: "STEPS", width: listStepsWidth, right: true})
	}
	cols = append(cols,
		listColumn{kind: columnRead, title: "CACHE R", width: 7, right: true},
		listColumn{kind: columnWrite, title: "CACHE W", width: 7, right: true},
		listColumn{kind: columnInput, title: "INPUT", width: 5, right: true},
		listColumn{kind: columnOutput, title: "OUTPUT", width: 6, right: true})
	return fitColumns(width, cols, []columnLimit{{columnSessions, 0}, {columnSteps, 0}, {columnProject, 0}, {columnBar, 0},
		{columnGroup, 28}, {columnRead, 0}, {columnWrite, 0}, {columnInput, 0}, {columnOutput, 0},
		{columnGroup, 1}, {columnTitle, 1}, {columnAgent, 0}, {columnShare, 4}})
}

func costRow(g model.CostGroup, columns []listColumn, total float64) (string, []string) {
	share := 0.0
	if total > 0 {
		share = min(1, normalizedUSD(g.Cost.USD/total))
	}
	return tableRow(columns, func(c listColumn) string {
		switch c.kind {
		case columnAgent, columnProject, columnTitle:
			return sessionCellWithPresentation(g.Session, sessionPresentation{}, time.Time{}, c)
		case columnGroup:
			name := displayModelName(g.Label)
			if n := ansi.StringWidth(name); n > c.width && c.width >= 3 {
				half := (c.width - 1) / 2
				return ansi.Cut(name, 0, half) + "…" + ansi.Cut(name, n-(c.width-1-half), n)
			}
			return name
		case columnBar:
			units := int(math.Round(share * float64(c.width*8)))
			full := units / 8
			bar := strings.Repeat("█", full)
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
		case columnSteps:
			return compactCount(int64(g.Steps), c.width)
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

func (d *detailState) updateCosts() {
	d.costs = d.session.TreeCosts()
	d.total = d.session.OwnedCost()
	d.splitCosts = "own " + formatCost(d.session.OwnedSelfCost()) + headerFieldSep + "subagents " + formatCost(d.session.OwnedDescendantCost())
}

func (d *detailState) costLines() []detailLine {
	groups := d.costs.ByModel
	if d.tab == tabActivity {
		groups = d.costs.Activity
	}
	columns := costColumns(d.width-4, detailViews[d.tab], false, groups)
	d.costColumns = columns
	if len(groups) == 0 {
		return []detailLine{{text: "No model usage.", role: detailSecondary}}
	}
	var lines []detailLine
	for _, g := range groups {
		row, cells := costRow(g, columns, d.total.USD)
		line := detailLine{key: "group:" + g.Label, text: row, nowrap: true}
		for i, c := range columns {
			if c.kind == columnBar {
				line.label = strings.TrimSpace(cells[i])
			}
		}
		lines = append(lines, line)
		if d.tab == tabModelCosts {
			lines = append(lines, rateLines(g)...)
		}
	}
	if d.tab == tabModelCosts {
		terms, amount := 0, 0
		for _, line := range lines {
			if line.role == detailSecondary && line.label != "" {
				terms = max(terms, ansi.StringWidth(line.text))
				amount = max(amount, ansi.StringWidth(line.label))
			}
		}
		terms = min(terms, max(0, d.width-4-amount-3))
		for i := range lines {
			line := &lines[i]
			if line.role == detailSecondary && line.label != "" {
				line.text = fmt.Sprintf("%-*s ≈ %*s", terms, line.text, amount, line.label)
			}
		}
	}
	if d.tab == tabActivity {
		lines = append(lines, attributionLines(d.session)...)
	} else if len(d.total.EstimatedRates) > 0 {
		lines = append(lines, detailLine{key: "estimate", text: "~ means the applied rate is not the logged model's own published rate.", role: detailSecondary})
	}
	return lines
}

func attributionLines(session *model.Session) []detailLine {
	var lines []detailLine
	if session.DuplicatedCount > 0 {
		lines = append(lines,
			attributionLine("owned", infoCostLine("owned", session.OwnedCost()), detailRow),
			attributionLine("gross", infoCostLine("gross", session.TotalCost()), detailRow),
			attributionLine("replayed", fmt.Sprintf("replayed total: %s, %s", formatReplayedCost(session.DuplicatedUSD, session.Cost.Estimated), requestCount(session.DuplicatedCount)), detailRow),
		)
		for _, owner := range session.DuplicatedOwners {
			lines = append(lines, attributionLine("owner:"+owner.SessionID, fmt.Sprintf("  replayed %s, %s, from %s",
				formatReplayedCost(owner.USD, session.Cost.Estimated), requestCount(owner.Count), duplicateOwnerLabel(owner)), detailRow))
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

func requestCount(count int) string {
	if count == 1 {
		return "1 request"
	}
	return fmt.Sprintf("%d requests", count)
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
	return detailLine{key: key, text: model.TerminalText(text), role: role}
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

func rateLines(g model.CostGroup) []detailLine {
	usage, modelUSD := g.Usage, g.Cost.USD
	if r := g.Replayed; r != nil {
		usage = usage.Add(r.Usage)
		modelUSD += r.USD
	}
	breakdown := g.Breakdown
	priced := len(g.Cost.MissingPricingModels) == 0 && validCostBreakdown(breakdown)
	modelEstimated := g.Cost.Estimated
	var lines []detailLine
	add := func(text, amount string) {
		lines = append(lines, detailLine{text: text, label: amount, role: detailSecondary})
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
		if g.Logged {
			label = "logged cost"
		}
		add("  "+label, formatCost(model.Cost{USD: modelUSD, Estimated: modelEstimated}))
	}
	if r := g.Replayed; r != nil {
		add(fmt.Sprintf("  %-12s %s", "replayed", formatTokenFlow(r.Usage)), formatReplayedCost(r.USD, modelEstimated))
	}
	return lines
}
