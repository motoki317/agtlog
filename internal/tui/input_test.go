package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

var screens = []string{"overview", "sessions", "cost", "detail overview", "timeline", "subagents", "detail cost", "item", "help"}

// openScreen shows a screen of a model with 30 sessions. Its clock moves a second
// per reading, so that no two presses of esc are a burst, and stands far enough
// after the sessions that their ages stay the same.
func openScreen(screen string, width, height int) Model {
	m, now := inputModel(30), goldenNow.Add(1000*time.Hour)
	m.now = func() time.Time { now = now.Add(time.Second); return now }
	for _, s := range m.sessions {
		ledgerSession(s, nil, model.Usage{Model: "atlas", InputTokens: 10}, model.Usage{Model: "orbit", InputTokens: 20})
	}
	m = send(m, map[string][]tea.Msg{
		"overview":        {use("Overview")},
		"cost":            {use("Cost"), use("model")},
		"detail overview": {"enter", use("Overview")},
		"timeline":        {"enter", row(0)},
		"subagents":       {"enter", "tab"},
		"detail cost":     {"enter", use("Cost")},
		"item":            {"enter", row(0), "enter"},
		"help":            {"?"},
	}[screen]...)
	return send(m, tea.WindowSizeMsg{Width: width, Height: height})
}

// where names the screen, one ‹ per step back, and the focus: @control or a row.
func where(m Model) string {
	f := m.frame()
	at := fmt.Sprint(f.view.cursor)
	if f.view.onControl {
		at = "@" + f.view.control
	}
	depth := len(m.detailStack)
	if m.detail != nil {
		depth++
	}
	if m.helpOpen {
		depth++
	}
	tab, _, _ := strings.Cut(strings.Trim(f.tabs[f.view.tab].text, "[]"), " (")
	return strings.Repeat("‹", depth) + tab + " " + at
}

func quits(m Model, input tea.Msg) bool {
	_, cmd := step(m, input)
	if cmd == nil {
		return false
	}
	_, quit := cmd().(tea.QuitMsg)
	return quit
}

func TestKeysPerScreen(t *testing.T) {
	order := []string{"up", "down", "left", "right", "tab", "shift+tab", "enter", "esc", "?"}
	for _, test := range []struct {
		screen string
		start  []tea.Msg
		want   string // By key, in order.
	}{
		{"overview", nil, "Overview @filter,Overview 0,Overview @filter,Overview 0,Sessions 29,Cost 0,Overview 0,quit,‹Help 0"},
		{"sessions", []tea.Msg{row(3)}, "Sessions 2,Sessions 4,Sessions @↓ bottom,Sessions 3,Cost 0,Overview 0,‹Timeline 0,quit,‹Help 0"},
		{"sessions", nil, "Sessions 28,Sessions 29,Sessions @↑ top,Sessions 29,Cost 0,Overview 0,‹Timeline 29,quit,‹Help 0"},
		{"sessions", []tea.Msg{row(0), "up"}, "Sessions @filter,Sessions 0,Sessions @AGENT,Sessions @PROJECT,Cost 0,Overview 0,Sessions @AGENT,Sessions 0,‹Help 0"},
		{"cost", []tea.Msg{row(1)}, "Cost 0,Cost 2,Cost 1,Cost 1,Overview 0,Sessions 29,Cost 1,quit,‹Help 0"},
		{"cost", []tea.Msg{row(2)}, "Cost 1,Cost 3,Cost @filter,Cost 2,Overview 0,Sessions 29,Cost 2,quit,‹Help 0"},
		{"detail overview", nil, "‹Overview @help,‹Overview 0,‹Overview 0,‹Overview 0,‹Timeline 29,‹Cost 0,‹Overview 0,Sessions 29,‹‹Help 0"},
		{"timeline", []tea.Msg{row(1)}, "‹Timeline 0,‹Timeline 2,‹Timeline @↓ bottom,‹Timeline 1,‹Subagents 28,‹Overview 0,‹‹User 0,Sessions 29,‹‹Help 0"},
		{"subagents", []tea.Msg{row(1)}, "‹Subagents 0,‹Subagents 2,‹Subagents @↓ bottom,‹Subagents 1,‹Cost 0,‹Timeline 29,‹‹Timeline 0,Sessions 29,‹‹Help 0"},
		{"detail cost", []tea.Msg{row(1)}, "‹Cost 0,‹Cost 2,‹Cost @month,‹Cost 1,‹Overview 0,‹Subagents 28,‹Cost 1,Sessions 29,‹‹Help 0"},
		{"item", nil, "‹‹User @↓ bottom,‹‹User 1,‹‹User @↓ bottom,‹‹User 0,‹‹User 0,‹‹User 0,‹‹User 0,‹Timeline 0,‹‹‹Help 0"},
		{"help", nil, "‹Help @↓ bottom,‹Help 1,‹Help @↓ bottom,‹Help 0,‹Help 0,‹Help 0,‹Help 0,Sessions 29,Sessions 29"},
	} {
		wants := strings.Split(test.want, ",")
		for i, key := range order {
			m := openScreen(test.screen, 100, 12)
			m = send(m, test.start...)
			got := where(send(m, key))
			if quits(m, key) {
				got = "quit"
			}
			if got != wants[i] {
				t.Errorf("%s at %v: %s goes to %q, want %q", test.screen, test.start, key, got, wants[i])
			}
			if !quits(m, "ctrl+c") {
				t.Errorf("%s: ctrl+c must quit", test.screen)
			}
		}
	}
}

