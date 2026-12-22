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
