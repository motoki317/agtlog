package agy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/internal/logfile"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

const DefaultHome = ".gemini/antigravity-cli"

var transcriptName = filepath.Join(".system_generated", "logs", "transcript_full.jsonl")

type Source struct {
	calculator cost.Calculator
	roots      []string
	homes      map[string]string
	metadata   *metadataCache
}

func NewSource(calculator cost.Calculator, roots []string) Source {
	s := Source{calculator: calculator, homes: make(map[string]string), metadata: &metadataCache{}}
	s.roots = sourceinternal.NormalizeRoots(roots, func(configured, root string) {
		home := filepath.Dir(filepath.Clean(configured))
		if resolved, err := filepath.EvalSymlinks(home); err == nil {
			home = resolved
		}
		s.homes[root] = home
	})
	return s
}

func Roots(home, _ string, extra []string) []string {
	roots := []string{filepath.Join(home, DefaultHome, "brain")}
	for _, dir := range extra {
		roots = append(roots, filepath.Join(dir, "brain"))
	}
	return roots
}

func (s Source) Agent() model.AgentKind { return model.AgentAgy }

func (s Source) Roots() []string { return slices.Clone(s.roots) }

func (s Source) CacheFingerprint() string { return "agy-2" }

func (s Source) Discover(ctx context.Context) ([]string, error) {
	var paths []string
	for _, root := range s.roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := discoverRoot(ctx, root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	slices.Sort(paths)
	return paths, nil
}

func discoverRoot(ctx context.Context, root string) ([]string, error) {
	brain, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer brain.Close()

	entries, err := fs.ReadDir(brain.FS(), ".")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(root, entry.Name(), transcriptName)
		conversation, err := brain.OpenRoot(entry.Name())
		var info fs.FileInfo
		if err == nil {
			info, err = conversation.Lstat(transcriptName)
			conversation.Close()
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		// Let the registry report unreadable conversations beside readable ones.
		if err != nil || info.Mode().IsRegular() {
			paths = append(paths, candidate)
		}
	}
	return paths, nil
}

func (s Source) Reprice(session *model.Session) { s.calculator.ApplySessionAgy(session) }

func (s Source) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conversation, err := locateConversation(path)
	if err != nil {
		return nil, err
	}
	root, err := conversation.open()
	if err != nil {
		return nil, err
	}
	defer root.Close()

	id := filepath.Base(conversation.dir)
	title, cwd, err := s.metadata.read(s.home(conversation), id)
	if err != nil {
		return nil, err
	}
	session := &model.Session{ID: id, Agent: s.Agent(), Path: path, Title: title, CWD: cwd}
	if cwd != "" {
		session.Project = filepath.Base(cwd)
	}

	usageIndexes := make(map[string]int)
	var promptSeen bool
	size, err := readTranscript(ctx, root, 0, func(step transcriptStep, _ *toolCallRef, _ []byte, offset, _ int64) {
		if stamp := step.timestamp(); !stamp.IsZero() {
			session.ObserveTimestamp(stamp)
		}
		session.HasError = session.HasError || step.Type == errorMessage
		switch step.Type {
		case userInput:
			session.Messages++
			if !promptSeen && session.Title == "" {
				session.Title = model.CleanTitle(userRequest(step.Content))
			}
			promptSeen = true
		case plannerResponse:
			if step.Content != "" {
				session.Messages++
			}
			session.ToolCalls += len(step.ToolCalls)
			usage := step.usage()
			session.Requests = append(session.Requests, model.RequestUsage{Offset: offset, Usage: usage})
			index, ok := usageIndexes[usage.Model]
			if !ok {
				index = len(session.Usage)
				usageIndexes[usage.Model] = index
				session.Usage = append(session.Usage, model.Usage{})
				if usage.Model != "" {
					session.Models = append(session.Models, usage.Model)
				}
			}
			session.Usage[index] = session.Usage[index].Add(usage)
			session.Usage[index].Model = usage.Model
		}
	})
	if err != nil {
		return nil, err
	}
	session.SourceSize = size
	s.Reprice(session)
	return session, nil
}

func (s Source) AffectedPathContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if filepath.Ext(path) == ".jsonl" {
		for _, root := range s.roots {
			relative, err := filepath.Rel(root, path)
			if err != nil || !filepath.IsLocal(relative) {
				continue
			}
			if id, _, nested := strings.Cut(relative, string(filepath.Separator)); nested {
				return filepath.Join(root, id, transcriptName), nil
			}
		}
	}
	return path, nil
}

type conversationPath struct {
	dir string
}

func locateConversation(path string) (conversationPath, error) {
	dir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if filepath.Clean(path) != filepath.Join(dir, transcriptName) {
		return conversationPath{}, fmt.Errorf("not an agy transcript: %s", path)
	}
	return conversationPath{dir: dir}, nil
}

func (s Source) home(p conversationPath) string {
	brain := filepath.Dir(p.dir)
	if home, ok := s.homes[brain]; ok {
		return home
	}
	return filepath.Dir(brain)
}

func (p conversationPath) open() (*os.Root, error) {
	brain, err := os.OpenRoot(filepath.Dir(p.dir))
	if err != nil {
		return nil, err
	}
	defer brain.Close()
	return brain.OpenRoot(filepath.Base(p.dir))
}

func readTranscript(ctx context.Context, root *os.Root, size int64, visit func(transcriptStep, *toolCallRef, []byte, int64, int64)) (int64, error) {
	file, info, err := logfile.OpenRegularEntry(root, transcriptName)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if size == 0 || size > info.Size() {
		size = info.Size()
	}
	var unanswered []toolCallRef
	var callCount int
	err = jsonl.ForEachContextWithOffset(ctx, io.LimitReader(file, size), func(line []byte, offset, length int64) {
		var step transcriptStep
		if jsonl.Unmarshal(line, &step) != nil || step.Type == "" {
			return
		}
		var answered *toolCallRef
		switch step.Type {
		case plannerResponse:
			for index, call := range step.ToolCalls {
				unanswered = append(unanswered, toolCallRef{stepIndex: step.Index, position: index, ordinal: callCount, name: call.Name})
				callCount++
			}
		case genericResult:
			if len(unanswered) > 0 {
				answered = &unanswered[0]
				unanswered = unanswered[1:]
			}
		}
		visit(step, answered, line, offset, length)
	})
	return size, err
}
