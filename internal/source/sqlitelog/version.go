package sqlitelog

import (
	"errors"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/motoki317/agtlog/internal/logfile"
)

type identity struct{ device, inode uint64 }
type stamp struct{ size, mtime int64 }

// An append invalidates a cached connection, not the read already in progress.
// A checkpoint or WAL restart can overwrite pages underneath that read.
type generation struct {
	main, wal, shm      identity
	database            stamp
	header              [32]byte
	salts               [8]byte
	backfill, attempted [4]byte
}

// Version is comparable across reads of the same path.
type Version struct {
	generation
	log     stamp
	mxFrame [4]byte
}

func (v Version) ModTime() time.Time {
	return time.Unix(0, max(v.database.mtime, v.log.mtime))
}

// Stat needs only file metadata and the WAL and WAL-index headers, not SQLite recovery.
func Stat(path string) (Version, error) {
	var s snapshot
	err := s.pin(path)
	return s.version, errors.Join(err, s.close())
}

func pinFile(name string, optional bool) (*os.File, identity, stamp, error) {
	f, info, err := logfile.OpenRegularPathEntry(name)
	if optional && errors.Is(err, os.ErrNotExist) {
		return nil, identity{}, stamp{}, nil
	}
	if err != nil {
		return nil, identity{}, stamp{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return f, identity{uint64(stat.Dev), stat.Ino}, stamp{info.Size(), info.ModTime().UnixNano()}, nil
}

func (s *snapshot) pin(path string) (err error) {
	v := &s.version
	s.main, v.main, v.database, err = pinFile(path, false)
	if err != nil {
		return err
	}
	s.wal, v.wal, v.log, err = pinFile(path+"-wal", true)
	if err != nil {
		return err
	}
	s.shm, v.shm, _, err = pinFile(path+"-shm", true)
	if err != nil {
		return err
	}
	if s.wal != nil {
		if _, err := s.wal.ReadAt(v.header[:], 0); err != nil && err != io.EOF {
			return err
		}
	}
	if s.shm != nil {
		// A commit followed by TRUNCATE can leave both WAL headers empty
		// and both backfill counters zero. Only the WAL-index salts differ.
		var index [132]byte
		if _, err := s.shm.ReadAt(index[:], 0); err != nil && err != io.EOF {
			return err
		}
		v.mxFrame = [4]byte(index[16:20])
		v.salts = [8]byte(index[32:40])
		v.backfill = [4]byte(index[96:100])
		v.attempted = [4]byte(index[128:132])
	}
	return nil
}
