package tui

import (
	"cmp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

// ledgerSession gives session one request per usage and prices them as its adapter
// does.
func ledgerSession(session *model.Session, table cost.Table, usages ...model.Usage) *model.Session {
	session.Requests = nil
	for _, usage := range usages {
		session.Requests = append(session.Requests, model.RequestUsage{Usage: usage})
	}
	// Pricing visits subagents too, but they keep the prices of their own table.
	subagents := session.Subagents
	session.Subagents = nil
	defer func() { session.Subagents = subagents }()
	calculator := cost.NewCalculator(table)
	switch session.Agent {
	case model.AgentCodex:
		calculator.ApplySessionCodex(session, "gpt-5")
	case model.AgentAgy:
		calculator.ApplySessionAgy(session)
	default:
		calculator.ApplySession(session)
	}
	return session
}

func costSessionLines(session *model.Session, by model.Dimensions) []detailLine {
	detail := newDetailState(session, 120, 80, styles{})
	detail.by = by
	detail.openTab(tabCost)
	return detail.lines
}

func TestCostShowsTheRatesOfEachModel(t *testing.T) {
	root := ledgerSession(&model.Session{ID: "root", Agent: model.AgentClaude, Path: "/workspace/root.jsonl"}, cost.Table{"atlas": {Input: 0.01}}, model.Usage{Model: "atlas", InputTokens: 100})
	m := send(NewModel([]*model.Session{root}, nil), tea.WindowSizeMsg{Width: 100, Height: 30}, "enter", use("Cost"))
	for _, want := range []string{"atlas", "100 × $10000/Mtok ≈ $1.00"} {
		if !strings.Contains(view(m), want) {
			t.Fatalf("missing %q:\n%s", want, view(m))
		}
	}
	replacement := ledgerSession(cloneSession(root), nil, model.Usage{Model: "borealis", InputTokens: 20}, model.Usage{Model: "atlas", InputTokens: 200})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	for _, want := range []string{"borealis", "20 · price unavailable", "atlas", "200 · price unavailable"} {
		if !strings.Contains(view(m), want) {
			t.Fatalf("stale rates, missing %q:\n%s", want, view(m))
		}
	}
	if m = send(m, use("model")); strings.Contains(view(m), "atlas") || !strings.Contains(view(m), "total") {
		t.Fatalf("without dimensions only the total stays:\n%s", view(m))
	}
}

func TestCostRoundTripDoesNotDisableTimelineTailFollowing(t *testing.T) {
	root := &model.Session{ID: "root", Agent: model.AgentClaude, Path: "/workspace/root.jsonl", Events: []model.Event{{Kind: model.EventUser, Text: "First"}}}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, "enter", use("Cost"), use("Timeline"))
	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Second"})
	previous := detailStateFromScreen(t, m.detail)
	pos := previous.position()
	if !pos.tail {
		t.Fatal("fixture must follow tail before refresh")
	}
	detail := previous.withSession(replacement, nil, goldenNow, pos)
	if detail.cursor != len(detail.rendered)-1 || !detail.followingTail() {
		t.Fatalf("refresh stopped following: focus=%d total=%d following=%t", detail.cursor, len(detail.rendered), detail.followingTail())
	}
}

