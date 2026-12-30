package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/motoki317/agtlog/internal/model"
)

const (
	tabOverview = iota
	tabTimeline
	tabSubagents
	tabCost
)

type detailState struct {
	viewState
	session          *model.Session
	crumbs           []string
	events           folds // Of the Timeline.
	width            int
	height           int
	now              time.Time
	clockTime        bool
	loadStatus       detailLoadStatus
	loadGeneration   uint64
	loadRestore      *anchor
	previousTimeline *model.Session
	progress         *loadProgress
	stopLoad         func() // Of a subagent.
	err              error
	styles           styles
	subagentTotal    int
	columns          []listColumn // Of the current tab, if it shows a table.
	lines            []detailLine
	rendered         []renderedRow
}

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

func newDetailStateBase(session *model.Session, styles styles) *detailState {
	state := &detailState{
		viewState: viewState{tab: tabTimeline, by: model.ByModel, groups: newFolds(true), sort: defaultSort},
		session:   session, styles: styles, subagentTotal: subagentCount(session),
		events: newFolds(false),
	}
	if project := model.TerminalLine(session.Project, 96); project != "" {
		state.crumbs = []string{project}
	}
	return state
}

func (d detailState) copy() *detailState   { return &d }
func (d *detailState) clone() detailScreen { return d.copy() }

// withSession returns a loaded copy that shows session at pos.
func (d *detailState) withSession(session *model.Session, crumbs []string, now time.Time, pos anchor) *detailState {
	d = d.copy()
	d.session, d.crumbs, d.now = session, crumbs, now
	d.subagentTotal = subagentCount(session)
	d.markLoaded()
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
	d.width, d.height = max(1, width), max(1, height)
	d.rebuild()
}

func (d *detailState) followingTail() bool { return d.tab == tabTimeline && d.cursor >= d.count-1 }

func (d *detailState) focused() detailLine {
	if d.count == 0 {
		return detailLine{}
	}
	return *d.rendered[d.rendered[d.cursor].owner].line
}

func (d *detailState) focusKey() string { return d.focused().key }

func (d *detailState) position() anchor {
	pos := d.anchor(d.focusKey())
	pos.tail = d.followingTail()
	if d.tab == tabTimeline {
		pos.atStart = false // New events must not move the text that is being read.
	}
	if d.count > 0 {
		pos.within = d.cursor - d.rendered[d.cursor].owner
	}
	return pos
}

func (d *detailState) openTab(tab int) {
	d.saved[d.tab] = d.position()
	d.tab, d.onControl = tab, false
	d.build(d.saved[tab])
}

func (d *detailState) toggleFold() {
	if !d.focused().fold.expandable {
		return
	}
	folds := &d.events
	if d.tab == tabCost {
		folds = &d.groups
	}
	folds.toggle(d.focusKey())
	d.rebuildFold()
}

func (d *detailState) toggleExpandAll() {
	d.events = newFolds(!d.events.open)
	d.rebuildFold()
}

// rebuildFold also scrolls to an unfolded body, which starts below the window for
// the last event.
func (d *detailState) rebuildFold() {
	pos := d.position()
	pos.tail = false
	d.build(pos)
	owner, end := d.rendered[d.cursor].owner, d.cursor+1
	for end < d.count && d.rendered[end].owner == owner {
		end++
	}
	d.offset = max(d.offset, min(owner, end-d.page))
}

func (d *detailState) rebuild() { d.build(d.position()) }

func (d *detailState) build(pos anchor) {
	d.columns = nil
	if d.loadStatus == detailStatusFailed {
		message := "detail unavailable"
		if d.err != nil {
			message = model.TerminalLine(d.err.Error(), 512)
		}
		d.lines = []detailLine{{text: "detail error: " + message, role: detailWarning}}
	} else {
		switch d.tab {
		case tabOverview:
			d.lines = d.overviewLines()
		case tabSubagents:
			d.lines = d.subagentLines()
		case tabCost:
			d.lines = d.costLines()
		default:
			d.lines = d.timelineLines()
		}
	}
	d.rendered = layoutLines(d.lines, d.bodyWidth())
	d.passive = d.lines[0].key == ""
	d.newestLast = d.tab == tabTimeline || d.tab == tabSubagents && d.sort.newestLast()

	row, found := pos.row, false
	for i, r := range d.rendered {
		if pos.key != "" && r.line.key == pos.key {
			row, found = i, true
			for row < i+pos.within && row+1 < len(d.rendered) && d.rendered[row+1].owner == i {
				row++
			}
			break
		}
	}
	if !found && d.tab != tabTimeline { // The text that is being read must not move.
		pos.key = ""
	}
	if pos.tail {
		row = len(d.rendered) - 1
	}
	d.restore(pos, row, len(d.rendered), d.frame().page())
}

