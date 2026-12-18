package verblore

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

type Message struct {
	Role string `json:"role"`
	Text string `json:"text"`
	At   string `json:"at,omitempty"`
}

type Meta struct {
	key        string
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Source     string   `json:"source"`
	Project    string   `json:"project"`
	Kind       string   `json:"kind"`
	Tags       []string `json:"tags"`
	At         string   `json:"at"`
	Saved      string   `json:"saved"`
	FirstSaved string   `json:"first_saved"`
	UpdatedAt  string   `json:"updated_at,omitempty"`
	TimeSource string   `json:"time_source,omitempty"`
	Channel    string   `json:"channel"`
	Writer     string   `json:"writer,omitempty"`
	URL        string   `json:"url"`
	File       string   `json:"file,omitempty"`
	Favorite        bool     `json:"favorite"`
	Archived        bool     `json:"archived"`
	Count           int      `json:"count"`
	Tier            string   `json:"tier,omitempty"`
	AccessCount     int      `json:"access_count,omitempty"`
	Retention       string   `json:"retention,omitempty"`
	RetentionReason string   `json:"retention_reason,omitempty"`
	AutoArchived    bool     `json:"auto_archived,omitempty"`
	Space           string   `json:"space,omitempty"`
	SpaceLocked     bool     `json:"space_locked,omitempty"`
	ParentMemory    string   `json:"parent_memory,omitempty"`
	ThreadID        string   `json:"thread_id,omitempty"`
	GitBranch       string   `json:"git_branch,omitempty"`
	GitHead         string   `json:"git_head,omitempty"`
	GitDirty        int      `json:"git_dirty,omitempty"`
}

type Memory struct {
	Insights []Insight `json:"insights,omitempty"`
	Origins  []Origin  `json:"origins,omitempty"`
	Versions []Version `json:"versions,omitempty"`
	Meta
	Messages   []Message    `json:"messages"`
	Summary    string       `json:"summary,omitempty"`
	Attachment *Attachment  `json:"attachment,omitempty"`
	Files      []MemoryFile `json:"files,omitempty"`
	assetKey   string
	revision   float64
}

type Store struct {
	db      *sql.DB
	cfg     controls
	vcache  *vectorCache
	rcache  *readCache
	qcache  *embedQueryCache
	metrics *runtimeMetrics
	backups *backupTracker
	// Review, reassignment and lock changes can leave counts and saved times unchanged.
	libraryRevision atomic.Uint64
	vectorRevision  atomic.Uint64
}

func (s *Store) cacheRev() uint64 {
	return s.vectorRevision.Load()
}

const schema = `
PRAGMA foreign_keys = ON;
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA temp_store = MEMORY;
PRAGMA cache_size = -32000;
PRAGMA mmap_size = 67108864;
PRAGMA secure_delete = ON;
PRAGMA busy_timeout = 5000;
CREATE TABLE IF NOT EXISTS memories (
 id TEXT PRIMARY KEY, title TEXT NOT NULL, source TEXT NOT NULL,
 project TEXT NOT NULL, kind TEXT NOT NULL, tags TEXT NOT NULL,
 at TEXT NOT NULL, saved TEXT NOT NULL, url TEXT NOT NULL,
 favorite INTEGER DEFAULT 0, archived INTEGER DEFAULT 0, count INTEGER NOT NULL,
 body BLOB NOT NULL, digest TEXT NOT NULL, revision REAL NOT NULL, edited INTEGER DEFAULT 0
);
CREATE TABLE IF NOT EXISTS attachments (
 memory TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 name TEXT NOT NULL, mime TEXT NOT NULL, data BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS blobs(hash TEXT PRIMARY KEY,bytes BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS asset_links(memory TEXT REFERENCES memories(id) ON DELETE CASCADE,digest TEXT NOT NULL,name TEXT NOT NULL,mime TEXT NOT NULL,blob TEXT REFERENCES blobs(hash),PRIMARY KEY(memory,digest));
CREATE INDEX IF NOT EXISTS blobref ON asset_links(blob);
CREATE TRIGGER IF NOT EXISTS clear_blob AFTER DELETE ON asset_links BEGIN
 DELETE FROM blobs WHERE hash=old.blob AND NOT EXISTS(SELECT 1 FROM asset_links WHERE blob=old.blob);
END;
CREATE TABLE IF NOT EXISTS versions(
 memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 digest TEXT NOT NULL, title TEXT NOT NULL, saved TEXT NOT NULL, revision REAL NOT NULL,
 body BLOB NOT NULL, conflict INTEGER NOT NULL, PRIMARY KEY(memory,digest)
);
CREATE TABLE IF NOT EXISTS spend(month TEXT PRIMARY KEY, amount INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS summaries(memory TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,body TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS invalidate_summary AFTER UPDATE OF body ON memories BEGIN DELETE FROM summaries WHERE memory=old.id; END;
CREATE TABLE IF NOT EXISTS imports(path TEXT PRIMARY KEY,stamp TEXT NOT NULL,finished TEXT NOT NULL,result TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS removed(id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS parts (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 seq INTEGER NOT NULL, passage TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', vec BLOB
);
CREATE INDEX IF NOT EXISTS part_memory ON parts(memory);
CREATE VIRTUAL TABLE IF NOT EXISTS terms USING fts5(title, passage, tokenize='unicode61');
CREATE TRIGGER IF NOT EXISTS drop_terms AFTER DELETE ON parts BEGIN
 DELETE FROM terms WHERE rowid=old.id;
END;

`

