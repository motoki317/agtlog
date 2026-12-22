package tui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/model"
)

const (
	listProjectWidth   = 8
	listProjectCap     = 18
	listTitleWidth     = 20
	listTitlePreferred = 40
	listModelWidth     = 13
	listAgeWidth       = 4
	listTimeWidth      = 15
	listStepsWidth     = 5
	listSubagentsWidth = 4
	listCostWidth      = 7
	listCursorWidth    = 2
)

var listAgentWidth = func() int {
	width := 6
	for _, definition := range agents.All() {
		width = max(width, ansi.StringWidth(string(definition.Kind)))
	}
	return width
}()

type listColumnKind int

const (
	columnAgent listColumnKind = iota
	columnProject
	columnTitle
	columnModel
	columnAge
	columnSteps
	columnSubagents
	columnCost
	columnGroup
	columnSessions
	columnBar
	columnShare
	columnRead
	columnWrite
	columnInput
	columnOutput
)

type listColumn struct {
	kind         listColumnKind
	title        string
	width        int
	right        bool
	absoluteTime bool
}

var sessionListColumnOrder = []listColumnKind{
	columnAgent,
	columnProject,
	columnTitle,
	columnModel,
	columnAge,
	columnSteps,
	columnSubagents,
	columnCost,
}

type sessionPresentation struct {
	subagent      *flattenedSubagent
	subagentCost  string
	cost          model.Cost
	subagentCount int
	steps         int
	model         modelLabel
}

func newSessionPresentation(session *model.Session) sessionPresentation {
	cost := session.OwnedCost()
	return sessionPresentation{
		cost: cost, subagentCount: subagentCount(session),
		model: selectedModelLabel(session, cost), steps: session.TotalSteps(),
	}
}

type listLayout struct {
	contextHeight, sessionsHeight, rowCapacity int
	pins
}

func (m Model) listLayout() listLayout {
	contextHeight := 3
	if m.filtering {
		contextHeight++
	}
	if m.height < contextHeight+5 {
		contextHeight = 0
	}
	height := panelHeight(m.height) - contextHeight

	available := height - 2
	if contextHeight == 0 && m.filtering && available > 1 {
		available--
	}
	p := pinned(available, topViews[m.tab], true)
	return listLayout{contextHeight, height, available - p.height(), p}
}

func listColumns(width int, absolute ...bool) []listColumn {
	return tableColumns(width, len(absolute) > 0 && absolute[0], sessionListColumnOrder, []columnLimit{
		{columnModel, 0}, {columnSteps, 0}, {columnSubagents, 0}, {columnProject, 0}, {columnAge, 0},
		{columnTitle, 1}, {columnCost, 0}, {columnAgent, 0},
	})
}

type columnLimit struct {
	kind    listColumnKind
	minimum int
}

func tableColumns(width int, absolute bool, order []listColumnKind, shrink []columnLimit) []listColumn {
	return fitColumns(width, columnSpecs(absolute, order), shrink)
}

func columnSpecs(absolute bool, order []listColumnKind) []listColumn {
	specs := [...]listColumn{
		columnAgent:     {title: "AGENT", width: listAgentWidth},
		columnProject:   {title: "PROJECT", width: listProjectWidth},
		columnTitle:     {title: "TITLE", width: listTitleWidth},
		columnModel:     {title: "MODEL", width: listModelWidth},
		columnAge:       {title: "AGE", width: listAgeWidth, right: true},
		columnSteps:     {title: "STEPS", width: listStepsWidth, right: true},
		columnSubagents: {title: "SUBS", width: listSubagentsWidth, right: true},
		columnCost:      {title: "COST", width: listCostWidth, right: true},
	}
	if absolute {
		specs[columnAge] = listColumn{title: "TIME", width: listTimeWidth, right: true, absoluteTime: true}
	}
	columns := make([]listColumn, len(order))
	for i, kind := range order {
		columns[i] = specs[kind]
		columns[i].kind = kind
	}
	return columns
}

