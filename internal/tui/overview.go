package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/model"
)

// textRows is the content of the top screen when it is not a list.
func (m *Model) textRows() []renderedRow {
	var lines []detailLine
	add := func(role detailRole, text string) {
		lines = append(lines, detailLine{text: text, hang: noteIndent, role: role})
	}
	switch {
	case m.discoveryLoading && len(m.sessions) == 0:
		add(detailSecondary, "Loading sessions…")
	case m.discoveryLoading && len(m.visible) == 0:
		add(detailSecondary, "No sessions match yet.")
	case m.discoveryErr != nil:
		add(detailWarning, "Session discovery failed.")
		add(detailWarning, model.TerminalLine(m.discoveryErr.Error(), 160))
		add(detailSecondary, "Use ↻ refresh to try again.")
	case len(m.sessions) == 0:
		var homes []string
		for _, definition := range agents.All() {
			homes = append(homes, "~/"+definition.DefaultHome)
		}
		add(detailSecondary, "No sessions found.")
		add(detailSecondary, "Default homes: "+strings.Join(homes, ", ")+".")
		add(detailSecondary, "Add homes with --<agent>-dir or AGTLOG_<AGENT>_DIRS.")
	case len(m.visible) == 0:
		add(detailSecondary, "No sessions match.")
	case m.tab == topOverview:
		lines = m.overviewLines()
	default:
		return nil
	}
	return layoutLines(lines, contentWidth(m.width))
}

// partialSuffix keeps a total from looking final while logs load.
const partialSuffix = " so far"

// loadingLine is short enough for its count to show in a narrow terminal.
func (m *Model) loadingLine() string {
	if !m.discoveryTotalKnown {
		return "loading…"
	}
	const cells = 12
	filled := cells * m.discoveryCompleted / max(1, m.discoveryTotal)
	return fmt.Sprintf("loading %d/%d logs %s%s", m.discoveryCompleted, m.discoveryTotal,
		strings.Repeat("█", filled), strings.Repeat("░", cells-filled))
}

func (m *Model) overviewLines() []detailLine {
	projects := make(map[string]bool)
	for _, s := range m.visible {
		projects[s.Project] = true
	}
	soFar := ""
	if m.discoveryLoading {
		soFar = partialSuffix
	}
	live := "off"
	if m.watchingRoots > 0 {
		live = "on, watching " + plural(m.watchingRoots, "folder")
	}
	return fieldLines(
		[]field{
			{label: "Sessions", value: strconv.Itoa(len(m.visible)) + soFar},
			{label: "Projects", value: strconv.Itoa(len(projects)) + soFar},
			{label: "Total cost", value: totalCost(m.costs.rows[0].Cost) + soFar},
		},
		[]field{{label: "Live updates", value: live}},
	)
}

func (d *detailState) overviewLines() []detailLine {
	s := d.session
	costs := model.CostTree([]*model.Session{s}, model.ByModel, time.Local)
	return fieldLines(
		[]field{{label: "Title", value: firstLine(s.Title)}},
		[]field{
			{label: "Agent", value: string(s.Agent), agent: s.Agent},
			{label: "Models", value: detailModels(s, costs[1:])},
			{label: "Project", value: s.Project},
			{label: "Folder", value: s.CWD},
			{label: "Branch", value: s.GitBranch},
		},
		[]field{
			{label: "Started", value: formatTimeAndAge(d.now, s.StartedAt)},
			{label: "Updated", value: formatTimeAndAge(d.now, s.UpdatedAt)},
			{label: "Duration", value: formatSpan(s.StartedAt, s.UpdatedAt)},
		},
		[]field{{label: "Total cost", value: totalCost(costs[0].Cost)}},
	)
}

func totalCost(cost model.Cost) string {
	total := formatCost(cost)
	if missing := len(cost.MissingPricingModels); missing > 0 {
		total += " (partial: no price for " + plural(missing, "model") + ")"
	}
	return total
}

func formatTimeAndAge(now, at time.Time) string {
	if at.IsZero() {
		return ""
	}
	age := "just now"
	if since := formatAge(now, at); since != "now" {
		age = since + " ago"
	}
	return at.Local().Format("2006-01-02 15:04") + ", " + age
}

func formatSpan(from, to time.Time) string {
	if from.IsZero() || to.IsZero() {
		return ""
	}
	seconds := int(max(0, to.Sub(from)).Seconds())
	minutes, hours, days := seconds/60, seconds/3600, seconds/(24*3600)
	switch {
	case minutes == 0:
		return fmt.Sprintf("%ds", seconds)
	case hours == 0:
		return fmt.Sprintf("%dm", minutes)
	case days == 0:
		return strings.TrimSuffix(fmt.Sprintf("%dh %dm", hours, minutes%60), " 0m")
	default:
		return strings.TrimSuffix(fmt.Sprintf("%dd %dh", days, hours%24), " 0h")
	}
}

func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}
