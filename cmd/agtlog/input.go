package main

import (
	"bytes"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
)

// Ultraviolet reads a run of escapes as one key with Alt. F35, which no keyboard
// has, takes that Alt if the scanner still holds the escape before it, and means
// nothing if the scanner has already let it go. So no second timeout is needed.
const escapeMarker = "\x1b[57398u"

func decodeEscape(_ tea.Model, msg tea.Msg) tea.Msg {
	if k, ok := msg.(tea.KeyPressMsg); ok && k.Code == tea.KeyF35 {
		switch k.Mod {
		case tea.ModAlt:
			return tea.KeyPressMsg{Code: tea.KeyEscape}
		case 0:
			return nil
		}
	}
	return msg
}

func separateEscapes(input io.Reader) io.Reader {
	if input == nil {
		return nil
	}
	r := &escapeReader{input: input}
	if f, ok := input.(*os.File); ok {
		return &escapeFile{f, r}
	}
	return r
}

// Bubble Tea needs the file descriptor for raw mode and read cancellation.
type escapeFile struct {
	*os.File
	reader *escapeReader
}

func (f *escapeFile) Read(p []byte) (int, error) { return f.reader.Read(p) }

type escapeReader struct {
	input   io.Reader
	lastEsc bool
	pending bytes.Buffer
	err     error
}

func (r *escapeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.pending.Len() == 0 {
		if r.err != nil {
			return 0, r.err
		}
		// The cancel reader waits for new input before each read, so nothing may
		// stay in pending when the caller has a buffer of normal size.
		n, err := r.input.Read(p[:max(1, len(p)/(len(escapeMarker)+1))])
		if n == 0 {
			return 0, err
		}
		r.err = err
		for _, b := range p[:n] {
			if r.lastEsc && b == '\x1b' {
				r.pending.WriteString(escapeMarker)
			}
			r.pending.WriteByte(b)
			r.lastEsc = b == '\x1b'
		}
	}
	return r.pending.Read(p)
}
