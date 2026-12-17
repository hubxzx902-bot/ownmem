package verblore

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// "Choose A" needs its preceding options. Evidence spans live on the original
// conversation, and become ineligible for recall when their text changes.
const knowledgeSchema = `
CREATE TABLE IF NOT EXISTS insights(
 id TEXT PRIMARY KEY, memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 kind TEXT NOT NULL, topic TEXT NOT NULL, statement TEXT NOT NULL,
 status TEXT NOT NULL, locked INTEGER NOT NULL DEFAULT 0,
 supersedes TEXT REFERENCES insights(id) ON DELETE SET NULL,
 start_seq INTEGER NOT NULL,end_seq INTEGER NOT NULL,anchor TEXT NOT NULL,
 valid INTEGER NOT NULL DEFAULT 1,origin TEXT NOT NULL,saved TEXT NOT NULL,
 scope TEXT NOT NULL DEFAULT 'project'
);
CREATE INDEX IF NOT EXISTS insight_by_source ON insights(memory,status);
CREATE INDEX IF NOT EXISTS insight_current ON insights(status,valid,topic);
CREATE TABLE IF NOT EXISTS knowledge_jobs(
 memory TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 digest TEXT NOT NULL, tries INTEGER NOT NULL DEFAULT 0,retry_at TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT ''
);
CREATE TRIGGER IF NOT EXISTS recheck_evidence AFTER UPDATE OF body ON memories BEGIN
 UPDATE insights SET valid=0 WHERE memory=old.id;
 DELETE FROM knowledge_jobs WHERE memory=old.id;
END;
`

type Insight struct {
	Count          int     `json:"count"`
	MessageAt      string  `json:"message_at,omitempty"`
	ConversationAt string  `json:"conversation_at,omitempty"`
	TimeSource     string  `json:"time_source,omitempty"`
	RawSaved       string  `json:"source_saved,omitempty"`
	Channel        string  `json:"channel,omitempty"`
	Writer         string  `json:"writer,omitempty"`
	ID             string  `json:"id"`
	Memory         string  `json:"memory"`
	Type           string  `json:"type"`
	Topic          string  `json:"topic"`
	Statement      string  `json:"statement"`
	Status         string  `json:"status"`
	Locked         bool    `json:"locked"`
	Supersedes     string  `json:"supersedes,omitempty"`
	Start          int     `json:"start_seq"`
	End            int     `json:"end_seq"`
	Valid          bool    `json:"valid"`
	Origin         string  `json:"origin"`
	Saved          string  `json:"saved"`
	Scope          string  `json:"scope"`
	Project        string  `json:"project"`
	Source         string  `json:"source"`
	Role           string  `json:"role"`
	Title          string  `json:"title"`
	Confidence     float64 `json:"confidence,omitempty"`
	SupportCount   int     `json:"support_count,omitempty"`
	LastVerifiedAt string  `json:"last_verified_at,omitempty"`
	AccessCount    int     `json:"access_count,omitempty"`
	LastAccessedAt string  `json:"last_accessed_at,omitempty"`
	AutoAction     string  `json:"auto_action,omitempty"`
	Stale          bool    `json:"stale,omitempty"`
	vectorKey      string
}
type InsightInput struct {
	Type       string `json:"type"`
	Topic      string `json:"topic"`
	Statement  string `json:"statement"`
	Status     string `json:"status,omitempty"`
	Locked     bool   `json:"locked,omitempty"`
	Start      int    `json:"start_seq"`
	End        int    `json:"end_seq"`
	Supersedes string `json:"supersedes,omitempty"`
	Scope      string `json:"scope,omitempty"`
}