func TestCostGroupsTheFilteredSessions(t *testing.T) {
	small := ledgerSession(&model.Session{ID: "moon", Agent: model.AgentClaude, Title: "Moon", UpdatedAt: goldenNow}, nil, model.Usage{Model: "atlas", CostUSD: new(1.0)})
	large := ledgerSession(&model.Session{ID: "sun", Agent: model.AgentFreeHand, Title: "Sun"}, nil, model.Usage{Model: "orbit", CostUSD: new(3.0)})
	m := send(NewModel([]*model.Session{large, small}, nil), tea.WindowSizeMsg{Width: 80, Height: 18}, use("Cost"))
	labels := func(m Model) string {
		var labels []string
		for _, row := range m.costs.rows {
			labels = append(labels, costLabel(row.CostGroup))
		}
		return strings.Join(labels, ", ")
	}
	for _, step := range []struct{ toggle, want string }{
		{"", "total, freehand, claude"},
		{"model", "total, freehand, orbit, claude, atlas"},
		{"agent", "total, orbit, atlas"},
		{"model", "total"},
		{"session", "total, Sun, Moon"},
	} {
		if step.toggle != "" {
			m = send(m, use(step.toggle))
		}
		if got := labels(m); got != step.want {
			t.Fatalf("after %q: rows %q, want %q", step.toggle, got, step.want)
		}
	}
	if !strings.Contains(view(m), "75%") || send(m, row(0), "enter").detail != nil {
		t.Fatal(view(m))
	}
	if opened := send(m, row(1), "enter"); opened.detail == nil || opened.detail.(*detailState).session != large {
		t.Fatal("a session row must open its session")
	}
	if m = send(m, use(filterField), "moon"); labels(m) != "total, Moon" || !strings.Contains(view(m), "100%") {
		t.Fatal(view(m))
	}
}

func TestCostSessionJumpAndInactiveReorder(t *testing.T) {
	m := inputModel(20)
	for _, s := range m.sessions {
		ledgerSession(s, nil, model.Usage{CostUSD: new(0.5)})
	}
	m.sessions[19].Subagents = nil
	m = send(m, use("Cost"), use("agent"), use("session"), row(last), use("↑ top"))
	if m.cursor != 0 {
		t.Fatal(view(m))
	}
	m = send(m, row(1))
	selected := m.listKey(m.cursor)
	m = send(m, use("Overview"), source.SessionUpdate{Sessions: []*model.Session{ledgerSession(&model.Session{ID: "new", Title: "New", Path: "new"}, nil, model.Usage{CostUSD: new(1.0)})}}, use("Cost"))
	if m.listKey(m.cursor) != selected || m.cursor != 2 {
		t.Fatalf("cursor %d key %q, want row 2 key %q\n%s", m.cursor, m.listKey(m.cursor), selected, view(m))
	}
}

func TestCostZeroDollarReplay(t *testing.T) {
	u := model.Usage{Model: "unpriced", InputTokens: 50, CacheReadTokens: 20, InputIncludesCacheRead: true, OutputTokens: 5}
	session := ledgerSession(&model.Session{Agent: model.AgentCodex, DuplicatedCount: 1, DuplicatedUsage: u, DuplicatedRequests: []bool{true, false}}, nil, u, u)
	d := newDetailState(session, 80, 18, styles{})
	d.openTab(tabCost)
	view := ansi.Strip(d.frame().render(nil))
	if strings.ContainsAny(view, "█░%") || !strings.Contains(view, "—") || !strings.Contains(view, "replayed     ↑20/0/30 ↓5 ≈ −~$0.00") {
		t.Fatal(view)
	}
}

func TestCostColumnsDropInPriorityOrder(t *testing.T) {
	session := ledgerSession(&model.Session{Agent: "probe"}, nil, model.Usage{CostUSD: new(1.0)})
	table := newCostTable([]*model.Session{session}, model.ByAgent, newFolds(true))
	for _, tc := range []struct {
		width int
		want  string
	}{
		{67, "AGENT COST BAR SHARE SESSIONS CACHE R CACHE W INPUT OUTPUT"},
		{66, "AGENT COST BAR SHARE CACHE R CACHE W INPUT OUTPUT"},
		{57, "AGENT COST BAR SHARE CACHE W INPUT OUTPUT"},
		{49, "AGENT COST BAR SHARE INPUT OUTPUT"},
		{41, "AGENT COST BAR SHARE OUTPUT"},
		{35, "AGENT COST BAR SHARE"},
		{28, "AGENT COST SHARE"},
		{20, "AGENT COST"},
	} {
		columns := table.columns(tc.width, true)
		var titles []string
		for _, column := range columns {
			titles = append(titles, cmp.Or(column.title, "BAR"))
		}
		row := styles{}.costLine(table, columns, tc.width, 1).plain
		if got := strings.Join(titles, " "); got != tc.want || ansi.StringWidth(row) != tc.width || !strings.Contains(row, "$1.00") {
			t.Errorf("width %d: %s, want %s\n%s", tc.width, got, tc.want, row)
		}
	}
}

