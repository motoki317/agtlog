// Package sqlitelog reads another process's SQLite WAL database without
// participating in its locks or writing to its directory. Recovery includes a
// complete commit frame even before its writer publishes the WAL index.
package sqlitelog

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/ncruces/go-sqlite3"
)

// Read is a single use of [Reader.Read], with the same retry rules.
func Read(ctx context.Context, path string, fn func(*sqlite3.Conn) error) (err error) {
	r := NewReader(path)
	defer func() { err = errors.Join(err, r.Close()) }()
	_, err = r.Read(ctx, fn)
	return err
}

// Reader serializes reads and reuses at most one open snapshot until Close.
type Reader struct {
	path    string
	gate    chan struct{}
	current *snapshot
	closed  bool
}

func NewReader(path string) *Reader {
	return &Reader{path: path, gate: make(chan struct{}, 1)}
}

func (r *Reader) Close() error {
	r.gate <- struct{}{}
	defer func() { <-r.gate }()
	r.closed = true
	return r.discard()
}

func (r *Reader) discard() error {
	if r.current == nil {
		return nil
	}
	s := r.current
	r.current = nil
	return s.close()
}

var errChanged = errors.New("SQLite database changed during read")

// Read runs fn in a read transaction and returns its version. A checkpoint or
// replacement can cause a retry: build results afresh each time and use them
// only if Read succeeds. Close statements and do not retain the connection.
func (r *Reader) Read(ctx context.Context, fn func(*sqlite3.Conn) error) (Version, error) {
	select {
	case <-ctx.Done():
		return Version{}, ctx.Err()
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	}
	if r.closed {
		return Version{}, os.ErrClosed
	}
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return Version{}, err
		}
		err := r.tryRead(ctx, fn)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err == nil {
			return r.current.version, nil
		}
		if e := r.discard(); e != nil {
			return Version{}, errors.Join(err, e)
		}
		changed := errors.Is(err, errChanged) || errors.Is(err, logfile.ErrIdentityChanged)
		if !changed || attempt == 3 {
			return Version{}, err
		}
		select {
		case <-ctx.Done():
			return Version{}, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (r *Reader) tryRead(ctx context.Context, fn func(*sqlite3.Conn) error) error {
	if r.current != nil {
		now, err := Stat(r.path)
		if err != nil {
			return err
		}
		if now != r.current.version {
			if err := r.discard(); err != nil {
				return err
			}
		}
	}
	var err error
	if r.current == nil {
		r.current = &snapshot{}
		if err := r.current.pin(r.path); err != nil {
			return err
		}
		err = r.current.open(ctx)
	} else {
		r.current.db.SetInterrupt(ctx)
	}
	s := r.current
	if err == nil {
		defer s.db.SetInterrupt(context.Background())
		err = fn(s.db)
	}
	after, checkErr := Stat(r.path)
	if errors.Is(checkErr, os.ErrNotExist) {
		return errChanged
	}
	if checkErr != nil {
		return checkErr
	}
	if after.generation != s.version.generation {
		return errChanged
	}
	return err
}
