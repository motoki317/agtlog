package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	"github.com/muesli/termenv"
)

func newBodyCursorModel(t *testing.T) Model {
	t.Helper()
	root := &model.Session{ID: "survey", Agent: model.AgentCodex, Path: "/workspace/survey.jsonl", Events: []model.Event{
		{Kind: model.EventAssistantText, Text: "Earlier report\nearlier body"},
		{Kind: model.EventToolCall, ToolName: "Read", ToolInput: "/workspace/route.go", Detail: &model.ToolDetail{Output: "first output\nsecond output\nthird output"}},
		{Kind: model.EventAssistantText, Text: "Later report\n" + strings.Repeat("later body\n", 20)},
	}}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 80, Height: 16}, "enter", use("expand all"), row(0))
	detail := detailStateFromScreen(t, m.detail)
	for range detail.eventRow(1) + 3 {
		m = send(m, "down")
	}
	detail = detailStateFromScreen(t, m.detail)
	if detail.rendered[detail.cursor].owner != detail.eventRow(1) || strings.TrimSpace(detail.rendered[detail.cursor].line.text) != "second output" {
		t.Fatalf("fixture cursor line=%d, want second tool output", detail.cursor)
	}
	return m
}

func TestTimelineBodyCursorActionsUseOwningEvent(t *testing.T) {
	m := newBodyCursorModel(t)
	before := detailStateFromScreen(t, m.detail)
	opened := send(m, "enter")
	item, ok := opened.detail.(*itemView)
	if !ok || item.event.ToolName != "Read" || item.event.Detail.Output != "first output\nsecond output\nthird output" {
		t.Fatalf("enter opened %T, want the owning Read event", opened.detail)
	}
	if got := detailStateFromScreen(t, send(opened, "esc").detail).cursor; got != before.cursor {
		t.Fatalf("item return cursor = %d, want %d", got, before.cursor)
	}
	folded := detailStateFromScreen(t, send(m, "left").detail)
	if key := before.focusKey(); folded.focusKey() != key || folded.cursor != folded.eventRow(1) || folded.events.expanded(key) {
		t.Fatalf("fold cursor=%d expanded=%t, want the first row of the same event", folded.cursor, folded.events.expanded(key))
	}
}

func TestUnfoldingTheLastEventShowsItsBody(t *testing.T) {
	m := send(inputModel(30), "enter")
	for _, input := range []tea.Msg{"right", use("expand all")} {
		unfolded := send(m, input)
		// The body is longer than the page, so its first line takes the top row.
		detail := detailStateFromScreen(t, unfolded.detail)
		if detail.cursor != detail.offset || !strings.Contains(view(unfolded), "flight-029") {
			t.Errorf("%v leaves the body out of view:\n%s", input, view(unfolded))
		}
	}
}

func TestTimelineRebuildPreservesBodyCursor(t *testing.T) {
	for _, input := range []tea.Msg{
		use("clock time"), tea.WindowSizeMsg{Width: 36, Height: 14}, tea.WindowSizeMsg{Width: 80, Height: 30},
	} {
		t.Run(fmt.Sprint(input), func(t *testing.T) {
			m := newBodyCursorModel(t)
			key := detailStateFromScreen(t, m.detail).focusKey()
			m = send(m, input)
			detail := detailStateFromScreen(t, m.detail)
			if detail.focusKey() != key || detail.cursor-detail.rendered[detail.cursor].owner != 3 {
				t.Fatalf("rebuild cursor line=%d, want same event offset 3", detail.cursor)
			}
		})
	}
}

