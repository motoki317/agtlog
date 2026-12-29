package pi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

const DefaultHome = ".pi/agent"

type Source struct {
	calculator cost.Calculator
	roots      []string
	flat       string
}

func NewSource(calculator cost.Calculator, roots []string, flat string) Source {
	if flat != "" {
		roots = append([]string{flat}, roots...)
	}
	roots = sourceinternal.NormalizeRoots(roots, nil)
	if flat != "" {
		flat = roots[0]
	}
	return Source{calculator: calculator, roots: roots, flat: flat}
}

func (s Source) Agent() model.AgentKind         { return model.AgentPi }
func (s Source) Roots() []string                { return slices.Clone(s.roots) }
func (s Source) CacheFingerprint() string       { return "pi-1" }
func (s Source) Reprice(session *model.Session) { s.calculator.ApplySession(session) }

func (s Source) FingerprintContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size()), nil
}

func (s Source) Discover(ctx context.Context) ([]model.Log, error) {
	return sourceinternal.JSONLLogs(ctx, s.roots, s.skip, nil)
}

func (s Source) VisitLogs(ctx context.Context, visit func(model.Log)) error {
	return sourceinternal.WalkJSONL(ctx, s.roots, s.skip, visit)
}

func (s Source) skip(root, path string) bool {
	// Deeper logs can contain work that extensions already charged to the parent.
	return root == s.flat || filepath.Dir(path) != root
}

func (s Source) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	session, err := s.read(ctx, path, nil)
	if session != nil {
		s.Reprice(session)
	}
	return session, err
}

func (s Source) LoadNodeEvents(ctx context.Context, session *model.Session) error {
	parsed, err := s.read(ctx, session.PhysicalPath(), session)
	if err != nil {
		return err
	}
	// Search loads a file once, but show can start at any inline node. Keep
	// the original graph so that ownership and CLI refs still point into it.
	nodes := make(map[string]*model.Session)
	for node := range session.Tree() {
		nodes[node.InlineName()] = node
	}
	for node := range parsed.Tree() {
		dst := nodes[node.InlineName()]
		if dst == nil {
			continue
		}
		dst.Events = node.Events
		for i := range dst.Events {
			e := &dst.Events[i]
			if e.Subagent != nil {
				e.Subagent = nodes[e.Subagent.InlineName()]
			}
		}
	}
	return nil
}

func (s Source) read(ctx context.Context, path string, snapshot *model.Session) (*model.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, info, err := logfile.OpenRegularPathEntry(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	size := info.Size()
	if snapshot != nil {
		size = snapshot.SourceSize
	}
	// Pi rewrites older sessions in place. Even a growing file need not
	// start with the bytes that supplied the summary.
	hash := sha256.New()
	reader := io.TeeReader(io.LimitReader(file, size), hash)
	p := parser{Session: &model.Session{Agent: s.Agent(), Path: path}, calculator: s.calculator, detail: snapshot != nil}
	first := true
	var headerErr error
	err = jsonl.ForEachContextWithOffset(ctx, reader, func(line []byte, offset, _ int64) {
		if first {
			if !json.Valid(line) {
				return
			}
			first = false
			headerErr = p.header(line)
		} else if p.ID != "" {
			p.entry(line, offset)
		}
	})
	if err != nil {
		return nil, err
	}
	digest := [sha256.Size]byte(hash.Sum(nil))
	if snapshot != nil {
		if p.ID == "" || snapshot.SourceDigest != digest {
			return nil, source.ErrRecordChanged
		}
	} else {
		if p.ID == "" {
			return nil, headerErr
		}
		for n := range p.Tree() {
			n.SourceSize, n.SourceDigest = size, digest
		}
	}
	return p.Session, nil
}
