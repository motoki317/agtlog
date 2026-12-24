package tui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/motoki317/agtlog/internal/model"
)

const (
	filterField = "filter"
	filterRunes = 128

	// Leaving a screen with one press too many must not also close the app.
	escapeBurst = 500 * time.Millisecond
)

func (m *Model) frame() frame {
	switch {
	case m.helpOpen:
		return m.helpFrame()
	case m.detail != nil:
		return m.detail.frame()
	default:
		return m.topFrame()
	}
}

func (m *Model) updateKey(msg tea.KeyMsg) tea.Cmd {
	f := m.frame()
	if f.view.focuses(filterField) && m.typeFilter(msg) {
		return nil
	}
	if msg.Type == tea.KeyEsc {
		// Two quick presses arrive as one esc with Alt.
		return m.escape(f)
	}
	if msg.Alt || msg.Paste {
		return nil
	}
	switch msg.Type {
	case tea.KeyCtrlC:
		return tea.Quit
	case tea.KeyUp, tea.KeyDown, tea.KeyLeft, tea.KeyRight:
		f.arrow(msg.Type)
	case tea.KeyTab, tea.KeyShiftTab:
		step := 1
		if msg.Type == tea.KeyShiftTab {
			step = len(f.tabs) - 1
		}
		if next := f.tabs[(f.view.tab+step)%len(f.tabs)]; next.run != nil {
			return next.run(m)
		}
	case tea.KeyEnter:
		if c, ok := f.focused(); ok {
			return c.run(m)
		}
		if f.open != nil {
			return f.open(m)
		}
	case tea.KeyRunes:
		if string(msg.Runes) == "?" {
			m.toggleHelp()
		}
	}
	return nil
}

// typeFilter handles the keys that mean something else in the filter field.
func (m *Model) typeFilter(msg tea.KeyMsg) bool {
	text := []rune(m.filter)
	switch {
	case msg.Alt:
		return false
	case msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace:
		text = append(text, []rune(model.TerminalText(string(msg.Runes)))...)
		m.setFilter(string(text[:min(len(text), filterRunes)]))
	case msg.Type == tea.KeyBackspace || msg.Type == tea.KeyCtrlH: // Some terminals send ^H.
		m.setFilter(string(text[:max(0, len(text)-1)]))
	case msg.Type == tea.KeyEnter:
		m.onControl = false
	default:
		return false
	}
	return true
}

func (m *Model) escape(f frame) tea.Cmd {
	switch now := m.now(); {
	case !f.back && now.Sub(m.lastEscape) < escapeBurst:
		m.lastEscape = now // A held key repeats for longer than a burst.
	case f.view.onControl:
		f.view.onControl = false
	case f.back:
		m.lastEscape = now
		m.back()
	case m.filter != "":
		m.setFilter("")
	default:
		return tea.Quit
	}
	return nil
}

func (m *Model) updateMouse(mouse tea.MouseMsg) tea.Cmd {
	switch mouse.Button {
	case tea.MouseButtonWheelUp:
		m.frame().view.move(-1)
	case tea.MouseButtonWheelDown:
		m.frame().view.move(1)
	case tea.MouseButtonLeft:
		if mouse.Action != tea.MouseActionRelease {
			return nil
		}
		h := hit{x: mouse.X, y: mouse.Y}
		m.frame().render(&h)
		if h.run != nil {
			return h.run(m)
		}
	}
	return nil
}

func (m *Model) toggleHelp() {
	m.helpOpen, m.help = !m.helpOpen, viewState{scroll: scroll{passive: true}}
}

func (m *Model) back() {
	last := len(m.detailStack) - 1
	switch {
	case m.helpOpen:
		m.toggleHelp()
	case last >= 0:
		if child, ok := m.detail.(*detailState); ok && child.stopLoad != nil {
			child.stopLoad()
		}
		m.detail = m.detailStack[last]
		m.detailStack = m.detailStack[:last]
	default:
		m.leaveDetail()
		m.detail = nil
	}
}
