package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/agents"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

func NewModel(sessions []*model.Session, registry *source.Registry) Model {
	return newModelWithClock(sessions, registry, time.Now)
}

func newModelWithClock(sessions []*model.Session, registry *source.Registry, now func() time.Time) Model {
	theme, err := ResolveTheme("")
	if err != nil {
		theme = themes["default"]
	}
	return newModelWithClockAndTheme(sessions, registry, now, theme)
}

type refreshTestSource struct {
	session *model.Session
}

func TestEmptyListExplainsWhereToFindSessions(t *testing.T) {
	for _, tab := range []use{"Overview", "Sessions", "Cost"} {
		text := strings.Join(strings.Fields(strings.ReplaceAll(view(send(NewModel(nil, nil), tab)), "│", " ")), " ")
		wants := []string{"No sessions found.", "Add homes with --<agent>-dir or AGTLOG_<AGENT>_DIRS."}
		for _, definition := range agents.All() {
			wants = append(wants, "~/"+definition.DefaultHome)
		}
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s misses %q: %s", tab, want, text)
			}
		}
	}
}

func TestEveryTabShowsDiscoveryProgressWhileLoading(t *testing.T) {
	m := NewModel(nil, source.NewRegistry(nil, source.Options{})).WithDiscoveryProgress(func() (int, int, bool) {
		return 7, 12, true
	})
	for _, tab := range []use{"Overview", "Sessions", "Cost"} {
		shown := view(send(m, tab))
		if !strings.Contains(shown, "Loading sessions…") || !strings.Contains(shown, "loading 7/12 logs ███████░░░░░") || strings.Contains(shown, "No sessions") || strings.Contains(shown, "↻ refresh") {
			t.Errorf("%s:\n%s", tab, shown)
		}
	}
}

func TestDiscoveryTickReadsLatestProgress(t *testing.T) {
	completed := 2
	m := NewModel(nil, nil).WithDiscoveryProgress(func() (int, int, bool) {
		return completed, 12, true
	})
	completed = 9
	m, cmd := step(m, discoveryTickMsg{})

	if cmd == nil || !strings.Contains(ansi.Strip(m.View().Content), "loading 9/12 logs") {
		t.Fatalf("discovery tick did not repaint latest progress:\n%s", ansi.Strip(m.View().Content))
	}
}

func TestEmptyDiscoverySettlesIntoNoSessionsState(t *testing.T) {
	m := NewModel(nil, nil).WithDiscoveryProgress(func() (int, int, bool) {
		return 0, 0, true
	})
	m = send(m, source.SessionUpdate{DiscoveryComplete: true})
	view := ansi.Strip(m.View().Content)

	if m.DiscoveryInFlight() || !strings.Contains(view, "No sessions found") || strings.Contains(view, "Loading sessions") {
		t.Fatalf("empty discovery did not settle:\n%s", view)
	}
}

func TestDiscoveryErrorIsVisibleAtNarrowWidth(t *testing.T) {
	m := NewModel(nil, nil).WithWatchingRoots(3).WithDiscoveryProgress(func() (int, int, bool) {
		return 0, 4, true
	})
	m = send(m, source.SessionUpdate{
		DiscoveryComplete: true,
		DiscoveryErr:      errors.New("fictional root is unreadable"),
	})
	m = send(m, tea.WindowSizeMsg{Width: 38, Height: 10})
	view := ansi.Strip(m.View().Content)

	if !strings.Contains(view, "Session discovery failed") || !strings.Contains(view, "fictional root is unreadable") {
		t.Fatalf("narrow error state hid discovery failure:\n%s", view)
	}
	if _, offered := findControl(&m, "↻ refresh"); !offered {
		t.Fatalf("a failed follower must leave a way to refresh:\n%s", view)
	}
}

func TestSuccessfulRefreshClearsDiscoveryError(t *testing.T) {
	m := NewModel(nil, nil).WithDiscoveryProgress(func() (int, int, bool) {
		return 0, 1, true
	})
	m = send(m, source.SessionUpdate{
		DiscoveryComplete: true,
		DiscoveryErr:      errors.New("fictional root is unreadable"),
	})
	session := &model.Session{ID: "recovered", Agent: model.AgentClaude, Title: "Recovered session"}
	m = send(m, refreshedMsg{generation: m.refreshGeneration, sessions: []*model.Session{session}})
	view := ansi.Strip(m.View().Content)

	if m.DiscoveryError() != nil || !strings.Contains(view, "Recovered session") || strings.Contains(view, "Session discovery failed") {
		t.Fatalf("successful refresh did not clear discovery error:\n%s", view)
	}
}

func TestFailedDiscoveryRetryShowsLatestError(t *testing.T) {
	m := NewModel(nil, nil).WithDiscoveryProgress(func() (int, int, bool) {
		return 0, 1, true
	})
	m = send(m, source.SessionUpdate{
		DiscoveryComplete: true,
		DiscoveryErr:      errors.New("fictional initial failure"),
	})
	m = send(m, refreshedMsg{
		generation: m.refreshGeneration,
		err:        errors.New("fictional retry failure"),
	})
	view := ansi.Strip(m.View().Content)

	if got := m.DiscoveryError(); got == nil || got.Error() != "fictional retry failure" {
		t.Fatalf("discovery error = %v, want latest retry failure", got)
	}
	if !strings.Contains(view, "fictional retry failure") || strings.Contains(view, "fictional initial failure") {
		t.Fatalf("failed retry left stale discovery error:\n%s", view)
	}
}

func TestListAndOverviewUseOwnedCost(t *testing.T) {
	replay := ledgerSession(&model.Session{
		ID: "replay", Agent: model.AgentClaude,
		DuplicatedUSD: 4, DuplicatedRequests: []bool{true, false},
	}, nil, model.Usage{CostUSD: new(4.0)}, model.Usage{CostUSD: new(6.0)})
	other := ledgerSession(&model.Session{ID: "other", Agent: model.AgentClaude}, nil, model.Usage{CostUSD: new(5.0)})
	m := NewModel([]*model.Session{replay, other}, nil)

	if shown := view(m); !strings.Contains(shown, "$6.00") || strings.Contains(shown, "$10") {
		t.Fatalf("replay row must show only its owned cost:\n%s", shown)
	}
	if shown := view(send(m, use("Overview"))); !strings.Contains(shown, "Total cost    $11 ") {
		t.Fatal(shown)
	}
}

func TestSelectedRowUsesOneFullWidthStyle(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	m := NewModel([]*model.Session{{ID: "lunar", Agent: model.AgentClaude, Title: "Map craters"}}, nil)
	line := strings.Split(m.View().Content, "\n")[3]
	plain := ansi.Cut(ansi.Strip(line), 1+cursorWidth, m.width-1)
	if !strings.Contains(plain, "Map craters") || !strings.Contains(line, m.styles.selected.Render("› ")+m.styles.selected.Render(plain)) {
		t.Fatalf("%q", line)
	}
}

