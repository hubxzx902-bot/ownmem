package ownmem

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const defaultProject = "未分类"

func isScratchWorkspaceName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "new-chat", "new_chat", "newchat", "chat", "chats",
		"scratch", "scratchpad", "tmp", "temp", "playground",
		"sandbox", "untitled", "draft", "drafts", "workspace", "default":
		return true
	}
	return false
}

// matchWorkspaceProject normalizes a workspace directory basename against
// existing projects and aliases: exact/alias match first, then longest unique
// prefix separated by '-', '_', ' ' or '.' (e.g. "ivk-Gemini-20261202" -> "ivk").
func (s *Store) matchWorkspaceProject(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return defaultProject
	}
	m := s.loadProjectMatcher()
	if canonical := m.canonicalAlias(name); canonical != name {
		return canonical
	}
	lower := strings.ToLower(name)
	for _, cand := range m.candidates {
		for _, term := range cand.terms {
			if strings.EqualFold(name, term) {
				return cand.canonical
			}
		}
	}
	bestProj := ""
	bestLen := 0
	ambiguous := false
	for _, cand := range m.candidates {
		candBest := 0
		for _, term := range cand.terms {
			t := strings.TrimSpace(term)
			if t == "" {
				continue
			}
			tLower := strings.ToLower(t)
			if isASCIIWord(tLower) {
				if len(tLower) < 3 {
					continue
				}
			} else if utf8.RuneCountInString(tLower) < 2 {
				continue
			}
			if len(lower) <= len(tLower) || !strings.HasPrefix(lower, tLower) {
				continue
			}
			sep := lower[len(tLower)]
			if sep != '-' && sep != '_' && sep != ' ' && sep != '.' {
				continue
			}
			if len(tLower) > candBest {
				candBest = len(tLower)
			}
		}
		if candBest == 0 {
			continue
		}
		if candBest > bestLen {
			bestLen = candBest
			bestProj = cand.canonical
			ambiguous = false
		} else if candBest == bestLen && cand.canonical != bestProj {
			ambiguous = true
		}
	}
	if bestProj != "" && !ambiguous {
		return bestProj
	}
	return name
}

// Only writes infer a project. Reads still require an explicit scope.
func (s *Store) writeBinding(workspace string) (Binding, bool) {
	if w, ok := s.bindingFor(workspace); ok {
		return w, true
	}
	w := Binding{Project: defaultProject, Capture: true, Extract: true}
	root, localExists := canonicalWorkspace(workspace)
	if root == "" {
		return w, false
	}
	if localExists {
		home, _ := os.UserHomeDir()
		if root == home || filepath.Dir(root) == root {
			return w, false
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return w, false
		}
		for dir := root; dir != home && filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
			if info, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
				root = dir
				break
			}
		}
		name := strings.TrimSpace(filepath.Base(root))
		if isScratchWorkspaceName(name) {
			return w, false
		}
		w.Root = root
		if name != "" && len([]rune(name)) <= 60 {
			w.Project = s.matchWorkspaceProject(name)
		}
		return w, false
	}
	// Remote client writing to a cloud server: infer project from path basename if valid.
	if isRootOrHomePath(root) {
		return w, false
	}
	parts := strings.Split(strings.TrimRight(root, "/"), "/")
	name := strings.TrimSpace(parts[len(parts)-1])
	if isScratchWorkspaceName(name) {
		return w, false
	}
	w.Root = root
	if name != "" && len([]rune(name)) <= 60 {
		w.Project = s.matchWorkspaceProject(name)
	}
	return w, false
}
