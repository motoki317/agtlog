package tui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/motoki317/agtlog/internal/source/jsonl"
	"github.com/sahilm/fuzzy"
)

// cells measures text as the renderer lays it out: by code point, until the
// terminal reports that it draws a grapheme cluster as one unit.
var cells = ansi.WcWidth

type detailScreen interface {
	clone() detailScreen
	frame() frame
	resize(width, height int)
}

type Model struct {
	viewState
	registry      *source.Registry
	sessions      []*model.Session
	visible       []*model.Session
	costs         costTable         // The total comes first. Empty on Sessions.
	text          []renderedRow     // What a passive top screen shows.
	agents        []model.AgentKind // The choices of the agent filter.
	agent         model.AgentKind
	filter        string
	detail        detailScreen
	detailStack   []detailScreen
	width         int
	height        int
	help          viewState
	helpOpen      bool
	status        string
	lastEscape    time.Time
	watchingRoots int
	theme         Theme
	styles        styles // Of the theme, for the colors that the terminal has.
	clockTime     bool
	now           func() time.Time
	ctx           context.Context
	// Generation counters tag async commands. A result applies only where its
	// generation still matches, so a superseded command cannot apply stale data.
	refreshGeneration   uint64
	ownershipGeneration uint64
	detailGeneration    uint64
	childGeneration     uint64
	itemGeneration      uint64
	detailLoad          *detailLoad // Of the open session. Its context ends with the visit.
	detailTicking       bool
	discoveryLoading    bool
	discoveryProgress   func() (completed, total int, known bool)
	discoveryCompleted  int
	discoveryTotal      int
	discoveryTotalKnown bool
	// The focus follows the newest session until the first input, because the
	// newest log is often the longest to read.
	discoveryFollows bool
	discoveryErr     error
}

type ageTickMsg struct{}
type discoveryTickMsg struct{}

const refreshingStatus = "refreshing…"

func NewModelWithContextAndTheme(ctx context.Context, sessions []*model.Session, registry *source.Registry, theme Theme) Model {
	m := newModelWithClockAndTheme(sessions, registry, time.Now, theme)
	m.ctx = ctx
	return m
}

func newModelWithClockAndTheme(sessions []*model.Session, registry *source.Registry, now func() time.Time, theme Theme) Model {
	m := Model{
		viewState: viewState{tab: topSessions, by: model.ByAgent, groups: newFolds(true), sort: defaultSort},
		registry:  registry, sessions: append([]*model.Session(nil), sessions...),
		width: 80, height: 24, theme: theme, styles: stylesFor(theme, colorprofile.TrueColor), now: now, ctx: context.Background(),
	}
	m.rebuildList()
	return m
}

func (m Model) WithWatchingRoots(count int) Model {
	m.watchingRoots = max(0, count)
	m.syncList(m.listPlace())
	return m
}

// WithDiscoveryProgress shows the loading state until a SessionUpdate with
// DiscoveryComplete arrives. Updates with DiscoveryPartial fill the lists
// before. The update loop polls progress while discovery runs on another
// goroutine, so progress must be safe for concurrent use.
func (m Model) WithDiscoveryProgress(progress func() (completed, total int, known bool)) Model {
	m.discoveryLoading = true
	m.discoveryProgress = progress
	m.discoveryFollows = true
	m.readDiscoveryProgress()
	m.refilter()
	return m
}

func (m Model) DiscoveryInFlight() bool { return m.discoveryLoading }

func (m Model) DiscoveryError() error { return m.discoveryErr }

func (m Model) Init() tea.Cmd {
	if m.discoveryLoading {
		return tea.Batch(nextAgeTick(), nextDiscoveryTick())
	}
	return nextAgeTick()
}

func nextAgeTick() tea.Cmd {
	return tea.Tick(time.Minute, func(time.Time) tea.Msg { return ageTickMsg{} })
}

func nextDiscoveryTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return discoveryTickMsg{} })
}

func (m *Model) readDiscoveryProgress() {
	if m.discoveryProgress == nil {
		return
	}
	m.discoveryCompleted, m.discoveryTotal, m.discoveryTotalKnown = m.discoveryProgress()
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if detail, ok := next.detail.(*detailState); ok && !next.detailTicking && detail.loadStatus == detailStatusLoading {
		next.detailTicking = true
		return next, tea.Batch(cmd, nextDetailTick())
	}
	return next, cmd
}