func TestSubagentCellIsBlankRecursiveAndCompact(t *testing.T) {
	nested := &model.Session{ID: "parent", Subagents: []*model.Session{{ID: "child", Subagents: []*model.Session{{ID: "grandchild"}}}}}
	tests := []struct {
		name         string
		presentation sessionPresentation
		want         string
	}{
		{name: "none", presentation: sessionPresentation{}, want: ""},
		{name: "recursive", presentation: newSessionPresentation(nested), want: "2"},
		{name: "compact", presentation: sessionPresentation{subagentCount: 12_345}, want: "12k"},
	}
	column := listColumn{kind: columnSubagents, width: listSubagentsWidth, right: true}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := sessionCell(&model.Session{}, test.presentation, time.Time{}, column); got != test.want {
				t.Fatalf("subagent cell = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHumanTokensUsesCompactTiers(t *testing.T) {
	tests := []struct {
		name   string
		tokens int64
		want   string
	}{
		{name: "plain", tokens: 999, want: "999"},
		{name: "thousands", tokens: 88_000, want: "88k"},
		{name: "millions", tokens: 1_200_000, want: "1.2M"},
		{name: "billions", tokens: 1_021_000_000, want: "1.0B"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := humanTokens(test.tokens); got != test.want {
				t.Fatalf("humanTokens(%d) = %q, want %q", test.tokens, got, test.want)
			}
		})
	}
}

func TestSessionListExcludesWorkflowGroupsFromSubagentCount(t *testing.T) {
	group := &model.Session{ID: "wf-river-run", Group: true, Subagents: []*model.Session{{ID: "mapper"}, {ID: "reviewer"}}}
	session := &model.Session{ID: "session-workflow", Agent: model.AgentClaude, Subagents: []*model.Session{group}}

	if got := subagentCount(session); got != 2 {
		t.Fatalf("subagentCount() = %d, want two agents excluding workflow group", got)
	}
}

func TestNumericCellsFitStandardColumns(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	subagents := func(count int) []*model.Session {
		result := make([]*model.Session, count)
		for index := range result {
			result[index] = &model.Session{ID: fmt.Sprintf("worker-%d", index)}
		}
		return result
	}
	tests := []struct {
		name    string
		session *model.Session
	}{
		{name: "representative", session: &model.Session{UpdatedAt: now.Add(-1_000 * 24 * time.Hour), Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 1_021_000_000}}}, Cost: model.Cost{USD: 1_000_000_000, Estimated: true}}},
		{name: "rounding boundary", session: &model.Session{Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 999_999_999}}}, Cost: model.Cost{USD: 9_999, Estimated: true}, Subagents: subagents(16)}},
		{name: "maximum scale", session: &model.Session{Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: int64(^uint64(0) >> 1)}}}, Cost: model.Cost{USD: 9_000_000_000_000_000_000, Estimated: true, MissingPricingModels: []string{"future-model"}}, Subagents: subagents(100)}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.session.ID = "lunar"
			test.session.Agent = model.AgentCodex
			columns := listColumns(160, false)
			for index := 4; index < len(columns); index++ {
				cell := fitPlain(sessionCell(test.session, newSessionPresentation(test.session), now, columns[index]), columns[index].width, columns[index].right)
				if width := ansi.StringWidth(cell); width > columns[index].width {
					t.Errorf("%s cell width = %d, want <= %d: %q", columns[index].title, width, columns[index].width, cell)
				}
			}
		})
	}
}

func TestFormatCostPreservesPositiveInfinity(t *testing.T) {
	if got := formatCost(model.Cost{USD: math.Inf(1)}); got != "$∞" {
		t.Fatalf("formatCost(+Inf) = %q, want $∞", got)
	}
}

func TestListColumnsByWidth(t *testing.T) {
	for _, test := range []struct {
		nested bool
		width  int
		want   string
	}{
		{false, 196, "AGENT PROJECT TITLE MODEL STARTED UPDATED SUBS COST"},
		{false, 86, "AGENT PROJECT TITLE MODEL STARTED UPDATED SUBS COST"},
		{false, 85, "AGENT PROJECT TITLE STARTED UPDATED SUBS COST"},
		{false, 76, "AGENT PROJECT TITLE STARTED UPDATED SUBS COST"}, // A terminal of 80.
		{false, 71, "AGENT PROJECT TITLE STARTED SUBS COST"},
		{false, 62, "AGENT PROJECT TITLE STARTED COST"},
		{false, 57, "AGENT TITLE STARTED COST"},
		{false, 48, "AGENT TITLE COST"},
		{true, 76, "AGENT TITLE MODEL STARTED UPDATED COST"},
		{true, 71, "AGENT TITLE MODEL STARTED COST"},
		{true, 62, "AGENT TITLE STARTED COST"},
		{true, 48, "AGENT TITLE COST"},
	} {
		columns := listColumns(test.width, test.nested)
		var titles []string
		for _, column := range columns {
			titles = append(titles, column.title)
		}
		if got := strings.Join(titles, " "); got != test.want || listColumnsWidth(columns) != test.width {
			t.Errorf("nested %t, width %d: %q in %d cells, want %q", test.nested, test.width, got, listColumnsWidth(columns), test.want)
		}
	}
}

func (s *refreshTestSource) Agent() model.AgentKind                                   { return model.AgentClaude }
func (*refreshTestSource) FingerprintContext(context.Context, string) (string, error) { return "", nil }
func (s *refreshTestSource) CacheFingerprint() string                                 { return "test-refresh-parser-v1" }
func (s *refreshTestSource) Roots() []string                                          { return []string{"/workspace"} }
func (s *refreshTestSource) Discover(context.Context) ([]model.Log, error) {
	return []model.Log{{Path: s.session.Path}}, nil
}

func (s *refreshTestSource) Parse(string) (*model.Session, error) { return s.session, nil }
func (s *refreshTestSource) ParseContext(_ context.Context, path string) (*model.Session, error) {
	return s.Parse(path)
}

func (s *refreshTestSource) Reprice(*model.Session) {}

func TestListRowStripsEscapeSequencesFromTitle(t *testing.T) {
	m := NewModel([]*model.Session{{ID: "alert", Agent: model.AgentClaude, Project: "harbor", Title: "\x1b[2JRed\x1b[8m alert"}}, nil)
	content := send(m, tea.WindowSizeMsg{Width: 120, Height: 20}).View().Content // view() would strip a leak.
	if !strings.Contains(content, "Red alert") || strings.Contains(content, "[2J") || strings.Contains(content, "[8m") {
		t.Fatalf("list row kept an escape sequence: %q", content)
	}
}

func TestFilterNarrowsRowsByFuzzyTitle(t *testing.T) {
	sessions := []*model.Session{
		{ID: "lunar", Agent: model.AgentClaude, Project: "observatory", Title: "Map lunar craters"},
		{ID: "ocean", Agent: model.AgentCodex, Project: "harbor", Title: "Chart ocean currents"},
	}
	m := NewModel(sessions, nil)

	m = send(m, use(filterField))
	for _, r := range "lncr" {
		m = send(m, typed(string(r)))
	}

	if len(m.visible) != 1 || m.visible[0].ID != "lunar" {
		t.Fatalf("visible sessions = %#v, want lunar session", m.visible)
	}
	if view := m.View().Content; !strings.Contains(view, "Map lunar craters") || strings.Contains(view, "Chart ocean currents") {
		t.Fatalf("filtered table did not match visible sessions:\n%s", view)
	}
	m = send(m, "enter", "enter")
	if m.detail == nil || detailStateFromScreen(t, m.detail).session.ID != "lunar" {
		t.Fatalf("filtered open selected %#v, want lunar", m.detail)
	}
}

func TestFilterWithoutResultsKeepsTheFocusedSession(t *testing.T) {
	m := send(NewModel([]*model.Session{
		{ID: "first", Agent: model.AgentClaude, Path: "/workspace/first.jsonl", Title: "First lunar survey"},
		{ID: "target", Agent: model.AgentCodex, Path: "/workspace/target.jsonl", Title: "Target lunar survey"},
		{ID: "third", Agent: model.AgentClaude, Path: "/workspace/third.jsonl", Title: "Third ocean survey"},
	}, nil), row(1))
	want := m.selectedIdentity()
	m = send(m, use(filterField), "zzz", "enter", "enter", ageTickMsg{})
	if m.detail != nil || !strings.Contains(view(m), "No sessions match.") {
		t.Fatal(view(m))
	}
	for name, cleared := range map[string]Model{
		"esc": send(m, "esc"), "×": send(m, use("×")), "backspace": send(m, use(filterField), "backspace", "backspace", "backspace"),
	} {
		if got := cleared.selectedIdentity(); got != want {
			t.Errorf("focus after %s = %q, want %q", name, got, want)
		}
	}
}

