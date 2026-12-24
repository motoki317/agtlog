package source

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
)

type WatchOptions struct {
	// Interval is the rest between two looks at the logs. A look that takes long
	// rests longer, so that following stays near two percent of one core.
	Interval time.Duration
	// A non-nil InitialDiscoveryDone holds the first Change until the channel
	// closes, so that no update reaches the consumer before the concurrent
	// startup Discover registers mirrored copies.
	InitialDiscoveryDone <-chan struct{}
}

const (
	defaultWatchInterval = time.Second
	watchRestFactor      = 50
	// A write covers the whole session, and an active log changes every second.
	// The next start resumes from an entry that is this old at little cost.
	followSaveInterval = time.Minute
)

type Change struct {
	Paths        []string
	RemovedPaths []string
}

type SessionUpdate struct {
	Paths        []string
	RemovedPaths []string
	Sessions     []*model.Session
	// DiscoveryPartial marks Sessions as all that discovery has read so far.
	DiscoveryPartial  bool
	DiscoveryComplete bool
	DiscoveryErr      error
	Unreadable        int // The logs that a complete discovery left out.
}

type followSessionIndex map[string]*model.Session

// followedLogs holds what the refresh of a log keeps for its next refresh.
type followedLogs map[string]*followedLog

type followedLog struct {
	checkpoint any
	parts      map[string]any
	saved      time.Time
}

type Follower struct {
	watcher *Watcher
	updates chan SessionUpdate
	done    chan struct{}
	cancel  context.CancelFunc
	once    sync.Once
	group   sync.WaitGroup
}

// Watcher polls. File notifications need a watch, and on macOS an open file, for
// everything beside the logs. See docs/ADR/20261224-poll-the-logs.md.
type Watcher struct {
	interval time.Duration
	scan     func(context.Context) (logVersions, error)
	known    logVersions
	events   chan Change
	ctx      context.Context
	cancel   context.CancelFunc
	group    sync.WaitGroup
}

type logVersion struct {
	modified int64
	size     int64
}

type logVersions map[string]logVersion