func (m Model) update(msg tea.Msg) (Model, tea.Cmd) {
	if _, ok := msg.(tea.MouseMotionMsg); ok {
		return m, nil
	}
	// Update has a value receiver, but detail screens are pointers. Clone the
	// active screen before any change so that the caller's Model stays intact.
	if m.detail != nil {
		m.detail = m.detail.clone()
	}
	m.detailStack = slices.Clone(m.detailStack)
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case ageTickMsg:
		cmd = m.ageTick()
	case discoveryTickMsg:
		cmd = m.discoveryTick()
	case detailTickMsg:
		m.detailTick()
	case refreshedMsg:
		cmd = m.applyRefresh(msg)
	case detailLoadedMsg:
		cmd = m.applyDetailLoaded(msg)
	case childDetailLoadedMsg:
		cmd = m.applyChildDetailLoaded(msg)
	case source.SessionUpdate:
		cmd = m.handleSessionUpdate(msg)
	case ownershipMsg:
		m.applyOwnership(msg)
	case tea.WindowSizeMsg:
		cmd = m.resize(msg)
	case tea.ColorProfileMsg:
		m.styles = stylesFor(m.theme, msg.Profile)
	case tea.ModeReportMsg:
		if msg.Mode == ansi.ModeUnicodeCore && !msg.Value.IsNotRecognized() && !msg.Value.IsPermanentlyReset() {
			cells = ansi.GraphemeWidth
		}
	case tea.KeyPressMsg:
		m.discoveryFollows = false
		cmd = m.updateKey(msg)
	case tea.PasteMsg:
		m.discoveryFollows = false
		m.paste(msg.Content)
	case tea.MouseMsg:
		m.discoveryFollows = false
		cmd = m.updateMouse(msg)
	default:
		if item, ok := m.detail.(*itemView); ok {
			cmd = item.update(msg)
		}
	}
	m.layout()
	return m, cmd
}

// layout fits the state to what the screen shows, so that frame only reads it.
func (m *Model) layout() {
	m.text = m.textRows()
	m.passive = m.text != nil
	count := len(m.visible)
	switch {
	case m.passive:
		count = len(m.text)
	case m.tab == topCost:
		count = len(m.costs.rows)
	}
	m.newestLast = !m.passive && m.tab == topSessions && m.sort.newestLast()
	m.bound(count, m.topFrame().page())
	if m.helpOpen {
		m.help.bound(len(m.helpRows()), m.height-2)
	}
	if f := m.frame(); f.view.onControl {
		_, f.view.onControl = f.focused()
	}
}

func (m *Model) ageTick() tea.Cmd {
	m.refreshDetailTimes()
	return nextAgeTick()
}

func (m *Model) discoveryTick() tea.Cmd {
	if !m.discoveryLoading {
		return nil
	}
	m.readDiscoveryProgress()
	return nextDiscoveryTick()
}

func (m *Model) applyRefresh(refreshed refreshedMsg) tea.Cmd {
	if refreshed.generation != m.refreshGeneration {
		return nil
	}
	if refreshed.err != nil {
		if m.discoveryErr != nil {
			m.discoveryErr = refreshed.err
		}
		m.status = "refresh: " + model.TerminalLine(refreshed.err.Error(), 160)
		return nil
	}
	open, isOpen := m.snapshotOpenDetail()
	m.sessions = refreshed.sessions
	m.discoveryErr = nil
	m.status = "refreshed"
	m.rebuildList()
	if isOpen {
		// A refresh rereads every session, so the open one counts as changed.
		return m.reconcileOpenDetail(open, true)
	}
	return nil
}

func (m *Model) applyDetailLoaded(loaded detailLoadedMsg) tea.Cmd {
	if loaded.generation != m.detailGeneration {
		return nil
	}
	stale := m.detailLoad != nil && m.detailLoad.stale
	if m.detailLoad != nil {
		m.detailLoad = m.detailLoad.done()
	}
	if root := m.detailRoot(); root != nil && root.session.Path == loaded.session.Path {
		current := sessionAt(m.sessions, loaded.session.Path)
		if loaded.err != nil && stale && current != nil {
			return m.startDetailLoad(current)
		}
		if loaded.err != nil {
			root.markLoadFailed(loaded.err)
			root.rebuild()
			m.failLoadingChildDetails(loaded.err)
			return nil
		}
		// Live updates can reattribute ownership while the load runs, so
		// the list's current attribution replaces the loaded copy's.
		if current != nil {
			copyOwnershipAttribution(loaded.session, current)
		}
		var next tea.Cmd
		if stale && current != nil {
			// Before the subagents load, because they belong to the latest load.
			next = m.startDetailLoad(current)
		}
		return tea.Batch(m.replaceDetailTree(loaded.session, true), next)
	}
	return nil
}

func (m *Model) handleSessionUpdate(update source.SessionUpdate) tea.Cmd {
	open, isOpen := m.snapshotOpenDetail()
	changed := false
	var attribute tea.Cmd
	if update.DiscoveryPartial || update.DiscoveryComplete {
		changed = m.applyDiscovery(update, open.path)
	} else {
		// The update can be newer than the snapshot that an in-flight manual
		// refresh reads, so it supersedes that refresh.
		m.refreshGeneration++
		if m.status == refreshingStatus {
			m.status = ""
		}
		changed = slices.Contains(update.RemovedPaths, open.path) ||
			slices.ContainsFunc(update.Sessions, func(s *model.Session) bool { return s.Path == open.path })
		m.applySessionUpdate(update)
		attribute = m.attributeOwnership()
	}
	if isOpen {
		return tea.Batch(attribute, m.reconcileOpenDetail(open, changed))
	}
	return attribute
}

