package sourceinternal

import "path/filepath"

// NormalizeRoots resolves symlinks because filepath.WalkDir does not descend
// into a root that is a symlink. A source with metadata outside its roots can
// retain the configured location for each surviving root.
func NormalizeRoots(roots []string, record func(configured, normalized string)) []string {
	seen := make(map[string]bool)
	normalized := make([]string, 0, len(roots))
	for _, configured := range roots {
		root := filepath.Clean(configured)
		if canonical, err := filepath.EvalSymlinks(root); err == nil {
			root = canonical
		}
		key := root
		if absolute, err := filepath.Abs(root); err == nil {
			key = absolute
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		normalized = append(normalized, root)
		if record != nil {
			record(configured, root)
		}
	}
	return normalized
}
