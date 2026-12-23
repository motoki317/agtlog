package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

func TestCostAlwaysShowsFullModelBlocks(t *testing.T) {
	root := &model.Session{Usage: []model.Usage{{Model: "claude-opus-4-8", InputTokens: 100}}, ModelCosts: map[string]float64{"claude-opus-4-8": 1}, ModelCostBreakdowns: map[string]model.CostBreakdown{"claude-opus-4-8": {Input: model.CostBuckets{{Tokens: 100, RatePerToken: 0.01}}}}, Subagents: []*model.Session{{ID: "child"}}}
	detail := newDetailState(root, 100, 30, newStyles())
	detail.press(tea.KeyMsg{Type: tea.KeyRight})
	if detail.focusedSubagent() != nil || detail.focused().expandable {
		t.Fatal("Cost must not focus a subagent")
	}
	text := strings.Join(timelineLineTexts(detail.lines), "\n")
	for _, want := range []string{"claude-opus-4-8", "100 × $10000", "$1.00"} {
		if !strings.Contains(text, want) {
			t.Fatalf("full model block missing %q: %s", want, text)
		}
	}
	for _, msg := range []tea.KeyMsg{{Type: tea.KeyUp}, {Type: tea.KeySpace}, {Type: tea.KeyEnter}} {
		detail.press(msg)
		if detail.focusedSubagent() != nil || strings.Join(timelineLineTexts(detail.lines), "\n") != text || len(detail.expanded) != 0 {
			t.Fatal("Cost keys changed plain model blocks or activated a subagent above the table")
		}
	}
	detail.resize(100, 11)
	detail.press(tea.KeyMsg{Type: tea.KeyHome})
	detail.press(tea.KeyMsg{Type: tea.KeyPgDown})
	if detail.offset == 0 || detail.cursor != detail.page {
		t.Fatal("page scrolling must expose model blocks with the cursor")
	}
	detail.press(tea.KeyMsg{Type: tea.KeyPgUp})
	if detail.offset != 0 || detail.cursor != 0 {
		t.Fatal("page scrolling did not restore top without changing selection")
	}
}

func costSessionLines(session *model.Session, tab int) []detailLine {
	detail := newDetailState(session, 120, 80, newStyles())
	detail.changeView(tab)
	return detail.lines
}

func TestCostFullModelBlocksRefreshWithoutSubagents(t *testing.T) {
	root := &model.Session{ID: "root", Agent: model.AgentClaude, Path: "/workspace/root.jsonl", Usage: []model.Usage{{Model: "model-a", InputTokens: 100}}}
	m := NewModel([]*model.Session{root}, nil)
	for _, msg := range []tea.Msg{tea.WindowSizeMsg{Width: 100, Height: 30}, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyRight}} {
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	replacement := cloneSession(root)
	replacement.Usage = []model.Usage{{Model: "new-model", InputTokens: 20}, {Model: "model-a", InputTokens: 200}}
	replacement.Messages = 4
	updated, _ := m.Update(source.SessionUpdate{Sessions: []*model.Session{replacement}})
	m = updated.(Model)
	detail := detailStateFromScreen(t, m.detail)
	if len(detail.subagents) != 0 || detail.focusedSubagent() != nil {
		t.Fatal("leaf model blocks became actionable after refresh")
	}
	text := strings.Join(timelineLineTexts(detail.lines), "\n")
	for _, want := range []string{"new-model", "20 · price unavailable", "model-a", "200 · price unavailable"} {
		if !strings.Contains(text, want) {
			t.Fatalf("stale model block missing %q: %s", want, text)
		}
	}
	detail.changeView(tabActivity)
	if !strings.Contains(strings.Join(strings.Fields(detail.lines[0].text), " "), "4 0 0 220 0") {
		t.Fatal(detail.lines[0].text)
	}
}

func TestCostWithoutSubagentsScrollsFullModelBlocks(t *testing.T) {
	detail := newDetailState(&model.Session{Usage: []model.Usage{{Model: "model-a", InputTokens: 100, OutputTokens: 20}}}, 40, 12, newStyles())
	detail.press(tea.KeyMsg{Type: tea.KeyRight})
	if len(detail.subagents) != 0 || detail.focusedSubagent() != nil {
		t.Fatal("leaf Cost has subagent focus")
	}
	for range 20 {
		detail.press(tea.KeyMsg{Type: tea.KeyDown})
	}
	if !strings.Contains(ansi.Strip(detail.render(nil)), "output") || detail.focusedSubagent() != nil {
		t.Fatal("leaf Cost cannot reach its last rate")
	}
	before := detail.offset
	for _, key := range []tea.KeyType{tea.KeySpace, tea.KeyEnter} {
		detail.press(tea.KeyMsg{Type: key})
	}
	if detail.offset != before || len(detail.expanded) != 0 {
		t.Fatal("leaf Cost has model expansion state")
	}
}

