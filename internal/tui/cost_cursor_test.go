package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

func costCursorSession() *model.Session {
	return ledgerSession(&model.Session{ID: "route", Agent: model.AgentClaude, Path: "/workspace/route.jsonl",
		Subagents: []*model.Session{
			{ID: "scout-a", Agent: model.AgentClaude, Title: "Zulu"},
			{ID: "scout-b", Agent: model.AgentClaude, Title: "Alpha"},
			{ID: "scout-c", Agent: model.AgentClaude, Title: "Bravo"},
		},
	}, nil, model.Usage{Model: "model-a", InputTokens: 100, OutputTokens: 20}, model.Usage{Model: "model-b", InputTokens: 200})
}

func newCostCursorModel(t *testing.T) Model {
	t.Helper()
	m := NewModel([]*model.Session{costCursorSession()}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 14}, "enter", use("Cost"))
	return m
}

func rateLine(t *testing.T, detail *detailState) int {
	t.Helper()
	for index, line := range detail.lines {
		if strings.Contains(line.text, "price unavailable") {
			return index
		}
	}
	t.Fatal("fixture has no cost line")
	return -1
}

func TestCostCursorActivation(t *testing.T) {
	m := newCostCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)
	for line := 0; line < detail.count; line++ {
		next, cmd := step(send(m, row(line)), "enter")
		if got := detailStateFromScreen(t, next.detail); got.session.ID != "route" || got.cursor != line || len(next.detailStack) != 0 || cmd != nil {
			t.Fatalf("open acted on metadata line %d", line)
		}
	}
	detail.openTab(tabSubagents)
	detail.place(1)
	selected := detail.focusedSubagent()
	m = send(m, "enter")
	if detailStateFromScreen(t, m.detail).session != selected || len(m.detailStack) != 1 {
		t.Fatal("subagent row did not open its child")
	}
	m = send(m, "esc")
	if got := detailStateFromScreen(t, m.detail); got.tab != tabSubagents || got.focusedSubagent() != selected {
		t.Fatal("back lost the selected subagent")
	}
}

func TestCostCursorSurvivesResize(t *testing.T) {
	for _, size := range []tea.WindowSizeMsg{{Width: 28, Height: 14}, {Width: 80, Height: 30}} {
		m := newCostCursorModel(t)
		line := rateLine(t, detailStateFromScreen(t, m.detail))
		m = send(m, row(line))
		key := detailStateFromScreen(t, m.detail).focusKey()
		m = send(m, size)
		detail := detailStateFromScreen(t, m.detail)
		if detail.focusKey() != key || detail.rendered[detail.cursor].line != &detail.lines[line] {
			t.Fatalf("%v: cursor row=%d key=%q, want line %d key %q", size, detail.cursor, detail.focusKey(), line, key)
		}
	}
}

func TestCostCursorLiveUpdate(t *testing.T) {
	for _, target := range []string{"cost", "subagent", "shrinking metadata", "no subagents"} {
		t.Run(target, func(t *testing.T) {
			m := newCostCursorModel(t)
			before := detailStateFromScreen(t, m.detail)
			line := rateLine(t, before)
			if target == "subagent" {
				before.openTab(tabSubagents)
				line = 1
			}
			if target == "shrinking metadata" {
				line = before.count - 1
			}
			before.place(line)
			key := before.focusKey()
			replacement := cloneSession(before.session)
			usages := []model.Usage{{Model: "new-model", InputTokens: 400}}
			for _, request := range replacement.Requests {
				usages = append(usages, request.Usage)
			}
			ledgerSession(replacement, nil, usages...)
			replacement.Subagents[1].UpdatedAt = m.now()
			if target == "shrinking metadata" {
				ledgerSession(replacement, nil)
			}
			if target == "no subagents" {
				replacement.Subagents = nil
			}
			m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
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

func TestCostCursorTabMemory(t *testing.T) {
	m := newCostCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)
	detail.openTab(tabSubagents)
	detail.place(1)
	remembered := detail.focusKey()
	detail.openTab(tabTimeline)
	detail.openTab(tabSubagents)
	if detail.focusKey() != remembered {
		t.Fatal("return lost remembered subagent")
	}
	detail.openTab(tabCost)
	detail.place(rateLine(t, detail))
	remembered = detail.focusKey()
	detail.openTab(tabTimeline)
	detail.openTab(tabCost)
	if detail.focusKey() != remembered {
		t.Fatal("metadata cursor lost")
	}
}

func TestCostWrappedCursorClick(t *testing.T) {
	m := newCostCursorModel(t)
	detail := detailStateFromScreen(t, m.detail)
	detail.resize(28, 16)
	line := rateLine(t, detail)
	first, end := detail.firstRenderedRow(line), detail.firstRenderedRow(line+1)
	if end-first < 2 {
		t.Fatal("fixture cost line must wrap")
	}
	detail.place(first)
	detail.press("down")
	if detail.cursor != first+1 {
		t.Fatal("expected continuation")
	}
	detail.place(first)
	m = send(m, clickOnRow(detail, first+1))
	if m.detail.(*detailState).cursor != first+1 {
		t.Fatal("continuation click missed")
	}
}

func TestCostMetadataCursorSurvivesAsyncLoad(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("child=%t", child), func(t *testing.T) {
			session := costCursorSession()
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
			m, cmd := step(m, "enter")
			if cmd == nil {
				t.Fatal("fixture must load asynchronously")
			}
			m = send(m, use("Cost"))
			detail := detailStateFromScreen(t, m.detail)
			line := rateLine(t, detail)
			detail.place(line)
			m = send(m, cmd())
			detail = detailStateFromScreen(t, m.detail)
			if detail.loadStatus != detailStatusLoaded || detail.tab != tabCost || detail.cursor != line || detail.focusedSubagent() != nil {
				t.Fatalf("async load lost metadata cursor: status=%v tab=%v line=%d, want %d", detail.loadStatus, detail.tab, detail.cursor, line)
			}
		})
	}
}
