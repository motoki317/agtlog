package agy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/scanner"

	"github.com/motoki317/agtlog/internal/model"
	"github.com/motoki317/agtlog/internal/source/internal/logfile"
	"github.com/motoki317/agtlog/internal/source/jsonl"
)

var (
	conversationMetadataName = filepath.Join("cache", "conversation_metadata.json")
	lastConversationsName    = filepath.Join("cache", "last_conversations.json")
)

type conversationMetadata struct {
	Conversations map[string]struct {
		Summary struct {
			Title         string
			WorkspaceURIs []string
		}
	}
}

type metadataCache struct {
	conversations jsonMemo[conversationMetadata]
	workspaces    jsonMemo[map[string]string]
}

func (m *metadataCache) read(home, id string) (title, cwd string, err error) {
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", "", err
	}
	defer root.Close()

	title, err = readAnnotation(root, annotationName(id))
	if err != nil {
		return "", "", err
	}
	summaryTitle, workspaceURI, err := m.summary(root, id)
	if err != nil {
		return "", "", err
	}
	if title == "" {
		title = model.CleanTitle(summaryTitle)
	}
	cwd = workspacePath(workspaceURI)
	if cwd == "" {
		cwd, err = m.recentWorkspace(root, id)
		if err != nil {
			return "", "", err
		}
	}
	return title, cwd, nil
}

func (m *metadataCache) summary(root *os.Root, id string) (title, workspaceURI string, err error) {
	metadata, err := m.conversations.load(root, conversationMetadataName, decodeJSON[conversationMetadata])
	if err != nil {
		return "", "", err
	}
	summary := metadata.Conversations[id].Summary
	if len(summary.WorkspaceURIs) > 0 {
		workspaceURI = summary.WorkspaceURIs[0]
	}
	return summary.Title, workspaceURI, nil
}

func (m *metadataCache) recentWorkspace(root *os.Root, id string) (string, error) {
	workspaces, err := m.workspaces.load(root, lastConversationsName, decodeWorkspaces)
	return workspaces[id], err
}

func annotationName(id string) string { return filepath.Join("annotations", id+".pbtxt") }

func readAnnotation(root *os.Root, name string) (string, error) {
	file, info, err := logfile.OpenRegular(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	if info.Size() > jsonl.MaxLineBytes {
		return "", nil
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()))
	if err != nil {
		return "", err
	}
	return model.CleanTitle(annotationTitle(string(data))), nil
}

func annotationTitle(input string) string {
	var scan scanner.Scanner
	scan.Init(strings.NewReader(input))
	scan.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanChars
	scan.Error = func(*scanner.Scanner, string) {}

	depth := 0
	for token := scan.Scan(); token != scanner.EOF; token = scan.Scan() {
		switch token {
		case '{', '<', '[':
			depth++
		case '}', '>', ']':
			depth--
		case '#':
			for scan.Peek() != '\n' && scan.Peek() != scanner.EOF {
				scan.Next()
			}
		case scanner.Ident:
			if depth == 0 && scan.TokenText() == "title" && scan.Scan() == ':' {
				return readQuotedTitle(&scan)
			}
		}
	}
	return ""
}

func readQuotedTitle(scan *scanner.Scanner) string {
	var title strings.Builder
	for token := scan.Scan(); token == scanner.String || token == scanner.Char; token = scan.Scan() {
		literal := scan.TokenText()
		quote := literal[0]
		if len(literal) < 2 || literal[len(literal)-1] != quote {
			return ""
		}
		for rest := literal[1 : len(literal)-1]; rest != ""; {
			value, multibyte, tail, err := strconv.UnquoteChar(rest, quote)
			if err != nil {
				return ""
			}
			if multibyte {
				title.WriteRune(value)
			} else {
				title.WriteByte(byte(value))
			}
			rest = tail
		}
	}
	return title.String()
}

func workspacePath(value string) string {
	if !strings.Contains(value, "://") {
		return filepath.FromSlash(value)
	}
	uri, err := url.Parse(value)
	if err != nil || uri.Scheme != "file" || uri.Path == "" {
		return ""
	}
	if uri.Host != "" && !strings.EqualFold(uri.Host, "localhost") {
		return filepath.FromSlash("//" + uri.Host + uri.Path)
	}
	path := filepath.FromSlash(uri.Path)
	if drivePath := filepath.FromSlash(strings.TrimPrefix(uri.Path, "/")); filepath.VolumeName(drivePath) != "" {
		return drivePath
	}
	return path
}

func decodeJSON[T any](data []byte) (T, error) {
	var value T
	err := json.Unmarshal(data, &value)
	return value, err
}