func TestFocusStartsAtTheNewestRowOrElseAtTheTop(t *testing.T) {
	sessions := []*model.Session{
		{ID: "a", Agent: model.AgentClaude, Path: "a", Title: "Alpha", StartedAt: goldenNow},
		{ID: "m", Agent: model.AgentClaude, Path: "m", Title: "Mike", StartedAt: goldenNow.Add(-time.Hour), UpdatedAt: goldenNow},
		{ID: "z", Agent: model.AgentCodex, Path: "z", Title: "Zulu", StartedAt: goldenNow.Add(-2 * time.Hour)},
	}
	found := NewModel(nil, nil).WithDiscoveryProgress(func() (int, int, bool) { return 0, 0, false })
	found = send(found, tea.WindowSizeMsg{Width: 100, Height: 12}, source.SessionUpdate{Sessions: sessions, DiscoveryComplete: true})
	nested := send(NewModel([]*model.Session{{ID: "root", Subagents: []*model.Session{{ID: "child", Subagents: sessions}}}}, nil),
		"enter", use("Subagents (4)"), row(0), "enter", use("Subagents (3)"))
	for _, m := range []Model{found, nested} {
		for _, test := range []struct {
			inputs []tea.Msg
			row    int
			title  string
		}{
			{nil, 2, "Alpha"},
			{[]tea.Msg{use("STARTED")}, 0, "Alpha"},
			{[]tea.Msg{use("UPDATED")}, 2, "Mike"},
			{[]tea.Msg{use("UPDATED"), use("UPDATED")}, 0, "Mike"},
			{[]tea.Msg{use("COST")}, 0, "Zulu"},
			{[]tea.Msg{use("TITLE")}, 0, "Alpha"},
			{[]tea.Msg{use("TITLE"), use("TITLE"), use("TITLE")}, 2, "Alpha"},
			{[]tea.Msg{row(1), "enter", "esc"}, 1, "Mike"},
		} {
			at := send(m, test.inputs...)
			f := at.frame()
			if line := f.line(f.view.cursor).plain; f.view.cursor != test.row || !strings.Contains(line, test.title) {
				t.Errorf("%v: row %d %q, want row %d %q", test.inputs, f.view.cursor, line, test.row, test.title)
			}
		}
	}
	for _, test := range []struct {
		inputs []tea.Msg
		row    int
		title  string
	}{
		{[]tea.Msg{row(1), use(filterField), "i"}, 0, "Mike"}, // Still listed.
		{[]tea.Msg{row(1), use(filterField), "codex"}, 0, "Zulu"},
		{[]tea.Msg{row(0), use(filterField), "claude"}, 1, "Alpha"},
		{[]tea.Msg{row(0), use("Cost"), use(filterField), "claude", use("Sessions")}, 1, "Alpha"},
		{[]tea.Msg{use("TITLE"), last, use(filterField), "claude"}, 0, "Alpha"},
		{[]tea.Msg{row(1), source.SessionUpdate{RemovedPaths: []string{found.sessions[0].Path}}}, 0, "Mike"},
	} {
		if m := send(found, test.inputs...); m.cursor != test.row || m.visible[m.cursor].Title != test.title {
			t.Errorf("%v: row %d %q, want row %d %q", test.inputs, m.cursor, m.visible[m.cursor].Title, test.row, test.title)
		}
	}
}

func TestListSortingDoesNotMutateCallerOwnedSlice(t *testing.T) {
	first := &model.Session{ID: "zulu", Title: "Zulu", StartedAt: time.Date(2026, time.July, 22, 11, 0, 0, 0, time.UTC)}
	second := &model.Session{ID: "alpha", Title: "Alpha", StartedAt: first.StartedAt.Add(time.Hour)}
	sessions := []*model.Session{first, second}
	m := NewModel(sessions, nil)

	m = clickText(t, m, "TITLE")
	if m.visible[0] != second {
		t.Fatalf("title-sorted first session = %q, want alpha", m.visible[0].ID)
	}
	if sessions[0] != first || sessions[1] != second {
		t.Fatalf("caller-owned session order mutated to %q, %q", sessions[0].ID, sessions[1].ID)
	}
}

func TestHeaderShowsTheSortCycle(t *testing.T) {
	m := NewModel([]*model.Session{{ID: "route", Agent: model.AgentClaude, Subagents: []*model.Session{{ID: "scout"}}}}, nil)
	for _, m := range []Model{m, openSubagents(m)} {
		for _, want := range []string{"STARTED↑", "AGENT↑", "AGENT↓", "STARTED↑"} {
			if arrows := strings.Count(view(m), "↑") + strings.Count(view(m), "↓"); arrows != 1 || !strings.Contains(view(m), want) {
				t.Fatalf("%d arrows, want only %q:\n%s", arrows, want, view(m))
			}
			m = clickText(t, m, "AGENT")
		}
	}
}

func TestSelectionIdentitySurvivesFilterAndResize(t *testing.T) {
	now := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	sessions := []*model.Session{
		{ID: "recent", Agent: model.AgentClaude, Path: "/workspace/recent.jsonl", Title: "Recent lunar survey", StartedAt: now, Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 10}}}},
		{ID: "target", Agent: model.AgentCodex, Path: "/workspace/target.jsonl", Title: "Target lunar survey", StartedAt: now.Add(-time.Hour), Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 500}}}},
		{ID: "large", Agent: model.AgentClaude, Path: "/workspace/large.jsonl", Title: "Large ocean survey", StartedAt: now.Add(-2 * time.Hour), Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 900}}}},
	}
	m := newModelWithClock(sessions, nil, func() time.Time { return now })
	m = send(m, "up")
	want := sessions[1].Identity()

	for _, input := range []tea.Msg{use(filterField), "lunar", tea.WindowSizeMsg{Width: 58, Height: 9}} {
		m = send(m, input)
		if got := m.selectedIdentity(); got != want {
			t.Fatalf("selection after %v = %q, want %q", input, got, want)
		}
	}
	if capacity := m.page; capacity > 0 && (m.cursor < m.offset || m.cursor >= m.offset+capacity) {
		t.Fatalf("selected row is outside window: cursor=%d offset=%d capacity=%d", m.cursor, m.offset, capacity)
	}
}

func TestShortModelsUsesCostliestModel(t *testing.T) {
	session := &model.Session{
		Models:     []string{"claude-cheap", "claude-expensive"},
		ModelCosts: map[string]float64{"claude-cheap": 0.10, "claude-expensive": 2.40},
	}
	if got := shortModels(session); got != "expensive +1" {
		t.Fatalf("shortModels() = %q, want costliest model", got)
	}
}

func TestShortModelsHandlesModelessWorkflowGroup(t *testing.T) {
	group := &model.Session{Group: true, Subagents: []*model.Session{{ID: "observer"}}}
	if got := shortModels(group); got != "—" {
		t.Fatalf("shortModels() = %q, want modeless workflow placeholder", got)
	}
}

func TestMissingPricingIsFlaggedInRowAndOverview(t *testing.T) {
	session := ledgerSession(&model.Session{ID: "lunar", Agent: model.AgentClaude, Project: "starship", Models: []string{"unknown-model"}}, nil, model.Usage{Model: "unknown-model"})
	m := send(NewModel([]*model.Session{session}, nil), tea.WindowSizeMsg{Width: 120, Height: 24})
	if shown := view(m); !strings.Contains(shown, "unknown-mod…!") || !strings.Contains(shown, "$0.00!") {
		t.Fatal(shown)
	}
	if shown := view(send(m, use("Overview"))); !strings.Contains(shown, "$0.00! (partial: no price for 1 model)") {
		t.Fatal(shown)
	}
}