// applyDiscovery replaces the list, because each snapshot of a discovery holds
// all that it read. It reports whether the session at path changed.
func (m *Model) applyDiscovery(update source.SessionUpdate, path string) (changed bool) {
	m.readDiscoveryProgress() // With the rows, so that the count is never behind them.
	if update.DiscoveryComplete {
		m.discoveryLoading, m.discoveryProgress = false, nil
		m.discoveryErr = update.DiscoveryErr
		if update.DiscoveryErr != nil {
			// No watcher runs after initial discovery fails.
			m.watchingRoots = 0
		}
		if update.Unreadable > 0 {
			m.status = "skipped " + plural(update.Unreadable, "unreadable log")
		}
	}
	previous := sessionAt(m.sessions, path)
	m.sessions = slices.Clone(update.Sessions)
	m.rebuildList()
	if m.discoveryFollows && !m.passive {
		m.toStart()
	}
	// A snapshot can hold another mirror of the open session. It never closes it.
	current := sessionAt(m.sessions, path)
	return previous != nil && current != nil && !sameTree(previous, current)
}

func sessionAt(sessions []*model.Session, path string) *model.Session {
	for _, session := range sessions {
		if session.Path == path {
			return session
		}
	}
	return nil
}

// sameTree compares what two snapshots of one discovery can differ in. Each log
// is read once, so only the links between sessions change.
func sameTree(a, b *model.Session) bool {
	return a.Path == b.Path && a.ID == b.ID && slices.EqualFunc(a.Subagents, b.Subagents, sameTree)
}

func (m *Model) resize(size tea.WindowSizeMsg) tea.Cmd {
	place := m.listPlace()
	m.width, m.height = max(1, size.Width), max(1, size.Height)
	m.syncList(place)
	if m.detail != nil {
		m.detail.resize(m.width, m.height)
	}
	for index, detail := range m.detailStack {
		m.detailStack[index] = detail.clone()
		m.detailStack[index].resize(m.width, m.height)
	}
	return nil
}

func (m *Model) openDetailRow() tea.Cmd {
	detail := m.detail.(*detailState)
	if detail.tab == tabCost {
		detail.toggleFold()
		return nil
	}
	if subagent := detail.focusedSubagent(); subagent != nil {
		child := newDetailStateBase(subagent, m.styles)
		child.now, child.clockTime = m.now(), m.clockTime
		child.events, child.sort, child.by = newFolds(detail.events.open), detail.sort, detail.by
		child.crumbs = append(slices.Clone(detail.crumbs), sessionLabel(detail.session))
		if detail.tab == tabSubagents {
			child.crumbs = append(child.crumbs, subagentCrumbLabels(detail.session, subagent)...)
		}
		child.resize(m.width, m.height)
		m.detailStack = append(m.detailStack, m.detail)
		m.detail = child
		if m.registry == nil {
			return nil
		}
		return m.startChildDetailLoad(child, nil)
	}
	event, exists := detail.focusedEvent()
	if !exists {
		return nil
	}
	m.detailStack = append(m.detailStack, m.detail)
	item, cmd := m.newItemView(event, detail)
	m.detail = item
	return cmd
}

func (m *Model) newItemView(event model.Event, parent *detailState) (*itemView, tea.Cmd) {
	item := newItemView(event, parent.session.Agent, parent.path(), m.width, m.height, m.styles, m.now())
	m.itemGeneration++
	item.ctx, item.generation, item.focusKey = m.ctx, m.itemGeneration, parent.focusKey()
	return item, item.requestRaw()
}

// previous is the screen being replaced, or nil when opening a new one.
func (m *Model) startChildDetailLoad(detail, previous *detailState) tea.Cmd {
	m.childGeneration++
	if previous != nil && previous.timelineSession() != nil {
		// A live parent reloads its open child on every update, so the previous
		// rows stay until the load arrives instead of flashing the placeholder.
		// The reader can move on them, so the load keeps the live focus rather
		// than a saved one.
		detail.markLoading(m.childGeneration, nil, previous.timelineSession())
		detail.build(previous.position())
	} else {
		if previous == nil {
			previous = detail
		}
		pos := previous.position()
		if previous.loadRestore != nil {
			pos = *previous.loadRestore
		}
		detail.markLoading(m.childGeneration, &pos, nil)
		detail.rebuild()
	}
	if previous.stopLoad != nil {
		previous.stopLoad()
	}
	ctx := m.ctx
	if m.detailLoad != nil {
		ctx = m.detailLoad.ctx
	}
	ctx, detail.stopLoad = context.WithCancel(ctx)
	detail.progress = &loadProgress{}
	return loadChildDetail(ctx, detail.progress, m.registry, detail.session, m.detailGeneration, detail.loadGeneration)
}

