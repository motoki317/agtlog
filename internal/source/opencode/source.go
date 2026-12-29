package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/sqlitelog"
	"github.com/ncruces/go-sqlite3"
)

const DefaultHome = ".local/share/opencode"

type Source struct {
	calculator cost.Calculator
	roots      []string
	stores     map[string]*store
}

func NewSource(calculator cost.Calculator, databases []string) *Source {
	s := &Source{calculator: calculator, stores: make(map[string]*store)}
	s.roots = sourceinternal.NormalizeRoots(databases, func(_, path string) { s.stores[path] = &store{path: path} })
	return s
}

func (*Source) Agent() model.AgentKind           { return model.AgentOpenCode }
func (s *Source) Roots() []string                { return slices.Clone(s.roots) }
func (*Source) CacheFingerprint() string         { return "opencode-4" }
func (s *Source) Reprice(session *model.Session) { s.calculator.ApplySession(session) }

type store struct {
	path          string
	mu            sync.Mutex
	reader        *sqlitelog.Reader
	idle          *time.Timer
	index, polled *catalog
}

// Idle polls need only the catalog. Drop the connection between bursts so a
// replaced database and its WAL cannot stay pinned for the life of the TUI.
func (d *store) read(ctx context.Context, poll bool, visit func(*sqlite3.Conn, *catalog) error) (*catalog, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if poll {
		d.polled = nil
		stamp, err := sqlitelog.Stat(d.path)
		if errors.Is(err, os.ErrNotExist) {
			d.polled = &catalog{}
			return d.polled, nil
		}
		if err != nil {
			return nil, err
		}
		if d.index != nil && stamp == d.index.stamp {
			if !d.index.young {
				d.polled = d.index
				return d.index, nil
			}
			// A coarse mtime can hide a second write in the same tick.
			if d.reader != nil {
				if err := d.reader.Close(); err != nil {
					return nil, err
				}
				d.reader = nil
			}
			d.index = nil
		}
	}
	if d.reader == nil {
		d.reader = sqlitelog.NewReader(d.path)
	}
	if d.idle != nil {
		d.idle.Stop()
	}
	defer func() {
		var timer *time.Timer
		timer = time.AfterFunc(5*time.Second, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if timer == d.idle {
				_ = d.reader.Close()
				d.reader = nil
			}
		})
		d.idle = timer
	}()
	var index *catalog
	err := d.reader.Read(ctx, func(db *sqlite3.Conn, stamp sqlitelog.Version) error {
		if err := limitRows(db); err != nil {
			return err
		}
		index = d.index
		if index == nil || index.stamp != stamp {
			var err error
			index, err = readCatalog(db, d.path, stamp)
			if err != nil {
				return err
			}
		}
		if visit != nil {
			return visit(db, index)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.index = index
	if poll {
		d.polled = index
	}
	return index, nil
}

type discovery map[string]func() (*catalog, error)

func (s *Source) PrepareDiscoveryContext(ctx context.Context) (context.Context, error) {
	if _, ok := ctx.Value(s).(discovery); ok {
		return ctx, nil
	}
	load := make(discovery)
	for path, d := range s.stores {
		load[path] = sync.OnceValues(func() (*catalog, error) { return d.read(ctx, false, nil) })
	}
	return context.WithValue(ctx, s, load), ctx.Err()
}

func (s *Source) index(ctx context.Context, path string) (*catalog, error) {
	d := s.stores[path]
	if d == nil {
		return nil, os.ErrNotExist
	}
	if load, ok := ctx.Value(s).(discovery); ok {
		return load[path]()
	}
	return d.read(ctx, false, nil)
}

func (s *Source) Discover(ctx context.Context) ([]model.Log, error) {
	var logs []model.Log
	err := s.logs(ctx, false, func(log model.Log) { logs = append(logs, log) })
	return logs, err
}

func (s *Source) VisitLogs(ctx context.Context, visit func(model.Log)) error {
	return s.logs(ctx, true, visit)
}

func (s *Source) logs(ctx context.Context, poll bool, visit func(model.Log)) error {
	var failures []error
	for _, path := range s.roots {
		var index *catalog
		var err error
		if poll {
			index, err = s.stores[path].read(ctx, true, nil)
		} else {
			index, err = s.index(ctx, path)
		}
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, &os.PathError{Op: "read", Path: path, Err: err})
			}
			continue
		}
		if index.issue != nil {
			failures = append(failures, &os.PathError{Op: "read", Path: path, Err: index.issue})
		}
		for _, log := range index.logs {
			visit(log)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(failures...)
}

func (s *Source) LogRemoved(ctx context.Context, path string) bool {
	d := s.stores[filepath.Dir(path)]
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.Err() != nil || d.polled == nil || d.polled.issue != nil {
		return false
	}
	n := d.polled.nodes[filepath.Base(path)]
	return n == nil || n.parent != nil
}

func (s *Source) FingerprintContext(ctx context.Context, path string) (string, error) {
	index, err := s.index(ctx, filepath.Dir(path))
	if err != nil {
		return "", err
	}
	n := index.nodes[filepath.Base(path)]
	if n == nil {
		return "", os.ErrNotExist
	}
	return n.revision, nil
}

func (s *Source) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	d := s.stores[filepath.Dir(path)]
	if d == nil {
		return nil, os.ErrNotExist
	}
	var session *model.Session
	_, err := d.read(ctx, false, func(db *sqlite3.Conn, index *catalog) error {
		root := index.nodes[filepath.Base(path)]
		if root == nil || root.parent != nil {
			return os.ErrNotExist
		}
		var err error
		session, err = index.parseTree(db, root)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.Reprice(session)
	return session, nil
}

func (s *Source) LoadNodeEvents(ctx context.Context, session *model.Session) error {
	d := s.stores[filepath.Dir(session.Path)]
	if d == nil {
		return os.ErrNotExist
	}
	var events []model.Event
	_, err := d.read(ctx, false, func(db *sqlite3.Conn, index *catalog) error {
		n := index.nodes[session.ID]
		if n == nil || n.revision != session.SourceVersion {
			return source.ErrRecordChanged
		}
		detail, err := index.parseNode(db, n, session.Subagents, true)
		if err != nil {
			return err
		}
		events = detail.Events
		return nil
	})
	if err != nil {
		return err
	}
	for i := range events {
		e := &events[i]
		if e.Usage != nil {
			_, e.Cost, e.Priced = s.calculator.PriceRequest(*e.Usage)
		}
	}
	session.Events = events
	return nil
}