func scrolledSurveyList(t *testing.T) (Model, []*model.Session) {
	t.Helper()
	sessions := make([]*model.Session, 20)
	for index := range sessions {
		sessions[index] = &model.Session{
			ID:        fmt.Sprintf("session-%02d", index),
			Agent:     model.AgentClaude,
			Path:      fmt.Sprintf("/workspace/survey-%02d.jsonl", index),
			Title:     fmt.Sprintf("Survey %02d", index),
			StartedAt: time.Unix(int64(100+index), 0),
		}
	}
	m := NewModel(sessions, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 9}, row(0))
	for range 10 {
		m = send(m, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	}
	if m.offset != 6 || m.cursor != 10 {
		t.Fatalf("setup offset=%d cursor=%d, want offset 6 with row 10 selected", m.offset, m.cursor)
	}
	return m, sessions
}

func TestListBackgroundRefreshKeepsScrollOffset(t *testing.T) {
	for _, test := range []struct {
		name       string
		discovery  bool
		msg        func([]*model.Session) tea.Msg
		wantOffset int
	}{
		{
			name: "live update",
			msg: func(sessions []*model.Session) tea.Msg {
				moved := *sessions[12]
				moved.UpdatedAt = time.Unix(200, 0)
				return source.SessionUpdate{Sessions: []*model.Session{&moved}}
			},
			wantOffset: 6,
		},
		{
			name: "live removal clamps to the new row count",
			msg: func(sessions []*model.Session) tea.Msg {
				var removed []string
				for _, session := range sessions[11:] {
					removed = append(removed, session.Path)
				}
				return source.SessionUpdate{RemovedPaths: removed}
			},
			wantOffset: 6,
		},
		{
			name:      "discovery snapshot",
			discovery: true,
			msg: func(sessions []*model.Session) tea.Msg {
				return source.SessionUpdate{Sessions: append([]*model.Session(nil), sessions...), DiscoveryComplete: true}
			},
			wantOffset: 6,
		},
		{
			name:       "age tick",
			msg:        func([]*model.Session) tea.Msg { return ageTickMsg{} },
			wantOffset: 6,
		},
		{
			name: "manual refresh result",
			msg: func(sessions []*model.Session) tea.Msg {
				return refreshedMsg{sessions: append([]*model.Session(nil), sessions...)}
			},
			wantOffset: 6,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, sessions := scrolledSurveyList(t)
			if test.discovery {
				m = send(m.WithDiscoveryProgress(func() (int, int, bool) { return 0, 0, false }), "up", "down")
			}
			want := sessions[10].Identity()

			m = send(m, test.msg(sessions))

			if m.offset != test.wantOffset || m.selectedIdentity() != want {
				t.Fatalf("offset=%d selected=%q, want offset %d with %q selected", m.offset, m.selectedIdentity(), test.wantOffset, want)
			}
		})
	}
}

func TestListBackgroundRefreshKeepsVisibleSelectionVisible(t *testing.T) {
	m, _ := scrolledSurveyList(t)
	m = send(m, last)
	capacity := m.page
	for range capacity - 1 {
		m = send(m, "up")
	}
	if m.offset != m.count-capacity || m.cursor != m.offset {
		t.Fatalf("setup offset=%d cursor=%d, want the first visible row selected at the bottom", m.offset, m.cursor)
	}
	want := m.selectedIdentity()

	inserted := &model.Session{ID: "session-new", Agent: model.AgentClaude, Path: "/workspace/survey-new.jsonl", Title: "Survey new", StartedAt: time.Unix(200, 0)}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{inserted}})

	if m.selectedIdentity() != want || m.cursor < m.offset || m.cursor >= m.offset+capacity {
		t.Fatalf("cursor=%d offset=%d capacity=%d selected=%q, want %q kept in view", m.cursor, m.offset, capacity, m.selectedIdentity(), want)
	}
}

func TestSessionUpdateUpsertsRowAndKeepsSelection(t *testing.T) {
	m := NewModel([]*model.Session{
		{ID: "first", Agent: model.AgentClaude, Path: "/workspace/first.jsonl", Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 10}}}},
		{ID: "second", Agent: model.AgentCodex, Path: "/workspace/second.jsonl", Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 20}}}},
	}, nil)
	m = send(m, "down")

	replacement := &model.Session{ID: "second", Agent: model.AgentCodex, Path: "/workspace/second.jsonl", Requests: []model.RequestUsage{{Usage: model.Usage{InputTokens: 300}}}}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	if len(m.sessions) != 2 || m.sessions[1].TotalUsage().InputTokens != 300 {
		t.Fatalf("sessions after update = %#v", m.sessions)
	}
	if got := m.selectedIdentity(); got != replacement.Identity() {
		t.Fatalf("selected identity = %q, want updated second row", got)
	}
}

func loadingModel(sessions ...*model.Session) Model {
	m := NewModel(nil, nil).WithDiscoveryProgress(func() (int, int, bool) { return 3, 12, true })
	return send(m, tea.WindowSizeMsg{Width: 100, Height: 12}, source.SessionUpdate{Sessions: sessions, DiscoveryPartial: true})
}

func startedAt(name string, age time.Duration) *model.Session {
	return &model.Session{ID: name, Path: name, Title: name, Agent: model.AgentClaude, StartedAt: goldenNow.Add(-age), Cost: model.Cost{USD: 1}, Requests: []model.RequestUsage{{USD: 1}}}
}

func TestPartialTotalsNeverLookFinal(t *testing.T) {
	newest, oldest := startedAt("newest", 0), startedAt("oldest", time.Hour)
	m := loadingModel(newest)
	for tab, want := range map[use]string{"Overview": "$1.00 so far", "Sessions": "loading 3/12 logs", "Cost": "total so far"} {
		if shown := view(send(m, tab)); !strings.Contains(shown, want) || !strings.Contains(shown, "loading 3/12 logs") {
			t.Errorf("%s misses %q:\n%s", tab, want, shown)
		}
	}
	if shown := view(send(m, use(filterField), "zzz")); !strings.Contains(shown, "No sessions match yet.") {
		t.Errorf("a filter without a match while loading:\n%s", shown)
	}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{oldest, newest}, DiscoveryComplete: true})
	for tab, want := range map[use]string{"Overview": "$2.00", "Sessions": "oldest", "Cost": "total"} {
		if shown := view(send(m, tab)); !strings.Contains(shown, want) || strings.Contains(shown, "so far") || strings.Contains(shown, "loading") {
			t.Errorf("%s of a complete list:\n%s", tab, shown)
		}
	}
}

func TestPartialListKeepsTheFocusAfterTheFirstInput(t *testing.T) {
	a, b, c, d := startedAt("a", 4*time.Hour), startedAt("b", 3*time.Hour), startedAt("c", 2*time.Hour), startedAt("d", time.Hour)
	more := source.SessionUpdate{Sessions: []*model.Session{a, b, c, d}, DiscoveryPartial: true}

	if m := send(loadingModel(b, c), more); m.visible[m.cursor] != d {
		t.Errorf("untouched focus is on %q, want the newest session", m.visible[m.cursor].Title)
	}
	moved := send(loadingModel(b, c), "up", more)
	if moved.visible[moved.cursor] != b {
		t.Errorf("moved focus is on %q, want the row that had it", moved.visible[moved.cursor].Title)
	}
	more.DiscoveryPartial, more.DiscoveryComplete = false, true
	if m := send(moved, more); m.visible[m.cursor] != b {
		t.Errorf("focus after the load is on %q, want the row that had it", m.visible[m.cursor].Title)
	}
}

