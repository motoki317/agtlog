package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

func overviewCursorSession() *model.Session {
	return &model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl",
		Usage: []model.Usage{{Model: "model-a", InputTokens: 100, OutputTokens: 20}, {Model: "model-b", InputTokens: 200}},
		Subagents: []*model.Session{
			{ID: "scout-a", Agent: model.AgentClaude, Title: "Zulu"},
			{ID: "scout-b", Agent: model.AgentClaude, Title: "Alpha"},
			{ID: "scout-c", Agent: model.AgentClaude, Title: "Bravo"},
		},
	}
}

func newOverviewCursorModel(t *testing.T) Model {
	t.Helper()
	m := NewModel([]*model.Session{overviewCursorSession()}, nil)
	for _, msg := range []tea.Msg{tea.WindowSizeMsg{Width: 80, Height: 16}, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyRight}} {
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	return m
}

func overviewCostLine(t *testing.T, detail *detailState) int {
	t.Helper()
	for index, line := range detail.lines {
		if strings.Contains(line.text, "price unavailable") {
			return index
		}
	}
	t.Fatal("fixture has no cost line")
	return -1
}

func TestOverviewCursorActivation(t *testing.T) {
	key := tea.KeyMsg{Type: tea.KeyEnter}

	m := newOverviewCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)
	for line := detail.count - len(detail.subagents) - 1; line >= 0; line-- {
		detail.press(tea.KeyMsg{Type: tea.KeyUp})
		updated, cmd := m.Update(key)
		m = updated.(Model)
		detail = detailStateFromScreen(t, m.detail)
		if detail.session.ID != "route" || detail.cursor != line || len(m.detailStack) != 0 || cmd != nil {
			t.Fatalf("open acted on metadata line %d", line)
		}
	}
	detail.place((detail.count - len(detail.subagents) + 1))
	selected := detail.focusedSubagent()
	updated, _ := m.Update(key)
	m = updated.(Model)
	if detailStateFromScreen(t, m.detail).session != selected || len(m.detailStack) != 1 {
		t.Fatal("subagent row did not open its child")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if got := detailStateFromScreen(t, m.detail); got.tab != tabOverview || got.focusedSubagent() != selected {
		t.Fatal("back lost the selected subagent")
	}
}

func TestOverviewCursorRebuilds(t *testing.T) {
	for _, onChild := range []bool{false, true} {
		for _, msg := range []tea.Msg{
			tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'T'}}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}},
			tea.WindowSizeMsg{Width: 28, Height: 14}, tea.WindowSizeMsg{Width: 80, Height: 30},
		} {
			t.Run(fmt.Sprintf("child=%t/%v", onChild, msg), func(t *testing.T) {
				m := newOverviewCursorModel(t)
				before := detailStateFromScreen(t, m.detail)
				line := overviewCostLine(t, before)
				if onChild {
					line = (before.count - len(before.subagents) + 1)
				}
				before.place(line)
				key := before.focusKey()
				updated, _ := m.Update(msg)
				m = updated.(Model)
				detail := detailStateFromScreen(t, m.detail)
				if detail.focusKey() != key || (!onChild && detail.cursor != line) || (onChild && detail.focusedSubagent() == nil) {
					t.Fatalf("rebuild cursor line=%d key=%q, want line=%d key=%q", detail.cursor, detail.focusKey(), line, key)
				}

			})
		}
	}
}

func TestOverviewCursorLiveUpdate(t *testing.T) {
	for _, target := range []string{"cost", "subagent", "shrinking metadata", "no subagents"} {
		t.Run(target, func(t *testing.T) {
			m := newOverviewCursorModel(t)
			before := detailStateFromScreen(t, m.detail)
			line := overviewCostLine(t, before)
			if target == "subagent" {
				line = (before.count - len(before.subagents) + 1)
			}
			if target == "shrinking metadata" {
				line = before.count - len(before.subagents) - 1
			}
			before.place(line)
			key := before.focusKey()
			replacement := cloneSession(before.session)
			replacement.Usage = append([]model.Usage{{Model: "new-model", InputTokens: 400}}, replacement.Usage...)
			replacement.Subagents[1].UpdatedAt = m.now()
			if target == "shrinking metadata" {
				replacement.Usage = nil
			}
			if target == "no subagents" {
				replacement.Subagents = nil
			}
			updated, _ := m.Update(source.SessionUpdate{Sessions: []*model.Session{replacement}})
			m = updated.(Model)
			detail := detailStateFromScreen(t, m.detail)
			if target == "shrinking metadata" {
				if detail.cursor >= detail.count {
					t.Fatal("missing row not clamped")
				}
			} else if detail.focusKey() != key {
				t.Fatalf("live focus=%q want %q", detail.focusKey(), key)
			}
		})
	}
}

