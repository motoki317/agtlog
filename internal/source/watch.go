package source

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/motoki317/agtlog/internal/model"
)

type WatchOptions struct {
	Debounce       time.Duration
	RescanInterval time.Duration
	// A non-nil InitialDiscoveryDone holds the first Change until the channel
	// closes, so that no update reaches the consumer before the concurrent
	// startup Discover registers mirrored copies.
	InitialDiscoveryDone <-chan struct{}
}

type Change struct {
	Paths        []string
	RemovedPaths []string
}

type SessionUpdate struct {
	Paths             []string
	RemovedPaths      []string
	Sessions          []*model.Session
	DiscoveryComplete bool
	DiscoveryErr      error
}

type followSessionIndex map[string]*model.Session
type followCheckpointIndex map[string]any

type Follower struct {
	watcher *Watcher
	updates chan SessionUpdate
	done    chan struct{}
	cancel  context.CancelFunc
	once    sync.Once
	group   sync.WaitGroup
}

type Watcher struct {
	watcher *fsnotify.Watcher
	options WatchOptions
	roots   []string
	known   map[string]string
	watched map[string]bool
	events  chan Change
	done    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	once    sync.Once
	group   sync.WaitGroup
}

func newWatcher(ctx context.Context, roots []string, options WatchOptions) (*Watcher, error) {
	if options.Debounce <= 0 {
		options.Debounce = 300 * time.Millisecond
	}
	if options.RescanInterval <= 0 {
		options.RescanInterval = 2 * time.Second
	}
	native, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	watchCtx, cancel := context.WithCancel(ctx)
	watcher := &Watcher{
		watcher: native,
		options: options,
		roots:   append([]string(nil), roots...),
		known:   make(map[string]string),
		watched: make(map[string]bool),
		events:  make(chan Change, 16),
		done:    make(chan struct{}),
		ctx:     watchCtx,
		cancel:  cancel,
	}
	known, err := watcher.scanFiles(true)
	if err != nil {
		cancel()
		_ = native.Close()
		return nil, err
	}
	watcher.known = known
	watcher.group.Add(1)
	go watcher.run()
	return watcher, nil
}

func (w *Watcher) Events() <-chan Change {
	return w.events
}

// Close waits for run before it closes fsnotify. run then exits through w.done
// or the context, so its close of w.events is ordered after the caller of
// Close. fsnotify closes its own channels after a syscall wakeup, which gives
// no such ordering. run also makes no fsnotify call while fsnotify closes.
func (w *Watcher) Close() error {
	var err error
	w.once.Do(func() {
		w.cancel()
		close(w.done)
		w.group.Wait()
		err = w.watcher.Close()
	})
	return err
}

