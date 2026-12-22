package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestHelpRendersAsFullWidthBorderedPanel(t *testing.T) {
	m := NewModel(nil, nil)
	lines := strings.Split(ansi.Strip(m.helpView(nil)), "\n")
	if !strings.HasPrefix(lines[0], "╭") || !strings.HasSuffix(lines[0], "╮") || ansi.StringWidth(lines[0]) != 80 {
		t.Fatalf("help top border = %q (width %d), want rounded full width", lines[0], ansi.StringWidth(lines[0]))
	}
}

func TestHelpGroupsAndMouseNotes(t *testing.T) {
	m := inputScreen("help", 80, 35)
	view := ansi.Strip(m.View())
	for _, want := range []string{"Help · click a command to run it", "Move", "Commands", "Mouse", "reverse the sort", "q, ctrl+c", "click again", "select text"} {
		if !strings.Contains(view, want) {
			t.Fatal(view)
		}
	}
	if strings.Count(view, "quit") != 1 || clickText(t, m, "click again").detail != nil {
		t.Fatal(view)
	}
}

func TestHelpNamesNextWrapAction(t *testing.T) {
	m := inputScreen("timeline", 120, 35)
	for _, action := range []string{"stop wrapping long lines", "wrap long lines"} {
		m = clickText(t, send(m, runeKey("?")), action)
	}
}
