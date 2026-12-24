package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

type firstKey struct{ name string }

func (firstKey) Init() tea.Cmd { return nil }
func (m firstKey) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok && m.name == "" {
		m.name = key.String()
		return m, tea.Quit
	}
	return m, nil
}
func (firstKey) View() tea.View { return tea.View{} }

// Over ssh, an escape sequence can arrive in two reads.
func TestProgramReadsWholeSequences(t *testing.T) {
	input := io.MultiReader(strings.NewReader("\x1b"), strings.NewReader("[A"))
	got, err := newBubbleTeaProgram(t.Context(), input, &bytes.Buffer{}, firstKey{}).Run()
	if err != nil {
		t.Fatal(err)
	}
	if name := got.(firstKey).name; name != "up" {
		t.Fatalf("an arrow in two parts acts as %q", name)
	}
}