func fitColumns(width int, columns []listColumn, shrink []columnLimit) []listColumn {
	if width <= 0 {
		return nil
	}
	for _, limit := range shrink {
		excess := listColumnsWidth(columns) - width
		if excess <= 0 {
			break
		}
		for i, c := range columns {
			if c.kind != limit.kind || c.width <= limit.minimum {
				continue
			}
			if limit.minimum == 0 {
				columns = slices.Delete(columns, i, i+1)
			} else {
				columns[i].width = max(limit.minimum, c.width-excess)
			}
			break
		}
	}
	slack := width - listColumnsWidth(columns)
	for _, growth := range []struct {
		kind listColumnKind
		cap  int
	}{{columnTitle, listTitlePreferred}, {columnBar, 24}, {columnProject, listProjectCap}, {columnTitle, width}} {
		if slack <= 0 {
			break
		}
		for i, c := range columns {
			if c.kind == growth.kind {
				n := max(0, min(slack, growth.cap-c.width))
				columns[i].width += n
				slack -= n
				break
			}
		}
	}
	return columns
}

func listColumnsWidth(columns []listColumn) int {
	total := max(0, len(columns)-1)
	for _, column := range columns {
		total += column.width
	}
	return total
}

func (m Model) visibleListColumns() []listColumn {
	return listColumns(max(0, m.width-2-listCursorWidth), m.absoluteTime)
}

func sessionCellWithPresentation(session *model.Session, presentation sessionPresentation, now time.Time, column listColumn) string {
	switch column.kind {
	case columnAgent:
		return model.TerminalLine(string(session.Agent), 32)
	case columnProject:
		return model.TerminalLine(session.Project, 96)
	case columnTitle:
		if presentation.subagent != nil {
			return subagentTitleCell(*presentation.subagent, column.width)
		}
		return model.TerminalLine(session.Title, 160)
	case columnModel:
		return presentation.model.fit(column.width)
	case columnAge:
		if column.absoluteTime {
			return formatDetailTime(session.UpdatedAt, sessionSpansMultipleDates(session))
		}
		if presentation.subagent != nil && now.IsZero() {
			return ""
		}
		return formatAge(now, session.UpdatedAt)
	case columnSteps:
		return compactCount(int64(presentation.steps), column.width)
	case columnSubagents:
		if presentation.subagentCount == 0 {
			return ""
		}
		return compactCount(int64(presentation.subagentCount), column.width)
	case columnCost:
		if presentation.subagent != nil {
			return presentation.subagentCost
		}
		return formatCostWidth(presentation.cost, column.width)
	default:
		return ""
	}
}

func sessionIdentity(session *model.Session) string {
	return string(session.Agent) + "\x00" + session.Path + "\x00" + session.ID
}

func subagentCount(session *model.Session) int {
	return session.DescendantAgentCount()
}

func shortModels(session *model.Session) string {
	return shortModelsWithCost(session, session.OwnedCost())
}

func shortModelsWithCost(session *model.Session, cost model.Cost) string {
	label := selectedModelLabel(session, cost)
	return label.name + label.markers
}

type modelLabel struct {
	name, markers string
}

func (label modelLabel) fit(width int) string {
	name := model.TerminalLine(label.name, 96)
	return ansi.Truncate(name, max(0, width-ansi.StringWidth(label.markers)), "…") + label.markers
}

func selectedModelLabel(session *model.Session, cost model.Cost) modelLabel {
	if len(session.Models) == 0 {
		return modelLabel{name: "—"}
	}
	selected := session.Models[0]
	if len(session.ModelCosts) > 0 {
		for _, candidate := range session.Models[1:] {
			if session.ModelCosts[candidate] > session.ModelCosts[selected] {
				selected = candidate
			}
		}
	} else {
		tokens := make(map[string]int64)
		for _, usage := range session.Usage {
			tokens[usage.Model] += usage.TotalTokens()
		}
		for _, candidate := range session.Models[1:] {
			if tokens[candidate] > tokens[selected] {
				selected = candidate
			}
		}
	}
	label := modelLabel{name: shortModelName(selected)}
	if len(session.Models) > 1 {
		label.markers = fmt.Sprintf(" +%d", len(session.Models)-1)
	}
	for _, missing := range cost.MissingPricingModels {
		if missing == selected || len(session.Models) == 1 {
			label.markers += "!"
			break
		}
	}
	return label
}