func newWatcher(ctx context.Context, scan func(context.Context) (logVersions, error), interval time.Duration) (*Watcher, error) {
	known, err := scan(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if known == nil {
		return nil, err
	}
	if interval <= 0 {
		interval = defaultWatchInterval
	}
	watchCtx, cancel := context.WithCancel(ctx)
	watcher := &Watcher{
		interval: interval, scan: scan, known: known,
		events: make(chan Change, 16), ctx: watchCtx, cancel: cancel,
	}
	watcher.group.Go(watcher.run)
	return watcher, nil
}

func (w *Watcher) Events() <-chan Change {
	return w.events
}

func (w *Watcher) Close() {
	w.cancel()
	w.group.Wait()
}

func (r *Registry) Follow(ctx context.Context, options WatchOptions) (*Follower, error) {
	followCtx, cancel := context.WithCancel(ctx)
	watcher, err := newWatcher(followCtx, r.scanLogs, options.Interval)
	if err != nil {
		cancel()
		return nil, err
	}
	follower := &Follower{
		watcher: watcher,
		updates: make(chan SessionUpdate, 16),
		done:    make(chan struct{}),
		cancel:  cancel,
	}
	follower.group.Add(1)
	go func() {
		defer follower.group.Done()
		defer close(follower.updates)
		var sessionIndex followSessionIndex
		var mirrorSnapshot *mirrorFollowSnapshot
		var mirrorCandidates mirrorCandidates
		visibleSnapshotPaths := make(map[string]bool)
		possiblyVisiblePaths := make(map[string]bool)
		codexIndexed := false
		initialDiscoveryDone := options.InitialDiscoveryDone
		followed := make(followedLogs)
		retryPaths := make(map[string]bool)
		for {
			select {
			case <-followCtx.Done():
				return
			case <-follower.done:
				return
			case change, ok := <-watcher.Events():
				if !ok {
					return
				}
				if initialDiscoveryDone != nil {
					select {
					case <-initialDiscoveryDone:
						initialDiscoveryDone = nil
					case <-followCtx.Done():
						return
					case <-follower.done:
						return
					}
				}
				retries := sortedPathSet(retryPaths)
				refreshCtx, err := r.prepareDiscoveryContext(followCtx)
				if err != nil {
					continue
				}
				changed := append([]string(nil), change.Paths...)
				changed = append(changed, r.removedParentPaths(refreshCtx, change.RemovedPaths)...)
				changed = append(changed, retries...)
				followed.drop(change.RemovedPaths)
				sessions, refreshFailures := r.refresh(refreshCtx, changed, followed)
				updateRetryPaths(retryPaths, sessions, refreshFailures, change.RemovedPaths)
				if r.followMirrors != nil {
					current := r.followMirrors.current.Load()
					if current != nil && current != mirrorSnapshot {
						mirrorSnapshot = current
						mirrorCandidates = current.candidates
						visibleSnapshotPaths = maps.Clone(current.visiblePaths)
						// The TUI can discard a manual refresh and retain its earlier rows.
						maps.Copy(possiblyVisiblePaths, current.visiblePaths)
						if mirrored := current.cloneSessions(); mirrored != nil {
							sessionIndex = mirrored
						} else if !codexIndexed {
							sessionIndex = nil
						}
					}
				}
				// A refresh can lack a shown row because its log became empty, or because the
				// row is newer. This Change just parsed these logs, so it can tell.
				for _, session := range sessions {
					if possiblyVisiblePaths[session.Path] {
						visibleSnapshotPaths[session.Path] = true
					}
				}
				claimed, err := r.claimedSessionPaths(refreshCtx, sessions, func(path string) bool {
					return possiblyVisiblePaths[path] || sessionIndex[path] != nil || retryPaths[path]
				})
				if err != nil {
					continue
				}
				needsCodexSnapshot := r.pathsUseAgent(change.RemovedPaths, model.AgentCodex)
				for _, session := range sessions {
					needsCodexSnapshot = needsCodexSnapshot || session.Agent == model.AgentCodex
				}
				indexRemovals := append(change.RemovedPaths, claimed...)
				needsMirrorSnapshot := mirrorCandidates.affects(sessions, indexRemovals)
				needsSnapshot := needsCodexSnapshot || needsMirrorSnapshot
				initialized := false
				if sessionIndex == nil && needsSnapshot {
					allSessions, _, discoveryFailures, discoverErr := r.discoverSessionsWithDiagnostics(refreshCtx, make(sourceDigests))
					if discoverErr == nil {
						sessionIndex = indexFollowSessions(allSessions)
						retryPaths = pathSet(discoveryFailures)
						initialized = true
					}
				}
				for _, path := range claimed {
					delete(retryPaths, path)
				}
				codexIndexed = codexIndexed || needsCodexSnapshot
				reconciledSnapshot := false
				if sessionIndex != nil {
					if !initialized {
						if err := sessionIndex.apply(refreshCtx, sessions, indexRemovals); err != nil {
							return
						}
					}
					if codexIndexed || needsMirrorSnapshot {
						var snapshotErr error
						sessions, snapshotErr = sessionIndex.snapshot(refreshCtx)
						if snapshotErr != nil {
							sessions = nil
						} else {
							reconciledSnapshot = true
						}
					}
				} else if needsSnapshot {
					sessions = nil
				}
				claimed = slices.DeleteFunc(claimed, func(path string) bool { return !possiblyVisiblePaths[path] })
				removed := mergePathRemovals(claimed, r.topLevelRemoved(refreshCtx, change.RemovedPaths))
				if reconciledSnapshot {
					currentPaths := sessionPathSet(sessions)
					removed = mergePathRemovals(removed, droppedSessionPaths(visibleSnapshotPaths, currentPaths))
					visibleSnapshotPaths = currentPaths
				} else {
					sessions = slices.DeleteFunc(sessions, func(session *model.Session) bool {
						empty := isEmptySession(session)
						if empty && possiblyVisiblePaths[session.Path] {
							removed = append(removed, session.Path)
						}
						return empty
					})
					for _, path := range removed {
						delete(visibleSnapshotPaths, path)
					}
					for _, session := range sessions {
						visibleSnapshotPaths[session.Path] = true
					}
				}
				if len(sessions) == 0 && len(removed) == 0 {
					continue
				}
				if followCtx.Err() != nil {
					return
				}
				for _, path := range removed {
					delete(possiblyVisiblePaths, path)
				}
				for _, session := range sessions {
					possiblyVisiblePaths[session.Path] = true
				}
				select {
				case follower.updates <- SessionUpdate{Paths: change.Paths, RemovedPaths: removed, Sessions: sessions}:
				case <-followCtx.Done():
					return
				case <-follower.done:
					return
				}
			}
		}
	}()
	return follower, nil
}

func (logs followedLogs) drop(paths []string) {
	for _, path := range paths {
		delete(logs, path)
	}
}

func pathSet(paths []string) map[string]bool {
	set := make(map[string]bool, len(paths))
	for _, path := range paths {
		set[path] = true
	}
	return set
}

func sessionPathSet(sessions []*model.Session) map[string]bool {
	paths := make(map[string]bool, len(sessions))
	for _, session := range sessions {
		if session != nil {
			paths[session.Path] = true
		}
	}
	return paths
}

func droppedSessionPaths(previous, current map[string]bool) []string {
	dropped := make([]string, 0)
	for path := range previous {
		if !current[path] {
			dropped = append(dropped, path)
		}
	}
	sort.Strings(dropped)
	return dropped
}

func mergePathRemovals(groups ...[]string) []string {
	paths := make(map[string]bool)
	for _, group := range groups {
		for _, path := range group {
			paths[path] = true
		}
	}
	return sortedPathSet(paths)
}

func sortedPathSet(paths map[string]bool) []string {
	sorted := make([]string, 0, len(paths))
	for path := range paths {
		sorted = append(sorted, path)
	}
	sort.Strings(sorted)
	return sorted
}

func updateRetryPaths(retryPaths map[string]bool, refreshed []*model.Session, failedPaths, removedPaths []string) {
	for _, session := range refreshed {
		if session != nil {
			delete(retryPaths, session.Path)
		}
	}
	for _, path := range failedPaths {
		retryPaths[path] = true
	}
	for _, path := range removedPaths {
		delete(retryPaths, path)
	}
}

func indexFollowSessions(sessions []*model.Session) followSessionIndex {
	index := make(followSessionIndex, len(sessions))
	for _, session := range sessions {
		if session != nil {
			index[session.Path] = session
		}
	}
	return index
}

// apply stores copies because a Change that builds no snapshot from the index
// delivers the refreshed sessions themselves. The consumer writes to delivered
// sessions, for example through AttributeOwnership.
func (index followSessionIndex) apply(ctx context.Context, refreshed []*model.Session, removedPaths []string) error {
	for _, path := range removedPaths {
		delete(index, path)
	}
	for _, session := range refreshed {
		if session == nil {
			continue
		}
		copied, err := copySessionTreeContext(ctx, session)
		if err != nil {
			return err
		}
		index[session.Path] = copied
	}
	return nil
}

func (index followSessionIndex) snapshot(ctx context.Context) ([]*model.Session, error) {
	paths := make([]string, 0, len(index))
	for path := range index {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	sessions := make([]*model.Session, 0, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sessions = append(sessions, index[path])
	}
	return buildSessionSnapshotContext(ctx, sessions)
}

func (r *Registry) pathsUseAgent(paths []string, agent model.AgentKind) bool {
	for _, path := range paths {
		for _, adapter := range r.sources {
			if adapter.Agent() == agent && insideAnyRoot(path, adapter.Roots()) {
				return true
			}
		}
	}
	return false
}

func (r *Registry) claimedSessionPaths(ctx context.Context, sessions []*model.Session, tracked func(string) bool) ([]string, error) {
	var claimed []string
	var visit func(Source, *model.Session) error
	visit = func(adapter Source, session *model.Session) error {
		for _, child := range session.Subagents {
			if tracked(child.Path) {
				parent, err := affectedPath(ctx, adapter, child.Path)
				if err != nil {
					return err
				}
				if parent != child.Path {
					claimed = append(claimed, child.Path)
				}
			}
			if err := visit(adapter, child); err != nil {
				return err
			}
		}
		return nil
	}
	for _, session := range sessions {
		if len(session.Subagents) == 0 {
			continue
		}
		for _, adapter := range r.sources {
			if adapter.Agent() == session.Agent && insideAnyRoot(session.Path, adapter.Roots()) {
				if err := visit(adapter, session); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	return claimed, nil
}

func (r *Registry) topLevelRemoved(ctx context.Context, paths []string) []string {
	var removed []string
	for _, path := range paths {
		for _, adapter := range r.sources {
			if !insideAnyRoot(path, adapter.Roots()) {
				continue
			}
			affected, err := affectedPath(ctx, adapter, path)
			if err != nil {
				return removed
			}
			if affected == path {
				removed = append(removed, path)
				r.removeCached(adapter, path)
			}
			break
		}
	}
	sort.Strings(removed)
	return removed
}

func (r *Registry) removedParentPaths(ctx context.Context, paths []string) []string {
	seen := make(map[string]bool)
	var parents []string
	for _, path := range paths {
		for _, adapter := range r.sources {
			if !insideAnyRoot(path, adapter.Roots()) {
				continue
			}
			affected, err := affectedPath(ctx, adapter, path)
			if err != nil {
				return parents
			}
			if affected != path && !seen[affected] {
				parents = append(parents, affected)
				seen[affected] = true
			}
			break
		}
	}
	sort.Strings(parents)
	return parents
}

func (f *Follower) Updates() <-chan SessionUpdate {
	return f.updates
}

func (f *Follower) Close() error {
	f.once.Do(func() {
		f.cancel()
		close(f.done)
		f.watcher.Close()
		f.group.Wait()
	})
	return nil
}

type affectedPathContextMapper interface {
	AffectedPathContext(context.Context, string) (string, error)
}

func affectedPath(ctx context.Context, adapter Source, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if mapper, ok := adapter.(affectedPathContextMapper); ok {
		return mapper.AffectedPathContext(ctx, path)
	}
	return path, nil
}

func (r *Registry) refresh(ctx context.Context, changedPaths []string, followed followedLogs) ([]*model.Session, []string) {
	type target struct {
		adapter Source
		path    string
	}
	seen := make(map[string]bool)
	var targets []target
	for _, changedPath := range changedPaths {
		for _, adapter := range r.sources {
			if !insideAnyRoot(changedPath, adapter.Roots()) {
				continue
			}
			affectedPath, err := affectedPath(ctx, adapter, changedPath)
			if err != nil {
				return nil, nil
			}
			key := string(adapter.Agent()) + "\x00" + affectedPath
			if !seen[key] {
				targets = append(targets, target{adapter: adapter, path: affectedPath})
				seen[key] = true
			}
			break
		}
	}

	var sessions []*model.Session
	var failedPaths []string
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		log := followed[target.path]
		if log == nil {
			log = &followedLog{parts: make(map[string]any)}
			followed[target.path] = log
		}
		save := time.Since(log.saved) >= followSaveInterval
		var before string
		cacheable := false
		if save {
			log.saved = time.Now()
			var fingerprintErr error
			before, fingerprintErr = sourceFingerprintContext(ctx, target.adapter, target.path)
			cacheable = fingerprintErr == nil
			if ctx.Err() != nil {
				break
			}
		}
		var session *model.Session
		var err error
		if resumable, ok := target.adapter.(resumableContextParser); ok {
			session, log.checkpoint, err = r.parseAndCacheResumableContext(ctx, resumable, target.path, before, cacheable, log.checkpoint)
		} else {
			session, _, err = r.parseAndCacheContext(ctx, target.adapter, target.path, before, cacheable, partMemory{parts: log.parts, save: save})
		}
		if err != nil {
			failedPaths = append(failedPaths, target.path)
			continue
		}
		if ctx.Err() != nil {
			break
		}
		sessions = append(sessions, session)
	}
	return sessions, failedPaths
}

func insideAnyRoot(path string, roots []string) bool {
	for _, root := range roots {
		relative, err := filepath.Rel(root, path)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (w *Watcher) run() {
	defer close(w.events)
	rest := w.interval
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(rest):
		}
		started := time.Now()
		current, err := w.scan(w.ctx)
		rest = max(w.interval, watchRestFactor*time.Since(started))
		if err != nil {
			// A log that this scan could not reach is not a removed log.
			for path, version := range w.known {
				if _, found := current[path]; found || current == nil {
					continue
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					current[path] = version
				}
			}
		}
		if current == nil {
			continue
		}
		change := w.known.changeTo(current)
		w.known = current
		if len(change.Paths) == 0 && len(change.RemovedPaths) == 0 {
			continue
		}
		select {
		case w.events <- change:
		case <-w.ctx.Done():
			return
		}
	}
}

func (known logVersions) changeTo(current logVersions) Change {
	var change Change
	for path, version := range current {
		if previous, found := known[path]; !found || previous != version {
			change.Paths = append(change.Paths, path)
		}
	}
	for path := range known {
		if _, found := current[path]; !found {
			change.RemovedPaths = append(change.RemovedPaths, path)
		}
	}
	sort.Strings(change.Paths)
	sort.Strings(change.RemovedPaths)
	return change
}

type logVisitor interface {
	VisitLogs(context.Context, func(path string, info fs.FileInfo)) error
}

// scanLogs returns no versions if the context ends.
func (r *Registry) scanLogs(ctx context.Context) (logVersions, error) {
	versions := make(logVersions)
	visit := func(path string, info fs.FileInfo) {
		versions[path] = logVersion{modified: info.ModTime().UnixNano(), size: info.Size()}
	}
	var failures []error
	for _, adapter := range r.sources {
		var err error
		if visitor, ok := adapter.(logVisitor); ok {
			err = visitor.VisitLogs(ctx, visit)
		} else {
			err = sourceinternal.WalkJSONL(ctx, adapter.Roots(), nil, visit)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failures = append(failures, err)
	}
	return versions, errors.Join(failures...)
}
