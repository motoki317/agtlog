package freehand

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/logfile"
	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

const DefaultHome = ".freehand"

var journalName = filepath.Join("log", "journal.jsonl")

const (
	metadataName = "session.json"
	taskName     = "task.md"
)

type Source struct {
	calculator cost.Calculator
	roots      []string
}

func NewSource(calculator cost.Calculator, roots []string) Source {
	return Source{calculator: calculator, roots: sourceinternal.NormalizeRoots(roots, nil)}
}

func Roots(home, override string, extra []string) []string {
	if override == "" {
		override = filepath.Join(home, DefaultHome)
	}
	roots := []string{filepath.Join(override, "sessions")}
	for _, dir := range extra {
		roots = append(roots, filepath.Join(dir, "sessions"))
	}
	return roots
}

func (s Source) Agent() model.AgentKind { return model.AgentFreeHand }

func (s Source) Roots() []string { return slices.Clone(s.roots) }

func (s Source) CacheFingerprint() string { return "freehand-7" }

func (s Source) Discover(ctx context.Context) ([]string, error) {
	var paths []string
	for _, root := range s.roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(root, entry.Name(), journalName)
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if info.Mode().IsRegular() {
				paths = append(paths, path)
			}
		}
	}
	slices.Sort(paths)
	return paths, nil
}

func (s Source) Reprice(session *model.Session) { s.calculator.ApplySession(session) }

func (s Source) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := openSession(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	metadata, err := readMetadata(root)
	if err != nil {
		return nil, err
	}
	session := &model.Session{
		ID: filepath.Base(root.Name()), Agent: s.Agent(), Path: path, CWD: metadata.CWD,
		Title: model.CleanTitle(metadata.Title),
	}
	session.ObserveTimestamp(metadata.createdAt())
	project := metadata.Project
	if project == "" {
		project = session.CWD
	}
	if project != "" {
		session.Project = filepath.Base(project)
	}

	if session.Title == "" {
		task, err := readFile(root, taskName)
		if err != nil {
			return nil, err
		}
		session.Title = model.CleanTitle(userText(string(task)))
	}

	usageIndexes := make(map[string]int)
	var promptSeen bool
	size, err := readJournal(ctx, root, 0, func(rec journalRecord, line []byte, offset, _ int64) {
		var unix int64
		if stamp := rec.timestamp(); !stamp.IsZero() {
			session.ObserveTimestamp(stamp)
			unix = stamp.Unix()
		}
		session.HasError = session.HasError || rec.hasAPIError()
		switch rec.Kind {
		case "user":
			if !rec.ContextOnly {
				session.Messages++
				if !promptSeen && session.Title == "" {
					session.Title = model.CleanTitle(userText(rec.Text))
				}
				promptSeen = true
			}
		case "assistant":
			session.Messages++
		case "tool_call":
			session.ToolCalls++
		case "model_call":
			usage := rec.usage()
			session.Requests = append(session.Requests, model.RequestUsage{
				MessageID: modelCallID(line), Offset: offset, Usage: usage, Unix: unix,
			})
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

func (s Source) FingerprintContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := openSession(path)
	if err != nil {
		return "", err
	}
	defer root.Close()

	journal, err := logfile.StatRegular(root, journalName)
	if err != nil {
		return "", err
	}
	fingerprint := fileFingerprint(journal)
	for _, name := range []string{metadataName, taskName} {
		info, err := logfile.StatRegular(root, name)
		switch {
		case errors.Is(err, os.ErrNotExist):
			fingerprint += ":missing"
		case err != nil:
			return "", err
		default:
			fingerprint += ":" + fileFingerprint(info)
		}
	}
	return fingerprint, nil
}

func fileFingerprint(info fs.FileInfo) string {
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

func openSession(path string) (*os.Root, error) {
	sessionDir := filepath.Dir(filepath.Dir(path))
	if filepath.Clean(path) != filepath.Join(sessionDir, journalName) {
		return nil, fmt.Errorf("not a FreeHand journal: %s", path)
	}
	sessions, err := os.OpenRoot(filepath.Dir(sessionDir))
	if err != nil {
		return nil, err
	}
	defer sessions.Close()
	return sessions.OpenRoot(filepath.Base(sessionDir))
}

func readJournal(ctx context.Context, root *os.Root, size int64, visit func(journalRecord, []byte, int64, int64)) (int64, error) {
	file, info, err := logfile.OpenRegular(root, journalName)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if size == 0 || size > info.Size() {
		size = info.Size()
	}
	err = jsonl.ForEachContextWithOffset(ctx, io.LimitReader(file, size), func(line []byte, offset, length int64) {
		var rec journalRecord
		if jsonl.Unmarshal(line, &rec) == nil && rec.Kind != "" {
			visit(rec, line, offset, length)
		}
	})
	return size, err
}

type sessionMetadata struct {
	CWD     string `json:"cwd"`
	Project string `json:"project"`
	Title   string `json:"title"`
	Created string `json:"created"`
}

func readMetadata(root *os.Root) (sessionMetadata, error) {
	data, err := readFile(root, metadataName)
	if err != nil {
		return sessionMetadata{}, err
	}
	var meta sessionMetadata
	if err := jsonl.Unmarshal(data, &meta); err != nil {
		return sessionMetadata{}, nil
	}
	return meta, nil
}

// readFile returns nil for a missing file.
func readFile(root *os.Root, name string) ([]byte, error) {
	file, info, err := logfile.OpenRegular(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info.Size() > jsonl.MaxLineBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, jsonl.MaxLineBytes)
	}
	return io.ReadAll(io.LimitReader(file, info.Size()))
}

func (meta sessionMetadata) createdAt() time.Time {
	if stamp, err := time.Parse(time.RFC3339Nano, meta.Created); err == nil {
		return stamp.UTC()
	}
	stamp, _ := time.Parse("2006-01-02T15:04:05-0700", meta.Created)
	return stamp.UTC()
}
