package tui

import (
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
)

type detailState struct {
	session     *model.Session
	costColumns []listColumn
	total       model.Cost
	splitCosts  string
	crumbs      []string
	scroll
	saved            [len(detailViews)]anchor
	expanded         map[string]bool
	defaultExpanded  bool
	width            int
	height           int
	now              time.Time
	absoluteTime     bool
	loadStatus       detailLoadStatus
	loadGeneration   uint64
	loadRestore      *anchor
	previousTimeline *model.Session
	err              error
	styles           styles
	wrap             bool
	tab              int
	subagentTotal    int
	subagentSort     sortState
	subagents        []flattenedSubagent
	lines            []detailLine
	rendered         []renderedRow
}

type renderedRow struct {
	detailIndex int
	owner       int
	text        string
	first       bool
}

type detailLayout struct {
	headerHeight        int
	timelineHeight      int
	contentHeight       int
	compact             bool
	compactPanelHeight  int
	compactHeaderHeight int
}

func newDetailLayout(height int) detailLayout {
	height = max(3, height)
	if height < 9 {
		panelHeight := panelHeight(height)
		capacity := max(0, panelHeight-2)
		headerHeight := min(3, capacity-1)
		return detailLayout{
			compact: true, compactPanelHeight: panelHeight, compactHeaderHeight: headerHeight,
			contentHeight: capacity - headerHeight,
		}
	}
	headerHeight := 5
	timelineHeight := height - 6
	return detailLayout{
		headerHeight: headerHeight, timelineHeight: timelineHeight,
		contentHeight: timelineHeight - 2,
	}
}

type detailLine struct {
	text            string
	label           string
	metrics         string
	key             string
	nowrap          bool
	expandable      bool
	subagent        bool
	subagentSession *model.Session
	subagentCost    string
	role            detailRole
	agent           model.AgentKind
	event           model.Event
}

type detailRole int

type detailLoadStatus int

const (
	detailPreviewLineCap         = 40
	detailPreviewRuneCap         = 4096
	subagentTitleMinVisibleWidth = 20
	timelineBodyIndent           = "  "
)

const (
	detailRelativeTimeWidth = 4
	detailClockTimeWidth    = 8
	detailDatedTimeWidth    = 15
	detailTimeGapWidth      = 1
)

const (
	detailStatusLoaded detailLoadStatus = iota
	detailStatusLoading
	detailStatusFailed
)

