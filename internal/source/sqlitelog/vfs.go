package sqlitelog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/vfs"
)

type snapshot struct {
	main, wal, shm *os.File
	version        Version
	name           string
	db             *sqlite3.Conn
}

func (s *snapshot) open(ctx context.Context) error {
	var header [20]byte
	if _, err := s.main.ReadAt(header[:], 0); err != nil && err != io.EOF {
		return err
	}
	if string(header[:16]) != "SQLite format 3\x00" {
		return sqlite3.NOTADB
	}
	if header[18] != 2 || header[19] != 2 {
		return errors.New("SQLite database must be in WAL mode for a lock-free read")
	}

	// Only the private VFS name goes in the URI. SQLite never sees the source path.
	s.name = fmt.Sprintf("agtlog-%p", s)
	vfs.Register(s.name, s)
	db, err := sqlite3.OpenFlags("file:log?vfs="+s.name, sqlite3.OPEN_READONLY|sqlite3.OPEN_URI)
	if err != nil {
		return err
	}
	s.db = db
	db.SetInterrupt(ctx)
	if _, err := db.Config(sqlite3.DBCONFIG_NO_CKPT_ON_CLOSE, true); err != nil {
		return err
	}
	db.Limit(sqlite3.LIMIT_ATTACHED, 0)
	// EXCLUSIVE keeps the recovered WAL index in memory instead of writing -shm.
	return db.Exec(`PRAGMA locking_mode=EXCLUSIVE; PRAGMA query_only=ON;
		PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY;
		BEGIN; SELECT 1 FROM sqlite_schema LIMIT 1`)
}

func (s *snapshot) close() error {
	err := s.db.Close()
	if s.name != "" {
		vfs.Unregister(s.name)
	}
	for _, f := range []*os.File{s.shm, s.wal, s.main} {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}
	return err
}

func (s *snapshot) Open(name string, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	var section *io.SectionReader
	switch {
	case name == "log" && flags&vfs.OPEN_MAIN_DB != 0:
		section = io.NewSectionReader(s.main, 0, s.version.database.size)
	case name == "log-wal" && flags&vfs.OPEN_WAL != 0:
		// On clean shutdown SQLite removes the WAL. A zero-length section
		// serves EOF without opening or creating a replacement.
		section = io.NewSectionReader(s.wal, 0, s.version.log.size)
	default:
		return nil, flags, sqlite3.CANTOPEN
	}
	return readFile{section, s}, flags&^(vfs.OPEN_READWRITE|vfs.OPEN_CREATE) | vfs.OPEN_READONLY, nil
}

func (*snapshot) Access(name string, flag vfs.AccessFlag) (bool, error) {
	return flag != vfs.ACCESS_READWRITE && (name == "log" || name == "log-wal"), nil
}
func (*snapshot) Delete(string, bool) error                { return sqlite3.IOERR_DELETE }
func (*snapshot) FullPathname(name string) (string, error) { return name, nil }

type readFile struct {
	section *io.SectionReader
	s       *snapshot
}

func (f readFile) ReadAt(b []byte, off int64) (int, error) {
	// WAL recovery runs before SQLite's query progress handler can interrupt it.
	if db := f.s.db; db != nil && db.GetInterrupt().Err() != nil {
		return 0, sqlite3.INTERRUPT
	}
	return f.section.ReadAt(b, off)
}
func (f readFile) Size() (int64, error)                          { return f.section.Size(), nil }
func (readFile) Close() error                                    { return nil }
func (readFile) WriteAt([]byte, int64) (int, error)              { return 0, sqlite3.READONLY }
func (readFile) Truncate(int64) error                            { return sqlite3.READONLY }
func (readFile) Sync(vfs.SyncFlag) error                         { return sqlite3.READONLY }
func (readFile) Lock(vfs.LockLevel) error                        { return nil }
func (readFile) Unlock(vfs.LockLevel) error                      { return nil }
func (readFile) CheckReservedLock() (bool, error)                { return false, nil }
func (readFile) SectorSize() int                                 { return 0 }
func (readFile) DeviceCharacteristics() vfs.DeviceCharacteristic { return 0 }
