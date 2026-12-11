package source

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	jsoniter "github.com/json-iterator/go"
	"github.com/motoki317/agtlog/internal/model"
)

var cacheJSON = jsoniter.ConfigCompatibleWithStandardLibrary

type cacheEntry struct {
	Version     int               `json:"version"`
	Agent       model.AgentKind   `json:"agent"`
	Fingerprint string            `json:"fingerprint"`
	Session     *model.Session    `json:"session"`
	Diagnostics []cacheDiagnostic `json:"diagnostics"`
}

type cacheDiagnostic struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

type partEntry struct {
	Version int             `json:"version"`
	Agent   model.AgentKind `json:"agent"`
	Path    string          `json:"path"`
	Data    json.RawMessage `json:"data"`
}

const partCacheVersion = 1

// cacheVersion covers the cacheEntry envelope. A change to what a parser stores
// in the Session payload bumps that adapter's CacheFingerprint instead. See
// docs/ADR/20260815-summary-cache-repricing.md.
const cacheVersion = 4

const maxSummaryCacheBytes = 64 << 20

const (
	cacheNamespaceBytes       = 16
	cacheTempDirName          = ".tmp"
	maxCacheTempSweepEntries  = 4096
	maxCacheTempSweepRemovals = 128
	staleCacheTempAge         = 24 * time.Hour
)

type fingerprinter interface {
	Fingerprint(string) (string, error)
}

type contextFingerprinter interface {
	FingerprintContext(context.Context, string) (string, error)
}

