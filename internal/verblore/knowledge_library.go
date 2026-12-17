package verblore

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

type filterOptions struct {
	Tags     map[string]int `json:"tags"`
	Sources  map[string]int `json:"sources"`
	Channels map[string]int `json:"channels"`
}

// For each dimension, constrain by the other selections. A selected source
// must not hide its siblings or prevent adding a second one.
func (s *Store) options(f Filter) (filterOptions, error) {
	cacheKey := ""
	if rawKey, err := json.Marshal(f); err == nil {
		cacheKey = "options:" + string(rawKey)
		if cached, ok := s.readCacheGet(cacheKey); ok {
			if v, ok2 := cached.(filterOptions); ok2 {
				return v, nil
			}
		}
	}
	out := filterOptions{map[string]int{}, map[string]int{}, map[string]int{}}
	for col, dest := range map[string]map[string]int{"m.source": out.Sources, "coalesce(nullif(m.channel,''),'unknown')": out.Channels, "j.value": out.Tags} {
		scope := f
		table := "memories m"
		switch col {
		case "m.source":
			scope.Source = ""
		case "j.value":
			scope.Tag = ""
			table += ",json_each(m.tags) j"
		default:
			scope.Channel = ""
		}
		cond, args := scope.where()
		rows, err := s.db.Query("SELECT "+col+",count(DISTINCT m.fingerprint) FROM "+table+" WHERE "+cond+" GROUP BY "+col, args...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var key string
			var n int
			if err = rows.Scan(&key, &n); err != nil {
				rows.Close()
				return out, err
			}
			dest[key] = n
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return out, err
		}
	}
	if cacheKey != "" {
		s.readCacheSet(cacheKey, out)
	}
	return out, nil
}

type projectRequest struct {
	Project string   `json:"project"`
	Confirm string   `json:"confirm"`
	Token   string   `json:"token"`
	Keep    []lesson `json:"keep"`
}
type lesson struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}
type projectPreview struct {
	Project  string   `json:"project"`
	Token    string   `json:"token"`
	Records  int      `json:"records"`
	Archived int      `json:"archived"`
	Messages int      `json:"messages"`
	Insights int      `json:"insights"`
	Locked   int      `json:"locked"`
	Versions int      `json:"versions"`
	Files    int      `json:"files"`
	Shared   int      `json:"shared"`
	Bindings int      `json:"bindings"`
	Lessons  []lesson `json:"lessons"`
}

const retainedProject = "保留的经验"

func previewProject(tx *sql.Tx, name string) (projectPreview, error) {
	p := projectPreview{Project: name, Lessons: []lesson{}}
	if name == "" || name != strings.TrimSpace(name) || utf8.RuneCountInString(name) > 60 {
		return p, errors.New("请选择要删除的项目")
	}
	if err := tx.QueryRow(`SELECT count(*),coalesce(sum(archived),0),coalesce(sum(count),0) FROM memories WHERE project=?`, name).Scan(&p.Records, &p.Archived, &p.Messages); err != nil {
		return p, err
	}
	if err := tx.QueryRow(`SELECT count(*),coalesce(sum(locked),0) FROM insights i JOIN memories m ON m.id=i.memory WHERE m.project=?`, name).Scan(&p.Insights, &p.Locked); err != nil {
		return p, err
	}
	if err := tx.QueryRow(`SELECT count(*) FROM bindings WHERE project=?`, name).Scan(&p.Bindings); err != nil {
		return p, err
	}
	if p.Records+p.Bindings == 0 {
		return p, errors.New("项目不存在或已删除")
	}
	if err := tx.QueryRow(`SELECT count(*) FROM versions v JOIN memories m ON m.id=v.memory WHERE m.project=?`, name).Scan(&p.Versions); err != nil {
		return p, err
	}
	if err := tx.QueryRow(`WITH links AS (
		SELECT a.blob FROM asset_links a JOIN memories m ON m.id=a.memory WHERE m.project=?
		UNION
		SELECT f.blob FROM memory_files f JOIN memories m ON m.id=f.memory WHERE m.project=?
	)
    SELECT (SELECT count(*) FROM attachments a JOIN memories m ON m.id=a.memory WHERE m.project=?)+count(*),
    count(*) FILTER (WHERE EXISTS(SELECT 1 FROM asset_links l JOIN memories m ON m.id=l.memory WHERE l.blob=links.blob AND m.project<>?) OR EXISTS(SELECT 1 FROM memory_files f JOIN memories m ON m.id=f.memory WHERE f.blob=links.blob AND m.project<>?)) FROM links`, name, name, name, name, name).Scan(&p.Files, &p.Shared); err != nil {
		return p, err
	}
	// Hash the exact scope, including archived entries, user edits, versions
	// and project bindings. Recompute inside the deleting transaction.
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(p); err != nil {
		return p, err
	}
	for _, q := range []string{
		`SELECT json_array(id,digest,title,source,saved,at,tags,archived,favorite) FROM memories WHERE project=? ORDER BY id`,
		`SELECT json_array(i.id,i.topic,i.statement,i.locked,i.status,i.valid,i.saved,i.scope) FROM insights i JOIN memories m ON i.memory=m.id WHERE m.project=? ORDER BY i.id`,
		`SELECT json_array(v.memory,v.digest,v.conflict) FROM versions v JOIN memories m ON v.memory=m.id WHERE m.project=? ORDER BY v.memory,v.digest`,
		`SELECT json_array(root,aliases,recall,capture,extract) FROM bindings WHERE project=? ORDER BY root`,
		`SELECT json_array(s.memory,s.body) FROM summaries s JOIN memories m ON s.memory=m.id WHERE m.project=? ORDER BY s.memory`,
	} {
		rows, err := tx.Query(q, name)
		if err != nil {
			return p, err
		}
		for rows.Next() {
			var row string
			if err = rows.Scan(&row); err != nil {
				rows.Close()
				return p, err
			}
			hash.Write([]byte(row))
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return p, err
		}
	}
	p.Token = hex.EncodeToString(hash.Sum(nil))
	if name != retainedProject {
		rows, err := tx.Query(`SELECT i.id,i.statement FROM insights i JOIN memories m ON i.memory=m.id WHERE m.project=? AND i.valid AND i.status='confirmed' AND i.kind IN ('knowledge','preference') ORDER BY i.saved DESC,i.id`, name)
		if err != nil {
			return p, err
		}
		defer rows.Close()
		for rows.Next() {
			var l lesson
			if err = rows.Scan(&l.ID, &l.Text); err != nil {
				return p, err
			}
			p.Lessons = append(p.Lessons, l)
		}
		if err = rows.Err(); err != nil {
			return p, err
		}
	}
	return p, nil
}