const (
	detailRow detailRole = iota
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

func newDetailStateBase(session *model.Session, styles styles) *detailState {
	state := &detailState{session: session, expanded: make(map[string]bool), defaultExpanded: false, loadStatus: detailStatusLoaded, styles: styles, wrap: true, subagentTotal: subagentCount(session)}
	state.updateCosts()
	if project := model.TerminalLine(session.Project, 96); project != "" {
		state.crumbs = []string{project}
	}
	return state
}

func (d *detailState) isExpanded(key string) bool {
	if expanded, ok := d.expanded[key]; ok {
		return expanded
	}
	return d.defaultExpanded
}

func (d detailState) copy() *detailState   { return &d }
func (d *detailState) clone() detailScreen { return d.copy() }

// withSession returns a loaded copy that shows session at pos.
func (d *detailState) withSession(session *model.Session, crumbs []string, now time.Time, pos anchor) *detailState {
	d = d.copy()
	d.session, d.crumbs, d.now = session, crumbs, now
	d.subagentTotal = subagentCount(session)
	d.markLoaded()
	d.updateCosts()
	d.build(pos)
	return d
}

func (d *detailState) markLoading(generation uint64, restore *anchor, previousTimeline *model.Session) {
	d.loadStatus = detailStatusLoading
	d.loadGeneration = generation
	d.loadRestore = restore
	d.previousTimeline = previousTimeline
	d.err = nil
}

func (d *detailState) markLoaded() {
	d.loadStatus = detailStatusLoaded
	d.loadGeneration = 0
	d.loadRestore = nil
	d.previousTimeline = nil
	d.err = nil
}

func (d *detailState) markLoadFailed(err error) {
	d.loadStatus = detailStatusFailed
	d.loadGeneration = 0
	d.loadRestore = nil
	d.previousTimeline = nil
	d.err = err
}

// A reload can show the previous timeline; nil means there are no rows yet.
func (d *detailState) timelineSession() *model.Session {
	switch d.loadStatus {
	case detailStatusLoaded:
		return d.session
	case detailStatusLoading:
		return d.previousTimeline
	default:
		return nil
	}
}

func (d *detailState) resize(width, height int) {
	d.width, d.height = max(1, width), max(3, height)
	d.rebuild()
}

func (d *detailState) setWrap(wrap bool)   { d.wrap = wrap; d.rebuild() }
func (d *detailState) followingTail() bool { return d.tab == tabTimeline && d.cursor >= d.count-1 }
func (d *detailState) focused() detailLine {
	if d.count == 0 {
		return detailLine{}
	}
	owner := d.rendered[d.cursor].owner
	return d.lines[d.rendered[owner].detailIndex]
}

func (d *detailState) focusKey() string { return d.focused().key }
func (d *detailState) position() anchor {
	pos := d.anchor(d.focusKey())
	pos.tail = d.followingTail()
	if d.count > 0 {
		pos.within = d.cursor - d.rendered[d.cursor].owner
	}
	return pos
}

func (d *detailState) changeView(index int) {
	if index == d.tab {
		return
	}
	d.saved[d.tab] = d.position()
	d.tab = index
	d.build(d.saved[index])
}

func (d *detailState) setFocusedExpanded(expanded bool) {
	item := d.focused()
	if !item.expandable || d.isExpanded(item.key) == expanded {
		return
	}
	d.expanded = maps.Clone(d.expanded)
	d.expanded[item.key] = expanded
	d.rebuildFold()
}

func (d *detailState) setAllExpanded(expanded bool) {
	d.expanded = make(map[string]bool)
	d.defaultExpanded = expanded
	d.rebuildFold()
}

func (d *detailState) rebuildFold() {
	pos := d.position()
	pos.tail = false
	d.build(pos)
}

func (d *detailState) rebuild() { d.build(d.position()) }
func (d *detailState) pins(layout detailLayout) pins {
	header := detailViews[d.tab].dimension != "" || d.tab == tabSubagents && len(d.subagents) > 0
	return pinned(layout.contentHeight, detailViews[d.tab], d.loadStatus != detailStatusFailed && header)
}

func (d *detailState) build(pos anchor) {
	var lines []detailLine
	if d.loadStatus == detailStatusFailed {
		d.subagents = nil
		message := "detail unavailable"
		if d.err != nil {
			message = model.TerminalLine(d.err.Error(), 512)
		}
		lines = []detailLine{{text: "detail error: " + message, role: detailWarning}}
	} else if d.tab == tabSubagents {
		lines = d.subagentLines()
	} else if detailViews[d.tab].dimension != "" {
		lines = d.costLines()
	} else if timeline := d.timelineSession(); timeline != nil {
		lines = d.sessionLines(timeline, d.session.Identity())
	} else {
		lines = []detailLine{{text: "Loading timeline…", role: detailSecondary}}
	}
	d.lines = lines
	d.rendered = make([]renderedRow, 0, len(lines))
	owner, match := 0, -1
	row := pos.row
	width := max(1, d.width-2)
	markerWidth := min(2, width)
	gutterWidth := min(d.timelineGutterWidth(), max(0, width-markerWidth))
	bodyWidth := max(0, width-markerWidth-gutterWidth)
	for detailIndex, line := range d.lines {
		if line.key != "" {
			owner = len(d.rendered)
			if line.key == pos.key {
				match = owner
			}
		}
		rows := []string{line.text}
		if line.metrics != "" {
			rows = []string{composeMetricRow(line.text, line.metrics, bodyWidth)}
		} else if d.wrap && !line.nowrap && bodyWidth > 0 && ansi.StringWidth(line.text) > bodyWidth {
			if d.tab != tabTimeline {
				rows = wordWrapRows(line.text, bodyWidth)
			} else {
				rows = strings.Split(ansi.Hardwrap(line.text, bodyWidth, true), "\n")
			}
		}
		for rowIndex, row := range rows {
			first := rowIndex == 0
			plain := strings.Repeat(" ", markerWidth) + d.timelineGutter(line.event.Timestamp, first, gutterWidth) + fitPlain(row, bodyWidth, false)
			d.rendered = append(d.rendered, renderedRow{owner: owner, detailIndex: detailIndex, text: plain, first: first})
		}
	}
	if match >= 0 {
		row = match
		for row < match+pos.within && row+1 < len(d.rendered) && d.rendered[row+1].owner == match {
			row++
		}
	}
	layout := newDetailLayout(d.height)
	if pos.tail {
		row = len(d.rendered) - 1
	}
	d.restore(row, pos.screenRow, len(d.rendered), layout.contentHeight-d.pins(layout).height())
}

func wordWrapRows(value string, width int) []string {
	var rows []string
	protected := strings.ReplaceAll(value, " × $", "\u00a0×\u00a0$")
	for _, row := range strings.Split(ansi.Wordwrap(protected, width, ""), "\n") {
		if ansi.StringWidth(row) <= width {
			rows = append(rows, strings.ReplaceAll(row, "\u00a0", " "))
			continue
		}
		for _, hardwrapped := range strings.Split(ansi.Hardwrap(row, width, true), "\n") {
			rows = append(rows, strings.ReplaceAll(hardwrapped, "\u00a0", " "))
		}
	}
	return rows
}

func (d *detailState) timelineGutterWidth() int {
	if d.tab != tabTimeline {
		return 0
	}
	width := detailRelativeTimeWidth
	if d.absoluteTime {
		width = detailClockTimeWidth
		if sessionSpansMultipleDates(d.session) {
			width = detailDatedTimeWidth
		}
	}
	return width + detailTimeGapWidth
}

func (d *detailState) timelineGutter(at time.Time, first bool, width int) string {
	if width <= 0 {
		return ""
	}
	stamp := ""
	if first && !at.IsZero() {
		if d.absoluteTime {
			stamp = formatDetailTime(at, sessionSpansMultipleDates(d.session))
		} else {
			stamp = formatAge(d.now, at)
		}
	}
	stampWidth := max(0, width-detailTimeGapWidth)
	return fitPlain(stamp, stampWidth, true) + strings.Repeat(" ", width-stampWidth)
}

func (d *detailState) focusedSubagent() *model.Session { return d.focused().subagentSession }
func (d *detailState) focusedEvent() (model.Event, bool) {
	line := d.focused()
	return line.event, d.tab == tabTimeline && !line.subagent && line.event.Kind != ""
}

func (d *detailState) eventForKey(key string) (model.Event, bool) {
	for _, line := range d.lines {
		if line.key == key && !line.subagent && line.event.Kind != "" {
			return line.event, true
		}
	}
	return model.Event{}, false
}

func (d *detailState) render(h *hit) string {
	layout := newDetailLayout(d.height)
	height := layout.timelineHeight
	nav := panelNav{views: d.views(), active: d.tab, scroll: d.scroll, pins: d.pins(layout)}
	if d.tab == tabTimeline {
		nav.jumpBottom = "↓ latest · end"
	}
	var content []panelLine
	var prefix string
	if layout.compact {
		height = layout.compactPanelHeight
		header := d.headerPanelLines()
		for _, i := range []int{0, 2, 1}[:layout.compactHeaderHeight] {
			content = append(content, header[i])
		}
		if len(d.crumbs) > 0 {
			nav.suffix = model.TerminalLine(strings.Join(d.crumbs, " › "), 256)
		}
	} else {
		prefix = d.header() + "\n"
	}
	y := layout.headerHeight
	var columns []listColumn
	if d.tab == tabSubagents {
		columns = d.visibleSubagentColumns()
	} else if detailViews[d.tab].dimension != "" {
		columns = d.costColumns
	}
	content = append(content, nav.pinnedLines(h, y+1+len(content), max(0, d.width-2), columns, d.subagentSort, d.styles)...)
	for i := d.offset; i < min(d.count, d.offset+d.page); i++ {
		row := d.rendered[i]
		line := d.lines[row.detailIndex]
		selected := i == d.cursor
		plain := row.text
		if selected {
			plain = "›" + plain[1:]
		}
		rowY := y + 1 + len(content)
		h.bind(1, rowY, d.width-2, "row", i)
		if line.expandable && row.first {
			if x := strings.Index(plain, foldMarker(true, d.isExpanded(line.key))); x >= 0 {
				h.bind(1+ansi.StringWidth(plain[:x]), rowY, 1, "fold", i)
			}
		}
		content = append(content, panelLine{plain: plain, styled: d.styleLine(plain, line, selected, row.first)})
	}
	return prefix + nav.panel(h, y, d.width, height, content, d.styles)
}

func (d *detailState) header() string {
	return renderPanel(d.panelTitle("Session"), "", d.headerPanelLines(), d.width, 5, d.styles)
}

func (d *detailState) panelTitle(name string) string {
	title := name
	if len(d.crumbs) > 0 {
		title += " · " + strings.Join(d.crumbs, " › ")
	}
	return ansi.Truncate(model.TerminalLine(title, 256), max(1, d.width-5), "…")
}

// headerFieldSep is a spaced vertical bar, which reads as a column boundary. A
// middle dot blurs adjacent header fields together.
const headerFieldSep = " │ "

func (d *detailState) headerPanelLines() []panelLine {
	session := d.session
	totalCost := d.total
	innerWidth := max(0, d.width-2)
	line1 := firstLine(session.Title)

	line2Parts := make([]string, 0, 3)
	if agent := model.TerminalLine(string(session.Agent), 32); agent != "" {
		line2Parts = append(line2Parts, agent)
	}
	project, cwd := model.TerminalLine(session.Project, 96), model.TerminalLine(session.CWD, 256)
	workspaceIndex := -1
	if project != "" && cwd != "" {
		workspaceIndex = len(line2Parts)
		line2Parts = append(line2Parts, project+" ("+cwd+")")
	} else if project != "" {
		line2Parts = append(line2Parts, project)
	} else if cwd != "" {
		line2Parts = append(line2Parts, cwd)
	}
	if models := model.TerminalLine(detailModels(session), 256); models != "" {
		line2Parts = append(line2Parts, models)
	}
	if workspaceIndex >= 0 && ansi.StringWidth(strings.Join(line2Parts, headerFieldSep)) > innerWidth {
		line2Parts[workspaceIndex] = project
	}
	line2 := strings.Join(line2Parts, headerFieldSep)

	line3Parts := make([]string, 0, 3)
	if branch := model.TerminalLine(session.GitBranch, 96); branch != "" {
		line3Parts = append(line3Parts, "branch "+branch)
	}
	started, updated := formatHeaderTime(session.StartedAt), formatHeaderTime(session.UpdatedAt)
	if started != "" && updated != "" {
		line3Parts = append(line3Parts, started+"→"+updated)
	} else if started != "" {
		line3Parts = append(line3Parts, started)
	} else if updated != "" {
		line3Parts = append(line3Parts, updated)
	}
	compactUsage := "total " + formatCost(totalCost)
	detailedUsage := compactUsage + headerFieldSep + d.splitCosts
	line3Parts = append(line3Parts, detailedUsage)
	if d.tab == tabActivity || ansi.StringWidth(strings.Join(line3Parts, headerFieldSep)) > innerWidth {
		line3Parts[len(line3Parts)-1] = compactUsage
	}
	for len(line3Parts) > 1 && ansi.StringWidth(strings.Join(line3Parts, headerFieldSep)) > innerWidth {
		line3Parts = line3Parts[1:]
	}
	line3 := strings.Join(line3Parts, headerFieldSep)
	plainLines := []string{
		fitPlain(line1, innerWidth, false),
		fitPlain(line2, innerWidth, false),
		fitPlain(line3, innerWidth, false),
	}
	lines := []panelLine{
		{plain: plainLines[0], styled: d.styles.emphasis.Render(plainLines[0])},
		{plain: plainLines[1], styled: d.styles.agentStyle(session.Agent).Render(plainLines[1])},
		{plain: plainLines[2], styled: d.styles.emphasis.Render(plainLines[2])},
	}
	return lines
}

func (d *detailState) styleLine(line string, detail detailLine, selected, first bool) string {
	gutterWidth := min(d.timelineGutterWidth(), max(0, ansi.StringWidth(line)-2))
	hasGutter := gutterWidth > 0 && ansi.StringWidth(line) == d.width-2
	if selected && hasGutter && !d.styles.mono {
		marker := ansi.Cut(line, 0, 2)
		gutter := ansi.Cut(line, 2, 2+gutterWidth)
		body := ansi.Cut(line, 2+gutterWidth, ansi.StringWidth(line))
		mutedSelection := d.styles.selected.Foreground(d.styles.muted.GetForeground())
		return d.styles.selected.Render(marker) + mutedSelection.Render(gutter) + d.styles.selected.Render(body)
	}
	if selected {
		return d.styles.selected.Render(line)
	}
	if hasGutter {
		marker := ansi.Cut(line, 0, 2)
		gutter := ansi.Cut(line, 2, 2+gutterWidth)
		body := ansi.Cut(line, 2+gutterWidth, ansi.StringWidth(line))
		return d.styles.row.Render(marker) + d.styles.muted.Render(gutter) + d.styleLineBody(body, detail, first)
	}
	return d.styleLineBody(line, detail, first)
}

// styleLineBody colors only the label and mutes the metrics. The rest of the row
// keeps the role's base style, so a long timeline does not become one color.
func (d *detailState) styleLineBody(line string, detail detailLine, first bool) string {
	if detail.role == detailRow && detail.subagentSession != nil {
		return d.styleSubagentLine(line, detail)
	}
	base := d.roleBaseStyle(detail.role)
	if detail.role == detailSecondary && detail.label != "" {
		if start := strings.LastIndex(line, detail.label); start >= 0 {
			return renderStyleCells(line, base, []styleCell{{start, start + len(detail.label), d.styles.row}})
		}
	}
	if !first {
		return base.Render(line)
	}
	var cells []styleCell
	if detail.label != "" {
		if start := strings.Index(line, detail.label); start >= 0 {
			cells = append(cells, styleCell{start: start, end: start + len(detail.label), style: d.labelStyle(detail)})
		}
	}
	if detail.metrics != "" {
		if start := strings.LastIndex(line, detail.metrics); start >= 0 {
			cells = append(cells, styleCell{start: start, end: start + len(detail.metrics), style: base.Foreground(d.styles.muted.GetForeground())})
		}
	}
	if len(cells) == 0 {
		return styleDetailRole(d.styles, detail.role, line)
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].start < cells[j].start })
	return renderStyleCells(line, base, cells)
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

