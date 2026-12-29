package sqlitelog_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/motoki317/agtlog/internal/source/sqlitelog"
	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/vfs"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writer(t *testing.T, name string) *sqlite3.Conn {
	t.Helper()
	db, err := sqlite3.Open(name)
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	must(t, db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;
		CREATE TABLE notes(value INTEGER, body BLOB);
		INSERT INTO notes VALUES(1,zeroblob(3000)),(1,zeroblob(3000))`))
	return db
}

// Changes made by the writer must not mask a change made by the reader.
func guard(t *testing.T, path string) func(func()) {
	t.Helper()
	type file struct {
		hash  [32]byte
		mtime int64
	}
	dir := filepath.Dir(path)
	capture := func() map[string]file {
		entries, err := os.ReadDir(dir)
		must(t, err)
		info, err := os.Stat(dir)
		must(t, err)
		state := map[string]file{".": {mtime: info.ModTime().UnixNano()}}
		for _, entry := range entries {
			info, err := entry.Info()
			must(t, err)
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			must(t, err)
			state[entry.Name()] = file{sha256.Sum256(data), info.ModTime().UnixNano()}
		}
		return state
	}
	want := capture()
	check := func() {
		if got := capture(); !maps.Equal(got, want) {
			t.Errorf("reader changed source: before %v, after %v", want, got)
		}
	}
	t.Cleanup(check)
	return func(write func()) {
		check()
		write()
		want = capture()
	}
}

func value(db *sqlite3.Conn, id int) (int, error) {
	st, _, err := db.Prepare(`SELECT value FROM notes WHERE rowid=?`)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	if err := st.BindInt(1, id); err != nil {
		return 0, err
	}
	if !st.Step() {
		return 0, st.Err()
	}
	return st.ColumnInt(0), nil
}

func TestReadDuringWrite(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      int
	}{
		{"append", `UPDATE notes SET value=3`, 2},
		{"checkpoint", `UPDATE notes SET value=3; PRAGMA wal_checkpoint(PASSIVE)`, 3},
		{"restart", `PRAGMA wal_checkpoint(RESTART); UPDATE notes SET value=3`, 3},
		{"truncate", `UPDATE notes SET value=3; PRAGMA wal_checkpoint(TRUNCATE)`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "notes.db")
			w := writer(t, path)
			must(t, w.Exec(`PRAGMA wal_checkpoint(TRUNCATE); UPDATE notes SET value=2`))
			if tc.name == "truncate" {
				must(t, w.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`))
			}
			// A coarse clock can hide the checkpoint in both file timestamps.
			coarseClock := func() {
				stamp := time.Unix(1700000000, 0)
				must(t, os.Chtimes(path, stamp, stamp))
				must(t, os.Chtimes(path+"-wal", stamp, stamp))
			}
			coarseClock()
			write := guard(t, path)
			var got [2]int
			changed := false
			must(t, sqlitelog.Read(t.Context(), path, func(db *sqlite3.Conn) error {
				first, err := value(db, 1)
				if err != nil {
					return err
				}
				if !changed {
					changed = true
					write(func() {
						must(t, w.Exec(tc.sql))
						coarseClock()
					})
				}
				last, err := value(db, 2)
				got = [2]int{first, last}
				return err
			}))
			if got != [2]int{tc.want, tc.want} {
				t.Fatalf("read %v, want both values %d", got, tc.want)
			}
		})
	}
}

// FULL sync runs after the commit frame is complete but before SQLite publishes it in -shm.
type pausingWriter struct {
	vfs.VFSFilename
	pause func()
}

func (p *pausingWriter) OpenFilename(name *vfs.Filename, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	f, flags, err := p.VFSFilename.OpenFilename(name, flags)
	if err == nil && flags&vfs.OPEN_WAL != 0 {
		f = pausingWAL{f, p}
	}
	return f, flags, err
}

type pausingWAL struct {
	vfs.File
	writer *pausingWriter
}

func (w pausingWAL) Sync(flags vfs.SyncFlag) error {
	if w.writer.pause != nil {
		w.writer.pause()
	}
	return w.File.Sync(flags)
}