func (m *Model) failLoadingChildDetails(err error) {
	lastFailed := -1
	for index, screen := range m.detailStack {
		detail, ok := screen.(*detailState)
		if !ok || detail.loadStatus != detailStatusLoading {
			continue
		}
		detail = detail.copy()
		detail.markLoadFailed(err)
		detail.rebuild()
		m.detailStack[index] = detail
		lastFailed = index
	}
	if detail, ok := m.detail.(*detailState); ok && detail.loadStatus == detailStatusLoading {
		detail.markLoadFailed(err)
		detail.rebuild()
		return
	}
	if _, itemOpen := m.detail.(*itemView); itemOpen && lastFailed == len(m.detailStack)-1 {
		m.detail = m.detailStack[lastFailed]
		m.detailStack = m.detailStack[:lastFailed]
	}
}

func (m *Model) openListSelection() tea.Cmd {
	if m.passive {
		return nil
	}
	var session *model.Session
	if m.tab == topSessions {
		session = m.visible[m.cursor]
	} else if session = m.costs.rows[m.cursor].Session; session == nil {
		m.toggleGroup()
		return nil
	}
	m.detailStack = nil
	detail := newDetailStateBase(session, m.styles)
	if m.tab == topCost {
		detail.by = cmp.Or(m.by&detailDimensions, detail.by)
	}
	detail.now, detail.clockTime = m.now(), m.clockTime
	var cmd tea.Cmd
	if m.registry != nil {
		detail.markLoading(0, nil, nil)
		m.leaveDetail()
		cmd = m.startDetailLoad(detail.session)
		detail.progress = m.detailLoad.progress
	}
	detail.resize(m.width, m.height)
	m.detail = detail
	return cmd
}

func (m *Model) toggleGroup() {
	if !m.costs.rows[m.cursor].fold.expandable {
		return
	}
	m.groups.toggle(m.selectedIdentity())
	m.rebuild()
}

func sessionLabel(session *model.Session) string {
	return cmp.Or(firstLine(session.Title), model.TerminalLine(session.ID, 0))
}

func subagentCrumbLabels(root, target *model.Session) []string {
	path := sessionPath(root, target)
	if len(path) < 2 {
		return nil
	}
	labels := make([]string, 0, len(path)-2)
	for _, session := range path[1 : len(path)-1] {
		if label := sessionLabel(session); label != "" {
			labels = append(labels, label)
		}
	}
	return labels
}