func TestOtherKeysDoNothing(t *testing.T) {
	others := []tea.Msg{"space"}
	for r := '!'; r <= '~'; r++ {
		if r != '?' {
			others = append(others, string(r))
		}
	}
	for _, code := range []rune{
		tea.KeyBackspace, tea.KeyDelete, tea.KeyInsert, tea.KeyHome, tea.KeyEnd, tea.KeyPgUp, tea.KeyPgDown, tea.KeyF1,
	} {
		others = append(others, tea.KeyPressMsg{Code: code})
	}
	for _, code := range []rune{tea.KeyUp, tea.KeyDown, 'd', 'u', '?'} {
		others = append(others, tea.KeyPressMsg{Code: code, Mod: tea.ModCtrl})
	}
	for _, code := range []rune{tea.KeyUp, tea.KeyDown} {
		others = append(others, tea.KeyPressMsg{Code: code, Mod: tea.ModShift})
	}
	others = append(others, tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModAlt}, tea.PasteMsg{Content: "?"})
	for _, screen := range screens {
		m := openScreen(screen, 80, 12)
		starts := []Model{send(m, "down")}
		if rows := m.frame().focusable(); len(rows) > 0 {
			controls := rows[len(rows)-1]
			starts = append(starts, reach(t, m, controls[len(controls)-1].name))
		}
		for _, m := range starts {
			for _, key := range others {
				if after, cmd := step(m, key); cmd != nil || view(after) != view(m) || where(after) != where(m) {
					t.Errorf("%s: %v moved to %s", where(m), key, where(after))
				}
			}
		}
	}
}

// reach walks to a control with the arrows only.
func reach(t *testing.T, m Model, name string) Model {
	t.Helper()
	for m = send(m, "left"); !m.frame().view.onControl; {
		m = send(m, "up")
	}
	m = send(m, "up", "up", "up", "up")
	for m.frame().view.onControl {
		for range 12 {
			if m.frame().view.focuses(name) {
				return m
			}
			m = send(m, "right")
		}
		m = send(m, "down")
	}
	t.Fatalf("the arrows do not reach %q:\n%s", name, view(m))
	return m
}

func TestEveryControlRunsByEnterAndByClick(t *testing.T) {
	for _, screen := range screens {
		for _, start := range []tea.Msg{row(0), last} {
			m := openScreen(screen, 120, 12)
			if !m.frame().back {
				m = send(m, use(filterField), "flight", "enter")
			}
			m = send(m, start)
			for _, controls := range m.frame().focusable() {
				for _, c := range controls {
					before := where(m)
					entered := send(reach(t, m, c.name), "enter")
					clicked := clickText(t, m, c.text)
					if view(entered) != view(clicked) {
						t.Errorf("%s: enter and a click on %q differ:\n%s\n%s", before, c.name, view(entered), view(clicked))
					}
					if c.name == filterField {
						if !clicked.focuses(filterField) {
							t.Errorf("%s: a click on the filter must focus it", before)
						}
					} else if view(clicked) == view(m) && c.name != "↻ refresh" || clicked.frame().view.onControl {
						t.Errorf("%s: a click on %q did nothing or took the focus", before, c.name)
					}
				}
			}
		}
	}
}