func TestReadDuringCommit(t *testing.T) {
	p := &pausingWriter{VFSFilename: vfs.Find("").(vfs.VFSFilename)}
	vfs.Register("pause", p)
	t.Cleanup(func() { vfs.Unregister("pause") })
	path := filepath.Join(t.TempDir(), "notes.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "vfs=pause"}
	w := writer(t, uri.String())
	var got int
	p.pause = func() {
		p.pause = nil
		t.Run("commit frame", func(t *testing.T) {
			guard(t, path)
			must(t, sqlitelog.Read(t.Context(), path, func(db *sqlite3.Conn) error {
				var err error
				got, err = value(db, 1)
				return err
			}))
		})
	}
	must(t, w.Exec(`UPDATE notes SET value=2`))
	if got != 2 {
		t.Fatalf("read %d at sync, want recovered commit", got)
	}
}

func TestReadSidecars(t *testing.T) {
	for _, sidecars := range []string{"none", "shm only", "wal only"} {
		t.Run(sidecars, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "#?vfs=os&mode=rw%2f+ test.db")
			w := writer(t, path)
			shm, err := os.ReadFile(path + "-shm")
			must(t, err)
			if sidecars == "wal only" {
				must(t, os.Remove(path+"-shm"))
			} else {
				must(t, w.Close())
				if _, err := os.Stat(path + "-wal"); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("expected a clean close, stat WAL: %v", err)
				}
				if sidecars == "shm only" {
					must(t, os.WriteFile(path+"-shm", shm, 0600))
				}
			}
			guard(t, path)
			must(t, sqlitelog.Read(t.Context(), path, func(db *sqlite3.Conn) error {
				if db.Exec(`UPDATE notes SET value=2`) == nil {
					t.Fatal("update succeeded")
				}
				got, err := value(db, 1)
				if err == nil && got != 1 {
					t.Fatalf("read %d, want 1", got)
				}
				return err
			}))
		})
	}
}

func TestReadRejectsUnsupportedFiles(t *testing.T) {
	for _, kind := range []string{"rollback journal", "not a database"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "notes.db")
			if kind == "rollback journal" {
				db, err := sqlite3.Open(path)
				must(t, err)
				must(t, db.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE notes(value)`))
				must(t, db.Close())
			} else {
				must(t, os.WriteFile(path, []byte("not a database"), 0600))
			}
			guard(t, path)
			err := sqlitelog.Read(t.Context(), path, func(*sqlite3.Conn) error {
				t.Fatal("read an unsupported database")
				return nil
			})
			if err == nil || kind == "rollback journal" && !strings.Contains(err.Error(), "WAL") {
				t.Fatalf("read error: %v", err)
			}
		})
	}
}

func TestReadReplacement(t *testing.T) {
	for _, change := range []string{"delete", "replace"} {
		t.Run(change, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "notes.db")
			must(t, writer(t, path).Close())
			other := path + ".new"
			w := writer(t, other)
			must(t, w.Exec(`UPDATE notes SET value=2`))
			must(t, w.Close())
			info, err := os.Stat(path)
			must(t, err)
			must(t, os.Chtimes(other, info.ModTime(), info.ModTime()))
			write := guard(t, path)
			before, err := sqlitelog.Stat(path)
			must(t, err)
			var got int
			err = sqlitelog.Read(t.Context(), path, func(db *sqlite3.Conn) error {
				v, err := value(db, 1)
				if v == 1 {
					write(func() {
						if change == "delete" {
							must(t, os.Remove(path))
						} else {
							must(t, os.Rename(other, path))
						}
					})
				}
				got = v
				return err
			})
			if change == "delete" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("deleted file: %v", err)
				}
				return
			}
			must(t, err)
			after, err := sqlitelog.Stat(path)
			must(t, err)
			if before == after || got != 2 {
				t.Fatalf("read %d, version changed: %v", got, before != after)
			}
		})
	}
}

func TestReaderReusesUnchangedSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.db")
	w := writer(t, path)
	write := guard(t, path)
	r := sqlitelog.NewReader(path)
	defer func() { must(t, r.Close()) }()
	var prev *sqlite3.Conn
	for _, want := range []int{1, 1, 2} {
		if want == 2 {
			write(func() { must(t, w.Exec(`UPDATE notes SET value=2`)) })
		}
		version, err := sqlitelog.Stat(path)
		must(t, err)
		err = r.Read(t.Context(), func(db *sqlite3.Conn, seen sqlitelog.Version) error {
			if seen != version {
				t.Fatal("callback version differs from the one read")
			}
			if prev != nil && want == 1 && prev != db {
				t.Fatal("unchanged database reopened")
			}
			prev = db
			got, err := value(db, 1)
			if err == nil && got != want {
				t.Fatalf("read %d, want %d", got, want)
			}
			return err
		})
		must(t, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err := r.Read(ctx, func(db *sqlite3.Conn, _ sqlitelog.Version) error {
		cancel()
		return db.Exec(`SELECT * FROM notes`)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestReaderSerializesAndCloses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.db")
	writer(t, path)
	guard(t, path)
	r := sqlitelog.NewReader(path)
	unexpected := func(*sqlite3.Conn, sqlitelog.Version) error { return errors.New("unexpected read") }
	err := r.Read(t.Context(), func(*sqlite3.Conn, sqlitelog.Version) error {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		err := r.Read(ctx, unexpected)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("second read did not wait for the first: %v", err)
		}
		return nil
	})
	must(t, err)
	must(t, r.Close())
	if err := r.Read(t.Context(), unexpected); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
}