func openStore(path string, engine *Engine) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// A single connection keeps sqlite pragmas and write order deterministic.
	db.SetMaxOpenConns(1)
	var v int
	if err = db.QueryRow("PRAGMA user_version").Scan(&v); err == nil && v > 16 {
		err = errors.New("数据库版本较新，请升级应用后再打开")
	}
	if err == nil {
		_, err = db.Exec(schema + knowledgeSchema + workspaceSchema)
		if err == nil && v < 2 {
			_, err = db.Exec("BEGIN; ALTER TABLE memories ADD COLUMN file TEXT NOT NULL DEFAULT ''; PRAGMA user_version = 2; COMMIT;")
		}
	}
	if err == nil && v < 3 {
		err = initVersions(db)
	}
	if err == nil && v < 4 {
		err = initIndex(db)
	}
	if err == nil && v < 5 {
		err = initTimeline(db)
	}
	if err == nil && v < 6 {
		err = initV6(db)
	}
	if err == nil && v < 7 {
		err = initV7(db)
	}
	if err == nil && v < 8 {
		err = initV8(db)
	}
	if err == nil && v < 9 {
		err = initV9(db)
	}
	if err == nil && v < 10 {
		err = initV10(db)
	}
	if err == nil && v < 11 {
		err = initV11(db)
	}
	if err == nil && v < 12 {
		err = initV12(db)
	}
	if err == nil && v < 13 {
		err = initV13(db)
	}
	if err == nil && v < 14 {
		err = initV14(db)
	}
	if err == nil && v < 15 {
		err = initV15(db)
	}
	if err == nil && v < 16 {
		err = initV16(db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, vcache: newVectorCache(), rcache: newReadCache(), qcache: newEmbedQueryCache(), metrics: &runtimeMetrics{}, backups: &backupTracker{}}
	if err = s.loadSettings(path, engine); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func stamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func excerpt(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (m *Memory) validate() error {
	m.Title = strings.TrimSpace(m.Title)
	m.Project = strings.TrimSpace(m.Project)
	if m.Project == "" {
		m.Project = defaultProject
	}
	if m.Kind == "" {
		m.Kind = "研究"
	}
	if !slices.Contains([]string{"开发", "研究", "日常"}, m.Kind) {
		return errors.New("请选择开发、研究或日常")
	}
	if m.Title == "" || utf8.RuneCountInString(m.Title) > 240 || utf8.RuneCountInString(m.Project) > 60 {
		return errors.New("标题需为 1～240 字，项目名不能超过 60 字")
	}
	if m.URL != "" {
		u, e := url.Parse(m.URL)
		if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || len(m.URL) > 2048 {
			return errors.New("来源链接必须是有效的 http 或 https 地址")
		}
	}
	out := []string{}
	for _, tag := range m.Tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || slices.Contains(out, tag) {
			continue
		}
		if utf8.RuneCountInString(tag) > 32 || len(out) >= 12 {
			return errors.New("最多 12 个标签，每个不超过 32 字")
		}
		out = append(out, tag)
	}
	m.Tags = out
	if m.Space != "" {
		sp, ok := normalizeSpace(m.Space)
		if !ok {
			return errors.New("空间必须为 work、personal、casual 或 vault")
		}
		m.Space = sp
	}
	m.Count = len(m.Messages)
	if m.Count == 0 {
		return errors.New("没有可保存的文本")
	}
	return nil
}

type Change struct {
	InsightID string `json:"insight_id,omitempty"`
	Merged    int    `json:"merged"`
	Conflicts int    `json:"conflicts"`
	ID        string `json:"id,omitempty"`
	Added     int    `json:"added"`
	Updated   int    `json:"updated"`
	Skipped   int    `json:"skipped"`
	Removed   int    `json:"removed"`
	Empty     int    `json:"empty"`
}

func (s *Store) transact(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.libraryRevision.Add(1)
	s.signal()
	return nil
}

func saveMemory(tx *sql.Tx, m *Memory, change *Change) error {
	if err := m.validate(); err != nil {
		return err
	}
	m.timeline()
	var gone bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM removed WHERE id=?)", m.ID).Scan(&gone); err != nil {
		return err
	}
	if gone {
		change.Removed++
		return nil
	}
	body, err := json.Marshal(m.Messages)
	if err != nil {
		return err
	}
	hash := digest(m.Title + "\x00" + string(body) + m.assetKey)
	fp := fingerprint(m.ID, m.Messages)
	if m.assetKey != "" {
		fp = m.assetKey
	}
	var previous string
	var rev float64
	var edited bool
	err = tx.QueryRow("SELECT digest,revision,edited FROM memories WHERE id=?", m.ID).Scan(&previous, &rev, &edited)
	tags, _ := json.Marshal(m.Tags)
	prevText := memoryPreviewText(m.Messages)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		m.Saved = stamp()
		var duplicate bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM memories WHERE fingerprint=? AND archived=0)", fp).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			change.Merged++
		}
		_, err = tx.Exec(`INSERT INTO memories(id,title,source,project,kind,tags,at,saved,url,file,count,body,digest,revision,fingerprint,first_saved,source_updated,time_source,channel,writer,preview,space,space_locked,parent_memory,thread_id,git_branch,git_head,git_dirty)
    VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, m.ID, m.Title, m.Source, m.Project, m.Kind, string(tags), m.At, m.Saved, m.URL, m.File, m.Count, body, hash, m.revision, fp, m.Saved, m.UpdatedAt, m.TimeSource, m.Channel, m.Writer, prevText, m.Space, m.SpaceLocked, m.ParentMemory, m.ThreadID, m.GitBranch, m.GitHead, m.GitDirty)
		change.Added++
	case err != nil:
		return err
	default:
		// A re-export must not overwrite local annotations or revert a newer branch.
		if hash == previous {
			_, err = tx.Exec(`UPDATE memories SET revision=max(revision,?),
                at=CASE WHEN at='' AND time_source='' THEN ? ELSE at END,
                time_source=CASE WHEN time_source='' THEN ? ELSE time_source END,
                source_updated=CASE WHEN source_updated='' OR julianday(?)>julianday(source_updated) THEN ? ELSE source_updated END
                WHERE id=? AND (revision<? OR (at='' AND ?<>'') OR (source_updated='' AND ?<>''))`,
				m.revision, m.At, m.TimeSource, m.UpdatedAt, m.UpdatedAt, m.ID, m.revision, m.At, m.UpdatedAt)
			change.Skipped++
			return err
		}
		if m.revision <= rev || (!strings.HasPrefix(m.ID, "g_") && !strings.HasPrefix(m.ID, "x_")) {
			if m.revision == rev && strings.HasPrefix(m.ID, "x_") {
				added, e := keepVersion(tx, m.ID, hash, m.Title, stamp(), m.revision, body, true)
				if e != nil {
					return e
				}
				if added {
					change.Conflicts++
					if change.ID == "" {
						change.ID = m.ID
					}
					return nil
				}
			}
			change.Skipped++
			return nil
		}
		old, e := readMemory(tx, m.ID)
		if e != nil {
			return e
		}
		if old.Kind != m.Kind {
			change.Skipped++
			return nil
		}
		var oldBody []byte
		if e = tx.QueryRow("SELECT body FROM memories WHERE id=?", m.ID).Scan(&oldBody); e != nil {
			return e
		}
		if _, e = keepVersion(tx, m.ID, previous, old.Title, old.Saved, rev, oldBody, false); e != nil {
			return e
		}
		if _, e = tx.Exec("DELETE FROM versions WHERE memory=? AND digest=?", m.ID, hash); e != nil {
			return e
		}
		m.Project, m.Tags = old.Project, old.Tags
		if edited {
			m.Title = old.Title
		}
		if old.TimeSource == "manual" || m.At == "" || (old.At != "" && m.TimeSource == "message") {
			m.At, m.TimeSource = old.At, old.TimeSource
		}
		_, err = tx.Exec("UPDATE memories SET title=?,at=?,count=?,body=?,digest=?,revision=?,fingerprint=?,saved=?,url=?,file=?,source_updated=?,time_source=?,channel=?,writer=?,preview=?,parent_memory=CASE WHEN ?<>'' AND parent_memory='' THEN ? ELSE parent_memory END,thread_id=CASE WHEN ?<>'' AND thread_id='' THEN ? ELSE thread_id END,git_branch=CASE WHEN ?<>'' THEN ? ELSE git_branch END,git_head=CASE WHEN ?<>'' THEN ? ELSE git_head END,git_dirty=CASE WHEN ?<>'' OR ?>0 THEN ? ELSE git_dirty END,retention=CASE WHEN retention='ephemeral' THEN '' ELSE retention END,retention_reason=CASE WHEN retention='ephemeral' THEN '' ELSE retention_reason END,retention_at=CASE WHEN retention='ephemeral' THEN '' ELSE retention_at END WHERE id=?", m.Title, m.At, m.Count, body, hash, m.revision, fp, stamp(), m.URL, m.File, m.UpdatedAt, m.TimeSource, m.Channel, m.Writer, prevText, m.ParentMemory, m.ParentMemory, m.ThreadID, m.ThreadID, m.GitBranch, m.GitBranch, m.GitHead, m.GitHead, m.GitBranch, m.GitDirty, m.GitDirty, m.ID)
		change.Updated++
	}
	if err != nil {
		return err
	}
	if change.ID == "" {
		change.ID = m.ID
	}
	if err = reindex(tx, m); err != nil {
		return err
	}
	if err = deriveHandoff(tx, m); err != nil {
		return err
	}
	return deriveEntities(tx, m)
}

const (
	passageSize = 540
	overlapSize = 64
)

func reindex(tx *sql.Tx, m *Memory) error {
	if err := reanchor(tx, m); err != nil {
		return err
	}
	// Insert replacements first so shared vectors survive metadata edits.
	var before int64
	if err := tx.QueryRow("SELECT coalesce(max(id),0) FROM parts WHERE memory=?", m.ID).Scan(&before); err != nil {
		return err
	}
	meta := tokens(m.Title+" "+m.Project+" "+strings.Join(m.Tags, " "), false)
	for i, msg := range m.Messages {
		runes := []rune(msg.Text)
		for len(runes) > 0 {
			n := min(passageSize, len(runes))
			chunk := string(runes[:n])
			title := ""
			if i == 0 && msg.Role != "excerpt" {
				title = m.Title
			}
			result, err := tx.Exec("INSERT INTO parts(memory,seq,passage,vector_key) VALUES(?,?,?,?)", m.ID, i, chunk, vectorKey(title, chunk))
			if err != nil {
				return err
			}
			key, err := result.LastInsertId()
			if err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO terms(rowid,title,passage) VALUES(?,?,?)", key, meta, tokens(chunk, false)); err != nil {
				return err
			}
			if n == len(runes) {
				break
			}
			runes = runes[n-overlapSize:]
		}
	}
	_, err := tx.Exec("DELETE FROM parts WHERE memory=? AND id<=?", m.ID, before)
	return err
}

const fields = "id,title,source,project,kind,tags,at,saved,url,file,favorite,archived,count,fingerprint,first_saved,source_updated,time_source,channel,writer,tier,access_count,retention,retention_reason,auto_archived,space,space_locked,parent_memory,thread_id,git_branch,git_head,git_dirty"

func (m *Meta) scan(row interface{ Scan(...any) error }, more ...any) error {
	var tags string
	cols := []any{&m.ID, &m.Title, &m.Source, &m.Project, &m.Kind, &tags, &m.At, &m.Saved, &m.URL, &m.File, &m.Favorite, &m.Archived, &m.Count, &m.key, &m.FirstSaved, &m.UpdatedAt, &m.TimeSource, &m.Channel, &m.Writer, &m.Tier, &m.AccessCount, &m.Retention, &m.RetentionReason, &m.AutoArchived, &m.Space, &m.SpaceLocked, &m.ParentMemory, &m.ThreadID, &m.GitBranch, &m.GitHead, &m.GitDirty}
	if err := row.Scan(append(cols, more...)...); err != nil {
		return err
	}
	return json.Unmarshal([]byte(tags), &m.Tags)
}

type reader interface{ QueryRow(string, ...any) *sql.Row }

func readMemory(r reader, id string) (Memory, error) {
	var m Memory
	var b []byte
	var hash string
	err := m.scan(r.QueryRow("SELECT "+fields+",body,digest FROM memories WHERE id=?", id), &b, &hash)
	if err != nil {
		return m, err
	}
	if err = json.Unmarshal(b, &m.Messages); err == nil {
		err = applyRestored(r, id, hash, m.Messages)
	}
	return m, err
}

type Edit struct {
	OccurredAt  *string   `json:"occurred_at"`
	Source      *string   `json:"source"`
	Title       *string   `json:"title"`
	Project     *string   `json:"project"`
	Tags        *[]string `json:"tags"`
	Favorite    *bool     `json:"favorite"`
	Archived    *bool     `json:"archived"`
	Space       *string   `json:"space"`
	SpaceLocked *bool     `json:"space_locked"`
}

func (s *Store) edit(id string, e Edit) error {
	return s.transact(func(tx *sql.Tx) error {
		m, err := readMemory(tx, id)
		if err != nil {
			return err
		}
		redo := e.Title != nil || e.Project != nil || e.Tags != nil
		if e.Title != nil {
			m.Title = *e.Title
		}
		if e.Project != nil {
			m.Project = *e.Project
		}
		if e.Tags != nil {
			m.Tags = *e.Tags
		}
		if e.OccurredAt != nil {
			if m.At, err = declaredTime(*e.OccurredAt); err != nil {
				return err
			}
			if err = checkTimeOrder(m.At, m.UpdatedAt); err != nil {
				return err
			}
			m.TimeSource = "manual"
		}
		if e.Source != nil {
			if !validSource(*e.Source) {
				return errors.New("来源无效")
			}
			m.Source = *e.Source
		}
		if e.Favorite != nil {
			m.Favorite = *e.Favorite
			if m.Favorite && m.Retention == "ephemeral" {
				m.Retention = ""
				m.RetentionReason = ""
			}
		}
		if e.Archived != nil {
			m.Archived = *e.Archived
			m.AutoArchived = false
			if !m.Archived {
				// Manually restoring from archive permanently exempts the memory from auto-archiving.
				m.Retention = "pinned"
				m.RetentionReason = ""
			}
		}
		if e.Space != nil {
			sp, ok := normalizeSpace(*e.Space)
			if !ok {
				return errors.New("空间必须为 work、personal、casual、vault 或留空")
			}
			m.Space = sp
			if e.SpaceLocked != nil {
				m.SpaceLocked = *e.SpaceLocked
			} else {
				m.SpaceLocked = sp != spaceUnassigned
			}
		} else if e.SpaceLocked != nil {
			m.SpaceLocked = *e.SpaceLocked
		}
		if err = m.validate(); err != nil {
			return err
		}
		tags, _ := json.Marshal(m.Tags)
		_, err = tx.Exec("UPDATE memories SET title=?,project=?,tags=?,favorite=?,archived=?,auto_archived=?,retention=?,retention_reason=?,edited=max(edited,?),at=?,time_source=?,source=?,space=?,space_locked=? WHERE id=?", m.Title, m.Project, string(tags), m.Favorite, m.Archived, m.AutoArchived, m.Retention, m.RetentionReason, e.Title != nil, m.At, m.TimeSource, m.Source, m.Space, m.SpaceLocked, id)
		if err != nil {
			return err
		}
		if redo {
			return reindex(tx, &m)
		}
		return nil
	})
}

func (s *Store) remove(id string) error {
	err := s.transact(func(tx *sql.Tx) error {
		var source string
		if err := tx.QueryRow("SELECT source FROM memories WHERE id=?", id).Scan(&source); err != nil {
			return err
		}
		if !strings.HasPrefix(id, "m_") {
			if _, err := tx.Exec("INSERT OR IGNORE INTO removed VALUES(?)", id); err != nil {
				return err
			}
		}
		_, err := tx.Exec("DELETE FROM memories WHERE id=?", id)
		return err
	})
	if err == nil {
		s.vcache.invalidate()
	}
	return err
}

type BatchMemoryRequest struct {
	Action  string   `json:"action"` // archive, unarchive, delete, move, space
	IDs     []string `json:"ids"`
	Project string   `json:"project,omitempty"`
	Space   string   `json:"space,omitempty"`
}

func (s *Store) batchMemories(req BatchMemoryRequest) (int, error) {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act != "archive" && act != "unarchive" && act != "delete" && act != "move" && act != "space" {
		return 0, errors.New("批量操作必须为 archive、unarchive、delete、move 或 space")
	}
	targetSpace := ""
	if act == "space" {
		sp, ok := normalizeSpace(req.Space)
		if !ok {
			return 0, errors.New("空间必须为 work、personal、casual、vault 或留空")
		}
		targetSpace = sp
	}
	targetProject := strings.TrimSpace(req.Project)
	if act == "move" {
		if targetProject == "" {
			targetProject = defaultProject
		}
		if utf8.RuneCountInString(targetProject) > 60 {
			return 0, errors.New("项目名不能超过 60 字")
		}
	}
	seen := make(map[string]bool, len(req.IDs))
	ids := make([]string, 0, len(req.IDs))
	for _, raw := range req.IDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > 200 {
		return 0, errors.New("每次批量操作请选择 1 到 200 条记忆")
	}
	affected := 0
	err := s.transact(func(tx *sql.Tx) error {
		for _, id := range ids {
			var res sql.Result
			var err error
			switch act {
			case "archive":
				res, err = tx.Exec("UPDATE memories SET archived=1,auto_archived=0 WHERE id=? AND archived=0", id)
			case "unarchive":
				res, err = tx.Exec("UPDATE memories SET archived=0,auto_archived=0,retention='pinned',retention_reason='' WHERE id=? AND archived=1", id)
			case "move":
				m, readErr := readMemory(tx, id)
				if errors.Is(readErr, sql.ErrNoRows) {
					continue
				}
				if readErr != nil {
					return readErr
				}
				if m.Project == targetProject {
					continue
				}
				m.Project = targetProject
				res, err = tx.Exec("UPDATE memories SET project=? WHERE id=?", targetProject, id)
				if err != nil {
					return err
				}
				if err = reindex(tx, &m); err != nil {
					return err
				}
			case "space":
				locked := 0
				if targetSpace != "" {
					locked = 1
				}
				res, err = tx.Exec("UPDATE memories SET space=?,space_locked=? WHERE id=?", targetSpace, locked, id)
			case "delete":
				var exists bool
				if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM memories WHERE id=?)", id).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					continue
				}
				if !strings.HasPrefix(id, "m_") {
					if _, err = tx.Exec("INSERT OR IGNORE INTO removed VALUES(?)", id); err != nil {
						return err
					}
				}
				res, err = tx.Exec("DELETE FROM memories WHERE id=?", id)
			}
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				affected += int(n)
			}
		}
		return nil
	})
	if err == nil && affected > 0 {
		s.vcache.invalidate()
	}
	return affected, err
}

func (s *Store) purgeAutoArchived() (int, error) {
	deleted := 0
	err := s.transact(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO removed(id) SELECT id FROM memories WHERE archived=1 AND auto_archived=1 AND id NOT LIKE 'm_%'`); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM memories WHERE archived=1 AND auto_archived=1`)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted = int(n)
		}
		return nil
	})
	if err == nil && deleted > 0 {
		s.vcache.invalidate()
	}
	return deleted, err
}

func (s *Store) backup(path string) error {
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return fmt.Errorf("目标文件已存在或无法访问")
	}
	if _, err := s.db.Exec("VACUUM INTO ?", path); err != nil {
		return err
	}
	return os.Chmod(path, 0600)
}
