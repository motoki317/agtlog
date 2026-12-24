package cli

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/motoki317/agtlog/internal/model"
)

type graphNode struct {
	root    *model.Session
	session *model.Session
	ref     string
	path    string
}

func indexSessionGraphs(roots []*model.Session) []graphNode {
	nodes := make([]graphNode, 0, len(roots))
	for _, root := range roots {
		rootRef := canonicalRootRef(root)
		nodes = append(nodes, graphNode{root: root, session: root, ref: rootRef})
		appendChildNodes(&nodes, root, root, rootRef, "")
	}
	return nodes
}

func addressableRoots(roots []*model.Session, diagnostics []commandDiagnostic) ([]*model.Session, []commandDiagnostic) {
	valid, _, diagnostics := addressableGraph(roots, diagnostics)
	return valid, diagnostics
}

func addressableGraph(roots []*model.Session, diagnostics []commandDiagnostic) ([]*model.Session, []graphNode, []commandDiagnostic) {
	invalid := make(map[*model.Session]string)
	for _, root := range roots {
		if root.ID == "" {
			invalid[root] = "session has no stable ID"
		}
	}
	nodes := indexSessionGraphs(roots)
	byRef := make(map[string]graphNode)
	for _, node := range nodes {
		if previous, exists := byRef[node.ref]; exists {
			invalid[previous.session] = "session graph contains a duplicate canonical ref"
			invalid[node.session] = "session graph contains a duplicate canonical ref"
			continue
		}
		byRef[node.ref] = node
	}
	reported := make(map[*model.Session]bool, len(invalid))
	for _, node := range nodes {
		message, rejected := invalid[node.session]
		if !rejected || reported[node.session] {
			continue
		}
		reported[node.session] = true
		diagnostics = append(diagnostics, commandDiagnostic{agent: node.session.Agent, path: node.session.Path, err: errors.New(message), code: "unaddressable_session", node: node})
	}
	valid := make([]*model.Session, 0, len(roots))
	for _, root := range roots {
		if _, rejected := invalid[root]; !rejected {
			valid = append(valid, root)
		}
	}
	addressable := make([]graphNode, 0, len(nodes))
	for _, node := range nodes {
		if _, rejected := invalid[node.root]; rejected {
			continue
		}
		if _, rejected := invalid[node.session]; rejected {
			continue
		}
		addressable = append(addressable, node)
	}
	slices.SortFunc(diagnostics, func(left, right commandDiagnostic) int {
		if left.agent != right.agent {
			return strings.Compare(string(left.agent), string(right.agent))
		}
		return strings.Compare(left.path, right.path)
	})
	return valid, addressable, diagnostics
}

func appendChildNodes(nodes *[]graphNode, root, parent *model.Session, rootRef, parentPath string) {
	usedPaths := make(map[string]bool, len(parent.Subagents))
	for _, child := range parent.Subagents {
		path := canonicalChildPath(child, parentPath)
		// Codex can reuse one agent path for two child threads. The later child
		// falls back to its ID so that both keep distinct refs.
		if usedPaths[path] {
			path = canonicalChildIDPath(child, parentPath)
		}
		usedPaths[path] = true
		*nodes = append(*nodes, graphNode{root: root, session: child, ref: rootRef + "#" + path, path: path})
		appendChildNodes(nodes, root, child, rootRef, path)
	}
}

func canonicalChildPath(child *model.Session, parentPath string) string {
	if child.AgentPath != "" {
		path := strings.Trim(child.AgentPath, "/")
		// Codex agent paths start with the /root segment that every descendant shares.
		path = strings.TrimPrefix(path, "root/")
		if path != "" {
			return escapeRefPath(path)
		}
	}
	if suffix := child.InlineName(); suffix != "" {
		return escapeRefPath(strings.Trim(suffix, "/"))
	}
	return canonicalChildIDPath(child, parentPath)
}

func canonicalChildIDPath(child *model.Session, parentPath string) string {
	segment := child.ID
	if segment == "" {
		// Claude names a subagent transcript agent-<agentId>.jsonl.
		segment = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(child.Path), "agent-"), filepath.Ext(child.Path))
	}
	segment = escapeRefComponent(segment)
	if parentPath == "" {
		return segment
	}
	return parentPath + "/" + segment
}