func TestWalkWithThePointer(t *testing.T) {
	m := openScreen("sessions", 100, 14)
	for _, do := range []struct{ click, want string }{
		{"Overview", "Overview 0"}, {"Cost", "Cost 0"}, {"[ ] model", "Cost 0"}, {"Sessions", "Sessions 29"},
		{"flight-022", "Sessions 22"}, {"flight-029", "Sessions 29"}, {"flight-029", "‹Timeline 29"},
		{"Overview", "‹Overview 0"}, {"Cost", "‹Cost 0"}, {"Timeline", "‹Timeline 29"}, {"↑ top", "‹Timeline 0"},
		{"▸", "‹Timeline 0"}, {"route", "‹Timeline 2"}, {"route", "‹‹User 0"}, {"? help", "‹‹‹Help 0"},
		{"‹ back", "‹‹User 0"}, {"‹ back", "‹Timeline 2"}, {"▾", "‹Timeline 0"},
		{"Subagents (29)", "‹Subagents 28"}, {"flight-020", "‹Subagents 20"}, {"flight-020", "‹‹Timeline 0"},
		{"‹ back", "‹Subagents 20"}, {"‹ back", "Sessions 29"},
	} {
		if m = clickText(t, m, do.click); where(m) != do.want {
			t.Fatalf("a click on %q leads to %q, want %q:\n%s", do.click, where(m), do.want, view(m))
		}
	}
	if !quits(m, "esc") {
		t.Fatal("esc must quit")
	}
}

func TestPointerReachesEveryTabOfANarrowTerminal(t *testing.T) {
	m := openScreen("timeline", 40, 12)
	for _, want := range []string{"Subagents", "Cost", "Overview", "Timeline"} {
		if m = clickText(t, m, "›"); !strings.Contains(where(m), want) {
			t.Fatalf("› leads to %q, want %s:\n%s", where(m), want, view(m))
		}
	}
}

func TestASecondClickAtOnePlaceHitsNothingElse(t *testing.T) {
	for width := 30; width <= 80; width++ {
		sessions, timeline := openScreen("sessions", width, 12), openScreen("timeline", width, 12)
		for _, m := range []Model{sessions, send(sessions, last), timeline, send(timeline, last)} {
			for _, text := range []string{"‹ back", "↑ top", "↓ bottom"} {
				if !strings.Contains(view(m), text) {
					continue
				}
				click := clickOn(t, m, text)
				once := send(m, click)
				if twice := send(once, click); where(twice) != where(once) {
					t.Errorf("%d columns: a second click on the place of %q goes from %q to %q", width, text, where(once), where(twice))
				}
			}
		}
	}
}

func TestWalkWithTheArrows(t *testing.T) {
	m := openScreen("sessions", 100, 14)
	for _, do := range []struct{ keys, want string }{
		{"shift+tab", "Overview 0"}, {"shift+tab", "Cost 0"}, {"tab tab", "Sessions 29"},
		{"left", "Sessions @↑ top"}, {"enter", "Sessions 0"},
		{"up", "Sessions @AGENT"}, {"right right enter enter", "Sessions @TITLE"}, {"up", "Sessions @filter"}, {"up", "Sessions @↓ bottom"},
		{"up", "Sessions @help"}, {"enter", "‹Help 0"}, {"up", "‹Help @help"}, {"enter", "Sessions @help"}, {"down down down", "Sessions @AGENT"}, {"down", "Sessions 0"},
		{"enter", "‹Timeline 29"}, {"left", "‹Timeline @↑ top"}, {"enter", "‹Timeline 0"},
		{"right", "‹Timeline 0"}, {"down enter", "‹‹User 0"}, {"?", "‹‹‹Help 0"}, {"?", "‹‹User 0"}, {"esc", "‹Timeline 1"},
		{"left up", "‹Timeline @expand all"}, {"right enter", "‹Timeline @clock time"}, {"esc", "‹Timeline 0"},
		{"tab", "‹Subagents 28"}, {"up enter", "‹‹Timeline 0"}, {"esc", "‹Subagents 27"},
		{"tab", "‹Cost 0"}, {"tab", "‹Overview 0"}, {"esc", "Sessions 0"},
	} {
		for _, key := range strings.Fields(do.keys) {
			m = send(m, key)
		}
		if where(m) != do.want {
			t.Fatalf("%q leads to %q, want %q:\n%s", do.keys, where(m), do.want, view(m))
		}
	}
	if !quits(m, "esc") {
		t.Fatal("esc must quit")
	}
}