// roleBaseStyle gives tool and Task rows the plain row style instead of accent,
// so only their label carries color.
func (d *detailState) roleBaseStyle(role detailRole) lipgloss.Style {
	switch role {
	case detailHeader:
		return d.styles.header
	case detailUserPrompt:
		return d.styles.userPrompt
	case detailSystemPrompt:
		return d.styles.systemPrompt
	case detailSecondary:
		return d.styles.muted
	case detailWarning:
		return d.styles.warning
	case detailDiffAdd:
		return d.styles.diffAdd
	case detailDiffRemove:
		return d.styles.diffRemove
	case detailDiffContext:
		return d.styles.muted
	default:
		return d.styles.row
	}
}

// labelStyle reuses the key-hint and header hues for prompt and tool labels
// instead of adding two theme colors.
func (d *detailState) labelStyle(detail detailLine) lipgloss.Style {
	base := d.roleBaseStyle(detail.role)
	switch detail.role {
	case detailAssistant:
		return d.styles.agentStyle(detail.agent)
	case detailUserPrompt:
		return base.Foreground(d.styles.keyHint.GetForeground()).Bold(true)
	case detailSystemPrompt:
		return base.Foreground(d.styles.muted.GetForeground())
	case detailTool:
		return base.Foreground(d.styles.header.GetForeground()).Bold(true)
	default:
		return d.styles.accent
	}
}

