package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

func send(m Model, msgs ...tea.Msg) Model {
	for _, msg := range msgs {
		next, _ := m.Update(msg)
		m = next.(Model)
	}
	return m
}

func inputModel(n int) Model {
	sessions := make([]*model.Session, n)
	for i := range sessions {
		name := fmt.Sprintf("flight-%03d", i)
		sessions[i] = &model.Session{ID: name, Title: name, Path: name, UpdatedAt: goldenNow.Add(-time.Duration(i) * time.Minute)}
	}
	for _, s := range sessions {
		sessions[0].Events = append(sessions[0].Events, model.Event{Kind: model.EventUser, Text: s.Title + "\n" + strings.Repeat("route\n", 30)})
	}
	sessions[0].Subagents = sessions[1:]
	return send(NewModel(sessions, nil), tea.WindowSizeMsg{Width: 80, Height: 12})
}

func clickText(t testing.TB, m Model, text string) Model {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.View()), "\n") {
		if x := strings.Index(line, text); x >= 0 {
			return send(m, tea.MouseMsg{X: ansi.StringWidth(line[:x]), Y: y, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft})
		}
	}
	t.Fatalf("missing %q:\n%s", text, m.View())
	return m
}

func TestJumpButtonsResumeFollowing(t *testing.T) {
	m := inputModel(20)
	m = send(m, tea.KeyMsg{Type: tea.KeyEnd})
	if !strings.Contains(m.View(), "↑ latest · home") {
		t.Fatal(m.View())
	}
	m = clickText(t, m, "↑ latest")
	if m.cursor != 0 {
		t.Fatal(m.View())
	}
	m = send(m, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyHome})
	m = clickText(t, m, "↓ latest")
	root := cloneSession(m.sessions[0])
	root.Events = append(root.Events, model.Event{Kind: model.EventUser, Text: "landing"})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{root}})
	if !strings.Contains(m.View(), "landing") {
		t.Fatal(m.View())
	}
}

func (d *detailState) press(key tea.KeyMsg) {
	m := Model{now: time.Now, detail: d, styles: d.styles, width: d.width, height: d.height}
	m.updateKey(key)
}

func (i *itemView) press(key tea.KeyMsg) {
	m := Model{now: time.Now, detail: i, styles: i.styles, width: i.width, height: i.height}
	m.updateKey(key)
}

func (d *detailState) firstRenderedRow(line int) int {
	for i, r := range d.rendered {
		if r.detailIndex == line {
			return i
		}
	}
	return -1
}

func (d *detailState) eventRow(index int) int {
	for i, r := range d.rendered {
		if i == r.owner {
			if index == 0 {
				return i
			}
			index--
		}
	}
	return -1
}

func (d *detailState) tabLabel() panelLabel {
	return (panelNav{views: d.views(), active: d.tab}).labels(nil, 0, 0, d.width-5, false, d.styles)
}

func runeKey(value string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(value)} }

func openSubagents(m Model) Model {
	right := tea.KeyMsg{Type: tea.KeyRight}
	return send(m, tea.KeyMsg{Type: tea.KeyEnter}, right, right, right)
}

func inputScreen(screen string, width, height int) Model {
	m := send(inputModel(30), tea.WindowSizeMsg{Width: width, Height: height})
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	switch screen {
	case "filter":
		return send(m, runeKey("/"))
	case "timeline":
		return send(m, enter, tea.KeyMsg{Type: tea.KeyHome})
	case "subagents":
		return openSubagents(m)
	case "item":
		return send(m, enter, enter)
	case "help":
		return send(m, runeKey("?"))
	}
	return m
}

func TestWheelMatchesArrowsAtEveryEdge(t *testing.T) {
	for _, screen := range []string{"list", "filter", "timeline", "subagents", "item", "help"} {
		t.Run(screen, func(t *testing.T) {
			keys := inputScreen(screen, 80, 12)
			wheel := inputScreen(screen, 80, 12)
			first := keys.View()
			for _, step := range []struct {
				key    tea.KeyType
				button tea.MouseButton
			}{{tea.KeyDown, tea.MouseButtonWheelDown}, {tea.KeyUp, tea.MouseButtonWheelUp}} {
				for i := 0; i < 50; i++ {
					keys = send(keys, tea.KeyMsg{Type: step.key})
					wheel = send(wheel, tea.MouseMsg{Action: tea.MouseActionPress, Button: step.button, Shift: true})
					if wheel.View() != keys.View() {
						t.Fatalf("step %d wheel and arrow differ", i)
					}
					if i == 0 && step.key == tea.KeyDown && keys.View() == first {
						t.Fatal("no movement")
					}
					if screen == "item" || screen == "help" {
						continue
					}
					s := wheel.currentScroll()
					if s.cursor < s.offset || s.cursor >= s.offset+s.page {
						t.Fatalf("invisible cursor %+v", s)
					}
					if step.key == tea.KeyDown && (s.cursor != min(i+1, s.count-1) || s.offset != max(0, s.cursor+1-s.page)) {
						t.Fatalf("step %d: %+v", i, s)
					}
				}
			}
		})
	}
}