const selectInsight = `SELECT i.id,i.memory,i.kind,i.topic,i.statement,i.status,i.locked,coalesce(i.supersedes,''),i.start_seq,i.end_seq,i.valid,i.origin,i.saved,i.scope,m.project,m.source,coalesce(json_extract(CAST(m.body AS TEXT),'$['||i.end_seq||'].role'),''),m.title,
coalesce(json_extract(CAST(m.body AS TEXT),'$['||i.end_seq||'].at'),(SELECT r.at FROM restored_times r WHERE r.memory=m.id AND r.digest=m.digest AND r.seq=i.end_seq),''),
m.at,m.time_source,m.saved,m.channel,m.writer,m.count,
i.confidence,i.support_count,i.last_verified_at,i.access_count,i.last_accessed_at,i.auto_action,i.stale,i.vector_key
FROM insights i JOIN memories m ON i.memory=m.id WHERE `

type queryer interface {
	Query(string, ...any) (*sql.Rows, error)
}

func insights(q queryer, where string, args ...any) ([]Insight, error) {
	rows, err := q.Query(selectInsight+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Insight{}
	for rows.Next() {
		var x Insight
		if err = rows.Scan(&x.ID, &x.Memory, &x.Type, &x.Topic, &x.Statement, &x.Status, &x.Locked, &x.Supersedes, &x.Start, &x.End, &x.Valid, &x.Origin, &x.Saved, &x.Scope, &x.Project, &x.Source, &x.Role, &x.Title, &x.MessageAt, &x.ConversationAt, &x.TimeSource, &x.RawSaved, &x.Channel, &x.Writer, &x.Count,
			&x.Confidence, &x.SupportCount, &x.LastVerifiedAt, &x.AccessCount, &x.LastAccessedAt, &x.AutoAction, &x.Stale, &x.vectorKey); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func anchorOf(msgs []Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Role)
		b.WriteByte(0)
		b.WriteString(m.Text)
		b.WriteByte(0)
	}
	return digest(b.String())
}

func reanchor(tx *sql.Tx, m *Memory) error {
	rows, err := tx.Query("SELECT id,start_seq,end_seq,anchor FROM insights WHERE memory=? AND valid=0", m.ID)
	if err != nil {
		return err
	}
	type found struct {
		id         string
		start, end int
	}
	var updates []found
	for rows.Next() {
		var id, key string
		var a, b int
		if err = rows.Scan(&id, &a, &b, &key); err != nil {
			rows.Close()
			return err
		}
		size := b - a + 1
		if a >= 0 && b < len(m.Messages) && anchorOf(m.Messages[a:b+1]) == key {
			updates = append(updates, found{id, a, b})
			continue
		}
		at := -1
		for k := 0; k+size <= len(m.Messages); k++ {
			if anchorOf(m.Messages[k:k+size]) == key {
				if at >= 0 {
					at = -1
					break
				}
				at = k
			}
		}
		if at >= 0 {
			updates = append(updates, found{id, at, at + size - 1})
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, u := range updates {
		if _, err = tx.Exec("UPDATE insights SET start_seq=?,end_seq=?,valid=1 WHERE id=?", u.start, u.end, u.id); err != nil {
			return err
		}
	}
	return nil
}

func normalizedTopic(topic string) string {
	return strings.ToLower(strings.Join(strings.Fields(topic), ""))
}
func checkInsight(in *InsightInput, m Memory) error {
	in.Topic = strings.TrimSpace(in.Topic)
	in.Statement = strings.TrimSpace(in.Statement)
	if !slices.Contains([]string{"decision", "preference", "fact", "event", "knowledge", "goal", "principle", "pattern"}, in.Type) {
		return errors.New("未知的记忆类型")
	}
	if in.Scope == "" {
		in.Scope = "project"
	}
	if in.Scope != "project" && (in.Scope != "global" || !slices.Contains([]string{"preference", "fact", "goal", "principle", "pattern"}, in.Type)) {
		return errors.New("只有明确的个人偏好、事实、目标、原则或行为模式可以跨项目使用")
	}
	if in.Status == "" {
		in.Status = "candidate"
	}
	if in.Status != "confirmed" && in.Status != "inferred" && in.Status != "candidate" {
		return errors.New("状态必须为 confirmed、inferred 或 candidate")
	}
	if in.Locked && in.Status != "confirmed" {
		return errors.New("请先确认再锁定")
	}
	if in.Start < 0 || in.End < in.Start || in.End >= len(m.Messages) || in.End-in.Start > 7 {
		return errors.New("请选择连续的 1 到 8 条原文作为依据")
	}
	if in.Topic == "" || in.Statement == "" || utf8.RuneCountInString(in.Topic) > 80 || utf8.RuneCountInString(in.Statement) > 500 || !validateText(in.Statement) || !validateText(in.Topic) {
		return errors.New("主题限 80 字，内容限 500 字，均不能为空")
	}
	if m.Archived {
		return errors.New("归档内容不可用作当前记忆")
	}
	return nil
}

func putInsight(tx *sql.Tx, m Memory, in InsightInput, origin string) (string, error) {
	if origin == "model" || origin == "rule" {
		in.Locked = false
		in.Supersedes = ""
		if origin == "rule" {
			in.Scope = "project"
		}
		if origin == "model" {
			in.Status = "candidate"
		}
	}
	if err := checkInsight(&in, m); err != nil {
		return "", err
	}
	anchor := anchorOf(m.Messages[in.Start : in.End+1])
	id := "k_" + digest(strings.Join([]string{m.ID, in.Type, in.Scope, normalizedTopic(in.Topic), in.Statement, anchor}, "\x00"))[:32]
	old, err := insights(tx, "i.id=?", id)
	if err != nil {
		return "", err
	}
	if len(old) > 0 {
		return id, nil
	}
	if in.Status == "confirmed" {
		err = settleTopic(tx, m.Project, id, &in, origin)
		if err != nil {
			return "", err
		}
	} else if in.Supersedes != "" && in.Status != "inferred" {
		return "", errors.New("候选记忆不能覆盖已有结论")
	}
	now := stamp()
	conf := 1.0
	if in.Status == "inferred" {
		conf = 0.72
	} else if in.Status == "candidate" {
		conf = 0.55
	}
	vkey := insightVectorKey(in.Topic, in.Statement)
	_, err = tx.Exec(`INSERT INTO insights(id,memory,kind,topic,statement,status,locked,supersedes,start_seq,end_seq,anchor,origin,saved,scope,confidence,support_count,last_verified_at,vector_key)
 VALUES(?,?,?,?,?,?,?,nullif(?,''),?,?,?,?,?,?,?,1,?,?)`, id, m.ID, in.Type, in.Topic, in.Statement, in.Status, in.Locked, in.Supersedes, in.Start, in.End, anchor, origin, now, in.Scope, conf, now, vkey)
	if err != nil {
		return id, err
	}
	if in.Status == "confirmed" || in.Status == "inferred" {
		_ = linkSingleInsightToEntities(tx, m, id, in, "")
	}
	return id, nil
}

// Replacing a decision must name its predecessor, not just a similar title.
func settleTopic(tx *sql.Tx, project, id string, in *InsightInput, origin string) error {
	if in.Type != "decision" && in.Type != "preference" && in.Type != "goal" && in.Type != "principle" && in.Type != "pattern" && in.Supersedes == "" {
		return nil
	}
	others, err := insights(tx, `i.id<>? AND i.kind=? AND i.scope=? AND (m.project=? OR i.scope='global') AND i.status='confirmed'`, id, in.Type, in.Scope, project)
	if err != nil {
		return err
	}
	var current *Insight
	for i := range others {
		if normalizedTopic(others[i].Topic) == normalizedTopic(in.Topic) {
			if current != nil {
				return errors.New("同一主题存在多条已确认记录，请先在原文中核对")
			}
			current = &others[i]
		}
	}
	if current == nil {
		if in.Supersedes != "" {
			return errors.New("被替代记录已变更或不属于同一项目和主题")
		}
		return nil
	}
	if origin == "rule" || origin == "model" {
		in.Status = "candidate"
		in.Locked = false
		in.Supersedes = ""
		return nil
	}
	if current.Locked {
		return errors.New("该主题已锁定，请先在原文中解锁")
	}
	if current.ID != in.Supersedes {
		return fmt.Errorf("请明确选择要替代的记录 %s", current.ID)
	}
	_, err = tx.Exec("UPDATE insights SET status='superseded' WHERE id=?", current.ID)
	return err
}

func (s *Store) addInsight(memory string, in InsightInput, origin string) (string, error) {
	var id string
	err := s.transact(func(tx *sql.Tx) error {
		m, e := readMemory(tx, memory)
		if e != nil {
			return e
		}
		id, e = putInsight(tx, m, in, origin)
		return e
	})
	return id, err
}

type RevisionInput struct {
	Project   string `json:"project"`
	Statement string `json:"statement"`
	Locked    bool   `json:"locked"`
}

// A user-entered change is its own dated source. Never overwrite a conversation
// or attach new wording to an old message that did not actually say it.
func (s *Store) reviseInsight(id string, in RevisionInput) (Change, error) {
	var change Change
	text := strings.TrimSpace(in.Statement)
	if text == "" || utf8.RuneCountInString(text) > 500 || !validateText(text) || privateText(text) {
		return change, errors.New("请输入 1 到 500 字的新内容，避免包含凭据")
	}
	err := s.transact(func(tx *sql.Tx) error {
		prior, err := insights(tx, `i.id=? AND m.project=? AND m.archived=0 AND i.status='confirmed' AND i.valid=1`, id, in.Project)
		if err != nil {
			return err
		}
		if len(prior) != 1 {
			return errors.New("当前结论或依据已变化，请刷新后核对")
		}
		old := prior[0]
		if !slices.Contains([]string{"decision", "preference", "goal"}, old.Type) {
			return errors.New("仅支持更新决定、偏好和目标")
		}
		if old.Locked {
			return errors.New("该主题已锁定，请先在原文中解锁")
		}
		if old.Statement == text {
			return errors.New("新内容与当前结论相同")
		}
		var kind string
		if err = tx.QueryRow("SELECT kind FROM memories WHERE id=?", old.Memory).Scan(&kind); err != nil {
			return err
		}
		now := stamp()
		// Include the predecessor so returning from A to B to A is a new event.
		m := Memory{Meta: Meta{
			ID: "m_" + digest("revision\x00" + id + "\x00" + text)[:32], Project: old.Project, Kind: kind,
			Title: old.Topic, Source: "手动保存", Channel: "manual", At: now, TimeSource: "manual",
		}, Messages: []Message{{Role: "user", Text: text, At: now}}}
		if err = saveMemory(tx, &m, &change); err != nil {
			return err
		}
		if change.Added != 1 {
			return errors.New("这次更新已经处理或删除，请刷新后核对")
		}
		change.InsightID, err = putInsight(tx, m, InsightInput{
			Type: old.Type, Topic: old.Topic, Statement: text, Scope: old.Scope,
			Status: "confirmed", Locked: in.Locked, Supersedes: old.ID,
		}, "manual")
		return err
	})
	if err != nil {
		return Change{}, err
	}
	return change, nil
}

type Review struct {
	Action     string `json:"action"`
	Supersedes string `json:"supersedes,omitempty"`
}

func (s *Store) review(id string, r Review) error {
	return s.transact(func(tx *sql.Tx) error {
		rows, err := insights(tx, "i.id=?", id)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return sql.ErrNoRows
		}
		x := rows[0]
		if x.Locked && r.Action != "unlock" {
			return errors.New("请先解锁这条记忆")
		}
		switch r.Action {
		case "confirm":
			if (x.Status != "candidate" && x.Status != "inferred") || !x.Valid {
				return errors.New("只能确认依据仍有效的候选或自动整理记忆")
			}
			in := InsightInput{Type: x.Type, Topic: x.Topic, Statement: x.Statement, Start: x.Start, End: x.End, Supersedes: r.Supersedes, Status: "confirmed", Scope: x.Scope}
			m, e := readMemory(tx, x.Memory)
			if e != nil {
				return e
			}
			if e = checkInsight(&in, m); e != nil {
				return e
			}
			if e = settleTopic(tx, m.Project, id, &in, "manual"); e != nil {
				return e
			}
			now := stamp()
			_, err = tx.Exec("UPDATE insights SET status='confirmed',supersedes=nullif(?,''),saved=?,last_verified_at=?,confidence=1.0,stale=0,origin='reviewed' WHERE id=?", r.Supersedes, now, now, id)
		case "reject":
			_, err = tx.Exec("UPDATE insights SET status='rejected' WHERE id=?", id)
		case "lock", "unlock":
			if r.Action == "lock" && (!x.Valid || x.Status != "confirmed") {
				return errors.New("只能锁定依据有效的已确认记忆")
			}
			_, err = tx.Exec("UPDATE insights SET locked=? WHERE id=?", r.Action == "lock", id)
		default:
			return errors.New("未知操作")
		}
		return err
	})
}
const defaultSyncExtractDebounce = 5 * time.Minute

var syncExtractDebounce = defaultSyncExtractDebounce

func queueKnowledge(tx *sql.Tx, id string) error {
	return queueKnowledgeDelayed(tx, id, 0)
}

func queueKnowledgeDelayed(tx *sql.Tx, id string, delay time.Duration) error {
	retryAt := ""
	if delay > 0 {
		retryAt = time.Now().UTC().Add(delay).Format(time.RFC3339Nano)
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO knowledge_jobs(memory,digest,tries,retry_at,error,mode,claimed_by,claimed_until)
 SELECT id,digest,0,?,'','full','','' FROM memories WHERE id=? AND archived=0`, retryAt, id)
	return err
}

// syncDebounceForMemory defers consolidation for actively updating conversations
// while allowing historical/already-quiet synced conversations to run immediately.
func syncDebounceForMemory(m Memory, now time.Time) time.Duration {
	if syncExtractDebounce <= 0 {
		return 0
	}
	var latest time.Time
	if len(m.Messages) > 0 {
		if ts, ok := parseMemoryTime(m.Messages[len(m.Messages)-1].At); ok {
			latest = ts
		}
	}
	if latest.IsZero() && m.revision > 0 {
		sec := int64(m.revision)
		nsec := int64((m.revision - float64(sec)) * 1e9)
		latest = time.Unix(sec, nsec).UTC()
	}
	if latest.IsZero() {
		if ts, ok := parseMemoryTime(m.At); ok {
			latest = ts
		}
	}
	if !latest.IsZero() && now.Sub(latest) >= syncExtractDebounce {
		return 0
	}
	return syncExtractDebounce
}

func parseMemoryTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func queueKnowledgeEntities(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`INSERT INTO knowledge_jobs(memory,digest,mode,claimed_by,claimed_until)
 SELECT id,digest,'entities','','' FROM memories WHERE id=? AND archived=0
 ON CONFLICT(memory) DO UPDATE SET
  digest=excluded.digest,
  mode=CASE WHEN knowledge_jobs.mode='full' AND knowledge_jobs.digest=excluded.digest AND knowledge_jobs.tries<3 THEN 'full' ELSE 'entities' END,
  tries=CASE WHEN knowledge_jobs.mode='full' AND knowledge_jobs.digest=excluded.digest AND knowledge_jobs.tries<3 THEN knowledge_jobs.tries ELSE 0 END,
  retry_at=CASE WHEN knowledge_jobs.mode='full' AND knowledge_jobs.digest=excluded.digest AND knowledge_jobs.tries<3 THEN knowledge_jobs.retry_at ELSE '' END,
  error=CASE WHEN knowledge_jobs.mode='full' AND knowledge_jobs.digest=excluded.digest AND knowledge_jobs.tries<3 THEN knowledge_jobs.error ELSE '' END,
  claimed_by=CASE WHEN knowledge_jobs.mode='full' AND knowledge_jobs.digest=excluded.digest AND knowledge_jobs.tries<3 THEN knowledge_jobs.claimed_by ELSE '' END,
  claimed_until=CASE WHEN knowledge_jobs.mode='full' AND knowledge_jobs.digest=excluded.digest AND knowledge_jobs.tries<3 THEN knowledge_jobs.claimed_until ELSE '' END`, id)
	return err
}

func (s *Store) autoExtractEnabled() bool {
	cfg := s.cfg.active.Load()
	return cfg != nil && cfg.AutoConsolidate && (cfg.Summary.Mode == "local" || cfg.Summary.Mode == "external" || cfg.Summary.Mode == "worker")
}

func projectExtractDisabledTx(tx *sql.Tx, project string) bool {
	if strings.TrimSpace(project) == "" {
		return false
	}
	var disabled bool
	err := tx.QueryRow("SELECT count(*)>0 AND max(extract)=0 FROM bindings WHERE project=?", project).Scan(&disabled)
	return err == nil && disabled
}

type ExtractBackfillReport struct {
	Queued  int `json:"queued"`
	Skipped int `json:"skipped"`
}

// enqueueBackfill queues unarchived historical memories that have no valid
// structured insight yet (optionally scoped to one project family) so imported
// records can be consolidated by knowledgeLoop under the configured budget.
func (s *Store) enqueueBackfill(project string, retryFailed bool) (ExtractBackfillReport, error) {
	var rep ExtractBackfillReport
	cfg := s.cfg.active.Load()
	canModel := cfg != nil && (cfg.Summary.Mode == "local" || (cfg.Summary.Mode == "external" && cfg.AutoConsolidate))
	if !canModel {
		return rep, errors.New("自动提炼需要启用本地模型或在设置中开启外部自动整理")
	}
	project = strings.TrimSpace(project)
	var family []string
	if project != "" {
		family = s.projectFamily(project)
	}
	err := s.transact(func(tx *sql.Tx) error {
		cond := "m.archived=0"
		args := []any{}
		if len(family) > 0 {
			placeholders := strings.Repeat("?,", len(family))
			placeholders = placeholders[:len(placeholders)-1]
			cond += " AND m.project IN (" + placeholders + ")"
			for _, p := range family {
				args = append(args, p)
			}
		} else {
			cond += " AND NOT EXISTS (SELECT 1 FROM bindings b WHERE b.project=m.project AND b.extract=0)"
		}
		rows, err := tx.Query("SELECT m.id,m.digest FROM memories m WHERE "+cond+" ORDER BY m.saved DESC LIMIT 500", args...)
		if err != nil {
			return err
		}
		type item struct{ id, digest string }
		var candidates []item
		for rows.Next() {
			var it item
			if err = rows.Scan(&it.id, &it.digest); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, it)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		for _, it := range candidates {
			var hasInsight bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM insights WHERE memory=? AND valid=1 AND status<>'rejected')", it.id).Scan(&hasInsight); err != nil {
				return err
			}
			if hasInsight {
				rep.Skipped++
				continue
			}
			var tries int
			jobErr := tx.QueryRow("SELECT tries FROM knowledge_jobs WHERE memory=? AND digest=?", it.id, it.digest).Scan(&tries)
			if jobErr == nil {
				if tries < 3 || !retryFailed {
					rep.Skipped++
					continue
				}
			} else if !errors.Is(jobErr, sql.ErrNoRows) {
				return jobErr
			}
			m, err := readMemory(tx, it.id)
			if err != nil {
				return err
			}
			if err = deriveRules(tx, m); err != nil {
				return err
			}
			if err = queueKnowledge(tx, it.id); err != nil {
				return err
			}
			rep.Queued++
		}
		return nil
	})
	return rep, err
}

func (s *Store) visibleInsights(id string) ([]Insight, error) {
	return insights(s.db, `i.memory=? AND i.status<>'rejected' ORDER BY i.locked DESC,i.saved DESC`, id)
}
