package verblore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const workspaceSchema = `
CREATE TABLE IF NOT EXISTS bindings(
 root TEXT PRIMARY KEY, project TEXT NOT NULL, recall INTEGER NOT NULL DEFAULT 0,
 capture INTEGER NOT NULL DEFAULT 0, extract INTEGER NOT NULL DEFAULT 0,
 aliases TEXT NOT NULL DEFAULT '',result TEXT NOT NULL DEFAULT '',event_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS hook_seen(
 session TEXT NOT NULL, item TEXT NOT NULL, seen INTEGER NOT NULL, PRIMARY KEY(session,item)
);
CREATE TABLE IF NOT EXISTS sync_sources(
 memory TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 root TEXT NOT NULL, session TEXT NOT NULL, provider TEXT NOT NULL, turns INTEGER NOT NULL
);
`

type Binding struct {
	Root       string `json:"root"`
	Project    string `json:"project"`
	Recall     bool   `json:"recall"`
	Capture    bool   `json:"capture"`
	Extract    bool   `json:"extract"`
	Aliases    string `json:"aliases"`
	Result     string `json:"result,omitempty"`
	EventAt    string `json:"event_at,omitempty"`
	RepoRemote string `json:"repo_remote,omitempty"`
}
type ProjectInfo struct {
	Name   string `json:"name"`
	Count  int    `json:"count"`
	Recent string `json:"last_import,omitempty"`
}
type OverviewInput struct {
	Project            string `json:"project,omitempty" jsonschema:"名称或别名"`
	Workspace          string `json:"workspace,omitempty" jsonschema:"当前工作区的绝对路径。未匹配时不会猜测其他项目"`
	Repo               string `json:"repo,omitempty" jsonschema:"可选，Git 仓库名，用于跨设备（macOS/Windows/Linux）对齐同一项目"`
	Remote             string `json:"remote,omitempty" jsonschema:"可选，规范化 Git Remote 指纹（如 github.com/org/repo），跨操作系统精确对齐项目"`
	IncludeDiscussions bool   `json:"include_discussions,omitempty" jsonschema:"仅在用户要求浏览项目相关讨论时开启。分组只供找原文，不能用作已确认结论。"`
}
type Overview struct {
	Resolved       string          `json:"resolved_project,omitempty"`
	Brief          string          `json:"brief,omitempty"`
	Projects       []ProjectInfo   `json:"projects"`
	Tags           []string        `json:"tags"`
	Context        []Evidence      `json:"context"`
	RecentHandoffs []Handoff       `json:"recent_handoffs,omitempty"`
	Entities       []EntitySummary `json:"entities,omitempty"`
	Topics         []string        `json:"topics,omitempty"`
	Discussions    []Discussion    `json:"discussions,omitempty"`
}

// Group references at read time. A topic name alone never supersedes a decision.
type ProjectTopic struct {
	Name     string    `json:"name"`
	Current  []Insight `json:"current,omitempty"`
	Inferred []Insight `json:"inferred,omitempty"`
	Pending  []Insight `json:"pending,omitempty"`
	History  []Insight `json:"history,omitempty"`
}

func projectTopics(facts []Insight) []ProjectTopic {
	out := []ProjectTopic{}
	index := map[string]int{}
	for _, fact := range facts {
		if !fact.Valid || fact.Status == "rejected" {
			continue
		}
		key := normalizedTopic(fact.Topic)
		pos, ok := index[key]
		if !ok {
			pos = len(out)
			index[key] = pos
			out = append(out, ProjectTopic{Name: fact.Topic})
		}
		t := &out[pos]
		switch fact.Status {
		case "confirmed":
			t.Current = append(t.Current, fact)
		case "inferred":
			t.Inferred = append(t.Inferred, fact)
		case "candidate":
			t.Pending = append(t.Pending, fact)
		case "superseded":
			t.History = append(t.History, fact)
		}
	}
	return out
}

