package sourceinternal

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// WalkJSONL visits the regular .jsonl files below the roots in no fixed order
// and passes over each directory that skip names. An entry that cannot be read
// does not hide the others: its error is part of the result. An entry that is
// gone is no error, because agents delete logs while agtlog runs.
func WalkJSONL(ctx context.Context, roots []string, skip func(name string) bool, visit func(path string, info fs.FileInfo)) error {
	var failures []error
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			switch {
			case err != nil:
			case entry.IsDir():
				if skip != nil && path != root && skip(entry.Name()) {
					return fs.SkipDir
				}
				return nil
			case filepath.Ext(path) == ".jsonl":
				var info fs.FileInfo
				if info, err = entry.Info(); err == nil && info.Mode().IsRegular() {
					visit(path, info)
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

// JSONLPaths lists what WalkJSONL visits and keep accepts.
func JSONLPaths(ctx context.Context, roots []string, skip func(name string) bool, keep func(path string) bool) ([]string, error) {
	var paths []string
	err := WalkJSONL(ctx, roots, skip, func(path string, _ fs.FileInfo) {
		if keep == nil || keep(path) {
			paths = append(paths, path)
		}
	})
	slices.Sort(paths)
	return slices.Compact(paths), err
}

// VisitSessionLogs visits the regular files with these names in each directory
// directly below the roots. It treats errors like WalkJSONL.
func VisitSessionLogs(ctx context.Context, names, roots []string, visit func(path string, info fs.FileInfo)) error {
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
					visit(path, info)
				} else if err != nil && !errors.Is(err, os.ErrNotExist) {
					failures = append(failures, err)
				}
			}
		}
	}
	return errors.Join(failures...)
}
