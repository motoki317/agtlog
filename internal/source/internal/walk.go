package sourceinternal

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
)

func FileLog(path string, info fs.FileInfo) model.Log {
	return model.Log{Path: path, Modified: info.ModTime(), Size: info.Size()}
}

// WalkJSONL visits the regular .jsonl files below the roots in no fixed order
// and passes over each directory that skip names. An entry that cannot be read
// does not hide the others: its error is part of the result. An entry that is
// gone is no error, because agents delete logs while agtlog runs.
func WalkJSONL(ctx context.Context, roots []string, skip func(root, path string) bool, visit func(model.Log)) error {
	var failures []error
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			switch {
			case err != nil:
			case entry.IsDir():
				if skip != nil && path != root && skip(root, path) {
					return fs.SkipDir
				}
				return nil
			case filepath.Ext(path) == ".jsonl":
				var info fs.FileInfo
				if info, err = entry.Info(); err == nil && info.Mode().IsRegular() {
					visit(FileLog(path, info))
				}
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, err)
			}
			return nil
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(failures...)
}

func JSONLLogs(ctx context.Context, roots []string, skip func(root, path string) bool, keep func(path string) bool) ([]model.Log, error) {
	var logs []model.Log
	err := WalkJSONL(ctx, roots, skip, func(log model.Log) {
		if keep == nil || keep(log.Path) {
			logs = append(logs, log)
		}
	})
	return SortLogs(logs), err
}

func SortLogs(logs []model.Log) []model.Log {
	slices.SortFunc(logs, func(a, b model.Log) int { return strings.Compare(a.Path, b.Path) })
	return slices.CompactFunc(logs, func(a, b model.Log) bool { return a.Path == b.Path })
}

// VisitSessionLogs visits the regular files with these names in each directory
// directly below the roots. It treats errors like WalkJSONL.
func VisitSessionLogs(ctx context.Context, names, roots []string, visit func(model.Log)) error {
	var failures []error
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !entry.IsDir() {
				continue
			}
			for _, name := range names {
				path := filepath.Join(root, entry.Name(), name)
				info, err := os.Lstat(path)
				if err == nil && info.Mode().IsRegular() {
					visit(FileLog(path, info))
				} else if err != nil && !errors.Is(err, os.ErrNotExist) {
					failures = append(failures, err)
				}
			}
		}
	}
	return errors.Join(failures...)
}

func FileRemoved(_ context.Context, path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}