func shortModelName(name string) string {
	name = strings.TrimPrefix(name, "claude-")
	name = strings.TrimSuffix(name, "-sol")
	if strings.HasSuffix(name, "-4-8") {
		name = strings.TrimSuffix(name, "-4-8") + "-4.8"
	}
	return name
}

func formatAge(now, updated time.Time) string {
	if updated.IsZero() {
		return "—"
	}
	age := now.Sub(updated)
	if age < 0 {
		age = 0
	}
	switch {
	case age < time.Minute:
		return "now"
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age.Minutes()))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh", int(age.Hours()))
	case age < 365*24*time.Hour:
		return fmt.Sprintf("%dd", int(age.Hours()/24))
	case age < 10*365*24*time.Hour:
		return fmt.Sprintf("%.1fy", age.Hours()/(24*365))
	default:
		return fmt.Sprintf("%.0fy", age.Hours()/(24*365))
	}
}

func humanTokens(tokens int64) string {
	return compactCount(tokens, 4)
}

func compactCount(value int64, maxWidth int) string {
	if value < 0 {
		value = 0
	}
	exact := strconv.FormatInt(value, 10)
	if len(exact) <= maxWidth {
		return exact
	}
	units := []string{"", "k", "M", "B", "T", "P", "E"}
	divisor := float64(1)
	unit := 0
	for unit+1 < len(units) && float64(value) >= divisor*1_000 {
		divisor *= 1_000
		unit++
	}
	for unit < len(units) {
		scaled := float64(value) / divisor
		for precision := 1; precision >= 0; precision-- {
			if precision == 1 && scaled >= 10 {
				continue
			}
			candidate := fmt.Sprintf("%.*f%s", precision, scaled, units[unit])
			if len(candidate) <= maxWidth {
				return candidate
			}
		}
		unit++
		divisor *= 1_000
	}
	return strings.Repeat("9", max(1, maxWidth))
}

func formatCost(cost model.Cost) string {
	return formatCostWidth(cost, listCostWidth)
}

func formatCostWidth(cost model.Cost, width int) string {
	prefix := "$"
	if cost.Estimated {
		prefix = "~$"
	}
	suffix := ""
	if len(cost.MissingPricingModels) > 0 {
		suffix = "!"
	}
	amountWidth := width - len(prefix) - len(suffix)
	return prefix + compactDollars(cost.USD, amountWidth) + suffix
}

func compactDollars(usd float64, maxWidth int) string {
	if math.IsInf(usd, 1) {
		return "∞"
	}
	usd = normalizedUSD(usd)
	units := []string{"", "k", "M", "B", "T", "P", "E"}
	divisor := float64(1)
	unit := 0
	for unit+1 < len(units) && usd >= divisor*1_000 {
		divisor *= 1_000
		unit++
	}
	for unit < len(units) {
		scaled := usd / divisor
		precision := 0
		if unit == 0 && scaled < 10 {
			precision = 2
		} else if unit > 0 && scaled < 10 {
			precision = 1
		}
		for ; precision >= 0; precision-- {
			candidate := fmt.Sprintf("%.*f%s", precision, scaled, units[unit])
			if len(candidate) <= maxWidth {
				return candidate
			}
		}
		unit++
		divisor *= 1_000
	}
	return strings.Repeat("9", max(1, maxWidth))
}