func sessionPath(root, target *model.Session) []*model.Session {
	var path []*model.Session
	var find func(*model.Session) bool
	find = func(session *model.Session) bool {
		path = append(path, session)
		if session == target {
			return true
		}
		for _, child := range session.Subagents {
			if find(child) {
				return true
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if !find(root) {
		return nil
	}
	return path
}

func detailBreadcrumbs(root, target *model.Session) []string {
	path := sessionPath(root, target)
	if len(path) == 0 {
		return nil
	}
	crumbs := make([]string, 0, len(path))
	if project := model.TerminalLine(root.Project, 96); project != "" {
		crumbs = append(crumbs, project)
	}
	for _, ancestor := range path[:len(path)-1] {
		if label := sessionLabel(ancestor); label != "" {
			crumbs = append(crumbs, label)
		}
	}
	return crumbs
}

func (m Model) detailRoot() *detailState {
	for _, screen := range m.detailStack {
		if detail, ok := screen.(*detailState); ok {
			return detail
		}
	}
	detail, _ := m.detail.(*detailState)
	return detail
}

func (m *Model) replaceDetailTree(root *model.Session, reloadChildren bool) tea.Cmd {
	screens := append(append([]detailScreen(nil), m.detailStack...), m.detail)
	sessions := make(map[string]*model.Session)
	var indexSessions func(*model.Session)
	indexSessions = func(session *model.Session) {
		sessions[session.Identity()] = session
		for _, child := range session.Subagents {
			indexSessions(child)
		}
	}
	indexSessions(root)
	openRoot := m.detailRoot()
	replacements := make([]detailScreen, 0, len(screens))
	var cmds []tea.Cmd
	for _, screen := range screens {
		state, ok := screen.(*detailState)
		if !ok {
			if item, ok := screen.(*itemView); ok && len(replacements) > 0 {
				parent, parentOK := replacements[len(replacements)-1].(*detailState)
				if !parentOK {
					continue
				}
				if parent.loadStatus == detailStatusLoading {
					replacements = append(replacements, item.clone())
					continue
				}
				if replacement, rawCmd, exists := m.replacementItemView(item, parent); exists {
					replacements = append(replacements, replacement)
					if rawCmd != nil {
						cmds = append(cmds, rawCmd)
					}
				}
			}
			continue
		}
		session := sessions[state.session.Identity()]
		if state == openRoot {
			// Callers match the open root by path, so its ID can differ from root's.
			session = root
		}
		if session == nil {
			break
		}
		replacement := state.withSession(session, detailBreadcrumbs(root, session), m.now(), state.position())
		if reloadChildren && len(replacements) > 0 {
			cmds = append(cmds, m.startChildDetailLoad(replacement, state))
		}
		replacements = append(replacements, replacement)
	}
	if len(replacements) == 0 {
		m.leaveDetail()
		m.detail, m.detailStack = nil, nil
		return nil
	}
	last := len(replacements) - 1
	m.detail = replacements[last]
	m.detailStack = replacements[:last]
	return tea.Batch(cmds...)
}

func (m *Model) replacementItemView(previous *itemView, parent *detailState) (*itemView, tea.Cmd, bool) {
	event, exists := parent.eventForKey(previous.focusKey)
	if !exists || !sameItemEvent(previous.event, event) {
		return nil, nil, false
	}
	replacement, rawCmd := m.newItemView(event, parent)
	replacement.focusKey = previous.focusKey
	// The previous record stays until the new one arrives, as the reader's place
	// in it does.
	replacement.rawLines = previous.rawLines
	replacement.rebuild()
	replacement.place(previous.offset)
	return replacement, rawCmd, true
}

func sameItemEvent(previous, replacement model.Event) bool {
	if previous.Kind != replacement.Kind {
		return false
	}
	if previous.CallID != "" || replacement.CallID != "" {
		return previous.CallID != "" && previous.CallID == replacement.CallID
	}
	if previous.AgentID != "" || replacement.AgentID != "" {
		return previous.AgentID != "" && previous.AgentID == replacement.AgentID
	}
	if !previous.Timestamp.IsZero() || !replacement.Timestamp.IsZero() {
		return !previous.Timestamp.IsZero() && previous.Timestamp.Equal(replacement.Timestamp)
	}
	return previous.Kind != model.EventToolCall || previous.ToolName == replacement.ToolName
}

func (m *Model) toggleClockTime() {
	m.clockTime = !m.clockTime
	m.refreshDetailTimes()
}

func (m *Model) refreshDetailTimes() {
	now := m.now()
	refresh := func(screen detailScreen) detailScreen {
		screen = screen.clone()
		if detail, ok := screen.(*detailState); ok {
			// The gutter of the Timeline computes the ages when it draws.
			stale := detail.tab != tabTimeline || detail.clockTime != m.clockTime
			detail.now = now
			detail.clockTime = m.clockTime
			if stale {
				detail.rebuild()
			}
		} else if item, ok := screen.(*itemView); ok {
			item.setNow(now)
		}
		return screen
	}
	if m.detail != nil {
		m.detail = refresh(m.detail)
	}
	for index, screen := range m.detailStack {
		m.detailStack[index] = refresh(screen)
	}
}

func (m *Model) refresh() tea.Cmd {
	if m.discoveryLoading || m.registry == nil {
		return nil
	}
	m.status = refreshingStatus
	m.refreshGeneration++
	return refreshSessions(m.ctx, m.registry, m.refreshGeneration)
}

type refreshedMsg struct {
	generation uint64
	sessions   []*model.Session
	err        error
}

func refreshSessions(ctx context.Context, registry *source.Registry, generation uint64) tea.Cmd {
	return func() tea.Msg {
		sessions, err := registry.Discover(ctx)
		return refreshedMsg{generation: generation, sessions: sessions, err: err}
	}
}

func (m *Model) applySessionUpdate(update source.SessionUpdate) {
	removed := make(map[string]bool, len(update.RemovedPaths))
	for _, path := range update.RemovedPaths {
		removed[path] = true
	}
	kept := m.sessions[:0]
	for _, session := range m.sessions {
		if !removed[session.Path] {
			kept = append(kept, session)
		}
	}
	m.sessions = kept
	// Rows merge by path, not identity: a transcript holds one top-level
	// session, and its parsed ID can change while the agent appends to the file.
	indices := make(map[string]int, len(m.sessions))
	for index, session := range m.sessions {
		indices[session.Path] = index
	}
	for _, session := range update.Sessions {
		if index, exists := indices[session.Path]; exists {
			// Nearly always still right. Without it, totals jump until the new one arrives.
			copyOwnershipAttribution(session, m.sessions[index])
			m.sessions[index] = session
		} else {
			indices[session.Path] = len(m.sessions)
			m.sessions = append(m.sessions, session)
		}
	}
	m.rebuildList()
}

type ownershipMsg struct {
	generation           uint64
	sessions, attributed []*model.Session
}

// attributeOwnership works on copies off the update goroutine, because it reads
// every request of every session.
func (m *Model) attributeOwnership() tea.Cmd {
	m.ownershipGeneration++
	result := ownershipMsg{generation: m.ownershipGeneration, sessions: slices.Clone(m.sessions)}
	for _, session := range m.sessions {
		copy := *session
		result.attributed = append(result.attributed, &copy)
	}
	return func() tea.Msg {
		source.AttributeOwnership(result.attributed)
		return result
	}
}

func (m *Model) applyOwnership(result ownershipMsg) {
	if result.generation != m.ownershipGeneration {
		return
	}
	open, isOpen := m.snapshotOpenDetail()
	changed := false
	for index, session := range result.sessions {
		if attributed := result.attributed[index]; !snapshotOwnershipAttribution(session).equalSession(attributed) {
			copyOwnershipAttribution(session, attributed)
			changed = true
		}
	}
	if !changed {
		return
	}
	m.rebuildList()
	if isOpen {
		m.refreshOpenOwnership(open.path, open.ownership)
	}
}

type ownershipAttribution struct {
	usd      float64
	usage    model.Usage
	count    int
	requests []bool
	owners   []model.DuplicateOwner
}

func snapshotOwnershipAttribution(session *model.Session) ownershipAttribution {
	return ownershipAttribution{
		usd:      session.DuplicatedUSD,
		usage:    session.DuplicatedUsage,
		count:    session.DuplicatedCount,
		requests: session.DuplicatedRequests,
		owners:   session.DuplicatedOwners,
	}

}

func (a ownershipAttribution) equalSession(session *model.Session) bool {
	return a.usd == session.DuplicatedUSD && a.usage == session.DuplicatedUsage && a.count == session.DuplicatedCount &&
		slices.Equal(a.requests, session.DuplicatedRequests) && slices.Equal(a.owners, session.DuplicatedOwners)
}

type openDetailSnapshot struct {
	path      string
	ownership ownershipAttribution
}

func (m Model) snapshotOpenDetail() (openDetailSnapshot, bool) {
	root := m.detailRoot()
	if root == nil {
		return openDetailSnapshot{}, false
	}
	return openDetailSnapshot{path: root.session.Path, ownership: snapshotOwnershipAttribution(root.session)}, true
}

// Match by path because the open session’s ID can change.
func (m *Model) reconcileOpenDetail(open openDetailSnapshot, changed bool) tea.Cmd {
	if !changed {
		m.refreshOpenOwnership(open.path, open.ownership)
		return nil
	}
	for _, session := range m.sessions {
		if session.Path != open.path {
			continue
		}
		if m.registry != nil {
			if m.detailLoad != nil && m.detailLoad.running {
				// An active session can change faster than a long log loads.
				m.detailLoad = m.detailLoad.outdated()
				return nil
			}
			return m.startDetailLoad(session)
		}
		return m.replaceDetailTree(session, false)
	}
	m.leaveDetail()
	m.detail, m.detailStack = nil, nil
	return nil
}

// An update to another session can change the open session’s share.
func (m *Model) refreshOpenOwnership(path string, previous ownershipAttribution) {
	var summary *model.Session
	for _, session := range m.sessions {
		if session.Path == path {
			summary = session
			break
		}
	}
	if summary == nil {
		return
	}
	if previous.equalSession(summary) {
		return
	}
	var root *detailState
	if len(m.detailStack) == 0 {
		root, _ = m.detail.(*detailState)
	} else {
		for index, screen := range m.detailStack {
			if _, ok := screen.(*detailState); !ok {
				continue
			}
			m.detailStack[index] = screen.clone()
			root, _ = m.detailStack[index].(*detailState)
			break
		}
	}
	if root == nil || root.session.Path != path {
		return
	}
	copyOwnershipAttribution(root.session, summary)
	if root.tab == tabOverview || root.tab == tabCost {
		root.rebuild()
	}
}

func copyOwnershipAttribution(target, source *model.Session) {
	if target == source {
		return
	}
	target.DuplicatedUSD = source.DuplicatedUSD
	target.DuplicatedUsage = source.DuplicatedUsage
	target.DuplicatedCount = source.DuplicatedCount
	target.DuplicatedRequests = source.DuplicatedRequests
	target.DuplicatedOwners = source.DuplicatedOwners
}

type detailLoadedMsg struct {
	generation uint64
	session    *model.Session
	err        error
}

type childDetailLoadedMsg struct {
	detailGeneration uint64
	loadGeneration   uint64
	identity         string
	session          *model.Session
	err              error
}

func (m *Model) applyChildDetailLoaded(loaded childDetailLoadedMsg) tea.Cmd {
	if loaded.detailGeneration != m.detailGeneration {
		return nil
	}
	apply := func(previous *detailState) (*detailState, bool) {
		if previous.loadStatus != detailStatusLoading || previous.loadGeneration != loaded.loadGeneration || previous.session.Identity() != loaded.identity {
			return previous, false
		}
		if loaded.err != nil {
			replacement := previous.copy()
			replacement.markLoadFailed(loaded.err)
			replacement.rebuild()
			return replacement, true
		}

		pos := previous.position()
		if previous.loadRestore != nil && previous.tab == tabTimeline {
			pos = *previous.loadRestore
		}
		return previous.withSession(loaded.session, previous.crumbs, m.now(), pos), true
	}

	for index, screen := range m.detailStack {
		previous, ok := screen.(*detailState)
		if !ok {
			continue
		}
		if replacement, matched := apply(previous); matched {
			m.detailStack[index] = replacement
			if item, ok := m.detail.(*itemView); ok && index == len(m.detailStack)-1 {
				if replacementItem, rawCmd, exists := m.replacementItemView(item, replacement); exists {
					m.detail = replacementItem
					return rawCmd
				}
				m.detail = replacement
				m.detailStack = m.detailStack[:index]
			}
			return nil
		}
	}
	if previous, ok := m.detail.(*detailState); ok {
		if replacement, matched := apply(previous); matched {
			m.detail = replacement
		}
	}
	return nil
}

// detailLoad is the visit to one session. Its context ends when the reader leaves
// the session, which also ends the loads of its subagents.
type detailLoad struct {
	ctx      context.Context
	leave    context.CancelFunc
	progress *loadProgress
	running  bool
	stale    bool // The log changed after the running load started.
}

func (l detailLoad) done() *detailLoad {
	l.running, l.stale = false, false
	return &l
}

func (l detailLoad) outdated() *detailLoad {
	l.stale = true
	return &l
}

type loadProgress struct{ read, total atomic.Int64 }

// percent is empty until the size of the log is known.
func (p *loadProgress) percent() string {
	if p == nil || p.total.Load() <= 0 {
		return ""
	}
	return fmt.Sprintf(" %d%%", min(99, 100*p.read.Load()/p.total.Load()))
}

func (m *Model) leaveDetail() {
	if m.detailLoad != nil {
		m.detailLoad.leave()
		m.detailLoad = nil
	}
}

// startDetailLoad loads into a copy because the command runs off the update
// goroutine while the list keeps reading the original.
func (m *Model) startDetailLoad(session *model.Session) tea.Cmd {
	m.detailGeneration++
	load := detailLoad{progress: &loadProgress{}, running: true}
	if m.detailLoad != nil {
		load.ctx, load.leave = m.detailLoad.ctx, m.detailLoad.leave
	} else {
		load.ctx, load.leave = context.WithCancel(m.ctx)
	}
	m.detailLoad = &load
	generation, registry, copy := m.detailGeneration, m.registry, cloneSession(session)
	return func() tea.Msg {
		err := loadNode(load.ctx, load.progress, registry, copy)
		return detailLoadedMsg{generation: generation, session: copy, err: err}
	}
}

func loadChildDetail(ctx context.Context, progress *loadProgress, registry *source.Registry, session *model.Session, detailGeneration, loadGeneration uint64) tea.Cmd {
	identity := session.Identity()
	copy := cloneSession(session)
	return func() tea.Msg {
		err := loadNode(ctx, progress, registry, copy)
		return childDetailLoadedMsg{
			detailGeneration: detailGeneration,
			loadGeneration:   loadGeneration,
			identity:         identity,
			session:          copy,
			err:              err,
		}
	}
}

func loadNode(ctx context.Context, progress *loadProgress, registry *source.Registry, session *model.Session) error {
	if info, err := os.Stat(session.PhysicalPath()); err == nil {
		progress.total.Store(info.Size())
	}
	return registry.LoadNodeDetail(jsonl.WithProgress(ctx, &progress.read), session)
}

type detailTickMsg struct{}

func nextDetailTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return detailTickMsg{} })
}