// Terminals with the Kitty keyboard protocol report these, and others the bare key.
func TestModifiersWithoutAMeaningChangeNoKey(t *testing.T) {
	m := send(openScreen("sessions", 100, 12), use(filterField), "flight")
	for _, test := range []struct {
		at   Model
		bare string
		key  tea.KeyPressMsg
	}{
		{send(m, "enter"), "enter", tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}},
		{send(m, "enter"), "enter", tea.KeyPressMsg{Code: tea.KeyKpEnter, Mod: tea.ModNumLock}},
		{send(m, "enter"), "up", tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModCapsLock}},
		{send(m, "enter", "enter"), "esc", tea.KeyPressMsg{Code: '[', Mod: tea.ModCtrl}},
		{send(m, "enter"), "tab", tea.KeyPressMsg{Code: 'i', Mod: tea.ModCtrl}},
		{send(m, "enter"), "enter", tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl}},
		{m, "backspace", tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModShift}},
	} {
		if got, want := view(send(test.at, test.key)), view(send(test.at, test.bare)); got != want || got == view(test.at) {
			t.Errorf("%s must act as %s:\n%s", test.key.Keystroke(), test.bare, got)
		}
	}
}

func TestControlCQuitsOnACyrillicKeyboard(t *testing.T) {
	m := inputModel(1)
	if !m.View().KeyboardEnhancements.ReportAlternateKeys || !quits(m, tea.KeyPressMsg{Code: 'с', BaseCode: 'c', Mod: tea.ModCtrl}) {
		t.Fatal("ctrl+c must quit")
	}
}

func TestEnterDoesNothingOnARowWithoutAFold(t *testing.T) {
	m := send(openScreen("detail cost", 120, 6), row(1))
	if view(send(m, "enter")) != view(m) {
		t.Errorf("enter on a model moves the screen:\n%s", view(send(m, "enter")))
	}
}

func TestEscapeUndoesOneThing(t *testing.T) {
	m := send(openScreen("sessions", 100, 14), use(filterField), "flight-10", "enter", "enter", "left")
	for _, want := range []string{"‹Timeline 0", "Sessions 0", "Sessions 10"} {
		if quits(m, "esc") {
			t.Fatalf("esc quits instead of going to %q", want)
		}
		if m = send(m, "esc"); where(m) != want {
			t.Fatalf("esc leads to %q, want %q", where(m), want)
		}
	}
	if m.filter != "" || !quits(m, "esc") {
		t.Fatal("esc must clear the filter, then quit")
	}
}

func TestOnlyLeavingAScreenHoldsUpTheNextEscape(t *testing.T) {
	m := inputModel(3)
	m.now = func() time.Time { return goldenNow }
	if m = send(m, use(filterField), "flight", "esc", "esc"); m.filter != "" || !quits(m, "esc") {
		t.Fatalf("esc stops at %s with the filter %q", where(m), m.filter)
	}
}

func TestQuitGuards(t *testing.T) {
	now := goldenNow
	m := inputModel(3)
	m.now = func() time.Time { return now }

	if m = send(m, use(filterField), "flight", "enter", "enter", "esc"); where(m) != "Sessions 2" {
		t.Fatalf("esc leads to %q", where(m))
	}
	// A held key repeats fast, but only after a delay.
	for held := escapeBurst - 1; held < 4*escapeBurst; held += 30 * time.Millisecond {
		now = goldenNow.Add(held)
		if m = send(m, "esc"); m.filter == "" || quits(m, "esc") {
			t.Fatalf("esc held for %v must stop at the first screen", held)
		}
	}
	now = now.Add(escapeBurst)
	m = send(m, "esc")
	now = now.Add(escapeBurst)
	if !quits(m, "esc") {
		t.Fatal("esc must quit")
	}
	if two := (tea.KeyPressMsg{Code: tea.KeyEscape, Mod: tea.ModAlt}); where(send(m, "enter", "?", two)) != "Sessions 2" {
		t.Fatal("alt+esc must close both help and the session")
	}
}