func modelCostView(width int, usages ...model.Usage) string {
	session := ledgerSession(&model.Session{}, nil, usages...)
	return view(send(NewModel([]*model.Session{session}, nil), tea.WindowSizeMsg{Width: width, Height: 15}, use("Cost"), use("agent"), use("model")))
}

func TestCostSharesAndCompactTokens(t *testing.T) {
	view := modelCostView(200,
		model.Usage{Model: "big", CostUSD: new(1000.0), InputTokens: 243000, OutputTokens: 9500000, CacheReadTokens: 15000000000, CacheCreation5mTokens: 243000},
		model.Usage{Model: "tiny", CostUSD: new(1.0)}, model.Usage{Model: "free", CostUSD: new(0.0)}, model.Usage{Model: "unknown"})
	fields := strings.Join(strings.Fields(view), " ")
	for _, want := range []string{"big $1.0k ████████████████████████ 100%", "15B 243k 243k 9.5M", "tiny $1.00 <1%", "free $0.00 0%", "unknown $0.00! —"} {
		if !strings.Contains(fields, want) {
			t.Errorf("missing %q:\n%s", want, view)
		}
	}
}

func TestModelCostNameShrinksInTheMiddle(t *testing.T) {
	name := "atlas-1234567-extended-context-tiered-premium"
	for _, width := range []int{80, 36} {
		got := modelCostView(width, model.Usage{Model: name, CostUSD: new(1.0)})
		if !strings.Contains(got, "atlas-1") || !strings.Contains(got, "…") || !strings.Contains(got, "-premium") {
			t.Errorf("width %d:\n%s", width, got)
		}
	}
}

// outline lists the rows of a Cost table: the focus, the marker and the label.
func outline(m Model) string {
	var rows []string
	for _, line := range strings.Split(view(m), "\n") {
		if label, _, ok := strings.Cut(line, "$"); ok {
			rows = append(rows, strings.Join(strings.Fields(strings.Trim(label, "│~ ")), " "))
		}
	}
	return strings.Join(rows, ", ")
}

func paidSession(title string, agent model.AgentKind, usd map[string]float64, subagents ...*model.Session) *model.Session {
	var usages []model.Usage
	for name, usd := range usd {
		usages = append(usages, model.Usage{Model: name, CostUSD: &usd})
	}
	return ledgerSession(&model.Session{ID: title, Path: title, Title: title, Agent: agent, Subagents: subagents}, nil, usages...)
}