// detailTick repaints the progress of a load. Update keeps the ticks going.
func (m *Model) detailTick() {
	m.detailTicking = false
	if detail, ok := m.detail.(*detailState); ok && detail.loadStatus == detailStatusLoading && detail.previousTimeline == nil {
		detail.rebuild()
	}
}

func cloneSession(session *model.Session) *model.Session {
	return cloneSessionGraph(session, make(map[*model.Session]*model.Session))
}

// cloneSessionGraph maps each original node to one copy, so an event's
// Subagent and the matching Subagents entry stay one node in the copy.
func cloneSessionGraph(session *model.Session, cloned map[*model.Session]*model.Session) *model.Session {
	if copy := cloned[session]; copy != nil {
		return copy
	}
	copy := *session
	cloned[session] = &copy
	copy.Models = append([]string(nil), session.Models...)
	copy.ModelCosts = make(map[string]float64, len(session.ModelCosts))
	for name, cost := range session.ModelCosts {
		copy.ModelCosts[name] = cost
	}
	copy.ModelCostBreakdowns = make(map[string]model.CostBreakdown, len(session.ModelCostBreakdowns))
	for name, breakdown := range session.ModelCostBreakdowns {
		copy.ModelCostBreakdowns[name] = breakdown.Clone()
	}
	copy.Cost.EstimatedRates = append([]model.EstimatedRate(nil), session.Cost.EstimatedRates...)
	copy.Cost.MissingPricingModels = append([]string(nil), session.Cost.MissingPricingModels...)
	copy.Events = append([]model.Event(nil), session.Events...)
	copy.Subagents = make([]*model.Session, len(session.Subagents))
	for index, subagent := range session.Subagents {
		copy.Subagents[index] = cloneSessionGraph(subagent, cloned)
	}
	for index := range copy.Events {
		if copy.Events[index].Subagent != nil {
			copy.Events[index].Subagent = cloneSessionGraph(copy.Events[index].Subagent, cloned)
		}
	}
	return &copy
}