func loadCacheDataFromRootContext(ctx context.Context, root *os.Root, adapter Source, entryPath string) ([]byte, bool) {
	if ctx.Err() != nil || root == nil {
		return nil, false
	}
	namespace, ok := cacheNamespace(adapter)
	if !ok {
		return nil, false
	}
	info, err := root.Lstat(namespace)
	if err != nil {
		return nil, false
	}
	namespaceRoot, opened := openCacheDirectory(root, namespace, info)
	if !opened {
		return nil, false
	}
	defer func() { _ = namespaceRoot.Close() }()
	info, err = namespaceRoot.Lstat(entryPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxSummaryCacheBytes {
		return nil, false
	}
	data, err := readRootFileContext(ctx, namespaceRoot, entryPath, info.Size())
	return data, err == nil
}

func loadCachedFromRootContext(ctx context.Context, root *os.Root, adapter Source, path, fingerprint string) (*model.Session, []DiscoveryDiagnostic, bool) {
	data, ok := loadCacheDataFromRootContext(ctx, root, adapter, cacheEntryName(adapter, path))
	if !ok {
		return nil, nil, false
	}
	var entry cacheEntry
	decoder := cacheJSON.NewDecoder(&contextReader{ctx: ctx, reader: bytes.NewReader(data)})
	if decoder.Decode(&entry) != nil || decoder.Decode(&struct{}{}) != io.EOF || entry.Version != cacheVersion || entry.Agent != adapter.Agent() || entry.Fingerprint != fingerprint || entry.Session == nil || entry.Session.Path != path {
		return nil, nil, false
	}
	if !validCachedSessionTree(ctx, entry.Session) {
		return nil, nil, false
	}
	diagnostics := make([]DiscoveryDiagnostic, 0, len(entry.Diagnostics))
	for _, diagnostic := range entry.Diagnostics {
		if ctx.Err() != nil {
			return nil, nil, false
		}
		diagnostics = append(diagnostics, DiscoveryDiagnostic{Agent: adapter.Agent(), Path: diagnostic.Path, Err: errors.New(diagnostic.Message)})
	}
	return entry.Session, diagnostics, true
}

func validCachedSessionTree(ctx context.Context, session *model.Session) bool {
	if ctx.Err() != nil || session == nil {
		return false
	}
	for _, child := range session.Subagents {
		if !validCachedSessionTree(ctx, child) {
			return false
		}
	}
	return true
}

func loadPartFromRootContext(ctx context.Context, root *os.Root, adapter Source, path string) ([]byte, bool) {
	data, ok := loadCacheDataFromRootContext(ctx, root, adapter, partEntryName(adapter, path))
	if !ok {
		return nil, false
	}
	var entry partEntry
	decoder := cacheJSON.NewDecoder(&contextReader{ctx: ctx, reader: bytes.NewReader(data)})
	if decoder.Decode(&entry) != nil || decoder.Decode(&struct{}{}) != io.EOF || entry.Version != partCacheVersion || entry.Agent != adapter.Agent() || entry.Path != path || len(entry.Data) == 0 {
		return nil, false
	}
	return entry.Data, true
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(buffer) > 128<<10 {
		buffer = buffer[:128<<10]
	}
	return r.reader.Read(buffer)
}

func readRootFileContext(ctx context.Context, root *os.Root, path string, size int64) ([]byte, error) {
	file, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data := make([]byte, 0, min(size, maxSummaryCacheBytes))
	buffer := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		read, readErr := file.Read(buffer)
		if len(data)+read > maxSummaryCacheBytes {
			return nil, errors.New("cache entry exceeds size limit")
		}
		data = append(data, buffer[:read]...)
		if errors.Is(readErr, io.EOF) {
			return data, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

func storeCachedToRootContext(ctx context.Context, root *os.Root, adapter Source, path, fingerprint string, session *model.Session, diagnostics []DiscoveryDiagnostic) {
	if ctx.Err() != nil || root == nil {
		return
	}
	cachedDiagnostics := make([]cacheDiagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		if ctx.Err() != nil {
			return
		}
		cachedDiagnostics = append(cachedDiagnostics, cacheDiagnostic{Path: diagnostic.Path, Message: diagnostic.Err.Error()})
	}
	data, err := json.Marshal(cacheEntry{Version: cacheVersion, Agent: adapter.Agent(), Fingerprint: fingerprint, Session: session, Diagnostics: cachedDiagnostics})
	if err != nil {
		return
	}
	storeCacheDataToRootContext(ctx, root, adapter, cacheEntryName(adapter, path), data)
}

func storePartToRootContext(ctx context.Context, root *os.Root, adapter Source, path string, payload []byte) {
	if ctx.Err() != nil || root == nil || len(payload) > maxSummaryCacheBytes {
		return
	}
	data, err := json.Marshal(partEntry{Version: partCacheVersion, Agent: adapter.Agent(), Path: path, Data: payload})
	if err != nil {
		return
	}
	storeCacheDataToRootContext(ctx, root, adapter, partEntryName(adapter, path), data)
}

func storeCacheDataToRootContext(ctx context.Context, root *os.Root, adapter Source, entryPath string, data []byte) {
	if ctx.Err() != nil || root == nil || len(data) > maxSummaryCacheBytes {
		return
	}
	namespace, ok := cacheNamespace(adapter)
	if !ok {
		return
	}
	if !ensureCacheDirectory(root, namespace) {
		return
	}
	namespaceInfo, err := root.Lstat(namespace)
	if err != nil {
		return
	}
	namespaceRoot, ok := openCacheDirectory(root, namespace, namespaceInfo)
	if !ok {
		return
	}
	defer func() { _ = namespaceRoot.Close() }()
	if !ensureCacheDirectory(namespaceRoot, cacheTempDirName) {
		return
	}
	if ctx.Err() != nil {
		return
	}
	temporary, temporaryPath, err := createCacheTemp(namespaceRoot)
	if err != nil {
		return
	}
	defer func() { _ = namespaceRoot.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return
	}
	if err := writeFileContext(ctx, temporary, data); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Close(); err != nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	_ = namespaceRoot.Rename(temporaryPath, entryPath)
}

func writeFileContext(ctx context.Context, file io.Writer, data []byte) error {
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := data
		if len(chunk) > 128<<10 {
			chunk = chunk[:128<<10]
		}
		written, err := file.Write(chunk)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func ensureCacheDirectory(root *os.Root, path string) bool {
	if err := root.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		return false
	}
	info, err := root.Lstat(path)
	return err == nil && cacheDirectorySafe(info)
}

func cacheDirectorySafe(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir() && info.Mode().Perm()&0o022 == 0
}

func openCacheDirectory(root *os.Root, path string, expected os.FileInfo) (*os.Root, bool) {
	if !cacheDirectorySafe(expected) {
		return nil, false
	}
	opened, err := root.OpenRoot(path)
	if err != nil {
		return nil, false
	}
	actual, err := opened.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		_ = opened.Close()
		return nil, false
	}
	return opened, true
}

func createCacheTemp(root *os.Root) (*os.File, string, error) {
	for range 100 {
		path := filepath.Join(cacheTempDirName, "summary-"+rand.Text()+".tmp")
		file, err := root.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		return file, path, err
	}
	return nil, "", errors.New("could not allocate cache temporary file")
}

func (r *Registry) openCacheRoot() (*os.Root, bool) {
	if r.options.CacheDir == "" {
		return nil, false
	}
	root, err := os.OpenRoot(r.options.CacheDir)
	if err != nil {
		return nil, false
	}
	if !r.cacheDirSafe() {
		_ = root.Close()
		return nil, false
	}
	openedInfo, openedErr := root.Stat(".")
	pathInfo, pathErr := os.Stat(r.options.CacheDir)
	if openedErr != nil || pathErr != nil || !os.SameFile(openedInfo, pathInfo) {
		_ = root.Close()
		return nil, false
	}
	return root, true
}

func (r *Registry) openOrCreateCacheRoot() (*os.Root, bool) {
	if root, ok := r.openCacheRoot(); ok {
		return root, true
	}
	if r.options.CacheDir == "" || !r.cacheDirSafe() {
		return nil, false
	}
	current := r.options.CacheDir
	var missing []string
	var currentInfo os.FileInfo
	for {
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return nil, false
			}
			currentInfo = info
			break
		}
		if !os.IsNotExist(err) {
			return nil, false
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil, false
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
	root, err := os.OpenRoot(current)
	if err != nil {
		return nil, false
	}
	openedInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(currentInfo, openedInfo) {
		_ = root.Close()
		return nil, false
	}
	for index := len(missing) - 1; index >= 0; index-- {
		name := missing[index]
		if err := root.Mkdir(name, 0o700); err != nil && !os.IsExist(err) {
			_ = root.Close()
			return nil, false
		}
		info, err := root.Lstat(name)
		if err != nil {
			_ = root.Close()
			return nil, false
		}
		next, ok := openCacheDirectory(root, name, info)
		_ = root.Close()
		if !ok {
			return nil, false
		}
		root = next
	}
	if !r.cacheDirSafe() {
		_ = root.Close()
		return nil, false
	}
	openedInfo, openedErr := root.Stat(".")
	pathInfo, pathErr := os.Stat(r.options.CacheDir)
	if openedErr != nil || pathErr != nil || !os.SameFile(openedInfo, pathInfo) {
		_ = root.Close()
		return nil, false
	}
	return root, true
}

func (r *Registry) sweepStaleCacheTemps(now time.Time) {
	root, ok := r.openCacheRoot()
	if !ok {
		return
	}
	defer func() { _ = root.Close() }()
	remainingEntries := maxCacheTempSweepEntries
	remainingRemovals := maxCacheTempSweepRemovals
	seenNamespaces := make(map[string]bool)
	for _, adapter := range r.sources {
		namespace, namespaceOK := cacheNamespace(adapter)
		if !namespaceOK || seenNamespaces[namespace] {
			continue
		}
		seenNamespaces[namespace] = true
		info, err := root.Lstat(namespace)
		if err != nil {
			continue
		}
		namespaceRoot, opened := openCacheDirectory(root, namespace, info)
		if !opened {
			continue
		}
		sweepCacheTempDirectory(namespaceRoot, cacheTempDirName, now, &remainingEntries, &remainingRemovals)
		_ = namespaceRoot.Close()
	}
	for _, namespace := range sweepCacheRoot(root, now, &remainingEntries, &remainingRemovals) {
		if seenNamespaces[namespace] {
			continue
		}
		info, err := root.Lstat(namespace)
		if err != nil {
			continue
		}
		namespaceRoot, opened := openCacheDirectory(root, namespace, info)
		if !opened {
			continue
		}
		sweepCacheTempDirectory(namespaceRoot, cacheTempDirName, now, &remainingEntries, &remainingRemovals)
		_ = namespaceRoot.Close()
	}
}

func sweepCacheRoot(root *os.Root, now time.Time, remainingEntries, remainingRemovals *int) []string {
	if *remainingEntries == 0 || *remainingRemovals == 0 {
		return nil
	}
	directory, err := root.Open(".")
	if err != nil {
		return nil
	}
	defer func() { _ = directory.Close() }()
	names, err := directory.Readdirnames(*remainingEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	*remainingEntries -= len(names)
	var namespaces []string
	for _, name := range names {
		if isCacheNamespaceName(name) {
			namespaces = append(namespaces, name)
			continue
		}
		if *remainingRemovals == 0 || !strings.HasPrefix(name, "summary-") || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		info, statErr := root.Lstat(name)
		if statErr != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < staleCacheTempAge {
			continue
		}
		if root.Remove(name) == nil {
			*remainingRemovals--
		}
	}
	return namespaces
}

func sweepCacheTempDirectory(root *os.Root, directoryPath string, now time.Time, remainingEntries, remainingRemovals *int) {
	if *remainingEntries == 0 || *remainingRemovals == 0 {
		return
	}
	if directoryPath != "." {
		info, err := root.Lstat(directoryPath)
		if err != nil || !cacheDirectorySafe(info) {
			return
		}
	}
	directory, err := root.Open(directoryPath)
	if err != nil {
		return
	}
	defer func() { _ = directory.Close() }()
	names, err := directory.Readdirnames(*remainingEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	*remainingEntries -= len(names)
	for _, name := range names {
		if *remainingRemovals == 0 {
			return
		}
		if !strings.HasPrefix(name, "summary-") || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		path := name
		if directoryPath != "." {
			path = filepath.Join(directoryPath, name)
		}
		info, statErr := root.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < staleCacheTempAge {
			continue
		}
		if root.Remove(path) == nil {
			*remainingRemovals--
		}
	}
}

func (r *Registry) removeCached(adapter Source, path string) {
	root, ok := r.openCacheRoot()
	if !ok {
		return
	}
	defer func() { _ = root.Close() }()
	namespace, ok := cacheNamespace(adapter)
	if !ok {
		return
	}
	info, err := root.Lstat(namespace)
	if err != nil {
		return
	}
	namespaceRoot, ok := openCacheDirectory(root, namespace, info)
	if !ok {
		return
	}
	defer func() { _ = namespaceRoot.Close() }()
	_ = namespaceRoot.Remove(cacheEntryName(adapter, path))
}

func (r *Registry) cacheDirSafe() bool {
	var roots []string
	for _, adapter := range r.sources {
		roots = append(roots, adapter.Roots()...)
	}
	return CacheDirOutsideRoots(r.options.CacheDir, roots)
}

func CacheDirOutsideRoots(cacheDir string, roots []string) bool {
	_, ok := ResolveCacheDir(cacheDir, roots)
	return ok
}

// ResolveCacheDir resolves symlinks in cacheDir, and a missing tail resolves
// through its deepest existing ancestor. It reports false if cacheDir or a root
// fails to resolve, or if the cache directory contains or falls inside a root.
// See docs/ADR/20260823-extra-agent-home-directories.md.
func ResolveCacheDir(cacheDir string, roots []string) (string, bool) {
	cachePath, err := resolveExistingPath(cacheDir)
	if err != nil {
		return "", false
	}
	for _, root := range roots {
		rootPath, resolveErr := resolveExistingPath(root)
		if resolveErr != nil {
			return "", false
		}
		if pathWithin(cachePath, rootPath) || pathWithin(rootPath, cachePath) {
			return "", false
		}
	}
	return cachePath, true
}

func pathWithin(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func resolveExistingPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := absolute
	var missing []string
	for {
		resolved, resolveErr := filepath.EvalSymlinks(current)
		if resolveErr == nil {
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(resolveErr) {
			return "", resolveErr
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", resolveErr
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func (r *Registry) discoverSessionWithCacheContext(ctx context.Context, root *os.Root, adapter Source, path string) (*model.Session, []DiscoveryDiagnostic, error) {
	if root == nil {
		return parseAndCacheToRootContext(ctx, nil, adapter, path, "", false)
	}
	fingerprint, err := sourceFingerprintContext(ctx, adapter, path)
	if err == nil {
		if session, diagnostics, ok := loadCachedFromRootContext(ctx, root, adapter, path, fingerprint); ok {
			adapter.Reprice(session)
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			return session, diagnostics, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return parseAndCacheToRootContext(ctx, root, adapter, path, fingerprint, err == nil)
}

func (r *Registry) parseAndCacheContext(ctx context.Context, adapter Source, path, before string, cacheable bool) (*model.Session, []DiscoveryDiagnostic, error) {
	root, _ := r.openOrCreateCacheRoot()
	if root != nil {
		defer func() { _ = root.Close() }()
	}
	return parseAndCacheToRootContext(ctx, root, adapter, path, before, cacheable)
}

func (r *Registry) parseAndCacheResumableContext(ctx context.Context, adapter resumableContextParser, path, before string, cacheable bool, checkpoint any) (*model.Session, any, error) {
	root, _ := r.openOrCreateCacheRoot()
	if root != nil {
		defer func() { _ = root.Close() }()
	}
	return parseAndCacheResumableToRootContext(ctx, root, adapter, path, before, cacheable, checkpoint)
}

func parseAndCacheResumableToRootContext(ctx context.Context, root *os.Root, adapter resumableContextParser, path, before string, cacheable bool, checkpoint any) (*model.Session, any, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	session, next, err := adapter.ParseResumableContext(ctx, path, checkpoint)
	if err != nil {
		return nil, nil, err
	}
	if err := finalizeParsedSessionContext(ctx, root, adapter, path, before, cacheable, session, nil); err != nil {
		return nil, nil, err
	}
	return session, next, nil
}

func parseAndCacheToRootContext(ctx context.Context, root *os.Root, adapter Source, path, before string, cacheable bool) (*model.Session, []DiscoveryDiagnostic, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	session, diagnostics, err := parseSessionWithDiagnosticsContext(ctx, root, adapter, path)
	if err != nil {
		return nil, diagnostics, err
	}
	if err := finalizeParsedSessionContext(ctx, root, adapter, path, before, cacheable, session, diagnostics); err != nil {
		return nil, diagnostics, err
	}
	return session, diagnostics, nil
}

func finalizeParsedSessionContext(ctx context.Context, root *os.Root, adapter Source, path, before string, cacheable bool, session *model.Session, diagnostics []DiscoveryDiagnostic) error {
	if session != nil && session.Path != path {
		return errors.New("parsed session path does not match discovered path")
	}
	if cacheable {
		after, fingerprintErr := sourceFingerprintContext(ctx, adapter, path)
		if fingerprintErr == nil && before == after {
			storeCachedToRootContext(ctx, root, adapter, path, after, session, diagnostics)
		}
	}
	return nil
}

type diagnosticContextParser interface {
	ParseWithDiagnosticsContext(context.Context, string, func(string, error)) (*model.Session, error)
}

func parseSessionWithDiagnosticsContext(ctx context.Context, root *os.Root, adapter Source, path string) (*model.Session, []DiscoveryDiagnostic, error) {
	var diagnostics []DiscoveryDiagnostic
	report := func(diagnosticPath string, diagnosticErr error) {
		diagnostics = append(diagnostics, DiscoveryDiagnostic{Agent: adapter.Agent(), Path: diagnosticPath, Err: diagnosticErr})
	}
	if parser, ok := adapter.(partContextParser); ok && root != nil {
		if _, cacheable := cacheNamespace(adapter); cacheable {
			session, err := parser.ParseWithPartsContext(ctx, path, report, func(partPath string) ([]byte, bool) {
				return loadPartFromRootContext(ctx, root, adapter, partPath)
			}, func(partPath string, data []byte) {
				storePartToRootContext(ctx, root, adapter, partPath, data)
			})
			return session, diagnostics, err
		}
	}
	if parser, ok := adapter.(diagnosticContextParser); ok {
		session, err := parser.ParseWithDiagnosticsContext(ctx, path, report)
		return session, diagnostics, err
	}
	session, err := adapter.ParseContext(ctx, path)
	return session, nil, err
}

func sourceFingerprintContext(ctx context.Context, adapter Source, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if custom, ok := adapter.(contextFingerprinter); ok {
		return custom.FingerprintContext(ctx, path)
	}
	if custom, ok := adapter.(fingerprinter); ok {
		return custom.Fingerprint(path)
	}
	return fileFingerprint(path)
}

func cacheNamespace(adapter Source) (string, bool) {
	fingerprint := adapter.CacheFingerprint()
	if fingerprint == "" {
		return "", false
	}
	hash := sha256.Sum256([]byte(fingerprint))
	return hex.EncodeToString(hash[:cacheNamespaceBytes]), true
}

func isCacheNamespaceName(name string) bool {
	if len(name) != 2*cacheNamespaceBytes {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func cacheEntryName(adapter Source, path string) string {
	hash := sha256.Sum256([]byte(string(adapter.Agent()) + "\x00" + path))
	return hex.EncodeToString(hash[:]) + ".json"
}

func partEntryName(adapter Source, path string) string {
	hash := sha256.Sum256([]byte("part\x00" + string(adapter.Agent()) + "\x00" + path))
	return hex.EncodeToString(hash[:]) + ".json"
}

func fileFingerprint(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("session path is a directory")
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size()), nil
}