func (m Model) listView(h *hit) string {
	layout := m.listLayout()
	innerWidth := max(0, m.width-2)
	var context, content []panelLine
	if layout.contextHeight > 0 {
		summary := fitPlain(m.listSummary(), innerWidth, false)
		context = append(context, panelLine{plain: summary})
	}
	if m.filtering {
		line := m.filterInputLine(innerWidth)
		filter := panelLine{plain: line, styled: m.styles.accent.Render(line)}
		if layout.contextHeight > 0 {
			context = append(context, filter)
		} else if layout.sessionsHeight > 3 {
			content = append(content, filter)
		}
	}
	var panels []string
	if len(context) > 0 {
		panels = append(panels, renderPanel("agtlog", "", context, m.width, layout.contextHeight, m.styles))
	}
	nav := panelNav{views: topViews[:], active: m.tab, scroll: m.scroll, pins: layout.pins, jumpTop: "↑ latest · home"}
	switch m.tab {
	case tabSessions:
		if m.sortState.active && !(m.sortState.kind == columnAge && m.sortState.desc) {
			nav.jumpTop = "↑ top · home"
		}
	case tabSessionCosts:
		nav.jumpTop = "↑ top · home"
	default:
		nav.jumpTop = ""
	}
	if m.filtering && layout.sessionsHeight == 3 && layout.contextHeight == 0 {
		nav.views, nav.active = topViews[m.tab:m.tab+1], 0
		nav.jumpTop = ""
		remaining := m.width - 5 - ansi.StringWidth("["+topViews[m.tab].title+"]"+panelSeparator)
		nav.suffix = strings.TrimSpace(m.filterInputLine(remaining))
	} else if m.filter.Value() != "" || m.agent != "" {
		nav.suffix = "filtered"
	}
	var columns []listColumn
	if m.tab == tabSessions {
		columns = m.visibleListColumns()
	} else {
		columns = costColumns(m.width-4, topViews[m.tab], true, m.costs[m.tab])
	}
	content = append(content, nav.pinnedLines(h, layout.contextHeight+1+len(content), innerWidth, columns, m.sortState, m.styles)...)
	rowCapacity := layout.rowCapacity
	if m.discoveryLoading {
		plain := fitPlain(m.discoveryLoadingLabel(), innerWidth, false)
		content = append(content, panelLine{plain: plain, styled: m.styles.muted.Render(plain)})
	} else if m.discoveryErr != nil {
		plain := fitPlain("Session discovery failed.", innerWidth, false)
		content = append(content, panelLine{plain: plain, styled: m.styles.warning.Render(plain)})
		if rowCapacity > 1 {
			plain = fitPlain(model.TerminalLine(m.discoveryErr.Error(), 160), innerWidth, false)
			content = append(content, panelLine{plain: plain, styled: m.styles.warning.Render(plain)})
		}
		if rowCapacity > 2 {
			plain = fitPlain("Press r to retry; press ? for keys.", innerWidth, false)
			content = append(content, panelLine{plain: plain, styled: m.styles.muted.Render(plain)})
		}
	} else if m.count == 0 && len(m.visible) > 0 {
		content = append(content, panelLine{plain: "No model usage."})
	} else {
		for index := m.offset; index < min(m.count, m.offset+m.page); index++ {
			h.bind(1, layout.contextHeight+1+len(content), innerWidth, "row", index)
			if m.tab == tabSessions {
				content = append(content, renderSessionPanelLine(m.visible[index], m.now(), columns, innerWidth, index == m.cursor, m.styles))
			} else {
				g := m.costs[m.tab][index]
				row, cells := costRow(g, columns, m.visibleCost.USD)
				var agent model.AgentKind
				if g.Session != nil {
					agent = g.Session.Agent
				} else if m.tab == tabAgents {
					agent = model.AgentKind(g.Label)
				}
				content = append(content, renderTableLine(row, cells, agent, g.Cost, columns, innerWidth, index == m.cursor, m.styles))
			}
		}
	}
	if !m.discoveryLoading && m.discoveryErr == nil && len(m.visible) == 0 {
		plain := fitPlain("No sessions found.", innerWidth, false)
		content = append(content, panelLine{plain: plain, styled: m.styles.muted.Render(plain)})
		if len(m.sessions) == 0 && rowCapacity > 1 {
			if rowCapacity > 2 {
				var homes []string
				for _, definition := range agents.All() {
					homes = append(homes, "~/"+definition.DefaultHome)
				}
				plain := fitPlain("Default homes: "+strings.Join(homes, ", ")+".", innerWidth, false)
				content = append(content, panelLine{plain: plain, styled: m.styles.muted.Render(plain)})
			}
			plain := fitPlain("Add homes with --<agent>-dir or AGTLOG_<AGENT>_DIRS. Press ? for keys.", innerWidth, false)
			content = append(content, panelLine{plain: plain, styled: m.styles.muted.Render(plain)})
		}
	}
	panels = append(panels, nav.panel(h, layout.contextHeight, m.width, layout.sessionsHeight, content, m.styles))
	return strings.Join(panels, "\n")
}