func TestFilterRowReservesSpaceForClear(t *testing.T) {
	for _, width := range []int{20, 40, 80, 120, 200} {
		for roots, end := range []string{"  ↻ refresh│", "│"} {
			m := send(openScreen("sessions", width, 12).WithWatchingRoots(roots), use(filterField))
			field, _ := findControl(&m, filterField)
			if line := strings.Split(view(m), "\n")[1]; line != "│ "+field.text+"  "+end {
				t.Errorf("width %d, roots %d: %q", width, roots, line)
			}
			for _, text := range []string{"z", strings.Repeat("月", 120) + "z"} {
				typed := send(m, text)
				got, _ := findControl(&typed, filterField)
				line := strings.Split(view(typed), "\n")[1]
				if cells.StringWidth(got.text) != cells.StringWidth(field.text) || line != "│ "+got.text+" ×"+end {
					t.Errorf("width %d, roots %d: %q", width, roots, line)
				}
				if !strings.HasSuffix(strings.TrimSpace(got.text), "z") || !strings.Contains(got.styled, m.styles.row.Reverse(true).Render(" ")) {
					t.Errorf("missing end of input or caret: %q", line)
				}
			}
		}
	}
}

func TestFilterField(t *testing.T) {
	long := strings.Repeat("0123456789", 6)
	for _, test := range []struct {
		name   string
		inputs []tea.Msg
		filter string
		shown  string
		where  string
	}{
		{"empty", nil, "", "agent, project, or title", "Sessions @filter"},
		{"letters with a meaning elsewhere", []tea.Msg{"q", "?", "space", "x"}, "q? x", "q? x", "Sessions @filter"},
		{"one read", []tea.Msg{"flight"}, "flight", "flight", "Sessions @filter"},
		{"a paste", []tea.Msg{tea.PasteMsg{Content: "fli\n\u202eght"}}, "fli  ght", "fli  ght", "Sessions @filter"},
		{"backspace", []tea.Msg{"月面", "backspace"}, "月", "月", "Sessions @filter"},
		{"backspace of an old terminal", []tea.Msg{"月面", "ctrl+h"}, "月", "月", "Sessions @filter"},
		{"the end of a long text", []tea.Msg{long}, long, "…" + long[5:] + " ", "Sessions @filter"},
		{"a limit", []tea.Msg{strings.Repeat("x", 200)}, strings.Repeat("x", filterRunes), "…xxx", "Sessions @filter"},
		{"enter", []tea.Msg{"flight", "enter"}, "flight", "flight", "Sessions 2"},
		{"down", []tea.Msg{"flight", "down"}, "flight", "flight", "Sessions @AGENT"},
		{"esc", []tea.Msg{"flight", "esc"}, "flight", "flight", "Sessions 2"},
		{"right", []tea.Msg{"flight", "right"}, "flight", "flight", "Sessions @×"},
		{"clear", []tea.Msg{"flight", "right", "enter"}, "", "agent, project, or title", "Sessions 2"},
	} {
		m := send(send(inputModel(3), use(filterField)), test.inputs...)
		if m.filter != test.filter || where(m) != test.where || !strings.Contains(view(m), "filter "+test.shown) {
			t.Errorf("%s: filter %q at %q:\n%s", test.name, m.filter, where(m), view(m))
		}
	}
}

func TestFilterRowActsOnEveryTopTab(t *testing.T) {
	m := send(openScreen("sessions", 120, 14), use(filterField), "codex")
	for tab, want := range map[use]string{"Overview": "Sessions 15", "Sessions": "15/15", "Cost": "total ~$0.00! — 15"} {
		if shown := strings.Join(strings.Fields(view(send(m, tab))), " "); !strings.Contains(shown, want) {
			t.Errorf("%s misses %q:\n%s", tab, want, shown)
		}
	}
}