func TestCostFoldsAndFocus(t *testing.T) {
	size := tea.WindowSizeMsg{Width: 100, Height: 16}
	moon, fullMoon := map[string]float64{"atlas": 1}, map[string]float64{"atlas": 1, "comet": 0.5}
	onTop := send(NewModel([]*model.Session{
		paidSession("Sun", model.AgentFreeHand, map[string]float64{"orbit-with-extended-context": 3}), paidSession("Moon", model.AgentClaude, moon),
	}, nil), size, use("Cost"), use("model"))
	sun := func(moon map[string]float64) *model.Session {
		return paidSession("Sun", model.AgentFreeHand, map[string]float64{"orbit-with-extended-context": 3}, paidSession("Moon", model.AgentClaude, moon))
	}
	inSession := send(NewModel([]*model.Session{sun(moon)}, nil), size, "enter", use("Cost"), use("own/subagents"))
	for _, screen := range []struct {
		Model
		first, second string
		update        *model.Session
	}{
		{onTop, "freehand", "claude", paidSession("Moon", model.AgentClaude, fullMoon)},
		{inSession, "own", "subagents", sun(fullMoon)},
	} {
		top := screen.frame().height - 1 - screen.frame().page()
		marker, name := leftClick(cursorWidth+1, top+1), leftClick(cursorWidth+3, top+1)
		const (
			open   = "total, › ▾ A, orbit-with-extended-context, ▾ B, atlas"
			folded = "total, › ▸ A, ▾ B, atlas"
			below  = "total, ▸ A, › ▾ B, atlas"
		)
		for _, test := range []struct {
			inputs []tea.Msg
			want   string
		}{
			{[]tea.Msg{row(1), "left"}, folded},
			{[]tea.Msg{row(1), "enter"}, folded},
			{[]tea.Msg{row(1), name}, folded},
			{[]tea.Msg{marker}, folded},
			{[]tea.Msg{marker, "right"}, open},
			{[]tea.Msg{marker, "enter"}, open},
			{[]tea.Msg{marker, name}, open},
			{[]tea.Msg{marker, marker}, open},
			{[]tea.Msg{row(1), "right"}, open},
			{[]tea.Msg{row(0), "enter", "right"}, "› total, ▾ A, orbit-with-extended-context, ▾ B, atlas"},
			{[]tea.Msg{row(2), "enter", "right"}, "total, ▾ A, › orbit-with-extended-context, ▾ B, atlas"},
			{[]tea.Msg{marker, "down", "tab", "shift+tab"}, below},
			{[]tea.Msg{marker, "down", tea.WindowSizeMsg{Width: 60, Height: 12}}, below},
			{[]tea.Msg{marker, "down", use("month"), use("month")}, "› total, ▾ A, orbit-with-extended-context, ▾ B, atlas"},
			{[]tea.Msg{marker, "down", source.SessionUpdate{Sessions: []*model.Session{screen.update}}}, below + ", comet"},
		} {
			want := strings.NewReplacer("A", screen.first, "B", screen.second).Replace(test.want)
			if m := send(screen.Model, test.inputs...); outline(m) != want {
				t.Errorf("%v shows %q, want %q:\n%s", test.inputs, outline(m), want, view(m))
			}
		}
		header := func(m Model) string { return strings.Split(view(m), "\n")[top-1] }
		if shut := send(screen.Model, marker); header(shut) != header(screen.Model) {
			t.Errorf("a fold moves the columns:\n%s\n%s", header(screen.Model), header(shut))
		}
		toggled := send(reach(t, send(screen.Model, marker, "down"), "month"), "enter")
		if !toggled.frame().view.focuses("month") || toggled.frame().view.cursor != 0 {
			t.Errorf("a checkbox must keep the focus and move the rows to the total: %s", where(toggled))
		}
	}
}

func TestCostRowsInsideASessionOpenIt(t *testing.T) {
	m := send(NewModel([]*model.Session{
		paidSession("Sun", model.AgentFreeHand, map[string]float64{"orbit": 3}), paidSession("Moon", model.AgentClaude, map[string]float64{"atlas": 1}),
	}, nil), tea.WindowSizeMsg{Width: 100, Height: 16}, use("Cost"), use("agent"), use("session"), use("model"), row(1), "left")
	const folded = "total, › ▸ Sun, ▾ Moon, atlas"
	if outline(m) != folded {
		t.Fatalf("a session folds to %q, want %q", outline(m), folded)
	}
	for index, title := range map[row]string{1: "Sun", 2: "Moon", 3: "Moon"} {
		at := send(m, index)
		opened := send(at, "enter")
		if opened.detail == nil || opened.detail.(*detailState).session.Title != title {
			t.Fatalf("row %d must open %s:\n%s", index, title, view(opened))
		}
		if back := send(opened, "esc"); view(back) != view(at) {
			t.Errorf("the way back leads to:\n%s\nwant:\n%s", view(back), view(at))
		}
	}
	for _, test := range []struct {
		checked []tea.Msg
		want    string
	}{
		{nil, "[ ] month  [ ] day  [ ] own/subagents  [x] model"},
		{[]tea.Msg{use("model"), use("day")}, "[ ] month  [x] day  [ ] own/subagents  [ ] model"},
		{[]tea.Msg{use("model")}, "[ ] month  [ ] day  [ ] own/subagents  [x] model"},
		{[]tea.Msg{use("day"), use("month")}, "[x] month  [ ] day  [ ] own/subagents  [x] model"},
		{[]tea.Msg{use("month"), use("day")}, "[ ] month  [x] day  [ ] own/subagents  [x] model"},
		{[]tea.Msg{use("month"), use("day"), use("day")}, "[ ] month  [ ] day  [ ] own/subagents  [x] model"},
	} {
		if opened := send(send(m, test.checked...), last, "enter", use("Cost")); !strings.Contains(view(opened), test.want) {
			t.Errorf("after %v the session misses %q:\n%s", test.checked, test.want, view(opened))
		}
	}
}