func TestRemovedKeysLeaveViewsAlone(t *testing.T) {
	for _, screen := range []string{"list", "timeline", "subagents", "item", "help"} {
		m := send(inputScreen(screen, 80, 14), tea.KeyMsg{Type: tea.KeyDown})
		before := m.View()
		keys := []tea.KeyMsg{{Type: tea.KeyTab}, {Type: tea.KeyShiftTab}}
		for _, r := range "jkhlgGOANEC" {
			keys = append(keys, runeKey(string(r)))
		}
		for _, key := range keys {
			next, cmd := m.Update(key)
			if cmd != nil || next.View() != before {
				t.Fatalf("%s reacted to %q", screen, key.String())
			}
		}
	}
}

func TestFilterRowClicksAndButtons(t *testing.T) {
	m := send(inputModel(16), tea.KeyMsg{Type: tea.KeyDown})
	selected := m.selectedIdentity()
	m = clickText(t, m, "/ filter")
	m = send(m, runeKey("flght"), tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyLeft}, tea.KeyMsg{Type: tea.KeyLeft}, runeKey("i"))
	if m.filter.Value() != "flight" {
		t.Fatal(m.View())
	}
	for range 2 {
		m = clickText(t, m, "flight-003")
	}
	if !m.filtering || m.cursor != 3 || m.detail != nil {
		t.Fatal(m.View())
	}
	m = clickText(t, m, "esc cancel")
	if m.filtering || m.selectedIdentity() != selected {
		t.Fatal(m.View())
	}
	m = send(m, runeKey("/flight"), tea.KeyMsg{Type: tea.KeyDown})
	m = clickText(t, m, "enter accept")
	if m.filtering || m.cursor != 2 || m.filter.Value() != "flight" {
		t.Fatal(m.View())
	}
}

func TestTimelineFoldClickAndSecondClick(t *testing.T) {
	for _, width := range []int{80, 120, 200} {
		m := inputScreen("timeline", width, 18)
		m = send(m, runeKey("T"), tea.KeyMsg{Type: tea.KeyDown})
		m = clickText(t, m, "▸")
		d := m.detail.(*detailState)
		if d.cursor != 0 || !d.isExpanded(d.focusKey()) {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "▾")
		if m.detail.(*detailState).count != 30 {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "flight-001")
		if m.detail.(*detailState).cursor != 1 {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "flight-001")
		if !strings.HasPrefix(m.detail.(*itemView).event.Text, "flight-001") {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "esc back")
		m = clickText(t, m, "Subagents (")
		m = clickText(t, m, "flight-002")
		m = clickText(t, m, "flight-002")
		if m.detail.(*detailState).session.Title != "flight-002" {
			t.Fatal(m.View())
		}
	}
}

func TestHeaderClicksAndSortWalk(t *testing.T) {
	for _, width := range []int{80, 120, 200} {
		for _, screen := range []string{"list", "subagents"} {
			m := inputScreen(screen, width, 18)
			state := func(m Model) sortState {
				if screen == "list" {
					return m.sortState
				}
				return m.detail.(*detailState).subagentSort
			}
			titles := []string{"AGENT", "PROJECT", "TITLE", "MODEL", "AGE", "STEPS", "SUBS", "COST"}
			if screen == "subagents" {
				titles = []string{"AGENT", "TITLE", "MODEL", "STEPS", "COST", "AGE"}
			}
			for _, title := range titles {
				clicked := inputScreen(screen, width, 18)
				if !strings.Contains(clicked.View(), title) {
					t.Fatalf("%s: %s", title, clicked.View())
				}
				for i := range 3 {
					target := title
					if title == "AGE" {
						target += []string{" ", "↑", "↓"}[i]
						if screen == "subagents" && i == 0 {
							target = "AGE│"
						}
					}
					if i > 0 && title != "AGE" {
						target = title[:3]
					}
					clicked = clickText(t, clicked, target)
					got := state(clicked)
					if i == 0 {
						m = send(m, runeKey("s"))
						if state(m) != got || !got.active || strings.ToUpper(sortColumnLabel(got.kind)) != title {
							t.Fatalf("%s %s %d: s=%+v click=%+v", screen, title, width, state(m), got)
						}
					}
					if i == 1 {
						reversed := send(m, runeKey("S"))
						if state(reversed) != got || got.desc == state(m).desc {
							t.Fatalf("reverse %s: %+v", title, got)
						}
					}
					if i == 2 && got.active {
						t.Fatalf("third click did not clear %s", title)
					}
				}
			}
			if state(send(m, runeKey("s"))).active {
				t.Fatal("s did not clear")
			}
		}
	}
}