func (m Model) filterInputLine(width int) string {
	if width <= 0 {
		return ""
	}
	runes := []rune(m.filter.Value())
	// Replace rather than drop, so the filter position, a rune index, still
	// points at the same rune.
	for index, r := range runes {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			runes[index] = ' '
		}
	}
	position := max(0, min(m.filter.Position(), len(runes)))
	before, after := string(runes[:position]), string(runes[position:])
	available := max(0, width-1)
	input := before + "▊" + after
	if ansi.StringWidth(input) <= available {
		return fitPlain("/"+input, width, false)
	}
	cursorColumn := ansi.StringWidth(before)
	start := max(0, cursorColumn-max(0, available-2))
	visible := ansi.Cut(input, start, start+available)
	if start > 0 && available > 0 {
		visible = "…" + ansi.Cut(input, start+1, start+available)
	}
	return fitPlain("/"+visible, width, false)
}

func renderListHeaderLine(columns []listColumn, width int, state sortState, styles styles, h *hit, y int) panelLine {
	markerWidth := min(listCursorWidth, max(0, width))
	marker := strings.Repeat(" ", markerWidth)
	if len(columns) == 0 {
		plain := strings.Repeat(" ", width)
		return panelLine{plain: plain, styled: styles.header.Render(plain)}
	}
	header := tableHeader(columns, state, styles, h, y)
	padding := strings.Repeat(" ", max(0, width-markerWidth-listColumnsWidth(columns)))
	return panelLine{plain: marker + header.plain + padding, styled: styles.header.Render(marker) + header.styled + styles.header.Render(padding)}
}

func tableHeader(columns []listColumn, state sortState, styles styles, h *hit, y int) panelLine {
	plainCells := make([]string, len(columns))
	styledCells := make([]string, len(columns))
	x := 1 + listCursorWidth
	for index, column := range columns {
		h.bind(x, y, column.width, "sort", int(column.kind))
		x += column.width + 1
		cell := renderHeaderCell(column, state, styles)
		plainCells[index] = cell.plain
		styledCells[index] = cell.styled
	}
	return panelLine{
		plain:  strings.Join(plainCells, " "),
		styled: strings.Join(styledCells, styles.header.Render(" ")),
	}
}

func renderHeaderCell(column listColumn, state sortState, styles styles) panelLine {
	if column.width <= 0 {
		return panelLine{}
	}
	plain := ""
	if state.active && state.kind == column.kind {
		titleWidth := column.width - 1
		title := ansi.Truncate(column.title, titleWidth, "")
		if column.right {
			plain = fitPlain(title, titleWidth, true) + sortArrow(state)
		} else {
			plain = fitPlain(title+sortArrow(state), column.width, false)
		}
	} else {
		plain = fitPlain(column.title, column.width, column.right)
	}
	style := styles.header
	return panelLine{plain: plain, styled: style.Render(plain)}
}

func sessionRow(session *model.Session, presentation sessionPresentation, now time.Time, columns []listColumn) (string, []string) {
	return tableRow(columns, func(c listColumn) string { return sessionCellWithPresentation(session, presentation, now, c) })
}

func tableRow(columns []listColumn, value func(listColumn) string) (string, []string) {
	plainCells := make([]string, len(columns))
	for index, column := range columns {
		plainCells[index] = fitPlain(value(column), column.width, column.right)
	}
	return strings.Join(plainCells, " "), plainCells
}