func (d *detailState) timelineLines() []detailLine {
	if timeline := d.timelineSession(); timeline != nil {
		return d.sessionLines(timeline, d.session.Identity())
	}
	return []detailLine{{text: "Loading timeline…" + d.progress.percent(), role: detailSecondary}}
}

func (d *detailState) path() []string {
	return append(slices.Clone(d.crumbs), sessionLabel(d.session))
}

func (d *detailState) frame() frame {
	st := d.styles
	f := frame{
		width: d.width, height: d.height, styles: st, view: &d.viewState, back: true,
		tabs: st.tabs(d.tab, "Overview", "Timeline", fmt.Sprintf("Subagents (%d)", d.subagentTotal), "Cost"),
		path: d.path(), line: d.line, open: (*Model).openDetailRow,
		fold: d.foldMark, toggleFold: d.toggleFold,
	}
	switch {
	case d.loadStatus == detailStatusFailed:
	case d.tab == tabTimeline:
		f.rows = []controlRow{pinned(
			st.checkbox("expand all", d.events.open, func(*Model) { d.toggleExpandAll() }),
			st.checkbox("clock time", d.clockTime, (*Model).toggleClockTime),
		)}
	case d.tab == tabSubagents && len(d.columns) > 0:
		f.rows = []controlRow{st.headers(d.columns, &d.viewState)}
	case d.tab == tabCost:
		f.rows = []controlRow{st.dimensions(&d.viewState, detailDimensions), st.headers(d.columns, nil)}
	}
	return f.fit()
}

func (d *detailState) foldMark(index int) foldMark {
	owner := d.rendered[index].owner
	mark := d.rendered[owner].line.fold
	mark.cell += d.gutterWidth()
	if index != owner {
		mark.cell = -1
	}
	return mark
}

func (d *detailState) gutterWidth() int {
	width := detailRelativeTimeWidth
	switch {
	case d.tab != tabTimeline:
		return 0
	case d.clockTime && sessionSpansMultipleDates(d.session):
		width = detailDatedTimeWidth
	case d.clockTime:
		width = detailClockTimeWidth
	}
	return min(width+detailTimeGapWidth, contentWidth(d.width))
}

func (d *detailState) bodyWidth() int { return contentWidth(d.width) - d.gutterWidth() }

func (d *detailState) gutter(row renderedRow) string {
	width := d.gutterWidth()
	if width == 0 {
		return ""
	}
	stamp := ""
	if event := row.line.event; row.first && event != nil && !event.Timestamp.IsZero() {
		if d.clockTime {
			stamp = formatDetailTime(event.Timestamp, sessionSpansMultipleDates(d.session))
		} else {
			stamp = formatAge(d.now, event.Timestamp)
		}
	}
	return fitPlain(stamp, width-detailTimeGapWidth, true) + strings.Repeat(" ", detailTimeGapWidth)
}

func (d *detailState) line(index int) panelLine {
	row := d.rendered[index]
	gutter, body := d.gutter(row), d.styles.line(row, d.bodyWidth())
	return panelLine{gutter + body.plain, d.styles.muted.Render(gutter) + body.styled, d.gutterWidth()}
}

func (d *detailState) focusedSubagent() *model.Session { return d.focused().subagentSession }

func (d *detailState) focusedEvent() (model.Event, bool) {
	line := d.focused()
	if d.tab == tabTimeline && !line.subagent && line.event != nil {
		return *line.event, true
	}
	return model.Event{}, false
}

func (d *detailState) eventForKey(key string) (model.Event, bool) {
	for _, line := range d.lines {
		if line.key == key && !line.subagent && line.event != nil {
			return *line.event, true
		}
	}
	return model.Event{}, false
}

func detailModels(session *model.Session, byCost []model.CostGroup) string {
	var names, labels []string
	for _, group := range byCost {
		names = append(names, group.Label)
	}
	var visit func(*model.Session)
	visit = func(s *model.Session) {
		names = append(names, s.Models...)
		for _, child := range s.Subagents {
			visit(child)
		}
	}
	visit(session)
	partial := map[string]bool{}
	for _, name := range session.TotalCost().MissingPricingModels {
		partial[shortModelName(name)] = true
	}
	for _, name := range names {
		label := shortModelName(name)
		if partial[label] {
			label += "!"
		}
		if name != "" && !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return strings.Join(labels, ", ")
}

func formatDetailTime(value time.Time, includeDate bool) string {
	if value.IsZero() {
		return ""
	}
	if includeDate {
		return value.Local().Format("Jan 2 15:04:05")
	}
	return value.Local().Format("15:04:05")
}

func sessionSpansMultipleDates(session *model.Session) bool {
	if session.StartedAt.IsZero() || session.UpdatedAt.IsZero() {
		return false
	}
	return session.StartedAt.Local().Format(time.DateOnly) != session.UpdatedAt.Local().Format(time.DateOnly)
}
