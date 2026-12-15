package main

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
	home, _ := os.UserHomeDir()
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil || !filepath.IsAbs(root) || root == home || filepath.Dir(root) == root {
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
