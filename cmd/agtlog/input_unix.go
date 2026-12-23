//go:build !windows

package main

import (
	"errors"
	"io"
	"os"
	"regexp"
	"time"

	"golang.org/x/sys/unix"
)

// Bubble Tea v2 waits as long before it takes an escape byte for the key.
var sequenceTimeout = 50 * time.Millisecond

// The longest sequence of a terminal, a mouse report, has under 20 bytes.
const sequenceRoom = 32

// Alt puts a second \x1b before a sequence, as in \x1b\x1b[A. A third shows that they
// were the key, so a held esc acts.
var unfinishedSequence = regexp.MustCompile(`((^|[^\x1b])\x1b{1,2}|\x1b(O|\[([ -?]*|M.{0,2})))$`)

// sequenceReader ends every read with a whole escape sequence. Bubble Tea v1 takes
// each read for complete, so a sequence that arrives in two reads, as over ssh,
// would act as the esc key and type its rest.
type sequenceReader struct{ *os.File }

// Bubble Tea sees a terminal, and can stop a read of it, only through these.
var _ interface {
	io.ReadWriteCloser
	Fd() uintptr
	Name() string
} = sequenceReader{}

func terminalInput(input io.Reader) io.Reader {
	if file, ok := input.(*os.File); ok {
		return sequenceReader{file}
	}
	return input
}

func (r sequenceReader) Read(p []byte) (int, error) {
	n, err := r.File.Read(p[:max(1, len(p)-sequenceRoom)])
	for n < len(p) && unfinishedSequence.Match(p[:n]) && r.ready() {
		// One byte at a time stops at the end of the sequence.
		if more, _ := r.File.Read(p[n : n+1]); more == 0 {
			break // The next read reports the error.
		}
		n++
	}
	return n, err
}

// ready waits with select, because poll and kqueue do not work on every macOS
// terminal.
func (r sequenceReader) ready() bool {
	fd := int(r.Fd())
	for {
		var set unix.FdSet
		set.Set(fd)
		timeout := unix.NsecToTimeval(int64(sequenceTimeout))
		n, err := unix.Select(fd+1, &set, nil, nil, &timeout)
		if !errors.Is(err, unix.EINTR) {
			return n > 0
		}
	}
}