func TestWheelMovesLikeTheArrowsAndStopsAtTheEnds(t *testing.T) {
	for _, screen := range screens {
		keys := openScreen(screen, 80, 10)
		wheel := keys
		for _, direction := range []struct {
			key    string
			button tea.MouseButton
			atEnd  bool
		}{{"down", tea.MouseWheelDown, true}, {"up", tea.MouseWheelUp, false}} {
			for range 40 {
				s := keys.frame().view.scroll
				if direction.key == "down" || s.cursor > 0 {
					keys = send(keys, direction.key)
				}
				wheel = send(wheel, tea.MouseWheelMsg{Button: direction.button, Mod: tea.ModShift})
				if view(wheel) != view(keys) || wheel.frame().view.onControl {
					t.Fatalf("%s: wheel at %s, arrow at %s", screen, where(wheel), where(keys))
				}
				if s = wheel.frame().view.scroll; s.count > 0 && (s.cursor < s.offset || s.cursor >= s.offset+s.page) {
					t.Fatalf("%s: focus out of view: %+v", screen, s)
				}
			}
			if s := wheel.frame().view.scroll; direction.atEnd != (s.offset > 0) && s.count > s.page {
				t.Errorf("%s: %s ends at %+v", screen, direction.key, s)
			}
		}
	}
}

func TestUpdateKeepsTheScreensOfTheOldModel(t *testing.T) {
	m := openScreen("item", 100, 20)
	want := view(send(m, "esc"))
	send(m, tea.WindowSizeMsg{Width: 60, Height: 10})
	if got := view(send(m, "esc")); got != want {
		t.Fatalf("a resize of the new model changes the old one:\n%s", got)
	}
}

func TestFocusReturns(t *testing.T) {
	m := send(openScreen("timeline", 80, 14), row(7), use("Subagents (29)"), row(9), use("Cost"), row(2), use("Subagents (29)"))
	if where(m) != "‹Subagents 9" {
		t.Fatal(where(m))
	}
	m = send(m, "enter")
	// The rows and the size change while a child covers the list.
	root := cloneSession(m.sessions[29])
	root.Subagents = append(root.Subagents, &model.Session{ID: "found", Title: "found", StartedAt: goldenNow.Add(-time.Hour)})
	root.Events = append(root.Events, model.Event{Kind: model.EventUser, Text: "landing"})
	m = send(m, tea.WindowSizeMsg{Width: 70, Height: 16}, source.SessionUpdate{Sessions: []*model.Session{root}}, "esc")
	for _, want := range []string{"‹Subagents 10", "‹Timeline 7"} {
		if where(m) != want {
			t.Fatalf("focus at %q, want %q:\n%s", where(m), want, view(m))
		}
		m = send(m, use("Timeline"))
	}

	// A screen remembers its last control, and the rows their focus.
	m = send(m, "left", "right", "esc")
	if where(m) != "‹Timeline 7" || where(send(m, "left")) != "‹Timeline @clock time" {
		t.Fatal(where(m), where(send(m, "left")))
	}
}

func TestJumps(t *testing.T) {
	m := inputModel(30) // A page shows 8 sessions, 9 events or subagents, and 10 lines of help or of an item.
	for _, test := range []struct {
		at   []tea.Msg
		want string
	}{
		{nil, "↑ top"},
		{[]tea.Msg{row(0)}, "↓ bottom"},
		{[]tea.Msg{row(0), row(14)}, "↓ bottom"},
		{[]tea.Msg{row(0), row(15)}, "↑ top ↓ bottom"},
		{[]tea.Msg{use(filterField), "flight-00"}, ""},
		{[]tea.Msg{"enter"}, "↑ top"},
		{[]tea.Msg{"enter", row(0)}, "↓ bottom"},
		{[]tea.Msg{"enter", row(0), row(17)}, "↑ top ↓ bottom"},
		{[]tea.Msg{"enter", use("Subagents (29)")}, "↑ top"},
		{[]tea.Msg{"enter", "enter"}, "↓ bottom"},
		{[]tea.Msg{"?"}, "↓ bottom"},
	} {
		at := send(m, test.at...)
		border, _, _ := strings.Cut(view(at), "\n")
		var shown []string
		for _, name := range []string{"↑ top", "↓ bottom"} {
			if strings.Contains(border, name) {
				shown = append(shown, name)
			}
		}
		if got := strings.Join(shown, " "); got != test.want {
			t.Errorf("%s: %q shows the jumps %q, want %q", where(at), border, got, test.want)
		}
	}
	m = send(m, "enter", row(0))
	m = clickText(t, m, "↓ bottom")
	root := cloneSession(m.sessions[29])
	root.Events = append(root.Events, model.Event{Kind: model.EventUser, Text: "landing"})
	if m = send(m, source.SessionUpdate{Sessions: []*model.Session{root}}); !strings.Contains(view(m), "landing") {
		t.Fatalf("a jump to the last event must follow new ones:\n%s", view(m))
	}
}