func TestCostColorsNameAnAgent(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	st := newStyles(themes["default"])
	claude, neutral, plain := st.agentStyle(model.AgentClaude), st.muted, st.row
	child := paidSession("Moon", model.AgentClaude, map[string]float64{"atlas": 1})
	m := send(NewModel([]*model.Session{paidSession("Sun", model.AgentClaude, map[string]float64{"orbit": 3}, child)}, nil),
		tea.WindowSizeMsg{Width: 120, Height: 20}, use("Cost"), use("month"), use("session"), use("model"))
	m.styles = st
	inSession := send(m, last, "enter", use("Cost"), use("own/subagents"))
	for _, test := range []struct {
		Model
		line, text string
		want       lipgloss.Style
	}{
		{m, "no date", "█", neutral}, {m, "▾ claude", "claude", claude}, {m, "▾ claude", "█", claude},
		{m, "▾ Sun", "Sun", plain}, {m, "▾ Sun", "█", claude}, {m, "orbit", "orbit", claude},
		{inSession, "▾ own", "own", plain}, {inSession, "▾ own", "█", claude}, {inSession, "orbit", "orbit", claude},
	} {
		color, _, _ := strings.Cut(test.want.Render("x"), "x")
		found := false
		for _, line := range strings.Split(test.View().Content, "\n") {
			before, _, ok := strings.Cut(line, test.text)
			found = found || ok && strings.Contains(ansi.Strip(line), test.line) && strings.HasSuffix(strings.TrimRight(before, " ▾"), color)
		}
		if !found {
			t.Errorf("no row %q has %q in %q:\n%s", test.line, test.text, color, ansi.Strip(test.View().Content))
		}
	}
}

func TestCostTitlesUseTheFreeWidth(t *testing.T) {
	title := strings.Repeat("Chart the lunar route ", 4) + "home"
	m := send(NewModel([]*model.Session{paidSession(title, model.AgentClaude, map[string]float64{"orbit": 3})}, nil), use("Cost"), use("agent"), use("session"))
	for _, test := range []struct{ width, title, bar int }{{80, 25, 7}, {120, 40, 12}, {200, len(title), 24}} {
		got := view(send(m, tea.WindowSizeMsg{Width: test.width, Height: 12}))
		if !strings.Contains(got, title[:test.title]) || !strings.Contains(got, strings.Repeat("█", test.bar)) {
			t.Errorf("width %d hides too much of the title or the bar:\n%s", test.width, got)
		}
	}
}

func TestLoggedRequestAndRateShareAModel(t *testing.T) {
	table := cost.Table{"atlas": {Input: 0.01}}
	logged := model.Usage{Model: "atlas", InputTokens: 40, CostUSD: new(1.23)}
	root := ledgerSession(&model.Session{}, table, logged, model.Usage{Model: "atlas", InputTokens: 60})
	text := strings.Join(timelineLineTexts(costSessionLines(root, model.ByModel)), "\n")
	for _, want := range []string{"60 × $10000/Mtok ≈ $0.60", "logged cost", "$1.23", "$1.83"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q:\n%s", want, text)
		}
	}
	e := model.Event{Usage: &logged}
	_, e.Cost, e.Priced = cost.NewCalculator(table).PriceRequest(logged)
	item := strings.Join(timelineLineTexts(itemRequestLines(e)), "\n")
	if !strings.Contains(item, "logged cost") || !strings.Contains(item, "$1.23") || !strings.Contains(strings.Join(eventMetricParts(e), " "), "$1.23") {
		t.Errorf("item %s, metrics %v", item, eventMetricParts(e))
	}
}