func renderSessionPanelLine(session *model.Session, now time.Time, columns []listColumn, width int, selected bool, styles styles) panelLine {
	presentation := newSessionPresentation(session)
	body, plainCells := sessionRow(session, presentation, now, columns)
	return renderTableLine(body, plainCells, session.Agent, presentation.cost, columns, width, selected, styles)
}

func renderTableLine(body string, plainCells []string, agent model.AgentKind, cost model.Cost, columns []listColumn, width int, selected bool, styles styles) panelLine {
	markerWidth := min(listCursorWidth, max(0, width))
	bodyWidth := width - markerWidth
	marker := fitPlain("  ", markerWidth, false)
	if selected {
		marker = fitPlain("› ", markerWidth, false)
	}
	plainBody := fitPlain(body, bodyWidth, false)
	plainRow := marker + plainBody
	if selected {
		return panelLine{plain: plainRow, styled: styles.selected.Render(plainRow)}
	}
	slack := bodyWidth - listColumnsWidth(columns)
	if slack < 0 {
		return panelLine{plain: plainRow}
	}
	styledCells := make([]string, len(columns))
	for index, column := range columns {
		if (column.kind == columnGroup || column.kind == columnBar) && columns[0].kind == columnGroup && agent != "" {
			styledCells[index] = styles.agentStyle(agent).Render(plainCells[index])
			continue
		}
		styledCells[index] = styleSessionCell(plainCells[index], agent, cost, column, styles)
	}
	padding := strings.Repeat(" ", slack)
	return panelLine{plain: plainRow, styled: styles.row.Render(marker) + strings.Join(styledCells, styles.row.Render(" ")) + styles.row.Render(padding)}
}

func styleSessionCell(cell string, agent model.AgentKind, cost model.Cost, column listColumn, styles styles) string {
	switch column.kind {
	case columnAgent:
		return styles.agentStyle(agent).Render(cell)
	case columnAge, columnSteps:
		return styles.muted.Render(cell)
	case columnBar, columnSubagents:
		return styles.accent.Render(cell)
	case columnCost:
		if cost.Estimated {
			return styles.estimated.Render(cell)
		}
	case columnModel:
		if len(cost.MissingPricingModels) > 0 {
			return styles.warning.Render(cell)
		}
	}
	return styles.row.Render(cell)
}

func (m Model) listSummary() string {
	if m.discoveryLoading {
		state := fmt.Sprintf("Discovering sessions · watching %d roots", m.watchedRootCount())
		if m.styles.mono {
			state += " · theme:mono"
		}
		return state
	}
	totalLabel := formatCost(m.visibleCost)
	if len(m.visibleCost.MissingPricingModels) > 0 {
		totalLabel += " partial"
	}
	state := fmt.Sprintf("%d sessions · %d projects · %s total · watching %d roots", len(m.visible), m.visibleProjects, totalLabel, m.watchedRootCount())
	if query := model.TerminalLine(m.filter.Value(), 24); query != "" && !m.filtering {
		state += " · /" + query
	}
	if m.tab == tabSessions && m.sortState.active {
		state += " · sort:" + sortColumnLabel(m.sortState.kind) + sortArrow(m.sortState)
	}
	if m.agent != "" {
		state += " · agent:" + string(m.agent)
	}
	if m.status != "" {
		state += " · " + m.status
	}
	if m.styles.mono {
		state += " · theme:mono"
	}
	return state
}

func (m Model) discoveryLoadingLabel() string {
	if m.discoveryTotalKnown {
		return fmt.Sprintf("Loading sessions… %d/%d", m.discoveryCompleted, m.discoveryTotal)
	}
	return "Loading sessions…"
}

func (m Model) watchedRootCount() int {
	return m.watchingRoots
}

// panelLine pairs a row's plain text with its styled rendering. A panel uses
// styled only when plain already fills the inner width exactly. Otherwise it
// renders the fitted plain text in the row style.
type panelLine struct {
	plain  string
	styled string
}

