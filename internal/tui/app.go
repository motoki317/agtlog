package tui

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/sahilm/fuzzy"
)

type detailScreen interface {
	setWrap(bool)
	render(*hit) string
	resize(width, height int)
}

type Model struct {
	registry        *source.Registry
	sessions        []*model.Session
	visible         []*model.Session
	visibleProjects int
	visibleCost     model.Cost
	costs           [len(topViews)][]model.CostGroup
	filter          textinput.Model
	filtering       bool
	sortState       sortState
	agent           model.AgentKind
	detail          detailScreen
	detailStack     []detailScreen
	scroll
	tab             int
	saved           [len(topViews)]anchor
	filterSelection anchor
	width           int
	height          int
	helpScroll      scroll
	helpOpen        bool
	status          string
	watchingRoots   int
	theme           Theme
	styles          styles
	absoluteTime    bool
	now             func() time.Time
	ctx             context.Context
	// Generation counters tag async commands. A result applies only where its
	// generation still matches, so a superseded command cannot apply stale data.
	refreshGeneration   uint64
	detailGeneration    uint64
	childGeneration     uint64
	itemGeneration      uint64
	discoveryLoading    bool
	discoveryProgress   func() (completed, total int, known bool)
	discoveryCompleted  int
	discoveryTotal      int
	discoveryTotalKnown bool
	// discoveryTouched holds the paths that watcher updates changed during
	// initial discovery. The follower parses changes only after discovery
	// returns, so these updates are newer than the discovery result.
	discoveryTouched map[string]bool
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
	filter := textinput.New()
	filter.Prompt = "/"
	filter.CharLimit = 128
	styleSet := newStyles(theme)
	m := Model{registry: registry, sessions: append([]*model.Session(nil), sessions...), filter: filter, width: 80, height: 24, theme: theme, styles: styleSet, now: now, ctx: context.Background()}
	m.rebuildList()
	return m
}

func (m Model) ThemeName() string { return m.theme.Name }

func (m Model) WithWatchingRoots(count int) Model {
	m.watchingRoots = max(0, count)
	return m
}

// WithDiscoveryProgress shows the loading state until a SessionUpdate with
// DiscoveryComplete arrives. The update loop polls progress while discovery
// runs on another goroutine, so progress must be safe for concurrent use.
func (m Model) WithDiscoveryProgress(progress func() (completed, total int, known bool)) Model {
	m.discoveryLoading = true
	m.discoveryProgress = progress
	m.discoveryTouched = make(map[string]bool)
	m.readDiscoveryProgress()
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
	if mouse, ok := msg.(tea.MouseMsg); ok && mouse.Action == tea.MouseActionMotion {
		return m, nil
	}
	// Update has a value receiver, but detail screens are pointers. Clone the
	// active screen before any change so that the caller's Model stays intact.
	m.detail = cloneDetailScreen(m.detail)
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case ageTickMsg:
		cmd = m.ageTick()
	case discoveryTickMsg:
		cmd = m.discoveryTick()
	case refreshedMsg:
		cmd = m.applyRefresh(msg)
	case detailLoadedMsg:
		cmd = m.applyDetailLoaded(msg)
	case childDetailLoadedMsg:
		cmd = m.applyChildDetailLoaded(msg)
	case source.SessionUpdate:
		cmd = m.handleSessionUpdate(msg)
	case tea.WindowSizeMsg:
		cmd = m.resize(msg)
	case tea.KeyMsg:
		cmd = m.updateKey(msg)
	case tea.MouseMsg:
		cmd = m.updateMouse(msg)
	default:
		if item, ok := m.detail.(*itemView); ok {
			cmd = item.update(msg)
		} else if m.filtering {
			cmd = m.editFilter(msg)
		}
	}
	return m, cmd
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
	if root := m.detailRoot(); root != nil && root.session.Path == loaded.session.Path {
		if loaded.err != nil {
			root.markLoadFailed(loaded.err)
			root.rebuild()
			m.failLoadingChildDetails(loaded.err)
			return nil
		}
		// Live updates can reattribute ownership while the load runs, so
		// the list's current attribution replaces the loaded copy's.
		for _, current := range m.sessions {
			if current.Path == loaded.session.Path {
				copyOwnershipAttribution(loaded.session, current)
				break
			}
		}
		return m.replaceDetailTree(loaded.session, true)
	}
	return nil
}