func TestTimelineLastLineCursorFollowsLiveTail(t *testing.T) {
	m := newBodyCursorModel(t)
	m = send(m, row(last))
	detail := detailStateFromScreen(t, m.detail)
	if detail.cursor != len(detail.rendered)-1 || !detail.followingTail() {
		t.Fatal("end must select the final body line and follow the tail")
	}
	grown := cloneSession(detail.session)
	grown.Events = append(grown.Events, model.Event{Kind: model.EventAssistantText, Text: "Newest report\nNewest body row"})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{grown}})
	detail = detailStateFromScreen(t, m.detail)
	if detail.cursor != len(detail.rendered)-1 || !detail.followingTail() || !strings.Contains(ansi.Strip(m.View()), "Newest body row") {
		t.Fatal("a followed live append must select and reveal the new final body line")
	}
}

func TestTimelineTailCursorStaysVisibleAfterWrappedBody(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprintf("live=%t", live), func(t *testing.T) {
			text := strings.Repeat("wrapped prose ", 20) + "\nFINAL BODY LINE"
			root := &model.Session{ID: "survey", Agent: model.AgentCodex, Path: "/workspace/survey.jsonl", Events: []model.Event{{Kind: model.EventAssistantText, Text: text}}}
			if live {
				root.Events[0].Text = "Initial report\nInitial body"
			}
			m := NewModel([]*model.Session{root}, nil)
			m = send(m, tea.WindowSizeMsg{Width: 28, Height: 16}, "enter", use("expand all"), row(last))
			if live {
				replacement := cloneSession(root)
				replacement.Events[0].Text = text
				m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
			}
			detail := detailStateFromScreen(t, m.detail)
			if detail.cursor != len(detail.rendered)-1 || !detail.followingTail() || !strings.Contains(ansi.Strip(m.View()), "FINAL BODY LINE") {
				t.Fatalf("tail cursor line=%d viewport=%d..%d, want final body visible", detail.cursor, detail.offset, detail.offset+detail.page-1)
			}
		})
	}
}

func TestTimelineLiveUpdatePreservesScrollWithinOversizedLine(t *testing.T) {
	root := &model.Session{ID: "survey", Agent: model.AgentCodex, Path: "/workspace/survey.jsonl", Events: []model.Event{{Kind: model.EventAssistantText, Text: strings.Repeat("wrapped prose ", 40)}}}
	m := NewModel([]*model.Session{root}, nil)
	m = send(m, tea.WindowSizeMsg{Width: 28, Height: 16}, "enter", use("expand all"), row(0), "down", "down", "down")
	before := detailStateFromScreen(t, m.detail)
	if before.cursor != 3 || before.offset != 0 || before.followingTail() {
		t.Fatal("fixture must scroll two rows into the final line without following the tail")
	}
	replacement := cloneSession(root)
	replacement.Title = "Updated survey"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	detail := detailStateFromScreen(t, m.detail)
	if detail.cursor != 3 || detail.offset != 0 || detail.followingTail() {
		t.Fatalf("live scroll cursor=%d offset=%d following=%t, want 3/0/false", detail.cursor, detail.offset, detail.followingTail())
	}
}

func TestTimelineDrillStartsAtLastBodyLine(t *testing.T) {
	child := &model.Session{ID: "scout", Agent: model.AgentClaude, Path: "/workspace/scout.jsonl", Events: []model.Event{{Kind: model.EventAssistantText, Text: "Child report\nFirst body\nLast body"}}}
	root := &model.Session{ID: "survey", Agent: model.AgentClaude, Path: "/workspace/survey.jsonl", Subagents: []*model.Session{child}, Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}}}
	registry := source.NewRegistry([]source.Source{detailTestSource{
		session: root,
		loadNodeEvents: func(_ context.Context, loaded *model.Session) error {
			if loaded.ID == child.ID {
				loaded.Events = append([]model.Event(nil), child.Events...)
			}
			return nil
		},
	}}, source.Options{})
	m := NewModel([]*model.Session{root}, registry)
	m, load := step(m, "enter")
	m = send(m, load(), use("expand all"))
	m, load = step(m, "enter")
	m = send(m, load())
	detail := detailStateFromScreen(t, m.detail)
	if detail.session.ID != child.ID || detail.loadStatus != detailStatusLoaded || detail.cursor != len(detail.rendered)-1 || strings.TrimSpace(detail.rendered[detail.cursor].line.text) != "Last body" || !detail.followingTail() {
		t.Fatalf("child=%s status=%v cursor=%d/%d expanded=%t tail=%t lines=%v, want the expanded child's final body line", detail.session.ID, detail.loadStatus, detail.cursor, len(detail.lines), detail.events.open, detail.followingTail(), timelineLineTexts(detail.lines))
	}
}