func TestCommandClicks(t *testing.T) {
	special := map[string]tea.KeyType{"esc": tea.KeyEsc, "enter": tea.KeyEnter, "space": tea.KeySpace, "↑": tea.KeyUp, "↓": tea.KeyDown, "←": tea.KeyLeft, "→": tea.KeyRight, "home": tea.KeyHome, "end": tea.KeyEnd, "pgup": tea.KeyPgUp, "pgdn": tea.KeyPgDown, "ctrl+c": tea.KeyCtrlC}
	for _, width := range []int{80, 120, 200} {
		for _, screen := range []string{"list", "timeline", "subagents", "item", "filter"} {
			t.Run(fmt.Sprintf("%d/%s", width, screen), func(t *testing.T) {
				newScreen := func() Model {
					m := inputScreen(screen, width, 32)
					m.registry = source.NewRegistry(nil, source.Options{})
					return m
				}
				for _, help := range []bool{false, true} {
					if help && screen == "filter" {
						continue
					}
					m := newScreen()
					if help {
						m = send(m, runeKey("?"))
					}
					lines := strings.Split(ansi.Strip(m.View()), "\n")
					seen := map[string]bool{}
					for y, line := range lines {
						if !help && y != len(lines)-1 || help && (y == 0 || y == len(lines)-1) {
							continue
						}
						text := strings.Trim(line, "│ ")
						if text == "Mouse" {
							break
						}
						if text == "" || text == "Move" || text == "Commands" {
							continue
						}
						hints := strings.Split(text, "   ")
						if help {
							hints = []string{text}
						}
						for _, hint := range hints {
							key, _, _ := strings.Cut(hint, " ")
							if key == "q," {
								key = "q"
								seen["ctrl+c"] = strings.Contains(hint, "ctrl+c")
							}
							if key == "←→" {
								key = "←"
							}
							seen[key] = true
							msg := runeKey(key)
							if k, ok := special[key]; ok {
								msg = tea.KeyMsg{Type: k}
							}
							expected, keyCmd := newScreen().Update(msg)
							if help && key == "?" {
								expected = newScreen()
							}
							x := ansi.StringWidth(line[:strings.Index(line, hint)]) + ansi.StringWidth(hint) - 1
							got, mouseCmd := m.Update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: x, Y: y})
							if got.View() != expected.View() || (mouseCmd == nil) != (keyCmd == nil) {
								t.Fatalf("help=%v hint=%q at %d,%d: click differs from key\n%s", help, hint, x, y, got.View())
							}
						}
					}
					if help {
						required := "↑ ↓ home end pgup pgdn q ctrl+c ?"
						switch screen {
						case "list":
							required += " ← → / a s S enter r T"
						case "timeline":
							required += " T ← → enter space e esc w"
						case "subagents":
							required += " T ← → enter s S esc w"
						case "item":
							required += " esc w"
						}
						for _, key := range strings.Fields(required) {
							if !seen[key] {
								t.Errorf("missing %s", key)
							}
						}
					}
				}
			})
		}
	}
}

func TestHelpUsesDisplayedSlice(t *testing.T) {
	m := send(inputScreen("timeline", 40, 6), runeKey("?"))
	for !strings.Contains(m.View(), "next view") {
		before := m.View()
		m = send(m, tea.MouseMsg{Button: tea.MouseButtonWheelDown})
		if before == m.View() {
			t.Fatal(before)
		}
	}
	m = clickText(t, m, "next view")
	if m.helpOpen || m.detail.(*detailState).tab != tabModelCosts {
		t.Fatal(m.View())
	}
	m = send(m, runeKey("?"), tea.KeyMsg{Type: tea.KeyEnd})
	for _, hint := range []string{"shift+drag", "option+drag", "esc close"} {
		if !strings.Contains(m.View(), hint) {
			t.Fatal(m.View())
		}
	}
	m = clickText(t, m, "esc close")
	if m.helpOpen {
		t.Fatal(m.View())
	}
}