func TestPartialListReloadsTheOpenSessionOnlyWhenItGainsSubagents(t *testing.T) {
	registry := source.NewRegistry(nil, source.Options{})
	parent, linked := startedAt("parent", time.Hour), startedAt("parent", time.Hour)
	linked.Subagents = []*model.Session{startedAt("child", 0)}
	m := loadingModel(parent)
	m.registry = registry
	m = send(m, "enter")
	m = send(m, detailLoadedMsg{generation: m.detailGeneration, session: cloneSession(parent)})

	same, cmd := step(m, source.SessionUpdate{Sessions: []*model.Session{startedAt("old", 9*time.Hour), startedAt("parent", time.Hour)}, DiscoveryPartial: true})
	if cmd != nil || same.detail == nil {
		t.Fatal("an unchanged open session was loaded again")
	}
	if _, cmd = step(same, source.SessionUpdate{Sessions: []*model.Session{linked}, DiscoveryComplete: true}); cmd == nil {
		t.Fatal("the open session did not load its new subagent")
	}
}

func TestUnreadableLogsAreCounted(t *testing.T) {
	m := send(loadingModel(), source.SessionUpdate{Sessions: []*model.Session{startedAt("a", 0)}, DiscoveryComplete: true, Unreadable: 2})
	if shown := view(m); !strings.Contains(shown, "skipped 2 unreadable logs") {
		t.Fatalf("missing the count of unreadable logs:\n%s", shown)
	}
}

func TestLeavingASessionCancelsItsLoad(t *testing.T) {
	parent := startedAt("parent", time.Hour)
	parent.Subagents = []*model.Session{startedAt("child", 0)}
	m := send(NewModel([]*model.Session{parent}, source.NewRegistry(nil, source.Options{})), "enter")
	visit := m.detailLoad.ctx
	m = send(m, detailLoadedMsg{generation: m.detailGeneration, session: cloneSession(parent)}, use("Subagents (1)"), row(0), "enter")
	child := detailStateFromScreen(t, m.detail)
	stopped := false
	stop := child.stopLoad
	child.stopLoad = func() { stopped = true; stop() }

	if m = send(m, "esc"); !stopped || visit.Err() != nil {
		t.Fatalf("leaving the subagent: stopped its load = %t, session context = %v", stopped, visit.Err())
	}
	if m = send(m, "esc"); m.detail != nil || visit.Err() == nil {
		t.Fatal("leaving the session did not cancel its load")
	}
}

func TestAnActiveSessionLoadsAgainOnlyAfterTheRunningLoad(t *testing.T) {
	session := startedAt("active", time.Hour)
	m := send(NewModel([]*model.Session{session}, source.NewRegistry(nil, source.Options{})), "enter")
	loading := m.detailGeneration

	m, cmd := step(m, source.SessionUpdate{Sessions: []*model.Session{startedAt("active", time.Hour)}})
	if cmd != nil || m.detailGeneration != loading {
		t.Fatal("a change replaced the running load")
	}
	m, cmd = step(m, detailLoadedMsg{generation: loading, session: cloneSession(session)})
	if cmd == nil || m.detailGeneration == loading || detailStateFromScreen(t, m.detail).loadStatus != detailStatusLoaded {
		t.Fatal("the finished load must show and start the next one")
	}
	if _, cmd = step(m, detailLoadedMsg{generation: m.detailGeneration, session: cloneSession(session)}); cmd != nil {
		t.Fatal("an unchanged session was loaded again")
	}
}

func messagesOf(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		return []tea.Msg{cmd()}
	}
	var messages []tea.Msg
	for _, cmd := range batch {
		messages = append(messages, messagesOf(cmd)...)
	}
	return messages
}

func TestAnOpenSubagentLoadsWhileItsActiveSessionLoadsAgain(t *testing.T) {
	parent := startedAt("parent", time.Hour)
	parent.Subagents = []*model.Session{startedAt("child", 0)}
	m := send(NewModel([]*model.Session{parent}, source.NewRegistry(nil, source.Options{})), "enter", use("Subagents (1)"), row(0), "enter")
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{cloneSession(parent)}})

	m, cmd := step(m, detailLoadedMsg{generation: m.detailGeneration, session: cloneSession(parent)})

	for _, message := range messagesOf(cmd) {
		if child, ok := message.(childDetailLoadedMsg); ok && child.detailGeneration == m.detailGeneration {
			return
		}
	}
	t.Fatal("the load of the open subagent is missing or outdated")
}

func TestLoadingNeverClosesTheOpenSession(t *testing.T) {
	m := send(loadingModel(startedAt("mirror-b", 0)), "enter")
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{startedAt("mirror-a", 0)}, DiscoveryPartial: true})
	if m.detail == nil {
		t.Fatal("the open session closed when the list chose another mirror")
	}
}

func TestTimelineShowsHowFarItsLoadIs(t *testing.T) {
	m := send(NewModel([]*model.Session{startedAt("long", 0)}, source.NewRegistry(nil, source.Options{})), "enter")
	progress := detailStateFromScreen(t, m.detail).progress
	progress.total.Store(200)
	progress.read.Store(86)
	if shown := view(send(m, detailTickMsg{})); !strings.Contains(shown, "Loading timeline… 43%") {
		t.Fatalf("missing the progress of the load:\n%s", shown)
	}
}

func TestSessionUpdateReattributesOwnershipAcrossFullSet(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	currentOwner := &model.Session{
		ID: "session-current", Agent: model.AgentClaude, Path: "/workspace/current.jsonl",
		StartedAt: started.Add(time.Minute), Requests: []model.RequestUsage{request},
	}
	replay := &model.Session{
		ID: "session-replay", Agent: model.AgentClaude, Path: "/workspace/replay.jsonl",
		StartedAt: started.Add(2 * time.Minute), Requests: []model.RequestUsage{request},
	}
	source.AttributeOwnership([]*model.Session{currentOwner, replay})
	m := NewModel([]*model.Session{currentOwner, replay}, nil)

	earlier := &model.Session{
		ID: "session-earlier", Agent: model.AgentClaude, Path: "/workspace/earlier.jsonl",
		StartedAt: started, Requests: []model.RequestUsage{request},
	}
	send(m, source.SessionUpdate{Sessions: []*model.Session{earlier}})

	if earlier.DuplicatedCount != 0 || currentOwner.DuplicatedCount != 1 || replay.DuplicatedCount != 1 ||
		len(currentOwner.DuplicatedOwners) != 1 || len(replay.DuplicatedOwners) != 1 ||
		currentOwner.DuplicatedOwners[0].SessionID != earlier.ID ||
		replay.DuplicatedOwners[0].SessionID != earlier.ID {
		t.Fatalf("live attribution = earlier %#v, current %#v, replay %#v", earlier, currentOwner, replay)
	}
}