func escapeRefPath(path string) string {
	parts := strings.Split(path, "/")
	for index := range parts {
		parts[index] = escapeRefComponent(parts[index])
	}
	return strings.Join(parts, "/")
}

func escapeRefComponent(value string) string {
	return url.PathEscape(value)
}

func resolveSelector(selector string, nodes []graphNode, diagnostics []commandDiagnostic) (graphNode, error) {
	for _, node := range nodes {
		if node.ref == selector {
			return node, nil
		}
	}
	if filepath.IsAbs(selector) {
		matches := matchNodes(nodes, func(node graphNode) bool {
			return node.session.InlineName() == "" && filepath.Clean(node.session.Path) == filepath.Clean(selector)
		})
		if len(matches) > 0 {
			return uniqueSelector(selector, matches)
		}
		for _, diagnostic := range diagnostics {
			if filepath.Clean(diagnostic.path) != filepath.Clean(selector) {
				continue
			}
			if diagnostic.code == "unaddressable_session" {
				return graphNode{}, unaddressableSelection(diagnostic)
			}
			if diagnostic.code == "unreadable_session" {
				return graphNode{}, runtimeError("unreadable_session", fmt.Sprintf("the selected session could not be read: %v", diagnostic.err))
			}
		}
	}
	exact := matchNodes(nodes, func(node graphNode) bool {
		return selectorEligible(node) && node.session.ID == selector
	})
	if len(exact) > 0 {
		return uniqueSelector(selector, exact)
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.code == "unaddressable_session" && (diagnostic.node.ref == selector || selector != "" && selectorEligible(diagnostic.node) && diagnostic.node.session.ID == selector) {
			return graphNode{}, unaddressableSelection(diagnostic)
		}
	}
	if len([]rune(selector)) < 6 {
		return graphNode{}, UsageError(fmt.Sprintf("selector %q matches no session ID, and an ID prefix needs at least 6 characters", selector))
	}
	prefix := matchNodes(nodes, func(node graphNode) bool {
		return selectorEligible(node) && strings.HasPrefix(node.session.ID, selector)
	})
	if len(prefix) > 0 {
		return uniqueSelector(selector, prefix)
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.code == "unaddressable_session" && selectorEligible(diagnostic.node) && strings.HasPrefix(diagnostic.node.session.ID, selector) {
			return graphNode{}, unaddressableSelection(diagnostic)
		}
	}
	return graphNode{}, resolutionError("not_found", "no session matches the selector", nil)
}

func unaddressableSelection(diagnostic commandDiagnostic) error {
	return runtimeError("unaddressable_session", "the selected session cannot be addressed: "+diagnostic.err.Error())
}

// selectorEligible rejects an inline child whose ID only repeats its ref path
// segment, such as a Codex agent name logged before its thread ID. That name is
// local to its parent session, so only the canonical ref selects the child.
func selectorEligible(node graphNode) bool {
	if node.session.Group {
		return true
	}
	if node.path == "" || node.session.InlineName() == "" {
		return true
	}
	parts := strings.Split(node.path, "/")
	return escapeRefComponent(node.session.ID) != parts[len(parts)-1]
}

func matchNodes(nodes []graphNode, matches func(graphNode) bool) []graphNode {
	result := make([]graphNode, 0)
	for _, node := range nodes {
		if matches(node) {
			result = append(result, node)
		}
	}
	return result
}

func uniqueSelector(selector string, nodes []graphNode) (graphNode, error) {
	if len(nodes) == 1 {
		return nodes[0], nil
	}
	candidates := make([]ErrorCandidate, 0, len(nodes))
	for _, node := range nodes {
		candidates = append(candidates, ErrorCandidate{
			Ref:       node.ref,
			Agent:     string(node.session.Agent),
			Project:   node.session.Project,
			Title:     node.session.Title,
			UpdatedAt: timestamp(node.session.UpdatedAt),
		})
	}
	slices.SortFunc(candidates, func(left, right ErrorCandidate) int { return strings.Compare(left.Ref, right.Ref) })
	return graphNode{}, resolutionError("ambiguous_ref", fmt.Sprintf("selector %q matches more than one session: choose a ref from candidates", selector), candidates)
}

func refForSession(nodes []graphNode, session *model.Session) string {
	for _, node := range nodes {
		if node.session == session {
			return node.ref
		}
	}
	return ""
}
