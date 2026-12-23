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
	case m.discoveryLoading:
		progress := ""
		if m.discoveryTotalKnown {
			progress = fmt.Sprintf(" %d/%d", m.discoveryCompleted, m.discoveryTotal)
		}
		add(detailSecondary, "Loading sessions…"+progress)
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

func (m *Model) overviewLines() []detailLine {
	projects := make(map[string]bool)
	for _, s := range m.visible {
		projects[s.Project] = true
	}
	live := "off"
	if m.watchingRoots > 0 {
		live = "on, watching " + plural(m.watchingRoots, "folder")
	}
	return fieldLines(
		[]field{
			{label: "Sessions", value: strconv.Itoa(len(m.visible))},
			{label: "Projects", value: strconv.Itoa(len(projects))},
			{label: "Total cost", value: totalCost(m.costs.rows[0].Cost)},
		},
		[]field{{label: "Live updates", value: live}},
	)
}

func (d *detailState) overviewLines() []detailLine {
	s := d.session
	updated := formatDate(s.UpdatedAt)
	if age := formatAge(d.now, s.UpdatedAt); age == "now" {
		updated += ", just now"
	} else if updated != "" {
		updated += ", " + age + " ago"
	}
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
		[]field{{label: "Started", value: formatDate(s.StartedAt)}, {label: "Updated", value: updated}},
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

func formatDate(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Local().Format("2006-01-02 15:04")
}

func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}