// rebuild applies a changed setting of the screen that shows.
func (m *Model) rebuild() {
	if d, ok := m.detail.(*detailState); ok {
		d.rebuild()
	} else {
		m.rebuildList()
	}
}

func (m *Model) rebuildList() {
	sortSessions(m.sessions, m.sort)
	m.refilter()
}

func (m *Model) refilter() {
	m.saved[m.tab] = m.listPlace()
	m.applyFilter()
	m.updateCosts()
	m.syncList(m.saved[m.tab])
}

func (m *Model) setFilter(text string) {
	m.filter = text
	m.refilter()
}

func (m *Model) openTab(tab int) {
	if d, ok := m.detail.(*detailState); ok {
		d.openTab(tab)
		return
	}
	m.saved[m.tab] = m.listPlace()
	m.tab, m.onControl = tab, false
	m.updateCosts()
	m.syncList(m.saved[tab])
}

// listPlace is the focused row. While no row is listed, it is the last one, so
// the focus returns with its row.
func (m *Model) listPlace() anchor {
	if m.passive && m.tab != topOverview {
		return m.saved[m.tab]
	}
	return m.anchor(m.selectedIdentity())
}

func (m *Model) listKey(index int) string {
	if m.tab == topCost {
		return m.costs.rows[index].Key
	}
	return m.visible[index].Identity()
}

