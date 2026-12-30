package main

import (
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type recordedKeys []string

func (recordedKeys) Init() tea.Cmd {
	return tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg { return tea.Quit() })
}
func (m recordedKeys) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		m = append(m, key.String())
	}
	return m, nil
}
func (recordedKeys) View() tea.View { return tea.View{} }

func TestProgramReadsWholeSequences(t *testing.T) {
	for _, tc := range []struct {
		reads []string
		want  string
	}{
		{[]string{"\x1b", "[A"}, "up"},
		{[]string{"\x1b"}, "esc"},
		{[]string{"\x1b\x1b"}, "esc esc"},
		{[]string{"\x1b", "\x1b"}, "esc esc"},
		{[]string{"\x1b\x1b\x1b"}, "esc esc esc"},
		{[]string{"\x1b", "\x1b", "\x1b"}, "esc esc esc"},
		{[]string{"\x1b\x1b[A"}, "esc up"},
		{[]string{"\x1b\x1b[", "A"}, "esc up"},
		{[]string{escapeMarker, "\x1b"}, "esc"},
		{[]string{"\x1b[1;3A"}, "alt+up"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			var reads []io.Reader
			for _, s := range tc.reads {
				reads = append(reads, strings.NewReader(s))
			}
			got, err := newBubbleTeaProgram(t.Context(), io.MultiReader(reads...), io.Discard, recordedKeys{}).Run()
			if err != nil {
				t.Fatal(err)
			}
			if names := strings.Join(got.(recordedKeys), " "); names != tc.want {
				t.Errorf("%q: got %q, want %q", tc.reads, names, tc.want)
			}
		})
	}
}

func TestSeparateEscapesSmallBuffer(t *testing.T) {
	r := separateEscapes(strings.NewReader("\x1b\x1b[A"))
	var got strings.Builder
	if _, err := io.CopyBuffer(&got, r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if want := "\x1b" + escapeMarker + "\x1b[A"; got.String() != want {
		t.Fatalf("got %q, want %q", got.String(), want)
	}
}