func TestTimelineLiveUpdatePreservesBodyCursor(t *testing.T) {
	m := newBodyCursorModel(t)
	before := detailStateFromScreen(t, m.detail)
	before.offset = 2
	key, offset := before.focusKey(), before.offset+1
	replacement := cloneSession(before.session)
	replacement.Events[0].Text += "\nnew earlier body"
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	detail := detailStateFromScreen(t, m.detail)
	if detail.focusKey() != key || detail.cursor-detail.rendered[detail.cursor].owner != 3 || detail.offset != offset {
		t.Fatalf("live cursor line=%d viewport=%d, want same event offset 3 and viewport %d", detail.cursor, detail.offset, offset)
	}
	if strings.TrimSpace(detail.rendered[detail.cursor].line.text) != "second output" {
		t.Fatal("live cursor no longer selects the same body line")
	}

	replacement = cloneSession(replacement)
	replacement.Events[1].Detail = &model.ToolDetail{Output: "only output"}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{replacement}})
	detail = detailStateFromScreen(t, m.detail)
	if detail.focusKey() != key || strings.TrimSpace(detail.rendered[detail.cursor].line.text) != "only output" {
		t.Fatal("a shortened event did not clamp the cursor to its last body line")
	}
}

func TestTimelineClickSelectsBodyLine(t *testing.T) {
	m := newBodyCursorModel(t)
	for _, text := range []string{"first output", "third output"} {
		m = clickText(t, m, text)
		detail := detailStateFromScreen(t, m.detail)
		if detail.rendered[detail.cursor].owner != detail.eventRow(1) || strings.TrimSpace(detail.rendered[detail.cursor].line.text) != text || !detail.events.expanded(detail.focusKey()) {
			t.Fatalf("click cursor line=%d, want expanded tool body %q", detail.cursor, text)
		}
	}
}

func TestTimelineHighlightsOneWrappedRow(t *testing.T) {
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })
	detail := newDetailState(&model.Session{ID: "survey", Agent: model.AgentCodex, Events: []model.Event{{Kind: model.EventAssistantText, Text: "first body\n" + strings.Repeat("wrapped prose ", 4) + "\nlast body"}}}, 28, 16, newStyles(Theme{Name: "mono"}))
	detail.expandAll(true)
	detail.place(2)
	start, end := detail.firstRenderedRow(2), detail.firstRenderedRow(3)
	highlighted := 0
	for _, line := range strings.Split(detail.frame().render(nil), "\n") {
		if strings.Contains(line, "\x1b[7m") {
			highlighted++
		}
	}
	if detail.cursor != 2 || end-start < 2 || highlighted != 1 {
		t.Fatalf("wrapped cursor line=%d highlighted=%d, want one of %d rows of line 2", detail.cursor, highlighted, end-start)
	}
	detail.press("down")
	if detail.cursor != start+1 || detail.rendered[detail.cursor].line != &detail.lines[2] {
		t.Fatal("down skipped continuation")
	}
	detail.place(start)
	m := NewModel(nil, nil)
	m.detail, m.width, m.height = detail, 28, 16
	m = send(m, clickOnRow(detail, start+1))
	detail = detailStateFromScreen(t, m.detail)
	if detail.cursor != start+1 || !detail.events.expanded(detail.focusKey()) {
		t.Fatal("clicking a continuation must select its text line without folding")
	}
}
