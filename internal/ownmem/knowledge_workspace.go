package ownmem

import (
	"os"
	"path/filepath"
	"strings"
)

const defaultProject = "未分类"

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
		w.Root = root
		if name := strings.TrimSpace(filepath.Base(root)); name != "" && len([]rune(name)) <= 60 {
			w.Project = name
		}
		return w, false
	}
	// Remote client writing to a cloud server: infer project from path basename if valid.
	if isRootOrHomePath(root) {
		return w, false
	}
	w.Root = root
	parts := strings.Split(strings.TrimRight(root, "/"), "/")
	if name := strings.TrimSpace(parts[len(parts)-1]); name != "" && len([]rune(name)) <= 60 {
		w.Project = name
	}
	return w, false
}