func TestJumpAppearsOnLiveThreshold(t *testing.T) {
	m := inputModel(9)
	m = send(m, tea.KeyMsg{Type: tea.KeyEnd})
	if strings.Contains(m.View(), "↑ latest") {
		t.Fatal(m.View())
	}
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{{ID: "newest", Path: "newest", UpdatedAt: goldenNow.Add(time.Minute)}}})
	if !strings.Contains(m.View(), "↑ latest") {
		t.Fatal(m.View())
	}
	m = send(m, runeKey("s"), tea.KeyMsg{Type: tea.KeyEnd})
	if !strings.Contains(m.View(), "↑ top") {
		t.Fatal(m.View())
	}
	m = inputModel(7)
	m = send(m, tea.KeyMsg{Type: tea.KeyEnter}, tea.KeyMsg{Type: tea.KeyHome})
	if strings.Contains(m.View(), "↓ latest") {
		t.Fatal(m.View())
	}
	root := cloneSession(m.sessions[0])
	root.Events = append(root.Events, model.Event{Kind: model.EventUser, Text: "landing"})
	m = send(m, source.SessionUpdate{Sessions: []*model.Session{root}})
	if !strings.Contains(m.View(), "↓ latest") {
		t.Fatal(m.View())
	}
	m = send(m, tea.KeyMsg{Type: tea.KeyPgDown})
	if strings.Contains(m.View(), "↓ latest") {
		t.Fatal(m.View())
	}
}

func TestCompactControlsLeaveOneClickableRow(t *testing.T) {
	for _, height := range []int{3, 4, 5, 6, 7, 8, 9, 10} {
		for _, screen := range []string{"list", "timeline", "subagents", "item"} {
			m := inputScreen(screen, 24, height)
			view := ansi.Strip(m.View())
			if !strings.Contains(view, "? help") || screen != "list" && !strings.Contains(view, "esc back") {
				t.Errorf("height %d %s missing buttons:\n%s", height, screen, view)
				continue
			}
			if !clickText(t, m, "? help").helpOpen {
				t.Fatal(view)
			}
			if screen == "item" {
				continue
			}
			if !strings.Contains(view, "│›") {
				t.Fatalf("hidden focus:\n%s", view)
			}
			m = clickText(t, m, "›")
			if screen == "list" && m.detail == nil || screen != "list" && len(m.detailStack) != 1 {
				t.Fatalf("row not clickable:\n%s", view)
			}
		}
	}
}

func TestInactiveAndStackedViewsKeepTheirRows(t *testing.T) {
	m := inputScreen("timeline", 80, 14)
	m = send(m, tea.KeyMsg{Type: tea.KeyPgDown}, tea.KeyMsg{Type: tea.KeyUp})
	timeline := m.detail.(*detailState).position()
	m = clickText(t, m, "Subagents (")
	m = send(m, tea.KeyMsg{Type: tea.KeyPgDown}, tea.KeyMsg{Type: tea.KeyUp})
	subagents := m.detail.(*detailState).position()
	m = clickText(t, m, "[Subagents (")
	m = send(m, tea.KeyMsg{Type: tea.KeyEnter})
	root := cloneSession(m.sessions[0])
	root.Subagents = append(root.Subagents, &model.Session{ID: "new", Title: "new", UpdatedAt: goldenNow})
	root.Events = append(root.Events, model.Event{Kind: model.EventUser, Text: "landing"})
	m = send(m, tea.WindowSizeMsg{Width: 70, Height: 16}, source.SessionUpdate{Sessions: []*model.Session{root}}, tea.KeyMsg{Type: tea.KeyEsc})
	for _, want := range []anchor{subagents, timeline} {
		got := m.detail.(*detailState).position()
		if got.key != want.key || got.screenRow != want.screenRow || got.within != want.within {
			t.Fatalf("got %+v want %+v", got, want)
		}
		m = clickText(t, m, "Timeline")
	}
}

func BenchmarkTimelineWheel(b *testing.B) {
	root := &model.Session{Events: make([]model.Event, 20_000)}
	for i := range root.Events {
		root.Events[i] = model.Event{Kind: model.EventUser, Text: "Flight report"}
	}
	m := send(NewModel([]*model.Session{root}, nil), tea.KeyMsg{Type: tea.KeyEnter})
	b.ReportAllocs()
	for b.Loop() {
		next, _ := m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp})
		m = next.(Model)
	}
}