func TestCostRoundTripDoesNotDisableTimelineTailFollowing(t *testing.T) {
	root := &model.Session{ID: "root", Agent: model.AgentClaude, Path: "/workspace/root.jsonl", Events: []model.Event{{Kind: model.EventUser, Text: "First"}}}
	m := NewModel([]*model.Session{root}, nil)
	for _, msg := range []tea.Msg{tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyLeft}} {
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	replacement := cloneSession(root)
	replacement.Events = append(replacement.Events, model.Event{Kind: model.EventAssistantText, Text: "Second"})
	restore := captureDetailRestoreState(detailStateFromScreen(t, m.detail))
	if !restore.position.tail {
		t.Fatal("fixture must follow tail before refresh")
	}
	detail := m.replacementDetailStateFromRestore(restore, replacement, nil)
	if detail.cursor != len(detail.rendered)-1 || !detail.followingTail() {
		t.Fatalf("refresh stopped following: focus=%d total=%d following=%t", detail.cursor, len(detail.rendered), detail.followingTail())
	}
}

func TestCostViewsUseFilteredSessionsAndOpenOnlySessionRows(t *testing.T) {
	right, enter := tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyEnter}
	for _, width := range []int{80, 120, 200} {
		small := &model.Session{ID: "moon", Agent: model.AgentClaude, Project: "sky", Title: "Moon", Cost: model.Cost{USD: 1}, ModelCosts: map[string]float64{"atlas": 1}, UpdatedAt: goldenNow}
		large := &model.Session{ID: "sun", Agent: model.AgentCodex, Project: "sky", Title: "Sun", Cost: model.Cost{USD: 3}, ModelCosts: map[string]float64{"orbit": 3}}
		m := send(NewModel([]*model.Session{large, small}, nil), tea.WindowSizeMsg{Width: width, Height: 18})
		m = clickText(t, m, "Cost")
		for i, label := range []string{"[agent]", "session  ", "model"} {
			m = clickText(t, m, label)
			before := m.View()
			if !strings.Contains(before, "75%") || !strings.Contains(before, "25%") || send(clickText(t, m, "COST"), runeKey("s"), runeKey("S")).View() != before {
				t.Fatal(before)
			}
			if m.tab != tabAgents+i {
				t.Fatal(before)
			}
			if m.tab == tabSessionCosts {
				for _, opened := range []Model{send(m, enter), clickText(t, m, "Sun")} {
					if opened.detail.(*detailState).session != large {
						t.Fatal(opened.View())
					}
				}
			} else if send(m, enter).detail != nil || clickText(t, m, "75%").detail != nil {
				t.Fatal(before)
			}
		}
		m = send(m, right, runeKey("/moon"), enter)
		if m.tab != tabModels || !strings.Contains(m.View(), "100%") || strings.Contains(m.View(), "orbit") {
			t.Fatal(m.View())
		}
		m = send(m, runeKey("/"), tea.KeyMsg{Type: tea.KeyEsc}, runeKey("a"))
		if m.count != 1 || !strings.Contains(m.View(), "atlas") || !strings.Contains(m.View(), "100%") {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "Sessions")
		m = send(m, enter, right)
		m = clickText(t, m, "own/subagents")
		m = clickText(t, m, "[Cost]")
		if !strings.Contains(m.View(), "[own/subagents]") || strings.Contains(m.View(), "enter open") {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "model")
		if !strings.Contains(m.View(), "[model]") {
			t.Fatal(m.View())
		}
	}
}

func TestCostSessionJumpAndInactiveReorder(t *testing.T) {
	right := tea.KeyMsg{Type: tea.KeyRight}
	m := send(inputModel(20), right, right, tea.KeyMsg{Type: tea.KeyEnd})
	m = clickText(t, m, "↑ top")
	if m.cursor != 0 {
		t.Fatal(m.View())
	}
	selected := m.selectedIdentity()
	m = send(m, right, source.SessionUpdate{Sessions: []*model.Session{{ID: "new", Title: "New", Path: "new", Cost: model.Cost{USD: 1}}}}, tea.KeyMsg{Type: tea.KeyLeft})
	if m.selectedIdentity() != selected || m.cursor != 1 {
		t.Fatal(m.View())
	}
}

func TestCostZeroDollarReplay(t *testing.T) {
	u := model.Usage{Model: "unpriced", InputTokens: 50, CacheReadTokens: 20, InputIncludesCacheRead: true, OutputTokens: 5}
	session := &model.Session{Agent: model.AgentCodex, Usage: []model.Usage{u}, Cost: model.Cost{MissingPricingModels: []string{u.Model}}, DuplicatedCount: 1, DuplicatedUsage: u, Requests: []model.RequestUsage{{Usage: u}}, DuplicatedRequests: []bool{true}}
	d := newDetailState(session, 80, 18, newStyles())
	d.changeView(tabModelCosts)
	view := ansi.Strip(d.render(nil))
	if strings.ContainsAny(view, "█░%") || !strings.Contains(view, "—") || !strings.Contains(view, "replayed     ↑20/0/30 ↓5 ≈ −$0.00") {
		t.Fatal(view)
	}
}