func (r *Registry) Follow(ctx context.Context, options WatchOptions) (*Follower, error) {
	followCtx, cancel := context.WithCancel(ctx)
	watcher, err := newWatcher(followCtx, r.Roots(), options)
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
		mayBeVisible := func(path string) bool {
			return visibleSnapshotPaths[path] || possiblyVisiblePaths[path]
		}
		codexIndexed := false
		initialDiscoveryDone := options.InitialDiscoveryDone
		checkpoints := make(followCheckpointIndex)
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
				checkpoints.drop(change.RemovedPaths)
				sessions, refreshFailures := r.refresh(refreshCtx, changed, checkpoints)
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
					return mayBeVisible(path) || sessionIndex[path] != nil || retryPaths[path]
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
					allSessions, _, discoveryFailures, discoverErr := r.discoverSessionsWithDiagnostics(refreshCtx)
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
				claimed = slices.DeleteFunc(claimed, func(path string) bool { return !mayBeVisible(path) })
				removed := mergePathRemovals(claimed, r.topLevelRemoved(refreshCtx, change.RemovedPaths))
				if reconciledSnapshot {
					currentPaths := sessionPathSet(sessions)
					removed = mergePathRemovals(removed, droppedSessionPaths(visibleSnapshotPaths, currentPaths))
					visibleSnapshotPaths = currentPaths
				} else {
					sessions = slices.DeleteFunc(sessions, func(session *model.Session) bool {
						empty := isEmptySession(session)
						if empty && mayBeVisible(session.Path) {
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

func (index followCheckpointIndex) drop(paths []string) {
	for _, path := range paths {
		delete(index, path)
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
	var err error
	f.once.Do(func() {
		f.cancel()
		close(f.done)
		err = f.watcher.Close()
		f.group.Wait()
	})
	return err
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

func (r *Registry) refresh(ctx context.Context, changedPaths []string, checkpoints followCheckpointIndex) ([]*model.Session, []string) {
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
		before, fingerprintErr := sourceFingerprintContext(ctx, target.adapter, target.path)
		if ctx.Err() != nil {
			break
		}
		var session *model.Session
		var err error
		if resumable, ok := target.adapter.(resumableContextParser); ok {
			var next any
			session, next, err = r.parseAndCacheResumableContext(ctx, resumable, target.path, before, fingerprintErr == nil, checkpoints[target.path])
			if err == nil && next != nil {
				checkpoints[target.path] = next
			} else {
				delete(checkpoints, target.path)
			}
		} else {
			session, _, err = r.parseAndCacheContext(ctx, target.adapter, target.path, before, fingerprintErr == nil)
			delete(checkpoints, target.path)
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

func (w *Watcher) addTree(root string) error {
	err := walkTreeContext(w.ctx, root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && !w.watched[path] {
			if err := w.watcher.Add(path); err != nil {
				return err
			}
			w.watched[path] = true
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (w *Watcher) run() {
	defer w.group.Done()
	defer close(w.events)
	pending := make(map[string]bool)
	var timer *time.Timer
	var timerC <-chan time.Time
	// Without a deadline, a file written more often than the debounce would
	// never flush. The rescan already leaves a missed event unseen for up to
	// RescanInterval, so a burst may delay a flush that long and no longer.
	var deadline time.Time
	rescan := time.NewTicker(w.options.RescanInterval)
	defer rescan.Stop()
	queue := func(path string) {
		if filepath.Ext(path) != ".jsonl" {
			return
		}
		if len(pending) == 0 {
			deadline = time.Now().Add(w.options.RescanInterval)
		}
		_, statErr := os.Stat(path)
		pending[path] = errors.Is(statErr, os.ErrNotExist)
		wait := min(w.options.Debounce, time.Until(deadline))
		if timer == nil {
			timer = time.NewTimer(wait)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(wait)
		}
		if fingerprint, err := fileFingerprint(path); err == nil {
			w.known[path] = fingerprint
		} else {
			delete(w.known, path)
		}
		timerC = timer.C
	}
	flush := func() {
		var paths, removed []string
		for path, isRemoved := range pending {
			if isRemoved {
				removed = append(removed, path)
			} else {
				paths = append(paths, path)
			}
			delete(pending, path)
		}
		sort.Strings(paths)
		sort.Strings(removed)
		if len(paths) > 0 || len(removed) > 0 {
			select {
			case w.events <- Change{Paths: paths, RemovedPaths: removed}:
			case <-w.done:
			}
		}
		timerC = nil
	}

	for {
		select {
		case <-w.ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-w.done:
			if timer != nil {
				timer.Stop()
			}
			return
		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}
			if event.Has(fsnotify.Create) {
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
					_ = w.addTree(event.Name)
					continue
				}
			}
			if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
				w.forgetTree(event.Name)
			}
			if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) || event.Has(fsnotify.Rename) || event.Has(fsnotify.Remove) {
				queue(event.Name)
			}
		case _, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
		case <-timerC:
			flush()
		case <-rescan.C:
			current, err := w.scanFiles(true)
			if err != nil {
				return
			}
			for path, fingerprint := range current {
				if w.known[path] != fingerprint {
					queue(path)
				}
			}
			for path := range w.known {
				if _, exists := current[path]; !exists {
					queue(path)
				}
			}
			w.known = current
		}
	}
}

func (w *Watcher) scanFiles(addWatches bool) (map[string]string, error) {
	files := make(map[string]string)
	for _, root := range w.roots {
		err := walkTreeContext(w.ctx, root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				if addWatches && !w.watched[path] {
					if err := w.watcher.Add(path); err == nil {
						w.watched[path] = true
					}
				}
				return nil
			}
			if filepath.Ext(path) != ".jsonl" {
				return nil
			}
			if fingerprint, err := fileFingerprint(path); err == nil {
				files[path] = fingerprint
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

const walkBatchEntries = 128

// walkTreeContext checks for cancellation between batches of directory entries.
// filepath.WalkDir reads a whole directory before its first visit, so it cannot
// stop inside a large directory.
func walkTreeContext(ctx context.Context, root string, visit fs.WalkDirFunc) error {
	info, err := os.Lstat(root)
	if err != nil {
		return visit(root, nil, err)
	}
	return walkEntryContext(ctx, root, fs.FileInfoToDirEntry(info), visit)
}

func walkEntryContext(ctx context.Context, path string, entry fs.DirEntry, visit fs.WalkDirFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := visit(path, entry, nil); err != nil {
		if errors.Is(err, fs.SkipDir) && entry.IsDir() {
			return nil
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !entry.IsDir() {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return visit(path, entry, err)
	}
	defer func() { _ = directory.Close() }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, readErr := directory.ReadDir(walkBatchEntries)
		for _, child := range entries {
			if err := walkEntryContext(ctx, filepath.Join(path, child.Name()), child, visit); err != nil {
				if errors.Is(err, fs.SkipDir) {
					continue
				}
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
		if readErr != nil {
			return visit(path, entry, readErr)
		}
	}
}

func (w *Watcher) forgetTree(root string) {
	for path := range w.watched {
		relative, err := filepath.Rel(root, path)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			delete(w.watched, path)
		}
	}
}