func (s *Store) projectPreview(name string) (projectPreview, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return projectPreview{}, err
	}
	defer tx.Rollback()
	return previewProject(tx, name)
}

func (s *Store) deleteProject(in projectRequest) error {
	if in.Project == "" || in.Project != in.Confirm || in.Token == "" {
		return errors.New("请预览后输入完整项目名称")
	}
	return s.transact(func(tx *sql.Tx) error {
		p, err := previewProject(tx, in.Project)
		if err != nil {
			return err
		}
		if p.Token != in.Token {
			return errors.New("项目内容已变化，请重新预览后再确认")
		}
		choices := map[string]string{}
		for _, v := range p.Lessons {
			choices[v.ID] = v.Text
		}
		for _, l := range in.Keep {
			t := strings.TrimSpace(l.Text)
			original, ok := choices[l.ID]
			if !ok || t == "" || t == strings.TrimSpace(original) || utf8.RuneCountInString(t) > 600 || privateText(t) {
				return errors.New("请将勾选的经验改写为 600 字内的通用表述，去掉项目细节和敏感信息")
			}
			delete(choices, l.ID)
			// Retain only the text explicitly rewritten by the user. Never copy
			// original provenance, attachments, scoped rules, or source links.
			m := Memory{Meta: Meta{ID: "m_" + digest("retained\x00" + t)[:32], Title: excerpt(t, 54), Source: "手动保存", Project: retainedProject, Kind: "研究", Channel: "manual", Tags: []string{"通用经验"}}, Messages: []Message{{Role: "excerpt", Text: t}}}
			var c Change
			if err = saveMemory(tx, &m, &c); err != nil {
				return err
			}
			if c.Removed != 0 {
				return errors.New("这条经验此前已删除，请检查保留内容")
			}
		}
		for _, q := range []string{
			"INSERT OR IGNORE INTO removed(id) SELECT id FROM memories WHERE project=?",
			"DELETE FROM hook_seen WHERE item IN (SELECT i.id FROM insights i JOIN memories m ON m.id=i.memory WHERE m.project=?)",
			"DELETE FROM bindings WHERE project=?",
			"DELETE FROM memories WHERE project=?",
		} {
			if _, err = tx.Exec(q, p.Project); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) libraryAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/overview", func(w http.ResponseWriter, r *http.Request) {
		topics, err := s.projectOverview(r.URL.Query().Get("project"))
		respond(w, topics, err)
	})
	mux.HandleFunc("GET /api/filters", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v, err := s.options(Filter{View: q.Get("view"), Project: q.Get("project"), Source: strings.Join(q["source"], ","), Tag: q.Get("tag"), Channel: q.Get("channel")})
		respond(w, v, err)
	})
	mux.HandleFunc("GET /api/projects", func(w http.ResponseWriter, r *http.Request) {
		rows, err := s.db.Query(`SELECT project,count(*) FROM memories GROUP BY project UNION ALL SELECT DISTINCT project,0 FROM bindings WHERE project NOT IN(SELECT project FROM memories) ORDER BY 1`)
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer rows.Close()
		ps := []ProjectInfo{}
		for rows.Next() {
			var p ProjectInfo
			if err = rows.Scan(&p.Name, &p.Count); err != nil {
				respond(w, nil, err)
				return
			}
			ps = append(ps, p)
		}
		respond(w, ps, rows.Err())
	})
	mux.HandleFunc("POST /api/projects/preview", func(w http.ResponseWriter, r *http.Request) {
		var in projectRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		p, err := s.projectPreview(in.Project)
		respond(w, p, err)
	})
	mux.HandleFunc("POST /api/projects/delete", func(w http.ResponseWriter, r *http.Request) {
		var in projectRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.deleteProject(in))
	})
}