func decodeWorkspaces(data []byte) (map[string]string, error) {
	last, err := decodeJSON[map[string]string](data)
	if err != nil {
		return nil, err
	}
	workspaces := make(map[string]string, len(last))
	for workspace, id := range last {
		path := workspacePath(workspace)
		if previous := workspaces[id]; path != "" && (previous == "" || path < previous) {
			workspaces[id] = path
		}
	}
	return workspaces, nil
}

type fileVersion struct {
	mtime int64
	size  int64
}

func versionOf(info fs.FileInfo) fileVersion {
	return fileVersion{mtime: info.ModTime().UnixNano(), size: info.Size()}
}

type jsonSnapshot[T any] struct {
	good     *fileVersion
	rejected *fileVersion
	value    T
}

func (snapshot jsonSnapshot[T]) matches(version fileVersion) bool {
	return (snapshot.good != nil && *snapshot.good == version) ||
		(snapshot.rejected != nil && *snapshot.rejected == version)
}

type jsonMemo[T any] struct {
	mu    sync.Mutex
	files map[string]jsonSnapshot[T]
}

func (memo *jsonMemo[T]) load(root *os.Root, name string, decode func([]byte) (T, error)) (T, error) {
	memo.mu.Lock()
	defer memo.mu.Unlock()

	var empty T
	info, err := logfile.StatRegular(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	path := filepath.Join(root.Name(), name)
	snapshot := memo.files[path]
	if snapshot.matches(versionOf(info)) {
		return snapshot.value, nil
	}
	file, info, err := logfile.OpenRegular(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	defer file.Close()

	version := versionOf(info)
	if snapshot.matches(version) {
		return snapshot.value, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, version.size))
	if err != nil {
		return empty, err
	}
	after, err := file.Stat()
	if err != nil {
		return empty, err
	}
	if versionOf(after) != version || int64(len(data)) != version.size {
		return snapshot.value, nil
	}
	value, err := decode(data)
	if err != nil {
		snapshot.rejected = &version
	} else {
		snapshot = jsonSnapshot[T]{good: &version, value: value}
	}
	if memo.files == nil {
		memo.files = make(map[string]jsonSnapshot[T])
	}
	memo.files[path] = snapshot
	return snapshot.value, nil
}

func (s Source) FingerprintContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	conversation, err := locateConversation(path)
	if err != nil {
		return "", err
	}
	forest, err := s.forest(ctx, conversation.brain())
	if err != nil {
		return "", err
	}
	fingerprint := sha256.New()
	if err := fingerprintTree(ctx, fingerprint, conversation, forest); err != nil {
		return "", err
	}
	if claim, claimed := forest.parents[conversation.id()]; claimed {
		fmt.Fprintf(fingerprint, "parent:%q\n", claim.parent)
		fingerprintSidecar(fingerprint, claim.stamp)
		return fmt.Sprintf("%x", fingerprint.Sum(nil)), nil
	}

	home, err := os.OpenRoot(s.home(conversation))
	if err != nil {
		return "", err
	}
	defer home.Close()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := annotationName(conversation.id())
	info, err := logfile.StatRegular(home, name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		fmt.Fprintf(fingerprint, "%q:missing\n", name)
	case err != nil:
		return "", err
	default:
		version := versionOf(info)
		fmt.Fprintf(fingerprint, "%q:%d:%d\n", name, version.mtime, version.size)
	}
	title, workspaceURI, err := s.metadata.summary(home, conversation.id())
	if err != nil {
		return "", err
	}
	recentWorkspace, err := s.metadata.recentWorkspace(home, conversation.id())
	if err != nil {
		return "", err
	}
	fmt.Fprintf(fingerprint, "%q:%q:%q\n", title, workspaceURI, recentWorkspace)
	return fmt.Sprintf("%x", fingerprint.Sum(nil)), nil
}

func fingerprintTree(ctx context.Context, fingerprint io.Writer, conversation conversationPath, forest *claimForest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := conversation.open()
	if err != nil {
		return err
	}
	info, err := logfile.StatRegularEntry(root, transcriptName)
	root.Close()
	if err != nil {
		return err
	}
	version := versionOf(info)
	fmt.Fprintf(fingerprint, "transcript:%q:%d:%d:%d\n", conversation.id(), version.mtime, version.size, info.Mode())
	node := forest.nodes[conversation.id()]
	if node == nil {
		return nil
	}
	for _, stamp := range node.sidecars {
		fingerprintSidecar(fingerprint, stamp)
	}
	for _, edge := range node.children {
		child := conversationPath{dir: filepath.Join(conversation.brain(), edge.child)}
		if err := fingerprintTree(ctx, fingerprint, child, forest); err != nil {
			return err
		}
	}
	return nil
}

func fingerprintSidecar(fingerprint io.Writer, stamp sidecarStamp) {
	fmt.Fprintf(fingerprint, "sidecar:%q:%d:%d:%x\n", stamp.name, stamp.version.mtime, stamp.version.size, stamp.digest)
}
