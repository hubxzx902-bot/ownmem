package main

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
	Root    string `json:"root"`
	Project string `json:"project"`
	Recall  bool   `json:"recall"`
	Capture bool   `json:"capture"`
	Extract bool   `json:"extract"`
	Aliases string `json:"aliases"`
	Result  string `json:"result,omitempty"`
	EventAt string `json:"event_at,omitempty"`
}
type ProjectInfo struct {
	Name   string `json:"name"`
	Count  int    `json:"count"`
	Recent string `json:"last_import,omitempty"`
}
type OverviewInput struct {
	Project            string `json:"project,omitempty" jsonschema:"名称或别名"`
	Workspace          string `json:"workspace,omitempty" jsonschema:"当前工作区的绝对路径。未匹配时不会猜测其他项目"`
	IncludeDiscussions bool   `json:"include_discussions,omitempty" jsonschema:"仅在用户要求浏览项目相关讨论时开启。分组只供找原文，不能用作已确认结论。"`
}
type Overview struct {
	Resolved    string        `json:"resolved_project,omitempty"`
	Projects    []ProjectInfo `json:"projects"`
	Tags        []string      `json:"tags"`
	Context     []Evidence    `json:"context"`
	Topics      []string      `json:"topics,omitempty"`
	Discussions []Discussion  `json:"discussions,omitempty"`
}

// Group references at read time. A topic name alone never supersedes a decision.
type ProjectTopic struct {
	Name    string    `json:"name"`
	Current []Insight `json:"current,omitempty"`
	Pending []Insight `json:"pending,omitempty"`
	History []Insight `json:"history,omitempty"`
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
	facts, err := insights(s.db, `m.project=? AND m.archived=0 AND i.valid=1
 AND i.status IN ('confirmed','candidate','superseded')
 ORDER BY (i.status='confirmed') DESC,i.locked DESC,i.saved DESC,i.id`, project)
	if err != nil {
		return nil, err
	}
	return projectTopics(facts), nil
}

func (s *Store) bindings() ([]Binding, error) {
	rows, err := s.db.Query("SELECT root,project,recall,capture,extract,aliases,result,event_at FROM bindings ORDER BY length(root) DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Binding{}
	for rows.Next() {
		var w Binding
		if err = rows.Scan(&w.Root, &w.Project, &w.Recall, &w.Capture, &w.Extract, &w.Aliases, &w.Result, &w.EventAt); err != nil {
			return nil, err
		}
		items = append(items, w)
	}
	return items, rows.Err()
}
func (s *Store) bind(w Binding) error {
	return s.bindWorkspace(w, false)
}

// Re-running the Agent setup must not require access to the administrative
// API just to look up and preserve a project's existing name and aliases.
func (s *Store) bindWorkspace(w Binding, keepBinding bool) error {
	if !filepath.IsAbs(w.Root) || strings.TrimSpace(w.Project) == "" || len([]rune(w.Project)) > 60 || len(w.Aliases) > 400 {
		return errors.New("请指定绝对工作区路径和有效项目")
	}
	root, err := filepath.EvalSymlinks(w.Root)
	if err != nil {
		return errors.New("工作区不存在")
	}
	home, _ := os.UserHomeDir()
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || root == home || filepath.Dir(root) == root {
		return errors.New("请指定单一项目，不能绑定主目录或磁盘根目录")
	}
	w.Project = strings.TrimSpace(w.Project)
	_, err = s.db.Exec(`INSERT INTO bindings(root,project,recall,capture,extract,aliases) VALUES(?,?,?,?,?,?)
 ON CONFLICT(root) DO UPDATE SET
 project=CASE WHEN ? THEN bindings.project ELSE excluded.project END,
 aliases=CASE WHEN ? THEN bindings.aliases ELSE excluded.aliases END,
 recall=excluded.recall,capture=excluded.capture,extract=excluded.extract`, root, w.Project, w.Recall, w.Capture, w.Extract, w.Aliases, keepBinding, keepBinding)
	return err
}
func (s *Store) bindingFor(workspace string) (Binding, bool) {
	if !filepath.IsAbs(workspace) {
		return Binding{}, false
	}
	real, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return Binding{}, false
	}
	ws, _ := s.bindings()
	for _, w := range ws {
		if real == w.Root || strings.HasPrefix(real, w.Root+string(os.PathSeparator)) {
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
		if !ok {
			return "", nil
		}
		bound = w.Project
		if requested == "" {
			return bound, nil
		}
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
		if name == "" || name == p.Name {
			out.Projects = append(out.Projects, p)
		}
		if len(out.Projects) >= 30 {
			break
		}
	}
	if name == "" {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT j.value FROM memories m,json_each(m.tags) j WHERE m.project=? AND m.archived=0 GROUP BY j.value ORDER BY count(DISTINCT m.fingerprint) DESC,j.value LIMIT 10`, name)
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
	facts, err := s.current(name, "", true)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, fact := range facts {
		if fact.Origin == "rule" && !fact.Locked {
			continue
		}
		// A short directory lets the client ask for more evidence without
		// injecting entire conversations or unconfirmed material at startup.
		if key := normalizedTopic(fact.Topic); fact.Project == name && !seen[key] && len(out.Topics) < 12 {
			seen[key] = true
			out.Topics = append(out.Topics, fact.Topic)
		}
		if len(out.Context) < 6 && slices.Contains([]string{"decision", "preference", "goal", "fact"}, fact.Type) {
			out.Context = append(out.Context, factEvidence(base, fact))
		}
		if len(out.Context) == 6 && len(out.Topics) == 12 {
			break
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
	cond, args := filter.where()
	cond += " AND i.valid=1 AND i.status='confirmed' AND (m.project=? OR (? AND i.scope='global' AND i.kind='preference' AND i.locked=1))"
	args = append(args, project, global)
	return insights(s.db, cond+" ORDER BY i.locked DESC,i.saved DESC,i.id LIMIT 500", args...)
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
	return err
}
func (s *Store) reportSync(root, info string) {
	_, _ = s.db.Exec("UPDATE bindings SET result=?,event_at=? WHERE root=?", info, stamp(), root)
}
