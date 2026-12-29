package source

import (
	"context"
	"crypto/sha256"
	"io"
	"path/filepath"
	"reflect"
	"sync/atomic"

	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/motoki317/agtlog/internal/model"
)

type mirrorIdentity struct {
	agent model.AgentKind
	id    string
}

type sourceDigest struct {
	sum [sha256.Size]byte
	ok  bool
}

// sourceDigests holds what was read by path, so that the snapshots of one
// discovery hash a mirrored log once.
type sourceDigests map[string]sourceDigest

type mirrorFollowSnapshot struct {
	failed       []logPath
	sessions     followSessionIndex
	visiblePaths map[string]bool
}

type mirrorFollowState struct {
	current atomic.Pointer[mirrorFollowSnapshot]
}

// collapseMirroredSessions must run before graph linking,
// because duplicate copies of one child session make child lookup ambiguous.
func collapseMirroredSessions(ctx context.Context, sessions []*model.Session, digests sourceDigests) ([]*model.Session, error) {
	collapsed := make([]*model.Session, 0, len(sessions))
	byIdentity := make(map[mirrorIdentity][]int)
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if session == nil || session.ID == "" {
			collapsed = append(collapsed, session)
			continue
		}
		identity := mirrorIdentity{agent: session.Agent, id: session.ID}
		matched := false
		for _, index := range byIdentity[identity] {
			equal, err := mirroredSessionsEqualContext(ctx, collapsed[index], session, digests)
			if err != nil {
				return nil, err
			}
			if !equal {
				continue
			}
			if filepath.Clean(session.Path) < filepath.Clean(collapsed[index].Path) {
				collapsed[index] = session
			}
			matched = true
			break
		}
		if matched {
			continue
		}
		byIdentity[identity] = append(byIdentity[identity], len(collapsed))
		collapsed = append(collapsed, session)
	}
	return collapsed, nil
}

// A new path can introduce the first mirror. An ID change or deletion can
// expose a previously hidden copy of the old ID.
func (index followSessionIndex) touchesMirrors(changed []*model.Session, removed []string) bool {
	paths := make(map[mirrorIdentity]string)
	another := func(s *model.Session) bool {
		if s == nil || s.ID == "" {
			return false
		}
		key := mirrorIdentity{s.Agent, s.ID}
		if path, ok := paths[key]; ok {
			return path != s.Path
		}
		paths[key] = s.Path
		return false
	}
	for _, s := range changed {
		if another(s) || another(index[s.Path]) {
			return true
		}
	}
	for _, path := range removed {
		if another(index[path]) {
			return true
		}
	}
	for path, s := range index {
		if other, ok := paths[mirrorIdentity{s.Agent, s.ID}]; ok && other != path {
			return true
		}
	}
	return false
}

func (state *mirrorFollowState) publish(parsedSessions, visibleSessions []*model.Session, failed []logPath) {
	snapshot := &mirrorFollowSnapshot{
		failed:       failed,
		visiblePaths: sessionPathSet(visibleSessions),
		sessions:     indexFollowSessions(parsedSessions),
	}
	state.current.Store(snapshot)
}

func mirroredSessionsEqualContext(ctx context.Context, left, right *model.Session, digests sourceDigests) (bool, error) {
	if left.SourceSize != right.SourceSize {
		return false, nil
	}
	if !reflect.DeepEqual(mirrorComparable(left), mirrorComparable(right)) {
		return false, nil
	}
	return mirrorSourcesEqualContext(ctx, left, right, digests)
}

func mirrorSourcesEqualContext(ctx context.Context, left, right *model.Session, digests sourceDigests) (bool, error) {
	leftDigest, err := digestSessionSourceContext(ctx, left, digests)
	if err != nil {
		return false, err
	}
	rightDigest, err := digestSessionSourceContext(ctx, right, digests)
	if err != nil {
		return false, err
	}
	if !leftDigest.ok || !rightDigest.ok || leftDigest.sum != rightDigest.sum {
		return false, nil
	}
	for index := range left.Subagents {
		equal, err := mirrorSourcesEqualContext(ctx, left.Subagents[index], right.Subagents[index], digests)
		if err != nil || !equal {
			return false, err
		}
	}
	return true, nil
}

// digestSessionSourceContext reports a read failure as a digest with ok false,
// so the copies do not collapse. Only cancellation returns an error.
func digestSessionSourceContext(ctx context.Context, session *model.Session, digests sourceDigests) (sourceDigest, error) {
	if err := ctx.Err(); err != nil {
		return sourceDigest{}, err
	}
	if session.SourceDigest != ([32]byte{}) {
		return sourceDigest{sum: session.SourceDigest, ok: true}, nil
	}
	path := session.PhysicalPath()
	if path == "" {
		return sourceDigest{}, nil
	}
	path = filepath.Clean(path)
	if digest, exists := digests[path]; exists {
		return digest, nil
	}
	file, _, err := logfile.OpenRegularPath(path)
	if err != nil {
		digests[path] = sourceDigest{}
		return sourceDigest{}, nil
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, &contextReader{ctx: ctx, reader: file}); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return sourceDigest{}, ctxErr
		}
		digests[path] = sourceDigest{}
		return sourceDigest{}, nil
	}
	var digest sourceDigest
	copy(digest.sum[:], hash.Sum(nil))
	digest.ok = true
	digests[path] = digest
	return digest, nil
}

// mirrorComparable clears the physical paths, which differ by home, and the
// Duplicated fields, which attribution recomputes after linking. It clears
// Event.Subagent pointers because the copy.Subagents comparison below covers
// those trees.
func mirrorComparable(session *model.Session) *model.Session {
	copy := *session
	copy.Path = ""
	copy.SourceVersion = ""
	copy.DuplicatedUSD = 0
	copy.DuplicatedUsage = model.Usage{}
	copy.DuplicatedCount = 0
	copy.DuplicatedRequests = nil
	copy.DuplicatedOwners = nil
	if len(session.Events) > 0 {
		copy.Events = append([]model.Event(nil), session.Events...)
		for index := range copy.Events {
			copy.Events[index].RecordRef.Path = ""
			copy.Events[index].Subagent = nil
		}
	}
	if len(session.Subagents) > 0 {
		copy.Subagents = make([]*model.Session, 0, len(session.Subagents))
		for _, child := range session.Subagents {
			copy.Subagents = append(copy.Subagents, mirrorComparable(child))
		}
	}
	return &copy
}
