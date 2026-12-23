package tui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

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
	listStepsWidth     = 5
	listSubagentsWidth = 4
	listCostWidth      = 7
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
	kind  listColumnKind
	title string
	width int
	right bool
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

func listColumns(width int) []listColumn {
	return fitColumns(width, columnSpecs(sessionListColumnOrder), []columnLimit{
		{columnModel, 0}, {columnSteps, 0}, {columnSubagents, 0}, {columnProject, 0}, {columnAge, 0},
		{columnTitle, 1}, {columnCost, 0}, {columnAgent, 0},
	})
}

type columnLimit struct {
	kind    listColumnKind
	minimum int
}

func columnSpecs(order []listColumnKind) []listColumn {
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

func sessionCell(session *model.Session, presentation sessionPresentation, now time.Time, column listColumn) string {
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
		return formatAge(now, session.UpdatedAt)
	case columnSteps:
		return compactCount(int64(presentation.steps), column.width)
	case columnSubagents:
		if presentation.subagentCount == 0 {
			return ""
		}
		return compactCount(int64(presentation.subagentCount), column.width)
	case columnCost:
		return formatCostWidth(presentation.cost, column.width)
	default:
		return ""
	}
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

// tableLine fills width with one row of cells.
func (s styles) tableLine(columns []listColumn, width int, agent model.AgentKind, cost model.Cost, value func(listColumn) string) panelLine {
	var plain, styled strings.Builder
	for i, column := range columns {
		if i > 0 {
			plain.WriteString(" ")
			styled.WriteString(s.row.Render(" "))
		}
		cell := fitPlain(value(column), column.width, column.right)
		plain.WriteString(cell)
		styled.WriteString(s.cell(column.kind, agent, cost).Render(cell))
	}
	padding := strings.Repeat(" ", max(0, width-listColumnsWidth(columns)))
	return panelLine{plain: plain.String() + padding, styled: styled.String() + s.row.Render(padding)}
}

func (s styles) cell(kind listColumnKind, agent model.AgentKind, cost model.Cost) lipgloss.Style {
	switch kind {
	case columnAgent:
		return s.agentStyle(agent)
	case columnGroup:
		if agent != "" {
			return s.agentStyle(agent)
		}
	case columnBar:
		if agent != "" {
			return s.agentStyle(agent)
		}
		return s.accent
	case columnAge, columnSteps:
		return s.muted
	case columnSubagents:
		return s.accent
	case columnCost:
		if cost.Estimated {
			return s.estimated
		}
	case columnModel:
		if len(cost.MissingPricingModels) > 0 {
			return s.warning
		}
	}
	return s.row
}

// headers is the row of column titles. With an order, a title sorts by its column.
func (s styles) headers(columns []listColumn, order *viewState) controlRow {
	var row controlRow
	for i, column := range columns {
		if order == nil {
			text := fitPlain(column.title, column.width, column.right)
			row = append(row, control{text: text, styled: s.header.Render(text)})
		} else {
			style := s.header.Foreground(s.keyHint.GetForeground())
			row = append(row, newControl(column.title, column.sortTitle(order.sort), style, func(m *Model) {
				order.sort = order.sort.press(column.kind)
				m.rebuild()
				order.place(0)
			}))
		}
		row[i].gap = 1
	}
	if len(row) > 0 {
		row[0].gap = cursorWidth
	}
	return row
}

func (column listColumn) sortTitle(order sortState) string {
	if !order.active || order.kind != column.kind {
		return fitPlain(column.title, column.width, column.right)
	}
	title := ansi.Truncate(column.title, column.width-1, "")
	if column.right {
		return fitPlain(title, column.width-1, true) + sortArrow(order)
	}
	return fitPlain(title+sortArrow(order), column.width, false)
}

const (
	topOverview = iota
	topSessions
	topCost
)

func (m *Model) topFrame() frame {
	st, width := m.styles, contentWidth(m.width)
	f := frame{
		width: m.width, height: m.height, styles: st, view: &m.viewState,
		tabs: st.tabs(m.tab, "Overview", "Sessions", "Cost"),
		rows: []controlRow{m.filterRow()},
		open: (*Model).openListSelection,
	}
	if m.status != "" {
		f.path = []string{m.status}
	}
	first := "↑ top"
	if m.tab == topCost {
		f.rows = append(f.rows, st.dimensions(&m.viewState, topDimensions))
	}
	if m.passive {
		f.rows = append(f.rows, controlRow{{}}) // Sets the text off from the controls.
		f.line = func(i int) panelLine { return st.line(m.text[i]) }
	} else if m.tab == topCost {
		columns := costColumns(width, m.by, true, m.costs)
		f.rows = append(f.rows, st.headers(columns, nil))
		f.line = func(i int) panelLine { return st.costLine(columns, width, m.costs[i], m.costs[0].Cost.USD) }
	} else {
		columns := listColumns(width)
		f.rows = append(f.rows, st.headers(columns, &m.viewState))
		f.line = func(i int) panelLine {
			session := m.visible[i]
			p := newSessionPresentation(session)
			return st.tableLine(columns, width, session.Agent, p.cost, func(c listColumn) string {
				return sessionCell(session, p, m.now(), c)
			})
		}
		if !m.sort.active || m.sort.kind == columnAge && m.sort.desc {
			first = "↑ latest"
		}
	}
	f.jumps = m.jumps(st, first, "")
	return f.fit()
}

// filterRow narrows every tab of the top screen.
func (m *Model) filterRow() controlRow {
	st := m.styles
	row := pinned(m.filterControl())
	if m.filter != "" {
		row = append(row, st.button("×", func(m *Model) { m.setFilter("") }))
		row[1].gap = 1
	}
	if len(m.agents) > 1 {
		choose := func(name string, kind model.AgentKind) {
			row = append(row, st.choice(name, m.agent == kind, func(m *Model) {
				m.agent = kind
				m.narrow()
			}))
		}
		label := st.label("agent")
		if m.filter == "" {
			label.gap += 2 // The place of the ×.
		}
		row = append(row, label)
		choose("all", "")
		for _, kind := range m.agents {
			choose(string(kind), kind)
		}
	}
	if m.watchingRoots == 0 && !m.discoveryLoading {
		refresh := st.button("↻ refresh", nil)
		refresh.run = (*Model).refresh
		row = append(row, refresh)
	}
	return row
}

// filterControl has no caret: typing appends to the text, and a long text shows
// its end.
func (m *Model) filterControl() control {
	const label, placeholder = "filter ", "agent, project, or title"
	inner := m.width - 2
	width := max(2, min(inner-len(label)-3, max(len(placeholder), min(inner/4, 40))))
	st := m.styles
	field, cursor := st.row.Underline(true), st.row.Reverse(true)
	text, style := m.filter, field
	if text == "" {
		text, style = placeholder, st.muted.Underline(true)
	} else if over := ansi.StringWidth(text) - (width - 1); over > 0 {
		text = ansi.TruncateLeft(text, over+1, "…")
	}
	at := ansi.StringWidth(text)
	if m.filter == "" {
		at = 0
	}
	text = fitPlain(text, width, false)
	styled := style.Render(text)
	if m.focuses(filterField) {
		styled = style.Render(ansi.Truncate(text, at, "")) + cursor.Render(ansi.Cut(text, at, at+1)) + style.Render(ansi.Cut(text, at+1, width))
	}
	return control{
		name: filterField, text: label + text, styled: st.muted.Render(label) + styled,
		run: act(func(m *Model) { m.control, m.onControl = filterField, true }),
	}
}
