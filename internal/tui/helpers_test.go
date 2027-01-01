package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
)

func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

var keys = map[string]tea.KeyPressMsg{
	"home": {Code: tea.KeyHome}, "end": {Code: tea.KeyEnd},
	"up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "left": {Code: tea.KeyLeft}, "right": {Code: tea.KeyRight},
	"tab": {Code: tea.KeyTab}, "shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift}, "enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape},
	"backspace": {Code: tea.KeyBackspace}, "ctrl+h": {Code: 'h', Mod: tea.ModCtrl}, "space": typed(" "), "ctrl+c": {Code: 'c', Mod: tea.ModCtrl},
}

func typed(text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: []rune(text)[0], Text: text}
}

func newStyles(theme Theme) styles {
	return stylesFor(theme, colorprofile.TrueColor)
}

// use runs the control with this text, without its state.
type use string

// row focuses a row of the content. A row past the end is the last one.
type row int

const last = row(1 << 30)

// step sends one input: a message, a use, a row, the name of a key, or text to type.
func step(m Model, input tea.Msg) (Model, tea.Cmd) {
	switch v := input.(type) {
	case use:
		if m.detail != nil {
			m.detail = m.detail.clone()
		}
		c, ok := findControl(&m, string(v))
		if !ok {
			panic(fmt.Sprintf("no control %q:\n%s", v, ansi.Strip(m.View().Content)))
		}
		cmd := c.run(&m)
		m.layout()
		return m, cmd
	case row:
		if m.detail != nil {
			m.detail = m.detail.clone()
		}
		m.frame().view.focusRow(int(v))
		return m, nil
	case string:
		key, ok := keys[v]
		if !ok {
			key = typed(v)
		}
		input = key
	case source.SessionUpdate:
		m, cmd := m.update(v)
		if v.DiscoveryPartial || v.DiscoveryComplete {
			return m, cmd
		}
		attribute, rest := splitOwnership(cmd)
		m, _ = m.update(attribute())
		return m, rest
	}
	return m.update(input)
}

// splitOwnership separates the attribution of a live update from what else the
// update starts.
func splitOwnership(cmd tea.Cmd) (attribute, rest tea.Cmd) {
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		return batch[0], batch[1]
	}
	return func() tea.Msg { return msg }, nil
}

func send(m Model, inputs ...tea.Msg) Model {
	for _, input := range inputs {
		m, _ = step(m, input)
	}
	return m
}

func controlRows(f frame) []controlRow {
	return append([]controlRow{{f.help()}, f.jumps, f.title}, f.rows...)
}

func findControl(m *Model, name string) (control, bool) {
	f := m.frame()
	for _, row := range append(controlRows(f), f.tabs) {
		for _, c := range row {
			text := strings.TrimSpace(c.text)
			if c.run != nil && (text == name || strings.Trim(text, "[]↑↓") == name || strings.HasSuffix(text, "] "+name)) {
				return c, true
			}
		}
	}
	return control{}, false
}

func (d *detailState) press(inputs ...tea.Msg) {
	m := send(Model{now: time.Now, detail: d, styles: d.styles, width: d.width, height: d.height}, inputs...)
	if next, ok := m.detail.(*detailState); ok && len(m.detailStack) == 0 {
		*d = *next
	}
}

func (i *itemView) press(inputs ...tea.Msg) {
	m := send(Model{now: time.Now, detail: i, styles: i.styles, width: i.width, height: i.height}, inputs...)
	if next, ok := m.detail.(*itemView); ok {
		*i = *next
	}
}

func (d *detailState) expandAll(expanded bool) {
	d.events.open = !expanded
	d.toggleExpandAll()
}

func (d *detailState) firstRenderedRow(line int) int {
	return slices.IndexFunc(d.rendered, func(r renderedRow) bool { return r.line == &d.lines[line] })
}

// eventRow is the first row of the event at index.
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

func view(m Model) string { return ansi.Strip(m.View().Content) }

func leftClick(x, y int) tea.MouseMsg {
	return tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft}
}

func clickOnRow(d *detailState, index int) tea.MouseMsg {
	f := d.frame()
	return leftClick(cursorWidth+1, f.height-1-f.page()+index-d.offset)
}

// clickOn is a click on text in the first line that has it.
func clickOn(t testing.TB, m Model, text string) tea.MouseMsg {
	t.Helper()
	for y, line := range strings.Split(view(m), "\n") {
		if at := strings.Index(line, text); at >= 0 {
			return leftClick(ansi.StringWidth(line[:at]), y)
		}
	}
	t.Fatalf("missing %q:\n%s", text, view(m))
	return nil
}

func clickText(t testing.TB, m Model, text string) Model {
	t.Helper()
	return send(m, clickOn(t, m, text))
}

// inputModel lists flight-000 to the newest, which has an event and, but for
// itself, a subagent for each of them.
func inputModel(n int) Model {
	sessions := make([]*model.Session, n)
	for i := range sessions {
		name := fmt.Sprintf("flight-%03d", i)
		agent := []model.AgentKind{model.AgentClaude, model.AgentCodex}[i%2]
		sessions[i] = &model.Session{ID: name, Agent: agent, Title: name, Path: name, StartedAt: goldenNow.Add(time.Duration(i-n) * time.Minute)}
	}
	newest := sessions[n-1]
	for _, s := range sessions {
		newest.Events = append(newest.Events, model.Event{Kind: model.EventUser, Text: s.Title + "\n" + strings.Repeat("route\n", 30)})
	}
	newest.Subagents = sessions[:n-1]
	return send(NewModel(sessions, nil), tea.WindowSizeMsg{Width: 80, Height: 12})
}

func inputScreen(screen string, width, height int) Model {
	m := send(inputModel(30), tea.WindowSizeMsg{Width: width, Height: height})
	switch screen {
	case "timeline":
		return send(m, "enter", row(0))
	case "subagents":
		return openSubagents(m)
	case "item":
		return send(m, "enter", row(0), "enter")
	case "help":
		return send(m, "?")
	}
	return m
}

func openSubagents(m Model) Model { return send(m, "enter", "tab") }
