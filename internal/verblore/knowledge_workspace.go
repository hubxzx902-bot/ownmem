package verblore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const defaultProject = "未分类"

var scratchWorkspacePattern = regexp.MustCompile(`^(?:new[-_ .]?chat|chats?|scratch(?:pad)?|tmp|temp|playground|sandbox|untitled|drafts?|workspace|default|session|conv(?:ersation)?)(?:[-_ .]*\d+|\s*\(\d+\))*$`)

func isScratchWorkspaceName(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return true
	}
	return scratchWorkspacePattern.MatchString(s)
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

// resolveLocalGitRoot returns the enclosing Git repository root for an existing
// local directory without ascending into the user's home directory or filesystem root.
func resolveLocalGitRoot(workspace string) string {
	root, localExists := canonicalWorkspace(workspace)
	if root == "" || !localExists {
		return root
	}
	home, _ := os.UserHomeDir()
	if root == home || filepath.Dir(root) == root {
		return root
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return root
	}
	for dir := root; dir != home && filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if info, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			return dir
		}
	}
	return root
}

// autoBindRoot normalizes a workspace path into a bindable root when it refers
// to a concrete project directory (never filesystem root, home dir, or scratch name).
func autoBindRoot(workspace string) (string, bool) {
	root, localExists := canonicalWorkspace(workspace)
	if root == "" {
		return "", false
	}
	if localExists {
		home, _ := os.UserHomeDir()
		if root == home || filepath.Dir(root) == root {
			return "", false
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return "", false
		}
		root = resolveLocalGitRoot(root)
		name := strings.TrimSpace(filepath.Base(root))
		if name == "" || isScratchWorkspaceName(name) {
			return "", false
		}
		return root, true
	}
	if isRootOrHomePath(root) {
		return "", false
	}
	parts := strings.Split(strings.TrimRight(root, "/"), "/")
	name := strings.TrimSpace(parts[len(parts)-1])
	if name == "" || isScratchWorkspaceName(name) {
		return "", false
	}
	return root, true
}

func ensureAutoBindingTx(ctx context.Context, tx *sql.Tx, root, project string) error {
	project = strings.TrimSpace(project)
	if root == "" || project == "" || project == defaultProject || len([]rune(project)) > 60 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT root FROM bindings")
	if err != nil {
		return err
	}
	var existing []string
	for rows.Next() {
		var r string
		if err = rows.Scan(&r); err != nil {
			rows.Close()
			return err
		}
		existing = append(existing, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, r := range existing {
		if pathUnder(r, root) {
			return nil
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO bindings(root,project,recall,capture,extract) VALUES(?,?,1,1,1)", root, project)
	return err
}

func (s *Store) ensureAutoBinding(ctx context.Context, workspace, project string) error {
	project = strings.TrimSpace(project)
	if project == "" || project == defaultProject || len([]rune(project)) > 60 {
		return nil
	}
	if _, ok := s.bindingFor(workspace); ok {
		return nil
	}
	root, ok := autoBindRoot(workspace)
	if !ok {
		return nil
	}
	project = s.loadProjectMatcher().canonicalAlias(project)
	return s.transact(func(tx *sql.Tx) error {
		return ensureAutoBindingTx(ctx, tx, root, project)
	})
}

// Only writes infer a project. Reads still require an explicit scope.
func (s *Store) writeBinding(workspace string) (Binding, bool) {
	if w, ok := s.bindingFor(workspace); ok {
		return w, true
	}
	w := Binding{Project: defaultProject, Capture: true, Extract: true}
	root, ok := autoBindRoot(workspace)
	if !ok {
		return w, false
	}
	parts := strings.Split(strings.TrimRight(root, "/"), "/")
	name := strings.TrimSpace(parts[len(parts)-1])
	w.Root = root
	if name != "" && len([]rune(name)) <= 60 {
		w.Project = s.matchWorkspaceProject(name)
	}
	return w, false
}