func TestNarrowFilterKeepsAcceptAndCancel(t *testing.T) {
	for _, height := range []int{3, 4, 12} {
		m := inputScreen("filter", 24, height)
		for _, label := range []string{"esc", "enter"} {
			if clickText(t, m, label).filtering {
				t.Fatal(m.View())
			}
		}
	}
}

func TestViewLabelsAndPinnedPriority(t *testing.T) {
	n := panelNav{views: []viewSpec{{title: "Summary"}, {title: "Group", dimension: "first"}, {title: "Group", dimension: "second"}}, active: 2}
	for _, test := range []struct {
		available int
		want      pins
	}{{3, pins{true, true}}, {2, pins{header: true}}, {1, pins{}}} {
		if got := pinned(test.available, n.views[n.active], true); got != test.want {
			t.Fatalf("%d rows: %+v", test.available, got)
		}
	}
	for _, test := range []struct {
		active        int
		dimensions    bool
		label, target string
		index         int
	}{{0, false, "[Summary]  Group", "Group", 1}, {2, false, "Summary  [Group]", "Group", 2}, {2, true, "by  first  [second]", "first", 1}} {
		n.active = test.active
		h := hit{x: strings.Index(test.label, test.target)}
		label := n.labels(&h, 0, 0, 80, test.dimensions, newStyles())
		if label.plain != test.label || h.key != "view" || h.index != test.index {
			t.Fatalf("%s: hit %s/%d", label.plain, h.key, h.index)
		}
	}
}

func TestSecondClickDrillsTimelineChild(t *testing.T) {
	child := &model.Session{ID: "probe", Title: "Survey crater"}
	root := &model.Session{ID: "launch", Events: []model.Event{{Kind: model.EventSubagent, Subagent: child}, {Kind: model.EventUser, Text: "Check landing"}}, Subagents: []*model.Session{child}}
	m := send(NewModel([]*model.Session{root}, nil), tea.KeyMsg{Type: tea.KeyEnter})
	m = clickText(t, m, "Survey crater")
	if m.detail.(*detailState).session != root {
		t.Fatal("first click drilled")
	}
	m = clickText(t, m, "Survey crater")
	if m.detail.(*detailState).session != child {
		t.Fatal(m.View())
	}
}

func TestKeyBarViewArrows(t *testing.T) {
	for _, width := range []int{80, 120, 200} {
		m := inputScreen("timeline", width, 18)
		bar := func(m Model) string { return strings.TrimSpace(strings.Split(ansi.Strip(m.View()), "\n")[m.height-1]) }
		if !strings.HasPrefix(bar(m), "esc back   enter open   space fold   ←→ view") || strings.ContainsAny(bar(m), "↑↓") || width == 200 && !strings.HasSuffix(bar(m), "? help   q quit") {
			t.Fatal(bar(m))
		}
		m = clickText(t, m, "→ view")
		if m.detail.(*detailState).tab != tabModelCosts || strings.Contains(bar(m), "T time") {
			t.Fatal(m.View())
		}
		m = clickText(t, m, "←→ view")
		if m.detail.(*detailState).tab != tabTimeline {
			t.Fatal(m.View())
		}
	}
}

func TestLiveInsertKeepsTopOrScrolledPosition(t *testing.T) {
	for _, key := range []tea.KeyType{tea.KeyHome, tea.KeyPgDown} {
		m := send(inputModel(20), tea.KeyMsg{Type: key})
		before := m.listPosition()
		wantOffset := m.offset
		if wantOffset > 0 {
			wantOffset += 3
		}
		var newer []*model.Session
		for i := range 3 {
			name := fmt.Sprintf("new-%d", i)
			newer = append(newer, &model.Session{ID: name, Path: name, Title: name, UpdatedAt: goldenNow.Add(time.Minute)})
		}
		m = send(m, source.SessionUpdate{Sessions: newer})
		if m.selectedIdentity() != before.key || m.offset != wantOffset {
			t.Errorf("focus %q offset %d, want %q offset %d:\n%s", m.selectedIdentity(), m.offset, before.key, wantOffset, m.View())
		}
	}
}

func TestJumpButtonPaddingIsClickable(t *testing.T) {
	m := send(inputModel(20), tea.KeyMsg{Type: tea.KeyEnd})
	for _, text := range []string{" ↑ latest", " ╮"} {
		if got := clickText(t, m, text); got.cursor != 0 {
			t.Errorf("click on %q missed:\n%s", text, got.View())
		}
	}
}