type panelLabel struct {
	jump   string
	plain  string
	styled string
}

func renderPanel(title, bottomHint string, content []panelLine, width, height int, styles styles) string {
	return renderPanelWithLabel(panelLabel{plain: title}, panelLabel{plain: bottomHint}, content, width, height, styles, nil, 0)
}

func renderPanelWithLabel(title, bottom panelLabel, content []panelLine, width, height int, styles styles, h *hit, y int) string {
	width, height = max(1, width), max(1, height)
	if width == 1 {
		return strings.TrimSuffix(strings.Repeat("|\n", height), "\n")
	}
	if height == 1 {
		return ansi.Truncate(title.plain, width, "…")
	}
	border := widthSafeBorder(lipgloss.RoundedBorder())
	innerWidth := width - 2
	lines := make([]string, 0, height)
	top := panelRule(border.Top, title, innerWidth, false, styles, h, y)
	lines = append(lines, styles.border.Render(border.TopLeft)+top+styles.border.Render(border.TopRight))
	for index := 0; index < height-2; index++ {
		line := panelLine{}
		if index < len(content) {
			line = content[index]
		}
		fitted := fitPlain(line.plain, innerWidth, false)
		rendered := line.styled
		if rendered == "" || fitted != line.plain {
			rendered = styles.row.Render(fitted)
		}
		lines = append(lines, styles.border.Render(border.Left)+rendered+styles.border.Render(border.Right))
	}
	lines = append(lines, styles.border.Render(border.BottomLeft)+panelRule(border.Bottom, bottom, innerWidth, true, styles, h, y+height-1)+styles.border.Render(border.BottomRight))
	return strings.Join(lines, "\n")
}

func widthSafeBorder(candidate lipgloss.Border) lipgloss.Border {
	glyphs := []string{
		candidate.Top, candidate.Bottom, candidate.Left, candidate.Right,
		candidate.TopLeft, candidate.TopRight, candidate.BottomLeft, candidate.BottomRight,
	}
	for _, glyph := range glyphs {
		if ansi.StringWidth(glyph) != 1 {
			return lipgloss.Border{
				Top: "-", Bottom: "-", Left: "|", Right: "|",
				TopLeft: "+", TopRight: "+", BottomLeft: "+", BottomRight: "+",
				MiddleLeft: "+", MiddleRight: "+", Middle: "+", MiddleTop: "+", MiddleBottom: "+",
			}
		}
	}
	return candidate
}

func panelRule(rule string, label panelLabel, width int, right bool, st styles, h *hit, y int) string {
	if width < 4 {
		return st.border.Render(strings.Repeat(rule, width))
	}
	plain := ansi.Truncate(strings.TrimSpace(model.TerminalText(label.plain)), width-3, "…")
	styled := label.styled
	if plain != label.plain || styled == "" {
		styled = st.title.Render(plain)
	}
	left, end := "", ""
	if plain != "" {
		padded := st.title.Render(" ") + styled + st.title.Render(" ")
		if right {
			end = padded
		} else {
			left = st.border.Render(rule) + padded
		}
	}
	if label.jump != "" {
		button := st.selected.Render(" " + label.jump + " ")
		key := "home"
		if right {
			key = "end"
		}
		end = button + end
		h.bind(1+width-ansi.StringWidth(end), y, ansi.StringWidth(button), key, 0)
	}
	if right && h != nil && h.compact != nil {
		left = st.keyHint.Render(keyBar(h.compact, h, 1, y, width-ansi.StringWidth(end)))
	}
	return left + st.border.Render(strings.Repeat(rule, max(0, width-ansi.StringWidth(left+end)))) + end
}

func fitPlain(value string, width int, right bool) string {
	if width <= 0 {
		return ""
	}
	value = ansi.Truncate(value, width, "…")
	padding := strings.Repeat(" ", max(0, width-ansi.StringWidth(value)))
	if right {
		return padding + value
	}
	return value + padding
}