// The reader is scoped to a single project, including evidence from beyond
// the first page of memories. Never import global preferences from other projects.
func (s *Store) projectOverview(project string) ([]ProjectTopic, error) {
	if strings.TrimSpace(project) == "" {
		return nil, errors.New("请选择项目")
	}
	family := s.projectFamily(project)
	placeholders := strings.Repeat("?,", len(family))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(family)+1)
	for _, p := range family {
		args = append(args, p)
	}
	args = append(args, family[0])
	facts, err := insights(s.db, `m.project IN (`+placeholders+`) AND m.archived=0 AND i.valid=1
 AND i.status IN ('confirmed','inferred','candidate','superseded')
 ORDER BY (m.project=?) DESC,(i.status='confirmed') DESC,(i.status='inferred') DESC,i.locked DESC,i.support_count DESC,i.saved DESC,i.id`, args...)
	if err != nil {
		return nil, err
	}
	return projectTopics(facts), nil
}

func (s *Store) bindings() ([]Binding, error) {
	rows, err := s.db.Query("SELECT root,project,recall,capture,extract,aliases,result,event_at,coalesce(repo_remote,'') FROM bindings ORDER BY length(root) DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Binding{}
	for rows.Next() {
		var w Binding
		if err = rows.Scan(&w.Root, &w.Project, &w.Recall, &w.Capture, &w.Extract, &w.Aliases, &w.Result, &w.EventAt, &w.RepoRemote); err != nil {
			return nil, err
		}
		items = append(items, w)
	}
	return items, rows.Err()
}
func (s *Store) bind(w Binding) error {
	return s.bindWorkspace(w, false)
}

// canonicalWorkspace resolves symlinks when the path exists locally, and
// safely normalizes remote client paths when the server runs on another host.
func canonicalWorkspace(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", false
	}
	if filepath.IsAbs(raw) {
		if real, err := filepath.EvalSymlinks(raw); err == nil {
			return real, true
		}
	}
	// Accept remote POSIX or Windows absolute paths cleanly without trusting "..".
	s := strings.ReplaceAll(raw, "\\", "/")
	isPOSIX := strings.HasPrefix(s, "/")
	isWin := len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && s[2] == '/'
	if !isPOSIX && !isWin {
		return "", false
	}
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", false
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "", false
	}
	if isPOSIX {
		return "/" + strings.Join(out, "/"), false
	}
	return strings.Join(out, "/"), false
}

func pathUnder(root, child string) bool {
	if child == root {
		return true
	}
	r := strings.TrimRight(strings.ReplaceAll(root, "\\", "/"), "/")
	c := strings.TrimRight(strings.ReplaceAll(child, "\\", "/"), "/")
	if isWindowsDrivePath(r) && isWindowsDrivePath(c) {
		rl, cl := strings.ToLower(r), strings.ToLower(c)
		return cl == rl || strings.HasPrefix(cl, rl+"/")
	}
	return c == r || strings.HasPrefix(c, r+"/")
}