func TestCostColumnsDropInPriorityOrder(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  string
	}{
		{65, "AGENT SHARE COST SESSIONS CACHE R CACHE W INPUT OUTPUT"},
		{64, "AGENT SHARE COST CACHE R CACHE W INPUT OUTPUT"},
		{55, "AGENT SHARE COST CACHE R CACHE W INPUT OUTPUT"},
		{47, "AGENT SHARE COST CACHE W INPUT OUTPUT"},
		{39, "AGENT SHARE COST INPUT OUTPUT"},
		{31, "AGENT SHARE COST OUTPUT"},
		{21, "AGENT SHARE COST"},
	} {
		columns := costColumns(tc.width, topViews[tabAgents], true, []model.CostGroup{{Label: "probe"}})
		header := tableHeader(columns, sortState{}, newStyles(), nil, 0).plain
		row, _ := costRow(model.CostGroup{Label: "probe", Cost: model.Cost{USD: 1}}, columns, 1)
		if strings.Join(strings.Fields(header), " ") != tc.want || strings.Contains(row, "█") != (tc.width >= 56) || ansi.StringWidth(row) > tc.width || ansi.StringWidth(row) != ansi.StringWidth(header) || !strings.Contains(row, "100%") || !strings.Contains(row, "$1.00") {
			t.Errorf("width %d\n%s\n%s", tc.width, header, row)
		}
	}
}

func TestCostFitsNarrowWidths(t *testing.T) {
	s := &model.Session{Agent: model.AgentClaude, Title: "Observe", ModelCosts: map[string]float64{"probe": 1}, Cost: model.Cost{USD: 1}}
	m := send(NewModel([]*model.Session{s, {Agent: model.AgentCodex}}, nil), tea.KeyMsg{Type: tea.KeyRight})
	for width := 1; width <= 80; width++ {
		m = send(m, tea.WindowSizeMsg{Width: width, Height: 12})
		for _, line := range strings.Split(m.View(), "\n") {
			if got := ansi.StringWidth(line); got > width {
				t.Fatalf("width %d rendered %d: %q", width, got, line)
			}
		}
	}
}

func TestCostSharesAndCompactTokens(t *testing.T) {
	s := &model.Session{Cost: model.Cost{USD: 1001, MissingPricingModels: []string{"unknown"}}, ModelCosts: map[string]float64{"big": 1000, "tiny": 1, "free": 0}, Usage: []model.Usage{{Model: "big", InputTokens: 243000, OutputTokens: 9500000, CacheReadTokens: 15000000000, CacheCreation5mTokens: 243000}}}
	right := tea.KeyMsg{Type: tea.KeyRight}
	m := send(NewModel([]*model.Session{s}, nil), tea.WindowSizeMsg{Width: 200, Height: 15}, right, right, right)
	view := ansi.Strip(m.View())
	for _, want := range []string{"big     " + strings.Repeat("█", 24) + " ", "15B 243k 243k 9.5M", "tiny <1%", "free 0%", "unknown —"} {
		if !strings.Contains(view, want) && !strings.Contains(strings.Join(strings.Fields(view), " "), want) {
			t.Errorf("missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "░") {
		t.Fatal(view)
	}
}

func TestModelCostPreservesBothEnds(t *testing.T) {
	name := "gemini-4-hydrogen-tiered-high"
	right := tea.KeyMsg{Type: tea.KeyRight}
	m := send(NewModel([]*model.Session{{ModelCosts: map[string]float64{name: 1}, Cost: model.Cost{USD: 1}}}, nil), right, right, right)
	for _, width := range []int{80, 36} {
		m = send(m, tea.WindowSizeMsg{Width: width, Height: 12})
		view := ansi.Strip(m.View())
		if strings.Contains(view, "SESSIONS") || strings.Contains(view, "█") || width == 80 && !strings.Contains(view, name) || width == 36 && (!strings.Contains(view, "gemini") || !strings.Contains(view, "…") || !strings.Contains(view, "high")) {
			t.Fatal(view)
		}
	}
}

func TestModelCostShrinksBeforeDroppingCache(t *testing.T) {
	name := "atlas-1234567-extended-context-tiered-premium"
	right := tea.KeyMsg{Type: tea.KeyRight}
	m := send(NewModel([]*model.Session{{ModelCosts: map[string]float64{name: 1}}}, nil), right, right, right)
	for _, width := range []int{80, 75, 74} {
		m = send(m, tea.WindowSizeMsg{Width: width, Height: 12})
		view := ansi.Strip(m.View())
		if strings.Contains(view, "CACHE R") != (width >= 75) || !strings.Contains(view, "CACHE W") || width <= 75 && !strings.Contains(view, "atlas-1234567…tiered-premium") {
			t.Errorf("width %d:\n%s", width, view)
		}
	}
}