func TestSessionUpdateReattributesOwnershipAfterRemoval(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	origin := &model.Session{
		ID: "session-origin", Agent: model.AgentClaude, Path: "/workspace/origin.jsonl",
		StartedAt: started, Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	replay := &model.Session{
		ID: "session-replay", Agent: model.AgentClaude, Path: "/workspace/replay.jsonl",
		StartedAt: started.Add(time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	source.AttributeOwnership([]*model.Session{origin, replay})
	m := NewModel([]*model.Session{origin, replay}, nil)

	m = send(m, source.SessionUpdate{RemovedPaths: []string{origin.Path}})

	if len(m.sessions) != 1 || m.sessions[0] != replay || replay.DuplicatedCount != 0 ||
		len(replay.DuplicatedOwners) != 0 {
		t.Fatalf("removal attribution = sessions %#v, replay %#v; want remaining replay to own request", m.sessions, replay)
	}
}

func TestSessionUpdateReattributesOwnershipAfterOriginMutation(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	origin := &model.Session{
		ID: "session-origin", Agent: model.AgentClaude, Path: "/workspace/origin.jsonl",
		StartedAt: started, Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	replay := &model.Session{
		ID: "session-replay", Agent: model.AgentClaude, Path: "/workspace/replay.jsonl",
		StartedAt: started.Add(time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	source.AttributeOwnership([]*model.Session{origin, replay})
	m := NewModel([]*model.Session{origin, replay}, nil)
	replacement := cloneSession(origin)
	replacement.StartedAt = started.Add(2 * time.Minute)

	send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	if replay.DuplicatedCount != 0 || replacement.DuplicatedCount != 1 ||
		len(replacement.DuplicatedOwners) != 1 ||
		replacement.DuplicatedOwners[0].SessionID != replay.ID {
		t.Fatalf("mutated-origin attribution = replacement %#v, replay %#v; want replay to become owner", replacement, replay)
	}
}

func TestLiveUpdateKeepsTheNewestAttribution(t *testing.T) {
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	origin := &model.Session{ID: "origin", Path: "/workspace/origin.jsonl", StartedAt: goldenNow, Requests: []model.RequestUsage{request}}
	replay := &model.Session{ID: "replay", Path: "/workspace/replay.jsonl", StartedAt: goldenNow.Add(time.Minute), Requests: []model.RequestUsage{request}}
	source.AttributeOwnership([]*model.Session{origin, replay})
	m := NewModel([]*model.Session{origin, replay}, nil)

	grown := cloneSession(replay)
	grown.Requests, grown.DuplicatedCount = []model.RequestUsage{request, model.RequestUsage{MessageID: "message-own"}}, 0
	m, older := m.update(source.SessionUpdate{RemovedPaths: []string{origin.Path}})
	m, newer := m.update(source.SessionUpdate{Sessions: []*model.Session{origin, grown}})
	if grown.DuplicatedCount != 1 {
		t.Fatal("a changed session shows its gross cost until the attribution arrives")
	}
	for _, result := range []tea.Msg{newer(), older()} {
		if m = send(m, result); grown.DuplicatedCount != 1 || replay.DuplicatedCount != 1 || len(grown.DuplicatedRequests) != 2 {
			t.Fatalf("a stale attribution replaces a newer one: %+v", grown)
		}
	}
}

func TestUnrelatedLiveUpdateRefreshesOpenCostOwnership(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	currentOwner := &model.Session{
		ID: "session-current", Agent: model.AgentClaude, Path: "/workspace/current.jsonl",
		StartedAt: started.Add(time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	replay := &model.Session{
		ID: "session-replay", Agent: model.AgentClaude, Path: "/workspace/replay.jsonl",
		StartedAt: started.Add(2 * time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	source.AttributeOwnership([]*model.Session{currentOwner, replay})
	m := NewModel([]*model.Session{currentOwner, replay}, nil)
	m = send(m, "enter", use("Cost"))

	earlier := &model.Session{
		ID: "session-earlier", Agent: model.AgentClaude, Path: "/workspace/earlier.jsonl", Title: "Earlier origin",
		StartedAt: started, Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{earlier}})

	view := ansi.Strip(m.detail.frame().render(nil))
	if !strings.Contains(view, "owned: $0.00") ||
		!strings.Contains(view, "replayed −$0.25, 1 request, from Earlier origin (session-earlier)") {
		t.Fatalf("open Cost tab did not refresh indirect ownership:\n%s", view)
	}
}

func TestUnrelatedLiveUpdateRefreshesOwnershipInBuriedRootDetail(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	child := &model.Session{ID: "session-child", Agent: model.AgentClaude}
	currentOwner := &model.Session{
		ID: "session-current", Agent: model.AgentClaude, Path: "/workspace/current.jsonl",
		StartedAt: started.Add(time.Minute), Cost: model.Cost{USD: 0.25},
		Requests: []model.RequestUsage{request}, Subagents: []*model.Session{child},
	}
	replay := &model.Session{
		ID: "session-replay", Agent: model.AgentClaude, Path: "/workspace/replay.jsonl",
		StartedAt: started.Add(2 * time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	source.AttributeOwnership([]*model.Session{currentOwner, replay})
	m := NewModel([]*model.Session{currentOwner, replay}, nil)
	root := newDetailState(currentOwner, 100, 30, m.styles)
	root.tab = tabCost
	root.rebuild()
	m.detailStack = []detailScreen{root}
	m.detail = newDetailState(child, 100, 30, m.styles)

	earlier := &model.Session{
		ID: "session-earlier", Agent: model.AgentClaude, Path: "/workspace/earlier.jsonl", Title: "Earlier origin",
		StartedAt: started, Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{earlier}})

	buried := detailStateFromScreen(t, m.detailStack[0])
	view := ansi.Strip(buried.frame().render(nil))
	if !strings.Contains(view, "owned: $0.00") ||
		!strings.Contains(view, "replayed −$0.25, 1 request, from Earlier origin (session-earlier)") {
		t.Fatalf("buried Cost tab did not refresh indirect ownership:\n%s", view)
	}
	if detailStateFromScreen(t, m.detail).session != child {
		t.Fatalf("buried-root refresh replaced active child detail: %#v", m.detail)
	}
}

func TestPendingDetailLoadCannotRestoreStaleOwnership(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	currentOwner := &model.Session{
		ID: "session-current", Agent: model.AgentClaude, Path: "/workspace/current.jsonl",
		StartedAt: started.Add(time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	replay := &model.Session{
		ID: "session-replay", Agent: model.AgentClaude, Path: "/workspace/replay.jsonl",
		StartedAt: started.Add(2 * time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	source.AttributeOwnership([]*model.Session{currentOwner, replay})
	m := NewModel([]*model.Session{currentOwner, replay}, nil)
	m = send(m, "enter")
	staleLoad := cloneSession(currentOwner)
	staleLoad.Events = []model.Event{{Kind: model.EventAssistantText, Text: "Loaded timeline"}}

	earlier := &model.Session{
		ID: "session-earlier", Agent: model.AgentClaude, Path: "/workspace/earlier.jsonl", Title: "Earlier origin",
		StartedAt: started, Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{earlier}})
	m = send(m, detailLoadedMsg{
		generation: m.detailGeneration,
		session:    staleLoad,
	})
	m = send(m, use("Cost"))

	view := ansi.Strip(m.detail.frame().render(nil))
	if !strings.Contains(view, "owned: $0.00") ||
		!strings.Contains(view, "replayed −$0.25, 1 request, from Earlier origin (session-earlier)") {
		t.Fatalf("pending detail load restored stale ownership:\n%s", view)
	}
}

func TestUnrelatedLiveUpdateDoesNotRebuildUnchangedOpenTimeline(t *testing.T) {
	open := &model.Session{
		ID: "open", Agent: model.AgentClaude, Path: "/workspace/open.jsonl",
		Events: []model.Event{{Kind: model.EventUser, Text: "Open timeline"}},
	}
	m := NewModel([]*model.Session{open}, nil)
	m = send(m, "enter")
	detail := detailStateFromScreen(t, m.detail)
	detail.lines[0].text = "cached timeline row"

	other := &model.Session{ID: "other", Agent: model.AgentClaude, Path: "/workspace/other.jsonl"}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{other}})

	if got := detailStateFromScreen(t, m.detail).lines[0].text; got != "cached timeline row" {
		t.Fatalf("unrelated update rebuilt unchanged timeline row as %q", got)
	}
}

func TestUnrelatedLiveUpdateKeepsOpenDetailState(t *testing.T) {
	open := &model.Session{ID: "open", Agent: model.AgentClaude, Path: "/workspace/open.jsonl", Events: []model.Event{{Kind: model.EventUser, Text: "Open"}}}
	other := &model.Session{ID: "other", Agent: model.AgentCodex, Path: "/workspace/other.jsonl"}
	m := NewModel([]*model.Session{open, other}, nil)
	m = send(m, "enter")
	detail := detailStateFromScreen(t, m.detail)
	detail.events.toggle("kept")

	replacement := cloneSession(other)
	replacement.Title = "Updated other"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})

	if m.detail == detail || !detailStateFromScreen(t, m.detail).events.expanded("kept") {
		t.Fatalf("unrelated update replaced open detail state: %#v", m.detail)
	}
}

func TestMatchingLiveUpdatePreservesDetailAndRemovalReturnsToList(t *testing.T) {
	open := &model.Session{ID: "open", Agent: model.AgentClaude, Path: "/workspace/open.jsonl", Title: "Before", Events: []model.Event{{Kind: model.EventUser, Text: "Open"}}}
	m := NewModel([]*model.Session{open}, nil)
	m = send(m, "enter")
	detail := detailStateFromScreen(t, m.detail)
	detail.events = newFolds(true)
	detail.events.toggle("kept")

	replacement := cloneSession(open)
	replacement.Title = "After"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	if m.detail == nil || detailStateFromScreen(t, m.detail).session.Title != "After" || detailStateFromScreen(t, m.detail).events.expanded("kept") || !detailStateFromScreen(t, m.detail).events.open {
		t.Fatalf("matching update lost detail state: %#v", m.detail)
	}

	m = send(m, source.SessionUpdate{RemovedPaths: []string{open.Path}})
	if m.detail != nil {
		t.Fatalf("removed open session left detail active: detail %#v", m.detail)
	}
}

func TestLiveUpdateKeepsDrilledDetailWhenOpenSessionIdentityChanges(t *testing.T) {
	path := "/workspace/session.jsonl"
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/agent-scout.jsonl", Title: "Scout"}
	unnamed := &model.Session{
		Agent: model.AgentClaude, Path: path, Title: "Before first session ID",
		Subagents: []*model.Session{child}, Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}},
	}
	m := NewModel([]*model.Session{unnamed}, nil)
	m.detailStack = []detailScreen{newDetailState(unnamed, m.width, m.height, m.styles)}
	m.detail = newDetailState(child, m.width, m.height, m.styles)

	named := cloneSession(unnamed)
	named.ID = "session-a"
	named.Title = "After first session ID"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{named}})

	if m.detail == nil || len(m.detailStack) != 1 {
		t.Fatalf("identity change closed the drilled detail: screen %v stack %d", m.detail, len(m.detailStack))
	}
	if root := detailStateFromScreen(t, m.detailStack[0]).session; root != named {
		t.Fatalf("open root = %#v, want the renamed session", root)
	}
	if top := detailStateFromScreen(t, m.detail).session; top != named.Subagents[0] {
		t.Fatalf("drilled child = %#v, want the renamed session's child", top)
	}
}

func TestLiveUpdateReloadsOpenDetailWhoseIdentityChanged(t *testing.T) {
	path := "/workspace/session.jsonl"
	unnamed := &model.Session{Agent: model.AgentClaude, Path: path, Title: "Before first session ID"}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: unnamed,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Loaded " + loaded.ID}}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{unnamed}, registry)
	m, load := step(m, "enter")
	m = send(m, load())

	named := &model.Session{ID: "session-a", Agent: model.AgentClaude, Path: path, Title: "After first session ID"}
	m, reload := step(m, source.SessionUpdate{Sessions: []*model.Session{named}})
	if reload == nil {
		t.Fatal("identity change did not reload the open detail")
	}
	m = send(m, reload())

	got := detailStateFromScreen(t, m.detail).session
	if got.ID != "session-a" || len(got.Events) != 1 || got.Events[0].Text != "Loaded session-a" {
		t.Fatalf("open detail after identity change = %#v, want the reloaded session-a", got)
	}
}

func TestManualRefreshThatDropsOpenSessionReturnsToList(t *testing.T) {
	now := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	open := &model.Session{ID: "open", Agent: model.AgentClaude, Path: "/workspace/open.jsonl", Title: "Open", StartedAt: now}
	other := &model.Session{ID: "other", Agent: model.AgentClaude, Path: "/workspace/other.jsonl", Title: "Other", StartedAt: now.Add(-time.Hour)}
	m := NewModel([]*model.Session{open, other}, nil)
	m = send(m, "enter")
	if got := detailStateFromScreen(t, m.detail).session; got != open {
		t.Fatalf("opened session = %#v, want open", got)
	}
	m.refreshGeneration = 1

	m = send(m, refreshedMsg{generation: 1, sessions: []*model.Session{other}})

	if m.detail != nil || m.detailStack != nil {
		t.Fatalf("refresh without the open session left detail active: detail %#v", m.detail)
	}
}

func TestManualRefreshReloadsOpenDetail(t *testing.T) {
	open := &model.Session{ID: "open", Agent: model.AgentClaude, Path: "/workspace/open.jsonl", Title: "Open"}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: open,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			loaded.Events = []model.Event{{Kind: model.EventUser, Text: "Loaded " + loaded.Title}}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{open}, registry)
	m, load := step(m, "enter")
	m = send(m, load())
	m.refreshGeneration = 1

	refreshed := cloneSession(open)
	refreshed.Title = "Refreshed"
	m, reload := step(m, refreshedMsg{generation: 1, sessions: []*model.Session{refreshed}})
	if reload == nil {
		t.Fatal("refresh did not reload the open detail")
	}
	m = send(m, reload())

	got := detailStateFromScreen(t, m.detail).session
	if got.Title != "Refreshed" || len(got.Events) != 1 || got.Events[0].Text != "Loaded Refreshed" {
		t.Fatalf("open detail after refresh = %#v, want the reloaded refreshed session", got)
	}
}

func TestManualRefreshRediscoversSessions(t *testing.T) {
	adapter := &refreshTestSource{session: &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Old title"}}
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{Workers: 1})
	m := NewModel([]*model.Session{adapter.session}, registry)
	adapter.session = &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Fresh title", Messages: 1}

	m, cmd := step(m, use("↻ refresh"))
	if cmd == nil {
		t.Fatal("refresh returned no command")
	}
	m = send(m, cmd())

	if len(m.sessions) != 1 || m.sessions[0].Title != "Fresh title" {
		t.Fatalf("sessions after refresh = %#v", m.sessions)
	}
}

func TestManualRefreshUpdatesOwnershipInOpenDetail(t *testing.T) {
	started := time.Date(2026, time.July, 24, 10, 0, 0, 0, time.UTC)
	request := model.RequestUsage{MessageID: "message-shared", RequestID: "request-shared", USD: 0.25}
	current := &model.Session{
		ID: "session-current", Agent: model.AgentClaude, Path: "/workspace/current.jsonl",
		StartedAt: started.Add(time.Minute), Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	m := NewModel([]*model.Session{current}, nil)
	m = send(m, "enter", use("Cost"))
	m.refreshGeneration = 1

	refreshedCurrent := cloneSession(current)
	earlier := &model.Session{
		ID: "session-earlier", Agent: model.AgentClaude, Path: "/workspace/earlier.jsonl", Title: "Earlier origin",
		StartedAt: started, Cost: model.Cost{USD: 0.25}, Requests: []model.RequestUsage{request},
	}
	refreshed := []*model.Session{refreshedCurrent, earlier}
	source.AttributeOwnership(refreshed)
	m = send(m, refreshedMsg{generation: 1, sessions: refreshed})

	view := ansi.Strip(m.detail.frame().render(nil))
	if !strings.Contains(view, "owned: $0.00") ||
		!strings.Contains(view, "replayed −$0.25, 1 request, from Earlier origin (session-earlier)") {
		t.Fatalf("manual refresh left open Cost ownership stale:\n%s", view)
	}
}

func TestLiveUpdateInvalidatesOlderRefreshResult(t *testing.T) {
	m := NewModel([]*model.Session{{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Initial"}}, nil)
	m.refreshGeneration = 1

	live := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Live"}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{live}})
	stale := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Stale refresh"}
	m = send(m, refreshedMsg{generation: 1, sessions: []*model.Session{stale}})

	if got := m.sessions[0].Title; got != "Live" {
		t.Fatalf("title after stale refresh = %q, want live update", got)
	}
}

func TestLiveUpdateThatSupersedesRefreshClearsRefreshingStatus(t *testing.T) {
	adapter := &refreshTestSource{session: &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Initial"}}
	registry := source.NewRegistry([]source.Source{adapter}, source.Options{Workers: 1})
	m := NewModel([]*model.Session{adapter.session}, registry)
	m, refresh := step(m, use("↻ refresh"))

	live := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Live"}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{live}}, refresh())

	if m.status != "" {
		t.Fatalf("status after superseded refresh = %q", m.status)
	}
}

func TestSessionUpdateReplacesPathWhoseIdentityChanged(t *testing.T) {
	path := "/workspace/session.jsonl"
	unnamed := &model.Session{Agent: model.AgentClaude, Path: path, Title: "Before first session ID"}
	m := NewModel([]*model.Session{unnamed}, nil)

	named := &model.Session{ID: "session-a", Agent: model.AgentClaude, Path: path, Title: "After first session ID"}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{named}})

	if len(m.sessions) != 1 || m.sessions[0] != named {
		t.Fatalf("sessions after identity change = %#v, want one row for the path", m.sessions)
	}
}

func TestNewerDetailLoadSupersedesOlderResult(t *testing.T) {
	current := &model.Session{ID: "lunar", Agent: model.AgentClaude, Path: "/workspace/session.jsonl", Title: "Current"}
	m := NewModel([]*model.Session{current}, nil)
	m.detail = newDetailState(current, m.width, m.height, m.styles)
	m.detailGeneration = 2

	newer := cloneSession(current)
	newer.Events = []model.Event{{Kind: model.EventAssistantText, Text: "newer"}}
	m = send(m, detailLoadedMsg{generation: 2, session: newer})
	older := cloneSession(current)
	older.Events = []model.Event{{Kind: model.EventAssistantText, Text: "older"}}
	m = send(m, detailLoadedMsg{generation: 1, session: older})

	if got := detailStateFromScreen(t, m.detail).session.Events[0].Text; got != "newer" {
		t.Fatalf("detail after stale load = %q, want newer", got)
	}
}

func TestAgeTickRefreshesRelativeAge(t *testing.T) {
	started := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	lunar := &model.Session{ID: "lunar", UpdatedAt: started, Events: []model.Event{{Timestamp: started, Kind: model.EventUser, Text: "Survey"}}}
	lunar.Subagents = []*model.Session{{ID: "scout", UpdatedAt: started}}
	for _, open := range [][]tea.Msg{nil, {"enter"}, {"enter", use("Subagents (1)")}, {"enter", use("Overview")}} {
		now := started.Add(30 * time.Second)
		m := send(newModelWithClock([]*model.Session{lunar}, nil, func() time.Time { return now }), open...)
		if !strings.Contains(view(m), "now") {
			t.Fatalf("initial view missing now age:\n%s", view(m))
		}
		now = now.Add(2 * time.Minute)

		m = send(m, ageTickMsg{})
		if !strings.Contains(view(m), "2m") {
			t.Fatalf("ticked view missing updated age:\n%s", view(m))
		}
	}
}

func TestModelCellKeepsPricingMarkers(t *testing.T) {
	const selected = "gemini-4-hydrogen-tiered-high"
	session := &model.Session{
		Agent: model.AgentAgy, Models: []string{selected, "gemini-4-neon"},
		Cost: model.Cost{MissingPricingModels: []string{selected}},
	}
	if got := shortModelName(selected); got != selected {
		t.Fatalf("shortModelName(%q) = %q, want the full Gemini model name", selected, got)
	}
	for _, width := range []int{listModelWidth, 9} {
		cell := selectedModelLabel(session, session.Cost).fit(width)
		if ansi.StringWidth(cell) != width || !strings.HasPrefix(cell, "gemi") || !strings.HasSuffix(cell, " +1!") {
			t.Fatalf("model cell = %q, want the Gemini prefix and +1! in %d cells", cell, width)
		}
	}
}

func TestCostAgentLabelUsesAgentColor(t *testing.T) {
	m := newModelWithClockAndTheme([]*model.Session{
		ledgerSession(&model.Session{Agent: model.AgentCodex}, cost.Table{"gpt-5": {Input: 1}}, model.Usage{Model: "gpt-5", InputTokens: 1}),
		ledgerSession(&model.Session{Agent: model.AgentClaude}, nil, model.Usage{}),
	}, nil, time.Now, themes["default"])
	m = send(m, use("Cost"))
	if !strings.Contains(m.View().Content, m.styles.agentStyle(model.AgentClaude).Render("  claude")) {
		t.Fatal(m.View().Content)
	}
}

func TestLiveOwnershipReconcilesDescendantsAndOpenCopies(t *testing.T) {
	request := model.RequestUsage{MessageID: "shared", Usage: model.Usage{InputTokens: 2}, USD: 0.25}
	child := &model.Session{ID: "child", Path: "/workspace/child", StartedAt: goldenNow, Requests: []model.RequestUsage{request}, Cost: model.Cost{USD: 0.25}}
	parent := &model.Session{ID: "parent", Path: "/workspace/parent", Subagents: []*model.Session{{ID: "group", Group: true, Subagents: []*model.Session{child}}}}
	origin := &model.Session{ID: "origin", Path: "/workspace/earlier", StartedAt: goldenNow.Add(-time.Minute), Requests: child.Requests, Cost: child.Cost}
	m := NewModel([]*model.Session{parent}, nil)
	root := newDetailState(cloneSession(parent), 100, 30, m.styles)
	root.tab = tabCost
	root.rebuild()
	m.detailStack = []detailScreen{root}
	m.detail = newDetailState(cloneSession(child), 100, 30, m.styles)
	m, cmd := m.update(source.SessionUpdate{Sessions: []*model.Session{origin}})
	result := cmd()
	if child.DuplicatedCount != 0 {
		t.Fatal("background attribution mutated the visible child")
	}
	m = send(m, result)
	for _, s := range []*model.Session{parent, m.detailRoot().session, detailStateFromScreen(t, m.detail).session} {
		if s.OwnedUsage().TotalTokens() != 0 || s.OwnedCost().USD != 0 || s.TotalCost().USD != 0.25 {
			t.Errorf("%s: owned tokens %d, USD %g, gross %g", s.ID, s.OwnedUsage().TotalTokens(), s.OwnedCost().USD, s.TotalCost().USD)
		}
	}
	if view := ansi.Strip(m.detailRoot().frame().render(nil)); !strings.Contains(view, "replayed total: −$0.25") {
		t.Errorf("Cost did not explain the difference:\n%s", view)
	}
}

func TestProgressUsesOnlyTheSummaryByteBound(t *testing.T) {
	registry := source.NewRegistry([]source.Source{detailTestSource{}}, source.Options{})
	for _, size := range []int64{0, 42} {
		progress := &loadProgress{}
		session := &model.Session{Agent: model.AgentClaude, Path: "/workspace/db/one", SourceSize: size}
		if err := loadNode(t.Context(), progress, registry, session); err != nil {
			t.Fatal(err)
		}
		if progress.total.Load() != size {
			t.Fatalf("byte bound=%d, want %d", progress.total.Load(), size)
		}
	}
}