func TestOverviewCursorTabMemory(t *testing.T) {
	m := newOverviewCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)
	detail.place((detail.count - len(detail.subagents) + 1))
	remembered := detail.focusKey()
	detail.changeView(tabTimeline)
	detail.changeView(tabOverview)
	if detail.focusKey() != remembered {
		t.Fatal("return lost remembered subagent")
	}
	detail.place(overviewCostLine(t, detail))
	remembered = detail.focusKey()
	detail.changeView(tabTimeline)
	detail.changeView(tabOverview)
	if detail.focusKey() != remembered {
		t.Fatal("metadata cursor lost")
	}
}

func TestOverviewCursorEdgeKeysAndClicks(t *testing.T) {
	m := newOverviewCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)

	detail.press(tea.KeyMsg{Type: tea.KeyHome})
	if detail.cursor != 0 || detail.offset != 0 {
		t.Fatal("home did not select Activity")
	}
	if !strings.Contains(detail.render(nil), fmt.Sprintf("1/%d", detail.count)) {
		t.Fatal("metadata counter missing")
	}
	detail.press(tea.KeyMsg{Type: tea.KeyEnd})
	if detail.cursor != len(detail.lines)-1 || detail.focusedSubagent() == nil || !(detail.offset+detail.page >= detail.count) {
		t.Fatal("end did not select last subagent")
	}
	m = clickText(t, m, "Subagents (")
	if m.detail.(*detailState).focusedSubagent() != nil {
		t.Fatal("metadata click drilled")
	}
}

func TestOverviewWrappedCursorClick(t *testing.T) {
	m := newOverviewCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)
	detail.resize(28, 16)
	line := overviewCostLine(t, detail)
	first, end := detail.firstRenderedRow(line), detail.firstRenderedRow(line+1)
	if end-first < 2 {
		t.Fatal("fixture cost line must wrap")
	}
	detail.place(first)
	detail.press(tea.KeyMsg{Type: tea.KeyDown})
	if detail.cursor != first+1 {
		t.Fatal("expected continuation")
	}
	detail.place(first)
	y := 6 + 1 + first + 1 - detail.offset
	m = send(m, tea.MouseMsg{X: 2, Y: y, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft})
	if m.detail.(*detailState).cursor != first+1 {
		t.Fatal("continuation click missed")
	}
}

func TestOverviewMetadataCursorSurvivesAsyncLoad(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("child=%t", child), func(t *testing.T) {
			session := overviewCursorSession()
			root := session
			if child {
				root = &model.Session{ID: "parent", Agent: model.AgentClaude, Path: "/workspace/parent.jsonl", Subagents: []*model.Session{session}, Events: []model.Event{{Kind: model.EventSubagent, Subagent: session}}}
			}
			registry := source.NewRegistry([]source.Source{detailTestSource{session: root}}, source.Options{})
			m := NewModel([]*model.Session{root}, registry)
			if child {
				m.detail = newDetailState(root, m.width, m.height, m.styles)
				m.detailGeneration = 1
			}
			updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			m = updated.(Model)
			if cmd == nil {
				t.Fatal("fixture must load asynchronously")
			}
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
			m = updated.(Model)
			detail := detailStateFromScreen(t, m.detail)
			line := overviewCostLine(t, detail)
			detail.place(line)
			updated, _ = m.Update(cmd())
			m = updated.(Model)
			detail = detailStateFromScreen(t, m.detail)
			if detail.loadStatus != detailStatusLoaded || detail.tab != tabOverview || detail.cursor != line || detail.focusedSubagent() != nil {
				t.Fatalf("async load lost metadata cursor: status=%v tab=%v line=%d, want %d", detail.loadStatus, detail.tab, detail.cursor, line)
			}
		})
	}
}