func (m *Model) handleSessionUpdate(update source.SessionUpdate) tea.Cmd {
	if m.discoveryLoading && !update.DiscoveryComplete {
		for _, path := range update.RemovedPaths {
			m.discoveryTouched[path] = true
		}
		for _, session := range update.Sessions {
			m.discoveryTouched[session.Path] = true
		}
	}
	// The update can be newer than the snapshot that an in-flight manual
	// refresh reads, so it supersedes that refresh.
	m.refreshGeneration++
	if m.status == refreshingStatus {
		m.status = ""
	}
	open, isOpen := m.snapshotOpenDetail()
	openChanged := false
	if isOpen {
		for _, path := range update.RemovedPaths {
			openChanged = openChanged || path == open.path
		}
		for _, session := range update.Sessions {
			openChanged = openChanged || session.Path == open.path
		}
	}
	m.applySessionUpdate(update)
	if update.DiscoveryComplete {
		m.readDiscoveryProgress()
		m.discoveryLoading = false
		m.discoveryProgress = nil
		m.discoveryTouched = nil
		m.discoveryErr = update.DiscoveryErr
		if update.DiscoveryErr != nil {
			m.status = "discovery: " + model.TerminalLine(update.DiscoveryErr.Error(), 160)
			// No watcher runs after initial discovery fails.
			m.watchingRoots = 0
		}
	}
	if isOpen {
		return m.reconcileOpenDetail(open, openChanged)
	}
	return nil
}

func (m *Model) resize(size tea.WindowSizeMsg) tea.Cmd {
	selected := m.listPosition()
	m.width, m.height = max(1, size.Width), max(3, size.Height)
	m.syncList(selected)
	if m.detail != nil {
		m.detail.resize(m.width, m.height)
	}
	for index, detail := range m.detailStack {
		m.detailStack[index] = cloneDetailScreen(detail)
		m.detailStack[index].resize(m.width, m.height)
	}
	return nil
}

func (m *Model) editFilter(msg tea.Msg) tea.Cmd {
	before := m.filter.Value()
	selected := m.listPosition()
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(msg)
	if before != m.filter.Value() {
		m.applyFilter()
		if selected.key == "" {
			selected = m.filterSelection
		}
		m.syncList(selected)
	}
	return cmd
}

func (m *Model) activateDetailSelection() tea.Cmd {
	detail, ok := m.detail.(*detailState)
	if !ok {
		return nil
	}
	if subagent := detail.focusedSubagent(); subagent != nil {
		wrap := detail.wrap
		crumbs := append([]string(nil), detail.crumbs...)
		if label := detailCrumbLabel(detail.session); label != "" {
			crumbs = append(crumbs, label)
		}
		if detail.tab == tabSubagents {
			crumbs = append(crumbs, subagentCrumbLabels(detail.session, subagent)...)
		}
		m.detailStack = append(m.detailStack, m.detail)
		child := newDetailStateBase(subagent, m.styles)
		child.now = m.now()
		child.absoluteTime = m.absoluteTime
		child.crumbs = crumbs
		child.defaultExpanded = detail.defaultExpanded
		child.wrap = wrap
		child.subagentSort = detail.subagentSort
		child.resize(m.width, m.height)
		m.detail = child
		if m.registry == nil {
			return nil
		}
		return m.startChildDetailLoad(child, nil)
	}
	if event, exists := detail.focusedEvent(); exists {
		crumbs := append([]string(nil), detail.crumbs...)
		if label := detailCrumbLabel(detail.session); label != "" {
			crumbs = append(crumbs, label)
		}
		m.detailStack = append(m.detailStack, m.detail)
		item := newItemViewWithState(event, detail.session.Agent, crumbs, m.width, m.height, m.styles, m.now(), detail.wrap)
		m.itemGeneration++
		item.ctx = m.ctx
		item.generation = m.itemGeneration
		item.focusKey = detail.focusKey()
		m.detail = item
		return item.requestRaw()
	}
	return nil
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
		detail.restoreView(captureDetailRestoreState(previous), m.width, m.height)
	} else {
		if previous == nil {
			previous = detail
		}
		loadRestore := captureDetailRestoreState(previous)
		if previous.loadRestore != nil {
			loadRestore = *previous.loadRestore
		}
		detail.markLoading(m.childGeneration, &loadRestore, nil)
		detail.rebuild()
	}
	return loadChildDetail(m.ctx, m.registry, detail.session, m.detailGeneration, detail.loadGeneration)
}

