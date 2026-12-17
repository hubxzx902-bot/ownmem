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

// detectGitRepoName inspects a local workspace's Git config to extract a stable
// repository name (e.g. "verblore" from git@github.com:org/verblore.git) so
// macOS, Linux, and Windows machines map the same repo to the same project even
// when their local directory paths differ.
func detectGitRepoName(workspace string) string {
	root := resolveLocalGitRoot(workspace)
	if root == "" {
		return ""
	}
	dotGit := filepath.Join(root, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return ""
	}
	cfgPath := ""
	if info.IsDir() {
		cfgPath = filepath.Join(dotGit, "config")
	} else if info.Mode().IsRegular() {
		if raw, e := os.ReadFile(dotGit); e == nil {
			line := strings.TrimSpace(string(raw))
			if strings.HasPrefix(strings.ToLower(line), "gitdir:") {
				gitDir := strings.TrimSpace(line[len("gitdir:"):])
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(root, gitDir)
				}
				cfgPath = filepath.Join(gitDir, "config")
				// Worktree gitdirs may delegate config to commondir.
				if _, ce := os.Stat(cfgPath); ce != nil {
					if common, cErr := os.ReadFile(filepath.Join(gitDir, "commondir")); cErr == nil {
						cdir := strings.TrimSpace(string(common))
						if !filepath.IsAbs(cdir) {
							cdir = filepath.Join(gitDir, cdir)
						}
						cfgPath = filepath.Join(cdir, "config")
					}
				}
			}
		}
	}
	if cfgPath != "" {
		if raw, e := os.ReadFile(cfgPath); e == nil {
			if name := parseGitOriginRepoName(string(raw)); name != "" {
				return name
			}
		}
	}
	base := strings.TrimSpace(filepath.Base(root))
	if isScratchWorkspaceName(base) {
		return ""
	}
	return base
}

func parseGitOriginRepoName(gitConfig string) string {
	inOrigin := false
	inAnyRemote := false
	fallback := ""
	for _, rawLine := range strings.Split(strings.ReplaceAll(gitConfig, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			lower := strings.ToLower(line)
			inOrigin = lower == `[remote "origin"]`
			inAnyRemote = strings.HasPrefix(lower, `[remote "`)
			continue
		}
		if !inOrigin && !inAnyRemote {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "url") {
			continue
		}
		name := repoNameFromRemoteURL(strings.TrimSpace(v))
		if name == "" {
			continue
		}
		if inOrigin {
			return name
		}
		if fallback == "" {
			fallback = name
		}
	}
	return fallback
}

func repoNameFromRemoteURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s, ".git")
	s = strings.ReplaceAll(s, "\\", "/")
	if idx := strings.LastIndexAny(s, "/:"); idx >= 0 {
		s = s[idx+1:]
	}
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) > 60 || isScratchWorkspaceName(s) {
		return ""
	}
	return s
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
	w.Root = root
	if repo := detectGitRepoName(workspace); repo != "" {
		if matched := s.matchWorkspaceProject(repo); matched != "" && matched != defaultProject {
			w.Project = matched
			return w, false
		}
	}
	parts := strings.Split(strings.TrimRight(strings.ReplaceAll(root, "\\", "/"), "/"), "/")
	name := strings.TrimSpace(parts[len(parts)-1])
	if name != "" && len([]rune(name)) <= 60 {
		w.Project = s.matchWorkspaceProject(name)
	}
	return w, false
}
