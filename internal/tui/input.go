package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/motoki317/agtlog/internal/model"
)

const (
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

func (m *Model) updateKey(msg tea.KeyPressMsg) tea.Cmd {
	f, name := m.frame(), keyName(msg)
	if f.view.typing && m.typeFilter(name, msg.Text) {
		return nil
	}
	switch name {
	case "esc":
		return m.escape(f)
	case "alt+esc": // tmux can encode two presses as one extended key.
		if cmd := m.escape(f); cmd != nil {
			return cmd
		}
		return m.escape(m.frame())
	case "ctrl+c":
		return tea.Quit
	case "up":
		f.view.move(-1)
	case "down":
		f.view.move(1)
	case "home":
		f.view.focusRow(0)
	case "end":
		f.view.focusRow(f.view.count - 1)
	case "left", "right":
		if !f.view.typing && f.fold != nil && f.view.count > 0 {
			unfold := name == "right"
			mark := f.fold(f.view.cursor)
			if mark.expandable && mark.expanded != unfold {
				f.toggleFold()
			}
		}
	case "tab", "shift+tab":
		step := 1
		if name == "shift+tab" {
			step = len(f.tabs) - 1
		}
		if next := f.tabs[(f.view.tab+step)%len(f.tabs)]; next.run != nil {
			return next.run(m)
		}
	case "enter":
		if f.open != nil {
			return f.open(m)
		}
	default:
		switch msg.Text {
		case "/":
			if field := f.filterField(); field.run != nil {
				return field.run(m)
			}
		case "?":
			m.toggleHelp()
		}
	}
	return nil
}

// keyName undoes what only terminals with the Kitty keyboard protocol tell apart.
func keyName(msg tea.KeyPressMsg) string {
	key := msg.Key()
	switch key.Code {
	case tea.KeyEnter, tea.KeyKpEnter, tea.KeyBackspace, tea.KeyEscape:
		key.Mod &= tea.ModAlt
	}
	switch name := key.Keystroke(); name {
	case "ctrl+[":
		return "esc"
	case "ctrl+i":
		return "tab"
	case "ctrl+m":
		return "enter"
	default:
		return name
	}
}

// typeFilter handles the keys that mean something else in the filter field.
func (m *Model) typeFilter(name, text string) bool {
	switch {
	case text != "":
		m.appendFilter(text)
	case name == "backspace" || name == "ctrl+h": // Some terminals send ^H.
		filter := []rune(m.filter)
		m.setFilter(string(filter[:max(0, len(filter)-1)]))
	case name == "enter":
		m.typing = false
	default:
		return false
	}
	return true
}

func (m *Model) appendFilter(text string) {
	filter := []rune(m.filter + model.TerminalText(text))
	m.setFilter(string(filter[:min(len(filter), filterRunes)]))
}

func (m *Model) paste(text string) {
	if m.frame().view.typing {
		m.appendFilter(text)
	}
}

func (m *Model) escape(f frame) tea.Cmd {
	switch now := m.now(); {
	case !f.back && now.Sub(m.lastEscape) < escapeBurst:
		m.lastEscape = now // A held key repeats for longer than a burst.
	case f.view.typing:
		f.view.typing = false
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

func (m *Model) updateMouse(msg tea.MouseMsg) tea.Cmd {
	mouse := msg.Mouse()
	switch msg.(type) {
	case tea.MouseWheelMsg:
		switch mouse.Button {
		case tea.MouseWheelUp:
			m.frame().view.move(-1)
		case tea.MouseWheelDown:
			m.frame().view.move(1)
		}
	case tea.MouseReleaseMsg:
		if mouse.Button != tea.MouseLeft {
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
