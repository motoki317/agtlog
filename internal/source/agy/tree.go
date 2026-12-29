package agy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

var sidecarDir = filepath.Join(".system_generated", "subagents")

type subagentSidecar struct {
	ConversationID string `json:"conversationId"`
	Descriptor     struct {
		Role string `json:"role"`
	} `json:"subagentDescriptor"`
	SpawnStepIndex *int     `json:"spawnStepIndex"`
	WorkspaceURIs  []string `json:"workspaceUris"`
}

type subagentClaim struct {
	parent, child string
	sidecar       subagentSidecar
	stamp         sidecarStamp
}

type sidecarStamp struct {
	name    string
	version fileVersion
	digest  [sha256.Size]byte
}

type conversationNode struct {
	children []subagentClaim
	sidecars []sidecarStamp
}

type claimForest struct {
	candidates []model.Log
	nodes      map[string]*conversationNode
	parents    map[string]subagentClaim
}

type forestSnapshotKey struct{ source *metadataCache }

type forestSnapshot map[string]func() (*claimForest, error)

func (s Source) PrepareDiscoveryContext(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := forestSnapshotKey{s.metadata}
	if _, ok := ctx.Value(key).(forestSnapshot); ok {
		return ctx, nil
	}
	snapshot := make(forestSnapshot, len(s.roots))
	for _, brain := range s.roots {
		snapshot[brain] = sync.OnceValues(func() (*claimForest, error) {
			return readForest(ctx, brain)
		})
	}
	return context.WithValue(ctx, key, snapshot), nil
}

func (s Source) forest(ctx context.Context, brain string) (*claimForest, error) {
	if snapshot, ok := ctx.Value(forestSnapshotKey{s.metadata}).(forestSnapshot); ok {
		if load := snapshot[brain]; load != nil {
			return load()
		}
	}
	return readForest(ctx, brain)
}

func (s Source) Discover(ctx context.Context) ([]model.Log, error) {
	ctx, err := s.PrepareDiscoveryContext(ctx)
	if err != nil {
		return nil, err
	}
	var logs []model.Log
	var failures []error
	for _, brain := range s.roots {
		forest, err := s.forest(ctx, brain)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, log := range forest.candidates {
			id := log.Path
			if _, claimed := forest.parents[id]; !claimed || forest.nodes[id] == nil {
				log.Path = filepath.Join(brain, id, transcriptName)
				logs = append(logs, log)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return sourceinternal.SortLogs(logs), errors.Join(failures...)
}

func (s Source) AffectedPathContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	for _, brain := range s.roots {
		relative, err := filepath.Rel(brain, path)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		id, _, nested := strings.Cut(relative, string(filepath.Separator))
		if !nested {
			continue
		}
		forest, err := s.forest(ctx, brain)
		if err != nil {
			return "", err
		}
		return filepath.Join(brain, forest.rootID(id), transcriptName), nil
	}
	return path, nil
}

func (forest *claimForest) rootID(id string) string {
	for {
		claim, ok := forest.parents[id]
		if !ok {
			return id
		}
		id = claim.parent
	}
}

func readForest(ctx context.Context, brain string) (*claimForest, error) {
	forest := &claimForest{
		nodes:   make(map[string]*conversationNode),
		parents: make(map[string]subagentClaim),
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(brain)
	if errors.Is(err, os.ErrNotExist) {
		return forest, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var claims []subagentClaim
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		conversation, err := root.OpenRoot(id)
		if err != nil {
			// Let the registry report unreadable conversations beside readable ones.
			if !errors.Is(err, os.ErrNotExist) {
				forest.candidates = append(forest.candidates, model.Log{Path: id})
			}
			continue
		}
		info, err := conversation.Lstat(transcriptName)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			forest.candidates = append(forest.candidates, model.Log{Path: id})
		case info.Mode().IsRegular():
			found, stamps := readClaims(ctx, conversation, id)
			forest.candidates = append(forest.candidates, sourceinternal.FileLog(id, info))
			forest.nodes[id] = &conversationNode{sidecars: stamps}
			claims = append(claims, found...)
		}
		conversation.Close()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	forest.linkClaims(claims)
	return forest, nil
}

func readClaims(ctx context.Context, root *os.Root, parent string) ([]subagentClaim, []sidecarStamp) {
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(sidecarDir))
	if err != nil {
		return nil, nil
	}
	var claims []subagentClaim
	var stamps []sidecarStamp
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		child, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || child == "" || !entry.Type().IsRegular() {
			continue
		}
		sidecar, stamp := readSidecar(root, entry.Name())
		stamps = append(stamps, stamp)
		if sidecar != nil && (sidecar.ConversationID == "" || sidecar.ConversationID == child) {
			claims = append(claims, subagentClaim{parent: parent, child: child, sidecar: *sidecar, stamp: stamp})
		}
	}
	return claims, stamps
}

func readSidecar(root *os.Root, name string) (*subagentSidecar, sidecarStamp) {
	stamp := sidecarStamp{name: name}
	file, info, err := logfile.OpenRegularEntry(root, filepath.Join(sidecarDir, name))
	if err != nil {
		return nil, stamp
	}
	defer file.Close()
	stamp.version = versionOf(info)
	if stamp.version.size > jsonl.MaxLineBytes {
		return nil, stamp
	}
	data, err := io.ReadAll(io.LimitReader(file, stamp.version.size))
	if err != nil || int64(len(data)) != stamp.version.size {
		return nil, stamp
	}
	after, err := file.Stat()
	if err != nil || versionOf(after) != stamp.version {
		return nil, stamp
	}
	stamp.digest = sha256.Sum256(data)
	var sidecar *subagentSidecar
	if json.Unmarshal(data, &sidecar) != nil {
		return nil, stamp
	}
	return sidecar, stamp
}

func (forest *claimForest) linkClaims(claims []subagentClaim) {
	// ReadDir supplies parent and filename order. Keep the first claim that
	// gives a child one owner and does not join a conversation to its own tree.
	for _, claim := range claims {
		if _, claimed := forest.parents[claim.child]; claimed || forest.rootID(claim.parent) == claim.child {
			continue
		}
		forest.parents[claim.child] = claim
		// Retain the owner of a missing transcript so a removal can refresh it.
		if forest.nodes[claim.child] != nil {
			node := forest.nodes[claim.parent]
			node.children = append(node.children, claim)
		}
	}
}

func (s Source) parseTree(ctx context.Context, conversation conversationPath, forest *claimForest, claim subagentClaim, report func(string, error)) (*model.Session, error) {
	session, spawnCalls, err := s.parseNode(ctx, conversation, claim)
	if err != nil {
		return nil, err
	}
	if node := forest.nodes[conversation.id()]; node != nil {
		for _, edge := range node.children {
			childPath := conversationPath{dir: filepath.Join(conversation.brain(), edge.child)}
			child, err := s.parseTree(ctx, childPath, forest, edge, report)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				report(childPath.path(), err)
				continue
			}
			if step := edge.sidecar.SpawnStepIndex; step != nil {
				child.SpawnCallID = spawnCalls[*step]
			}
			session.Subagents = append(session.Subagents, child)
		}
	}
	return session, nil
}