func (m *Model) selectedIdentity() string {
	if m.passive || m.count == 0 {
		return ""
	}
	return m.listKey(m.cursor)
}

func (m *Model) syncList(place anchor) {
	m.layout()
	if m.passive {
		m.place(place.row)
		return
	}
	for row := range m.count {
		if m.listKey(row) == place.key {
			m.restore(place, row, m.count, m.page)
			return
		}
	}
	m.toStart()
}

func (m *Model) applyFilter() {
	listed := map[model.AgentKind]bool{m.agent: true}
	candidates := make([]*model.Session, 0, len(m.sessions))
	for _, session := range m.sessions {
		listed[session.Agent] = true
		if m.agent == "" || session.Agent == m.agent {
			candidates = append(candidates, session)
		}
	}
	m.agents = nil
	for _, definition := range agents.All() {
		if listed[definition.Kind] {
			m.agents = append(m.agents, definition.Kind)
		}
	}
	m.visible = candidates
	query := model.SessionFilterQuery(m.filter)
	if query == "" {
		return
	}
	haystacks := make([]string, len(candidates))
	for index, session := range candidates {
		haystacks[index] = model.SessionFilterText(session)
	}
	matches := fuzzy.FindNoSort(query, haystacks)
	m.visible = make([]*model.Session, len(matches))
	for index, match := range matches {
		m.visible[index] = candidates[match.Index]
	}
}

// updateCosts builds only what the current tab shows, because a filter keystroke
// waits for it.
func (m *Model) updateCosts() {
	switch m.tab {
	case topOverview:
		m.costs = newCostTable(m.visible, 0, m.groups)
	case topCost:
		m.costs = newCostTable(m.visible, m.by, m.groups)
	default:
		m.costs = costTable{}
	}
	if m.discoveryLoading && len(m.costs.rows) > 0 {
		m.costs.rows[0].Label += partialSuffix
		m.costs.label = max(m.costs.label, cells.StringWidth(m.costs.rows[0].Label))
	}
}

func (m Model) View() tea.View {
	view := tea.NewView(m.frame().render(nil))
	view.AltScreen = true
	view.MouseMode = tea.MouseModeCellMotion
	view.KeyboardEnhancements.ReportAlternateKeys = true // For ctrl+c on a layout without a c.
	return view
}

// StaticView is plain text with every visible row, for output that is not a terminal.
func (m Model) StaticView() string {
	m.height = max(m.height, len(m.visible)+m.height-m.page)
	m.syncList(m.listPlace())
	return ansi.Strip(m.frame().render(nil))
}
