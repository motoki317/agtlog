package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/motoki317/agtlog/internal/model"
	sourceinternal "github.com/motoki317/agtlog/internal/source/internal"
)

type Source struct {
	parser Parser
	roots  []string
}

func NewSource(parser Parser, roots []string) Source {
	return Source{parser: parser, roots: sourceinternal.NormalizeRoots(roots, nil)}
}

const DefaultHome = ".codex"

func Roots(home, codexHome string, extra []string) []string {
	var roots []string
	if codexHome != "" {
		roots = append(roots, filepath.Join(codexHome, "sessions"))
	} else {
		roots = append(roots, filepath.Join(home, DefaultHome, "sessions"))
	}
	for _, dir := range extra {
		roots = append(roots, filepath.Join(dir, "sessions"))
	}
	return sourceinternal.NormalizeRoots(roots, nil)
}

func (s Source) Agent() model.AgentKind {
	return model.AgentCodex
}

func (s Source) Roots() []string {
	return append([]string(nil), s.roots...)
}

func (s Source) CacheFingerprint() string {
	return s.parser.CacheFingerprint()
}

func (s Source) Discover(ctx context.Context) ([]string, error) {
	return sourceinternal.JSONLPaths(ctx, s.roots, nil, nil)
}

func (s Source) ParseContext(ctx context.Context, path string) (*model.Session, error) {
	return s.parser.ParseContext(ctx, path)
}

func (s Source) ParseResumableContext(ctx context.Context, path string, checkpoint any) (*model.Session, any, error) {
	previous, _ := checkpoint.(*summaryCheckpoint)
	session, next, err := s.parser.parseResumableContext(ctx, path, previous)
	return session, next, err
}

func (s Source) Reprice(session *model.Session) {
	s.parser.calculator.ApplySessionCodex(session, s.parser.defaultPricingModel)
}

func (s Source) LoadEvents(ctx context.Context, session *model.Session) error {
	return s.parser.LoadEvents(ctx, session)
}

func (s Source) LoadNodeEvents(ctx context.Context, session *model.Session) error {
	return s.parser.LoadNodeEvents(ctx, session)
}

func (s Source) FingerprintContext(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	fingerprint, err := fileFingerprint(path)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s", s.parser.CacheFingerprint(), fingerprint)))
	return hex.EncodeToString(digest[:]), nil
}

func fileFingerprint(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("session path is not a regular file")
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size()), nil
}
