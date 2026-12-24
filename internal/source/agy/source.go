package agy

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

const DefaultHome = ".gemini/antigravity-cli"

var (
	transcriptName      = filepath.Join(".system_generated", "logs", "transcript_full.jsonl")
	shortTranscriptName = filepath.Join(".system_generated", "logs", "transcript.jsonl")
)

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

// VisitLogs goes straight to the transcripts, because a conversation has many
// other files. The short transcript counts too, because the title and the
// sidecars can change after the last write to the full one.
func (s Source) VisitLogs(ctx context.Context, visit func(string, fs.FileInfo)) error {
	return sourceinternal.VisitSessionLogs(ctx, []string{transcriptName, shortTranscriptName}, s.roots, visit)
}

func (s Source) CacheFingerprint() string { return "agy-5" }

func (s Source) Reprice(session *model.Session) { s.calculator.ApplySessionAgy(session) }

func (s Source) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	return s.ParseWithDiagnosticsContext(ctx, path, func(string, error) {})
}

func (s Source) ParseWithDiagnosticsContext(ctx context.Context, path string, report func(string, error)) (*model.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conversation, err := locateConversation(path)
	if err != nil {
		return nil, err
	}
	forest, err := s.forest(ctx, conversation.brain())
	if err != nil {
		return nil, err
	}
	session, err := s.parseTree(ctx, conversation, forest, forest.parents[conversation.id()], report)
	if err != nil {
		return nil, err
	}
	s.Reprice(session)
	return session, nil
}

func (s Source) parseNode(ctx context.Context, conversation conversationPath, claim subagentClaim) (*model.Session, map[int]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root, err := conversation.open()
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	id := conversation.id()
	session := &model.Session{ID: id, Agent: s.Agent(), Path: conversation.path(), ParentID: claim.parent}
	if claim.parent == "" {
		session.Title, session.CWD, err = s.metadata.read(s.home(conversation), id)
		if err != nil {
			return nil, nil, err
		}
	} else {
		session.Title = model.CleanTitle(claim.sidecar.Descriptor.Role)
		if len(claim.sidecar.WorkspaceURIs) > 0 {
			session.CWD = workspacePath(claim.sidecar.WorkspaceURIs[0])
		}
	}
	if session.CWD != "" {
		session.Project = filepath.Base(session.CWD)
	}

	usageIndexes := make(map[string]int)
	var spawnCalls map[int]string
	var promptSeen bool
	size, err := readTranscript(ctx, root, 0, func(step transcriptStep, answered *toolCallRef, _ []byte, offset, _ int64) {
		var unix int64
		if stamp := step.timestamp(); !stamp.IsZero() {
			session.ObserveTimestamp(stamp)
			unix = stamp.Unix()
		}
		session.HasError = session.HasError || step.Type == errorMessage
		if claim.parent != "" && session.Title == "" {
			session.Title = model.CleanTitle(step.message())
		}
		switch step.Type {
		case userInput:
			session.Messages++
			if claim.parent == "" && !promptSeen && session.Title == "" {
				session.Title = model.CleanTitle(userRequest(step.Content))
			}
			promptSeen = true
		case plannerResponse:
			if step.Content != "" {
				session.Messages++
			}
			session.ToolCalls += len(step.ToolCalls)
			usage := step.usage()
			session.Requests = append(session.Requests, model.RequestUsage{Offset: offset, Usage: usage, Unix: unix})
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
		case genericResult:
			if answered != nil && answered.name == invokeSubagent {
				if spawnCalls == nil {
					spawnCalls = make(map[int]string)
				}
				if _, seen := spawnCalls[step.Index]; !seen {
					spawnCalls[step.Index] = toolCallID(answered.stepIndex, answered.position)
				}
			}
		}
	})
	if err != nil {
		return nil, nil, err
	}
	session.SourceSize = size
	return session, spawnCalls, nil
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

func (p conversationPath) id() string    { return filepath.Base(p.dir) }
func (p conversationPath) brain() string { return filepath.Dir(p.dir) }
func (p conversationPath) path() string  { return filepath.Join(p.dir, transcriptName) }

func (s Source) home(p conversationPath) string {
	brain := p.brain()
	if home, ok := s.homes[brain]; ok {
		return home
	}
	return filepath.Dir(brain)
}

func (p conversationPath) open() (*os.Root, error) {
	brain, err := os.OpenRoot(p.brain())
	if err != nil {
		return nil, err
	}
	defer brain.Close()
	return brain.OpenRoot(p.id())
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