func TestANewSessionKeepsTheFocus(t *testing.T) {
	newer, older := goldenNow.Add(time.Minute), goldenNow.Add(-time.Hour)
	for _, open := range [][]tea.Msg{nil, {"enter", use("Subagents (19)")}} {
		opened := send(inputModel(20), open...)
		bottom := opened.frame().view.offset
		for _, test := range []struct {
			name   string
			inputs []tea.Msg
			starts time.Time
			moved  int // The focused row.
			offset int
		}{
			{"below the last row", nil, newer, 0, bottom + 3},
			{"below the window", []tea.Msg{row(bottom - 1)}, newer, 0, bottom - 1},
			{"below a full window", []tea.Msg{row(0), last, row(bottom + 1)}, newer, 0, bottom + 1},
			{"above the bottom", nil, older, 3, bottom + 3},
			{"above the middle", []tea.Msg{row(5)}, older, 3, 8},
			{"above the first row", []tea.Msg{use("STARTED")}, newer, 3, 0},
			{"above a lower window", []tea.Msg{use("STARTED"), last}, newer, 3, bottom + 3},
		} {
			m := send(send(inputModel(20), open...), test.inputs...)
			before := m.frame()
			focus, count, line := before.view.cursor, before.view.count, before.line(before.view.cursor).plain

			root := cloneSession(m.sessions[slices.IndexFunc(m.sessions, func(s *model.Session) bool { return s.Subagents != nil })])
			var added []*model.Session
			for i := range 3 {
				name := fmt.Sprintf("new-%d", i)
				added = append(added, &model.Session{ID: name, Path: name, Title: name, StartedAt: test.starts})
			}
			if open != nil {
				root.Subagents, added = append(root.Subagents, added...), nil
			}
			m = send(m, source.SessionUpdate{Sessions: append(added, root)})
			f := m.frame()

			if f.view.count != count+3 || f.view.cursor != focus+test.moved || f.line(f.view.cursor).plain != line || f.view.offset != test.offset {
				t.Errorf("%s: %q at row %d and offset %d, want %q at row %d and offset %d",
					test.name, f.line(f.view.cursor).plain, f.view.cursor, f.view.offset, line, focus+test.moved, test.offset)
			}
		}
	}
}

func TestFocusOfAGoneRow(t *testing.T) {
	update := func(m Model, change func(root *model.Session)) Model {
		root := cloneSession(m.sessions[len(m.sessions)-1])
		change(root)
		return send(m, source.SessionUpdate{Sessions: []*model.Session{root}})
	}
	// A page shows 9 subagents.
	for _, count := range []int{6, 30} {
		for sort, start := range map[string]int{"STARTED": count - 3, "TITLE": 0} {
			m := openSubagents(inputModel(count))
			if sort != "STARTED" {
				m = send(m, use(sort))
			}
			m = update(send(m, row(1)), func(root *model.Session) {
				root.Subagents = slices.Delete(root.Subagents, 1, 2)
			})
			if want := fmt.Sprint("‹Subagents ", start); where(m) != want {
				t.Errorf("%d by %s: focus at %q, want %q:\n%s", count, sort, where(m), want, view(m))
			}
		}
	}

	m := send(NewModel([]*model.Session{paidSession("Sun", model.AgentClaude, map[string]float64{"atlas": 3, "comet": 2, "orbit": 1})}, nil),
		tea.WindowSizeMsg{Width: 80, Height: 12}, "enter", use("Cost"))
	atlas := slices.IndexFunc(m.detail.(*detailState).lines, func(line detailLine) bool { return strings.Contains(line.text, "atlas") })
	m = send(m, row(atlas), source.SessionUpdate{Sessions: []*model.Session{paidSession("Sun", model.AgentClaude, map[string]float64{"comet": 2, "orbit": 1})}})
	if where(m) != "‹Cost 0" {
		t.Errorf("focus at %q, want the total:\n%s", where(m), view(m))
	}

	// A subagent gets another identity when its own log arrives.
	m = inputModel(30)
	m.sessions[29].Events[4] = model.Event{Kind: model.EventSubagent, Subagent: m.sessions[4]}
	m = update(send(m, "enter", row(4)), func(root *model.Session) { root.Events[4].Subagent.Path = "found" })
	if where(m) != "‹Timeline 4" {
		t.Errorf("the text that is read moves to %q:\n%s", where(m), view(m))
	}
}

