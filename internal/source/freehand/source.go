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
	"syscall"
	"time"

	"github.com/motoki317/agtlog/internal/cost"
	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

const DefaultHome = ".freehand"

var journalName = filepath.Join("log", "journal.jsonl")

const metadataName = "session.json"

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

func (s Source) CacheFingerprint() string { return "freehand-5" }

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

	usageIndexes := make(map[string]int)
	var promptSeen bool
	size, err := readJournal(ctx, root, 0, func(rec journalRecord, line []byte, offset, _ int64) {
		if stamp := rec.timestamp(); !stamp.IsZero() {
			session.ObserveTimestamp(stamp)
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
				MessageID: modelCallID(line), Offset: offset, Usage: usage,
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

	journal, err := regularInfo(root, journalName)
	if err != nil {
		return "", err
	}
	fingerprint := fileFingerprint(journal)
	metadata, err := regularInfo(root, metadataName)
	if errors.Is(err, os.ErrNotExist) {
		return fingerprint + ":missing", nil
	}
	if err != nil {
		return "", err
	}
	return fingerprint + ":" + fileFingerprint(metadata), nil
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

func regularInfo(root *os.Root, name string) (fs.FileInfo, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	return info, nil
}

func openRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	before, err := regularInfo(root, name)
	if err != nil {
		return nil, nil, err
	}
	// A swap to a pipe between Stat and Open must not block detail loading.
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		file.Close()
		return nil, nil, fmt.Errorf("%s changed while opening", name)
	}
	return file, opened, nil
}

func readJournal(ctx context.Context, root *os.Root, size int64, visit func(journalRecord, []byte, int64, int64)) (int64, error) {
	file, info, err := openRegular(root, journalName)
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
	file, info, err := openRegular(root, metadataName)
	if errors.Is(err, os.ErrNotExist) {
		return sessionMetadata{}, nil
	}
	if err != nil {
		return sessionMetadata{}, err
	}
	defer file.Close()
	if info.Size() > jsonl.MaxLineBytes {
		return sessionMetadata{}, fmt.Errorf("%s exceeds %d bytes", metadataName, jsonl.MaxLineBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()))
	if err != nil {
		return sessionMetadata{}, err
	}
	var meta sessionMetadata
	if err := jsonl.Unmarshal(data, &meta); err != nil {
		return sessionMetadata{}, nil
	}
	return meta, nil
}

func (meta sessionMetadata) createdAt() time.Time {
	if stamp, err := time.Parse(time.RFC3339Nano, meta.Created); err == nil {
		return stamp.UTC()
	}
	stamp, _ := time.Parse("2006-01-02T15:04:05-0700", meta.Created)
	return stamp.UTC()
}
