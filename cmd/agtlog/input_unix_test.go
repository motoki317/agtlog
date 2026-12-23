//go:build !windows

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func openPipe(t *testing.T) (read, write *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		read.Close()
		write.Close()
	})
	return read, write
}

// waitForLateParts keeps a loaded machine from failing a test.
func waitForLateParts(t *testing.T) {
	timeout := sequenceTimeout
	sequenceTimeout = time.Minute
	t.Cleanup(func() { sequenceTimeout = timeout })
}

func writeApart(write *os.File, parts ...string) {
	defer write.Close() // Ends a read that waits for too much.
	for _, part := range parts {
		_, _ = write.WriteString(part)
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReadsEndWithAWholeSequence(t *testing.T) {
	waitForLateParts(t)
	buffer := make([]byte, 256) // As Bubble Tea reads.
	wheel := "\x1b[<65;10;5M"
	// One more byte fills the first read, and the reader takes the rest byte by byte.
	text := strings.Repeat("x", len(buffer)-sequenceRoom-1)
	for name, test := range map[string]struct{ parts, want []string }{
		"arrow":         {[]string{"\x1b", "[A"}, []string{"\x1b[A"}},
		"keypad arrow":  {[]string{"\x1bO", "A"}, []string{"\x1bOA"}},
		"wheel":         {[]string{"\x1b[<65;10", ";5M"}, []string{wheel}},
		"split twice":   {[]string{"\x1b", "[<65;1", "0;5M"}, []string{wheel}},
		"X10 wheel":     {[]string{"\x1b[M", "a", "!!"}, []string{"\x1b[Ma!!"}},
		"after a whole": {[]string{wheel + "\x1b[", "B"}, []string{wheel + "\x1b[B"}},
		"alt arrow":     {[]string{"\x1b\x1b[", "A"}, []string{"\x1b\x1b[A"}},
		"alt, arrow":    {[]string{"\x1b", "\x1b[A"}, []string{"\x1b\x1b[A"}},
		"alt escape, [": {[]string{"\x1b\x1b", "[A"}, []string{"\x1b\x1b[A"}},
		"text":          {[]string{"route"}, []string{"route"}},
		"held escape":   {[]string{text + "\x1b\x1b\x1b\x1b"}, []string{text + "\x1b\x1b\x1b", "\x1b"}},
		"flood":         {[]string{strings.Repeat(wheel, 30)}, []string{strings.Repeat(wheel, 21), strings.Repeat(wheel, 9)}},
	} {
		t.Run(name, func(t *testing.T) {
			read, write := openPipe(t)
			go writeApart(write, test.parts...)
			var got []string
			for {
				n, err := sequenceReader{read}.Read(buffer)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, string(buffer[:n]))
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("read %q, want %q", got, test.want)
			}
		})
	}
}

func TestWaitAfterALoneEscapeEnds(t *testing.T) {
	read, write := openPipe(t)
	_, _ = write.WriteString("\x1b")
	stuck := time.AfterFunc(10*time.Second, func() { write.Close() })
	var p [256]byte
	n, err := sequenceReader{read}.Read(p[:])
	if !stuck.Stop() {
		t.Fatal("the read waits for the end of the input")
	}
	if err != nil || string(p[:n]) != "\x1b" {
		t.Fatalf("read %q, %v", p[:n], err)
	}
}

type firstKey struct {
	press tea.Cmd
	name  string
}

func (m firstKey) Init() tea.Cmd { return m.press }
func (m firstKey) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok && m.name == "" {
		m.name = key.String()
		return m, tea.Quit
	}
	return m, nil
}
func (firstKey) View() string { return "" }

func TestProgramReadsWholeSequences(t *testing.T) {
	waitForLateParts(t)
	read, write := openPipe(t)
	press := func() tea.Msg {
		writeApart(write, "\x1b", "[A")
		return nil
	}
	got, err := newBubbleTeaProgram(context.Background(), read, &bytes.Buffer{}, firstKey{press: press}).Run()
	if err != nil {
		t.Fatal(err)
	}
	if name := got.(firstKey).name; name != "up" {
		t.Fatalf("an arrow in two parts acts as %q", name)
	}
}