func (m *Model) failLoadingChildDetails(err error) {
	lastFailed := -1
	for index, screen := range m.detailStack {
		detail, ok := screen.(*detailState)
		if !ok || detail.loadStatus != detailStatusLoading {
			continue
		}
		detail = detail.clone()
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
	if m.count == 0 {
		return nil
	}
	index := m.cursor
	m.detailStack = nil
	session := m.visible[index]
	if m.tab == tabSessionCosts {
		session = m.costs[m.tab][index].Session
	}
	detail := newDetailStateBase(session, m.styles)
	detail.now = m.now()
	detail.absoluteTime = m.absoluteTime
	var cmd tea.Cmd
	if m.registry != nil {
		detail.markLoading(0, nil, nil)
		m.detailGeneration++
		cmd = loadDetail(m.ctx, m.registry, detail.session, m.detailGeneration)
	}
	detail.resize(m.width, m.height)
	m.detail = detail
	return cmd
}

func detailCrumbLabel(session *model.Session) string {
	if title := firstLine(session.Title); title != "" {
		return ansi.Truncate(title, 48, "…")
	}
	return model.TerminalLine(session.ID, 48)
}

func subagentCrumbLabels(root, target *model.Session) []string {
	path := sessionPath(root, target)
	if len(path) < 2 {
		return nil
	}
	labels := make([]string, 0, len(path)-2)
	for _, session := range path[1 : len(path)-1] {
		if label := detailCrumbLabel(session); label != "" {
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
		if label := detailCrumbLabel(ancestor); label != "" {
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

func cloneDetailScreen(screen detailScreen) detailScreen {
	switch screen := screen.(type) {
	case *detailState:
		return screen.clone()
	case *itemView:
		return screen.clone()
	default:
		return screen
	}
}

func (m *Model) replaceDetailTree(root *model.Session, reloadChildren bool) tea.Cmd {
	screens := append(append([]detailScreen(nil), m.detailStack...), m.detail)
	sessions := make(map[string]*model.Session)
	var indexSessions func(*model.Session)
	indexSessions = func(session *model.Session) {
		sessions[sessionIdentity(session)] = session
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
					replacements = append(replacements, cloneDetailScreen(item))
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
		session := sessions[sessionIdentity(state.session)]
		if state == openRoot {
			// Callers match the open root by path, so its ID can differ from root's.
			session = root
		}
		if session == nil {
			break
		}
		replacement := m.replacementDetailState(state, session, root)
		replacement.markLoaded()
		if reloadChildren && len(replacements) > 0 {
			cmds = append(cmds, m.startChildDetailLoad(replacement, state))
		}
		replacements = append(replacements, replacement)
	}
	if len(replacements) == 0 {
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
	crumbs := append([]string(nil), parent.crumbs...)
	if label := detailCrumbLabel(parent.session); label != "" {
		crumbs = append(crumbs, label)
	}
	offset := previous.intendedYOffset()
	replacement := newItemViewWithState(event, parent.session.Agent, crumbs, m.width, m.height, m.styles, m.now(), previous.wrap)
	m.itemGeneration++
	replacement.ctx = m.ctx
	replacement.generation = m.itemGeneration
	rawCmd := replacement.requestRaw()
	replacement.focusKey = previous.focusKey
	replacement.moveTo(offset)
	if rawCmd != nil {
		replacement.restoreYOffset = &offset
	}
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

func (m *Model) replacementDetailState(previous *detailState, session, root *model.Session) *detailState {
	return m.replacementDetailStateFromRestore(captureDetailRestoreState(previous), session, detailBreadcrumbs(root, session))
}

func captureDetailRestoreState(detail *detailState) detailRestoreState {
	restore := detailRestoreState{
		position: detail.position(), saved: detail.saved,
		defaultExpanded: detail.defaultExpanded,
		wrap:            detail.wrap,
		tab:             detail.tab,
		subagentSort:    detail.subagentSort,
		expanded:        detail.expanded,
	}

	return restore
}

func (m *Model) replacementDetailStateFromRestore(restore detailRestoreState, session *model.Session, crumbs []string) *detailState {
	replacement := newDetailStateBase(session, m.styles)
	replacement.now = m.now()
	replacement.absoluteTime = m.absoluteTime
	replacement.wrap = restore.wrap
	replacement.defaultExpanded = restore.defaultExpanded
	replacement.crumbs = append([]string(nil), crumbs...)
	replacement.tab = restore.tab
	replacement.subagentSort = restore.subagentSort
	replacement.expanded = restore.expanded
	replacement.restoreView(restore, m.width, m.height)
	return replacement
}

func (d *detailState) restoreView(restore detailRestoreState, width, height int) {
	d.width, d.height = width, height
	d.saved = restore.saved
	d.build(restore.position)
}

func (m *Model) cycleTheme() {
	m.theme = cycleTheme(m.theme)
	m.styles = newStyles(m.theme)
	if m.detail != nil {
		setDetailScreenStyles(m.detail, m.styles)
	}
	for index, detail := range m.detailStack {
		m.detailStack[index] = cloneDetailScreen(detail)
		setDetailScreenStyles(m.detailStack[index], m.styles)
	}
}

func (m *Model) toggleTimeFormat() {
	m.absoluteTime = !m.absoluteTime
	m.refreshDetailTimes()
}

func (m *Model) refreshDetailTimes() {
	now := m.now()
	refresh := func(screen detailScreen) detailScreen {
		screen = cloneDetailScreen(screen)
		if detail, ok := screen.(*detailState); ok {
			detail.now = now
			detail.absoluteTime = m.absoluteTime
			detail.rebuild()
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

func setDetailScreenStyles(screen detailScreen, styleSet styles) {
	switch screen := screen.(type) {
	case *detailState:
		screen.styles = styleSet
		screen.rebuild()
	case *itemView:
		screen.styles = styleSet
		screen.rebuild()
	}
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
	// Without earlier watcher updates, the discovery result is the whole list,
	// and discovery has already attributed ownership across it.
	if update.DiscoveryComplete && len(m.discoveryTouched) == 0 && len(m.sessions) == 0 && len(update.RemovedPaths) == 0 {
		m.sessions = append([]*model.Session(nil), update.Sessions...)
		m.rebuildList()
		return
	}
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
		if update.DiscoveryComplete && m.discoveryTouched[session.Path] {
			continue
		}
		if index, exists := indices[session.Path]; exists {
			m.sessions[index] = session
		} else {
			indices[session.Path] = len(m.sessions)
			m.sessions = append(m.sessions, session)
		}
	}
	source.AttributeOwnership(m.sessions)
	m.rebuildList()
}

type ownershipAttribution struct {
	usd     float64
	usage   model.Usage
	count   int
	byModel map[string]model.Replay
	owners  []model.DuplicateOwner
}

func snapshotOwnershipAttribution(session *model.Session) ownershipAttribution {
	return ownershipAttribution{
		usd:     session.DuplicatedUSD,
		usage:   session.DuplicatedUsage,
		count:   session.DuplicatedCount,
		byModel: maps.Clone(session.DuplicatedByModel),
		owners:  append([]model.DuplicateOwner(nil), session.DuplicatedOwners...),
	}

}

func (a ownershipAttribution) equalSession(session *model.Session) bool {
	return a.usd == session.DuplicatedUSD && a.usage == session.DuplicatedUsage && a.count == session.DuplicatedCount &&
		maps.Equal(a.byModel, session.DuplicatedByModel) && slices.Equal(a.owners, session.DuplicatedOwners)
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
			m.detailGeneration++
			return loadDetail(m.ctx, m.registry, session, m.detailGeneration)
		}
		return m.replaceDetailTree(session, false)
	}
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
			m.detailStack[index] = cloneDetailScreen(screen)
			root, _ = m.detailStack[index].(*detailState)
			break
		}
	}
	if root == nil || root.session.Path != path {
		return
	}
	copyOwnershipAttribution(root.session, summary)
	root.updateCosts()
	if detailViews[root.tab].dimension != "" {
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
	target.DuplicatedByModel = maps.Clone(source.DuplicatedByModel)
	target.DuplicatedOwners = append([]model.DuplicateOwner(nil), source.DuplicatedOwners...)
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
		if previous.loadStatus != detailStatusLoading || previous.loadGeneration != loaded.loadGeneration || sessionIdentity(previous.session) != loaded.identity {
			return previous, false
		}
		if loaded.err != nil {
			replacement := previous.clone()
			replacement.markLoadFailed(loaded.err)
			replacement.rebuild()
			return replacement, true
		}

		restore := captureDetailRestoreState(previous)
		if previous.loadRestore != nil && previous.tab == tabTimeline {
			restore.position = previous.loadRestore.position
		}
		replacement := m.replacementDetailStateFromRestore(restore, loaded.session, previous.crumbs)
		replacement.markLoaded()
		return replacement, true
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

// loadDetail loads into a copy because the command runs off the update
// goroutine while the list keeps reading the original.
func loadDetail(ctx context.Context, registry *source.Registry, session *model.Session, generation uint64) tea.Cmd {
	copy := cloneSession(session)
	return func() tea.Msg {
		err := registry.LoadNodeDetail(ctx, copy)
		return detailLoadedMsg{generation: generation, session: copy, err: err}
	}
}

func loadChildDetail(ctx context.Context, registry *source.Registry, session *model.Session, detailGeneration, loadGeneration uint64) tea.Cmd {
	identity := sessionIdentity(session)
	copy := cloneSession(session)
	return func() tea.Msg {
		err := registry.LoadNodeDetail(ctx, copy)
		return childDetailLoadedMsg{
			detailGeneration: detailGeneration,
			loadGeneration:   loadGeneration,
			identity:         identity,
			session:          copy,
			err:              err,
		}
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
	copy.Usage = append([]model.Usage(nil), session.Usage...)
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

func (m *Model) rebuildList() {
	selected := m.listPosition()

	state := m.sortState
	if !state.active {
		state = sortState{kind: columnAge, desc: true, active: true}
	}
	sortSessions(m.sessions, state)
	m.applyFilter()
	m.syncList(selected)
}

func (m Model) listPosition() anchor { return m.anchor(m.selectedIdentity()) }

func (m *Model) listKey(index int) string {
	if m.tab == tabSessions {
		return sessionIdentity(m.visible[index])
	}
	g := m.costs[m.tab][index]
	if g.Session != nil {
		return sessionIdentity(g.Session)
	}
	return "group:" + g.Label
}

func (m Model) selectedIdentity() string {
	if m.count == 0 {
		return ""
	}
	return m.listKey(m.cursor)
}

func (m *Model) syncList(selected anchor) {
	count := len(m.visible)
	if m.tab != tabSessions {
		count = len(m.costs[m.tab])
	}
	cursor := selected.row
	for i := range count {
		if m.listKey(i) == selected.key {
			cursor = i
			break
		}
	}
	if selected.row == selected.screenRow {
		selected.screenRow = cursor
	}
	m.restore(cursor, selected.screenRow, count, m.listLayout().rowCapacity)
}

func (m *Model) applyFilter() {
	candidates := make([]*model.Session, 0, len(m.sessions))
	for _, session := range m.sessions {
		if m.agent != "" && session.Agent != m.agent {
			continue
		}
		candidates = append(candidates, session)
	}
	query := model.SessionFilterQuery(m.filter.Value())
	if query == "" {
		m.visible = candidates
		m.updateVisibleSummary()
		return
	}
	haystacks := make([]string, len(candidates))
	for index, session := range candidates {
		haystacks[index] = model.SessionFilterText(session)
	}
	matches := fuzzy.FindNoSort(query, haystacks)
	m.visible = make([]*model.Session, 0, len(matches))
	for _, match := range matches {
		m.visible = append(m.visible, candidates[match.Index])
	}
	m.updateVisibleSummary()
}

func (m *Model) updateVisibleSummary() {
	groups := model.ListCosts(m.visible)
	m.costs[tabAgents], m.costs[tabSessionCosts], m.costs[tabModels] = groups.ByAgent, groups.BySession, groups.ByModel
	projects := make(map[string]bool)
	missing := make(map[string]bool)
	total := model.Cost{}
	for _, row := range groups.BySession {
		projects[row.Session.Project] = true
		cost := row.Cost
		total.USD += cost.USD
		total.Estimated = total.Estimated || cost.Estimated
		for _, name := range cost.MissingPricingModels {
			if !missing[name] {
				total.MissingPricingModels = append(total.MissingPricingModels, name)
				missing[name] = true
			}
		}
	}
	m.visibleProjects = len(projects)
	m.visibleCost = total
}

func (m Model) View() string { return m.render(nil) }

// StaticView renders every visible row for output that is not a terminal.
func (m Model) StaticView() string {
	contextHeight := 3
	if m.filtering {
		contextHeight++
	}
	// Four rows hold the session panel borders, its header, and the key bar.
	m.height = max(m.height, len(m.visible)+contextHeight+4)
	m.syncList(m.listPosition())
	return m.View()
}