func isWindowsDrivePath(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func isRootOrHomePath(p string) bool {
	s := strings.TrimRight(strings.ReplaceAll(p, "\\", "/"), "/")
	if s == "" || s == "/" {
		return true
	}
	segs := strings.Split(strings.TrimPrefix(s, "/"), "/")
	if len(segs) <= 1 {
		return true
	}
	// Reject obvious home directories like /Users/<name> or /home/<name> or C:/Users/<name>.
	if len(segs) == 2 && (segs[0] == "Users" || segs[0] == "home") {
		return true
	}
	if len(segs) == 3 && len(segs[0]) == 2 && segs[0][1] == ':' && strings.EqualFold(segs[1], "Users") {
		return true
	}
	return false
}

// Re-running the Agent setup must not require access to the administrative
// API just to look up and preserve a project's existing name and aliases.
func (s *Store) bindWorkspace(w Binding, keepBinding bool) error {
	return s.bindWorkspaceMode(w, keepBinding, false)
}

func (s *Store) bindWorkspaceMode(w Binding, keepBinding, allowRemote bool) error {
	if strings.TrimSpace(w.Project) == "" || len([]rune(w.Project)) > 60 || len(w.Aliases) > 400 {
		return errors.New("请指定绝对工作区路径和有效项目")
	}
	root, localExists := canonicalWorkspace(w.Root)
	if root == "" {
		return errors.New("请指定绝对工作区路径和有效项目")
	}
	if localExists {
		home, _ := os.UserHomeDir()
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() || root == home || filepath.Dir(root) == root {
			return errors.New("请指定单一项目，不能绑定主目录或磁盘根目录")
		}
	} else {
		if !allowRemote {
			return errors.New("工作区不存在")
		}
		if isRootOrHomePath(root) {
			return errors.New("请指定单一项目，不能绑定主目录或磁盘根目录")
		}
	}
	w.Project = strings.TrimSpace(w.Project)
	remote := strings.ToLower(strings.TrimSpace(w.RepoRemote))
	if remote == "" && localExists {
		remote = detectGitSnapshot(root, false).Remote
	}
	_, err := s.db.Exec(`INSERT INTO bindings(root,project,recall,capture,extract,aliases,repo_remote) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(root) DO UPDATE SET
 project=CASE WHEN ? THEN bindings.project ELSE excluded.project END,
 aliases=CASE WHEN ? THEN bindings.aliases ELSE excluded.aliases END,
 repo_remote=CASE WHEN excluded.repo_remote<>'' THEN excluded.repo_remote ELSE bindings.repo_remote END,
 recall=excluded.recall,capture=excluded.capture,extract=excluded.extract`, root, w.Project, w.Recall, w.Capture, w.Extract, w.Aliases, remote, keepBinding, keepBinding)
	if err == nil && s.rcache != nil {
		s.rcache.clear()
	}
	return err
}
func (s *Store) bindingFor(workspace string) (Binding, bool) {
	real, _ := canonicalWorkspace(workspace)
	if real == "" {
		return Binding{}, false
	}
	ws, _ := s.bindings()
	for _, w := range ws {
		if pathUnder(w.Root, real) {
			return w, true
		}
	}
	return Binding{}, false
}
func (s *Store) bindingForRemote(remote string) (Binding, bool) {
	fp := strings.ToLower(strings.TrimSpace(remote))
	if fp == "" {
		return Binding{}, false
	}
	ws, _ := s.bindings()
	for _, w := range ws {
		if strings.EqualFold(strings.TrimSpace(w.RepoRemote), fp) {
			return w, true
		}
	}
	return Binding{}, false
}
func (s *Store) projectList() ([]ProjectInfo, error) {
	rows, err := s.db.Query(`SELECT project,count(DISTINCT fingerprint),max(saved) FROM memories WHERE archived=0 GROUP BY project ORDER BY max(saved) DESC,project`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectInfo{}
	for rows.Next() {
		var x ProjectInfo
		if err = rows.Scan(&x.Name, &x.Count, &x.Recent); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Missing or ambiguous scope is deliberately not a global query.
func (s *Store) resolve(in OverviewInput) (string, error) {
	requested := strings.TrimSpace(in.Project)
	var bound string
	if in.Workspace != "" {
		w, ok := s.bindingFor(in.Workspace)
		if !ok && strings.TrimSpace(in.Remote) != "" {
			w, ok = s.bindingForRemote(in.Remote)
		}
		if ok {
			bound = w.Project
			if requested == "" {
				return bound, nil
			}
		} else if repo := strings.TrimSpace(in.Repo); repo != "" && requested == "" {
			requested = repo
		} else if !ok {
			return "", nil
		}
	} else if requested == "" && strings.TrimSpace(in.Remote) != "" {
		if w, ok := s.bindingForRemote(in.Remote); ok && w.Project != "" {
			return w.Project, nil
		}
	}
	if requested == "" {
		requested = strings.TrimSpace(in.Repo)
	}
	if requested == "" {
		return "", nil
	}
	projects, err := s.projectList()
	if err != nil {
		return "", err
	}
	names := []string{}
	for _, p := range projects {
		if requested == p.Name {
			if bound != "" && p.Name != bound {
				return "", nil
			}
			return p.Name, nil
		}
		if strings.EqualFold(requested, p.Name) {
			names = append(names, p.Name)
		}
	}
	ws, err := s.bindings()
	if err != nil {
		return "", err
	}
	for _, w := range ws {
		aliases := strings.FieldsFunc(w.Aliases, func(c rune) bool { return c == ',' || c == '，' || c == '\n' })
		aliases = append(aliases, filepath.Base(w.Root), w.Project)
		for _, alias := range aliases {
			if strings.EqualFold(requested, strings.TrimSpace(alias)) && !slices.Contains(names, w.Project) {
				names = append(names, w.Project)
			}
		}
	}
	if len(names) != 1 || bound != "" && names[0] != bound {
		return "", nil
	}
	return names[0], nil
}

func (s *Store) overview(base string, in OverviewInput) (Overview, error) {
	return s.overviewContext(context.Background(), base, in)
}

func (s *Store) overviewContext(ctx context.Context, base string, in OverviewInput) (Overview, error) {
	out := Overview{Projects: []ProjectInfo{}, Tags: []string{}, Context: []Evidence{}}
	sc := authScopeFromContext(ctx)
	if sc.WriteOnly {
		return out, errors.New("当前令牌仅允许写入，不可读取概览")
	}
	name, err := s.resolve(in)
	if err != nil {
		return out, err
	}
	if name == "" && (in.Project != "" || in.Workspace != "") {
		return out, nil
	}
	out.Resolved = name
	ps, err := s.projectList()
	if err != nil {
		return out, err
	}
	for _, p := range ps {
		if !sc.Unrestricted {
			effSpace := s.effectiveSpaceFor(s.db, "", p.Name)
			if !sc.allowsSpace(effSpace, p.Name) {
				continue
			}
		}
		if name == "" || name == p.Name {
			out.Projects = append(out.Projects, p)
		}
		if len(out.Projects) >= 30 {
			break
		}
	}
	if name == "" {
		if hs, hErr := s.recentHandoffs(ctx, base, HandoffQuery{WindowHours: 24, Limit: 3}); hErr == nil && len(hs) > 0 {
			out.RecentHandoffs = hs
		}
		if ents, eErr := s.listEntities(ctx, "", false); eErr == nil && len(ents) > 0 {
			out.Entities = ents[:min(6, len(ents))]
		}
		return out, nil
	}
	family := s.projectFamily(name)
	placeholders := strings.Repeat("?,", len(family))
	placeholders = placeholders[:len(placeholders)-1]
	tagArgs := make([]any, len(family))
	for i, p := range family {
		tagArgs[i] = p
	}
	rows, err := s.db.Query(`SELECT j.value FROM memories m,json_each(m.tags) j WHERE m.project IN (`+placeholders+`) AND m.archived=0 GROUP BY j.value ORDER BY count(DISTINCT m.fingerprint) DESC,j.value LIMIT 10`, tagArgs...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var tag string
		if err = rows.Scan(&tag); err != nil {
			rows.Close()
			return out, err
		}
		out.Tags = append(out.Tags, tag)
	}
	rows.Close()
	if rows.Err() != nil {
		return out, rows.Err()
	}
	facts, err := s.activeInsights(name, Filter{}, true)
	if err != nil {
		return out, err
	}
	facts = s.filterInsightsByScope(ctx, facts)
	seen := map[string]bool{}
	var briefFacts []Insight
	for _, fact := range facts {
		if fact.Origin == "rule" && !fact.Locked {
			continue
		}
		briefFacts = append(briefFacts, fact)
		// A short directory lets the client ask for more evidence without
		// injecting entire conversations or unconfirmed material at startup.
		if key := normalizedTopic(fact.Topic); slices.Contains(family, fact.Project) && !seen[key] && len(out.Topics) < 12 {
			seen[key] = true
			out.Topics = append(out.Topics, fact.Topic)
		}
		if len(out.Context) < 6 && slices.Contains([]string{"decision", "preference", "goal", "fact", "principle", "pattern"}, fact.Type) {
			out.Context = append(out.Context, factEvidence(base, fact))
		}
	}
	if bErr := s.db.QueryRowContext(ctx, "SELECT content FROM project_briefs WHERE project=?", name).Scan(&out.Brief); bErr != nil || out.Brief == "" {
		out.Brief = formatBrief(name, briefFacts, 950)
	}
	if hs, hErr := s.recentHandoffs(ctx, base, HandoffQuery{Project: name, WindowHours: 24, Limit: 3}); hErr == nil && len(hs) > 0 {
		out.RecentHandoffs = hs
	}
	if ents, eErr := s.listEntities(ctx, "", false); eErr == nil && len(ents) > 0 {
		var rel []EntitySummary
		for _, e := range ents {
			if slices.ContainsFunc(e.Projects, func(p string) bool { return slices.Contains(family, p) }) {
				rel = append(rel, e)
			}
			if len(rel) >= 6 {
				break
			}
		}
		if len(rel) > 0 {
			out.Entities = rel
		}
	}
	if in.IncludeDiscussions {
		out.Discussions, err = s.discussions(ctx, base, name, 5, 4)
	}
	return out, err
}
func (s *Store) current(project, source string, global bool) ([]Insight, error) {
	return s.currentFrom(project, Filter{Source: source}, global)
}
func (s *Store) currentFrom(project string, filter Filter, global bool) ([]Insight, error) {
	family := s.projectFamily(project)
	if len(family) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat("?,", len(family))
	placeholders = placeholders[:len(placeholders)-1]
	cond, args := filter.where()
	cond += " AND i.valid=1 AND i.status='confirmed' AND (m.project IN (" + placeholders + ") OR (? AND i.scope='global' AND i.kind IN ('preference','fact','goal')))"
	for _, p := range family {
		args = append(args, p)
	}
	args = append(args, global, family[0])
	return insights(s.db, cond+" ORDER BY (m.project=?) DESC,i.locked DESC,i.support_count DESC,i.saved DESC,i.id LIMIT 2000", args...)
}
func (s *Store) activeInsights(project string, filter Filter, global bool) ([]Insight, error) {
	family := s.projectFamily(project)
	if len(family) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat("?,", len(family))
	placeholders = placeholders[:len(placeholders)-1]
	cond, args := filter.where()
	cond += " AND i.valid=1 AND i.stale=0 AND i.status IN ('confirmed','inferred') AND (m.project IN (" + placeholders + ") OR (? AND i.scope='global' AND i.kind IN ('preference','fact','goal')))"
	for _, p := range family {
		args = append(args, p)
	}
	args = append(args, global, family[0])
	return insights(s.db, cond+" ORDER BY (m.project=?) DESC,i.locked DESC,(i.status='confirmed') DESC,i.support_count DESC,i.access_count DESC,i.saved DESC,i.id LIMIT 2000", args...)
}
func (s *Store) updateBinding(w Binding) error {
	r, err := s.db.Exec("UPDATE bindings SET recall=?,capture=?,extract=?,aliases=? WHERE root=? AND project=?", w.Recall, w.Capture, w.Extract, w.Aliases, w.Root, w.Project)
	if err != nil {
		return err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	if !w.Extract {
		_, err = s.db.Exec("DELETE FROM knowledge_jobs WHERE memory IN (SELECT memory FROM sync_sources WHERE root=?)", w.Root)
	}
	if err == nil && strings.TrimSpace(w.Project) != "" {
		_, _ = s.backfillEntityRules(w.Project)
	}
	if err == nil && s.rcache != nil {
		s.rcache.clear()
	}
	return err
}
func (s *Store) reportSync(root, info string) {
	_, _ = s.db.Exec("UPDATE bindings SET result=?,event_at=? WHERE root=?", info, stamp(), root)
}