func TestFrameHoldsAtEverySize(t *testing.T) {
	for _, screen := range screens {
		for _, width := range []int{1, 2, 3, 4, 5, 8, 12, 20, 24, 40, 60, 80, 120, 200} {
			for height := 1; height <= 14; height++ {
				m := openScreen(screen, width, height)
				for _, m := range []Model{m, send(m, last)} {
					shown := view(m)
					lines := strings.Split(shown, "\n")
					if len(lines) != height {
						t.Fatalf("%s at %dx%d has %d lines:\n%s", screen, width, height, len(lines), shown)
					}
					for _, line := range lines {
						if ansi.StringWidth(line) != width {
							t.Fatalf("%s at %dx%d has a line of %d cells:\n%s", screen, width, height, ansi.StringWidth(line), shown)
						}
					}
					f := m.frame()
					if height < 3 {
						continue
					}
					if width >= 8 && (!strings.Contains(shown, "?") || !f.view.passive && !strings.Contains(shown, "│›")) {
						t.Fatalf("%s at %dx%d hides help or the focused row:\n%s", screen, width, height, shown)
					}
					if width >= 24 && (!strings.Contains(shown, "? help") || f.back && !strings.Contains(shown, "‹ back") || width >= 40 && !strings.Contains(shown, f.tabs[f.view.tab].text)) {
						t.Fatalf("%s at %dx%d hides help, back, or the active tab:\n%s", screen, width, height, shown)
					}
				}
			}
		}
	}
}

func TestOverviewKeepsItsFirstValueInALowTerminal(t *testing.T) {
	for height := 3; height <= 6; height++ {
		if m := openScreen("overview", 80, height); !strings.Contains(view(m), "│  Sessions ") {
			t.Errorf("height %d:\n%s", height, view(m))
		}
	}
}

func TestNoControlIsMuted(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	for _, screen := range screens {
		m := openScreen(screen, 120, 14)
		m.styles = newStyles(themes["default"])
		f := m.frame()
		for _, controls := range append(f.focusable(), f.tabs) {
			for _, c := range controls {
				if c.run != nil && c.styled == m.styles.muted.Render(c.text) {
					t.Errorf("%s: %q looks like a label", screen, c.name)
				}
			}
		}
	}
}

func TestClicksHitInATerminalOfTwoRows(t *testing.T) {
	if m := clickText(t, openScreen("sessions", 80, 2), "? help"); !m.helpOpen {
		t.Fatalf("a click on ? help leads to %q:\n%s", where(m), view(m))
	}
}

func TestColorsChangeNoText(t *testing.T) {
	unsetEnv(t, "NO_COLOR")
	for _, screen := range screens {
		colored := openScreen(screen, 100, 14)
		colored.styles = newStyles(themes["default"])
		mono := openScreen(screen, 100, 14)
		mono.styles = newStyles(Theme{Name: "mono"})
		if colored.View().Content == view(colored) || view(colored) != view(mono) {
			t.Errorf("%s differs:\n%s\n%s", screen, view(colored), view(mono))
		}
	}
}

func BenchmarkTimelineWheel(b *testing.B) {
	root := &model.Session{Events: make([]model.Event, 20_000)}
	for i := range root.Events {
		root.Events[i] = model.Event{Kind: model.EventUser, Text: "Flight report"}
	}
	m := send(NewModel([]*model.Session{root}, nil), "enter")
	b.ReportAllocs()
	for b.Loop() {
		m = send(m, tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	}
}