func styleDetailRole(styleSet styles, role detailRole, line string) string {
	switch role {
	case detailHeader:
		return styleSet.header.Render(line)
	case detailAccent, detailTool:
		return styleSet.accent.Render(line)
	case detailUserPrompt:
		return styleSet.userPrompt.Render(line)
	case detailSystemPrompt:
		return styleSet.systemPrompt.Render(line)
	case detailSecondary:
		return styleSet.muted.Render(line)
	case detailWarning:
		return styleSet.warning.Render(line)
	case detailDiffAdd:
		return styleSet.diffAdd.Render(line)
	case detailDiffRemove:
		return styleSet.diffRemove.Render(line)
	case detailDiffContext:
		return styleSet.muted.Render(line)
	}
	return styleSet.row.Render(line)
}

func detailModels(session *model.Session) string {
	if len(session.Models) == 0 {
		return ""
	}
	missing, _ := modelCostMarkers(session.Cost)
	labels := make([]string, 0, len(session.Models))
	for _, name := range session.Models {
		label := shortModelName(name)
		if missing[name] {
			label += "!"
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ", ")
}

func formatHeaderTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.Format("Jan 02 15:04")
}

func formatDetailTime(value time.Time, includeDate bool) string {
	if value.IsZero() {
		return ""
	}
	if includeDate {
		return value.Format("Jan 2 15:04:05")
	}
	return value.Format("15:04:05")
}

func sessionSpansMultipleDates(session *model.Session) bool {
	if session == nil || session.StartedAt.IsZero() || session.UpdatedAt.IsZero() {
		return false
	}
	startYear, startMonth, startDay := session.StartedAt.Date()
	endYear, endMonth, endDay := session.UpdatedAt.Date()
	return startYear != endYear || startMonth != endMonth || startDay != endDay
}
