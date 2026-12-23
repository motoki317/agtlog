package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

// ledgerSession gives session one request per usage and prices them as its adapter
// does. Only the Claude and FreeHand adapters take a CostUSD over the rates in table.
func ledgerSession(session *model.Session, table cost.Table, usages ...model.Usage) *model.Session {
	session.Usage, session.Requests = usages, nil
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
	detail := newDetailState(session, 120, 80, newStyles())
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
		for _, group := range m.costs {
			labels = append(labels, costLabel(group))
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
	m.sessions[0].Subagents = nil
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
	d := newDetailState(session, 80, 18, newStyles())
	d.openTab(tabCost)
	view := ansi.Strip(d.frame().render(nil))
	if strings.ContainsAny(view, "█░%") || !strings.Contains(view, "—") || !strings.Contains(view, "replayed     ↑20/0/30 ↓5 ≈ −~$0.00") {
		t.Fatal(view)
	}
}

func TestCostColumnsDropInPriorityOrder(t *testing.T) {
	group := model.CostGroup{Label: "probe", Dimension: model.ByAgent, Level: 1, Cost: model.Cost{USD: 1}}
	for _, tc := range []struct {
		width int
		want  string
	}{
		{67, "AGENT SHARE COST SESSIONS CACHE R CACHE W INPUT OUTPUT"},
		{66, "AGENT SHARE COST CACHE R CACHE W INPUT OUTPUT"},
		{49, "AGENT SHARE COST CACHE W INPUT OUTPUT"},
		{41, "AGENT SHARE COST INPUT OUTPUT"},
		{33, "AGENT SHARE COST OUTPUT"},
		{23, "AGENT SHARE COST"},
	} {
		columns := costColumns(tc.width, model.ByAgent, true, []model.CostGroup{group})
		var titles []string
		for _, column := range columns {
			if column.title != "" {
				titles = append(titles, column.title)
			}
		}
		row := newStyles().costLine(columns, tc.width, group, 1).plain
		if got := strings.Join(titles, " "); got != tc.want || ansi.StringWidth(row) != tc.width || !strings.Contains(row, "100%") || !strings.Contains(row, "$1.00") {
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
	for _, want := range []string{"big ████████████████████████ 100%", "15B 243k 243k 9.5M", "tiny <1%", "free 0%", "unknown —"} {
		if !strings.Contains(fields, want) {
			t.Errorf("missing %q:\n%s", want, view)
		}
	}
}

func TestModelCostNameShrinksInTheMiddle(t *testing.T) {
	name := "atlas-1234567-extended-context-tiered-premium"
	for _, width := range []int{120, 80, 36} {
		got := modelCostView(width, model.Usage{Model: name, CostUSD: new(1.0)})
		if !strings.Contains(got, "atlas-1") || !strings.Contains(got, "…") || !strings.Contains(got, "-premium") {
			t.Errorf("width %d:\n%s", width, got)
		}
	}
}
