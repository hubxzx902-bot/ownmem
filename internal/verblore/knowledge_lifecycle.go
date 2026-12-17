package verblore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// initV6 upgrades schema from v5 to v6 idempotently with lifecycle, autonomous
// consolidation audit logs, insight vectors, project briefs, and sync receipts.
func initV6(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`ALTER TABLE insights ADD COLUMN confidence REAL NOT NULL DEFAULT 1.0`,
		`ALTER TABLE insights ADD COLUMN support_count INTEGER NOT NULL DEFAULT 1`,
		`ALTER TABLE insights ADD COLUMN last_verified_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE insights ADD COLUMN access_count INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE insights ADD COLUMN last_accessed_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE insights ADD COLUMN auto_action TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE insights ADD COLUMN stale INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE insights ADD COLUMN vector_key TEXT NOT NULL DEFAULT ''`,
		`UPDATE insights SET last_verified_at=saved WHERE last_verified_at=''`,
		`CREATE INDEX IF NOT EXISTS insight_vector_key ON insights(vector_key)`,
		`CREATE TRIGGER IF NOT EXISTS clean_insight_vectors AFTER DELETE ON insights BEGIN
		  DELETE FROM vectors WHERE key=old.vector_key
		   AND NOT EXISTS(SELECT 1 FROM parts WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM insights WHERE vector_key=old.vector_key);
		 END`,
		`ALTER TABLE memories ADD COLUMN access_count INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE memories ADD COLUMN last_accessed_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE memories ADD COLUMN tier TEXT NOT NULL DEFAULT 'hot'`,
		`CREATE INDEX IF NOT EXISTS memories_tier ON memories(archived, tier, project)`,
		`CREATE TABLE IF NOT EXISTS insight_events(
		  id INTEGER PRIMARY KEY AUTOINCREMENT,
		  insight_id TEXT NOT NULL,
		  project TEXT NOT NULL DEFAULT '',
		  action TEXT NOT NULL,
		  prev_status TEXT NOT NULL DEFAULT '',
		  new_status TEXT NOT NULL DEFAULT '',
		  related_id TEXT NOT NULL DEFAULT '',
		  reason TEXT NOT NULL DEFAULT '',
		  created_at TEXT NOT NULL,
		  reverted INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS insight_events_recent ON insight_events(reverted, id DESC)`,
		`CREATE TABLE IF NOT EXISTS project_briefs(
		  project TEXT PRIMARY KEY,
		  content TEXT NOT NULL,
		  digest TEXT NOT NULL,
		  updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sync_receipts(
		  device TEXT NOT NULL,
		  batch_key TEXT NOT NULL,
		  memory_id TEXT NOT NULL,
		  revision REAL NOT NULL,
		  turns INTEGER NOT NULL,
		  created_at TEXT NOT NULL,
		  PRIMARY KEY(device, batch_key)
		)`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	rows, err := tx.Query("SELECT id,topic,statement FROM insights WHERE vector_key=''")
	if err != nil {
		return err
	}
	type pair struct{ id, key string }
	var backfill []pair
	for rows.Next() {
		var id, topic, stmt string
		if err = rows.Scan(&id, &topic, &stmt); err != nil {
			rows.Close()
			return err
		}
		backfill = append(backfill, pair{id, insightVectorKey(topic, stmt)})
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, p := range backfill {
		if _, err = tx.Exec("UPDATE insights SET vector_key=? WHERE id=?", p.key, p.id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("PRAGMA user_version=6"); err != nil {
		return err
	}
	return tx.Commit()
}

// initV10 upgrades schema from v9 to v10 idempotently with memory retention
// classification (keep/ephemeral/pinned) and auto-archiving provenance.
func initV10(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`ALTER TABLE memories ADD COLUMN retention TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE memories ADD COLUMN retention_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE memories ADD COLUMN retention_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE memories ADD COLUMN auto_archived INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX IF NOT EXISTS memories_retention ON memories(archived, retention, auto_archived)`,
		`PRAGMA user_version=10`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const autoArchiveCooldownDays = 3

type runtimeMetrics struct {
	hookCalls        atomic.Int64
	hookHits         atomic.Int64
	hookSemanticHits atomic.Int64
	autoRecallCalls  atomic.Int64
	autoRecallHits   atomic.Int64
	autoSemanticHits atomic.Int64
	consolidateRuns  atomic.Int64
	autoAdded        atomic.Int64
	autoReinforced   atomic.Int64
	autoSuperseded   atomic.Int64
	autoConflicts    atomic.Int64
	compactionRuns   atomic.Int64
	coldDemoted      atomic.Int64
	autoArchived     atomic.Int64
}

type InsightEvent struct {
	ID         int64  `json:"id"`
	InsightID  string `json:"insight_id"`
	Project    string `json:"project"`
	Action     string `json:"action"`
	PrevStatus string `json:"prev_status"`
	NewStatus  string `json:"new_status"`
	RelatedID  string `json:"related_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
	CreatedAt  string `json:"created_at"`
	Reverted   bool   `json:"reverted"`
	Topic      string `json:"topic,omitempty"`
	Statement  string `json:"statement,omitempty"`
}

func recordInsightEvent(tx *sql.Tx, insightID, project, action, prevStatus, newStatus, relatedID, reason string) error {
	_, err := tx.Exec(`INSERT INTO insight_events(insight_id,project,action,prev_status,new_status,related_id,reason,created_at)
 VALUES(?,?,?,?,?,?,?,?)`, insightID, project, action, prevStatus, newStatus, relatedID, excerpt(strings.TrimSpace(reason), 180), stamp())
	return err
}

func (s *Store) recentInsightEvents(limit int) ([]InsightEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.db.Query(`SELECT e.id,e.insight_id,e.project,e.action,e.prev_status,e.new_status,e.related_id,e.reason,e.created_at,e.reverted,
 coalesce(i.topic,''),coalesce(i.statement,'')
 FROM insight_events e LEFT JOIN insights i ON i.id=e.insight_id
 ORDER BY e.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InsightEvent{}
	for rows.Next() {
		var ev InsightEvent
		if err = rows.Scan(&ev.ID, &ev.InsightID, &ev.Project, &ev.Action, &ev.PrevStatus, &ev.NewStatus, &ev.RelatedID, &ev.Reason, &ev.CreatedAt, &ev.Reverted, &ev.Topic, &ev.Statement); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// revertInsightEvent rolls back an autonomous consolidation event transactionally.
func (s *Store) revertInsightEvent(eventID int64) error {
	return s.transact(func(tx *sql.Tx) error {
		var ev InsightEvent
		err := tx.QueryRow(`SELECT id,insight_id,project,action,prev_status,new_status,related_id,reverted FROM insight_events WHERE id=?`, eventID).
			Scan(&ev.ID, &ev.InsightID, &ev.Project, &ev.Action, &ev.PrevStatus, &ev.NewStatus, &ev.RelatedID, &ev.Reverted)
		if err != nil {
			return err
		}
		if ev.Reverted {
			return errors.New("该自动变更已经撤销")
		}
		var locked bool
		var origin string
		if err = tx.QueryRow("SELECT locked,origin FROM insights WHERE id=?", ev.InsightID).Scan(&locked, &origin); err == nil {
			if locked {
				return errors.New("该记忆已被人工锁定，请先解锁再撤销")
			}
			if origin == "reviewed" || origin == "manual" || origin == "explicit" {
				return errors.New("该记忆已由人工核对确认，不能通过自动事件撤销")
			}
		}
		switch ev.Action {
		case "auto_add", "conflict":
			if _, err = tx.Exec("UPDATE insights SET status='rejected' WHERE id=?", ev.InsightID); err != nil {
				return err
			}
		case "auto_supersede":
			if _, err = tx.Exec("UPDATE insights SET status='rejected' WHERE id=?", ev.InsightID); err != nil {
				return err
			}
			if ev.RelatedID != "" {
				restore := ev.PrevStatus
				if restore == "" {
					restore = "confirmed"
				}
				if _, err = tx.Exec("UPDATE insights SET status=? WHERE id=? AND status='superseded'", restore, ev.RelatedID); err != nil {
					return err
				}
			}
		case "auto_reinforce", "auto_promote":
			prev := ev.PrevStatus
			if prev == "" {
				prev = "inferred"
			}
			if _, err = tx.Exec("UPDATE insights SET status=?,support_count=max(1,support_count-1) WHERE id=?", prev, ev.InsightID); err != nil {
				return err
			}
		case "auto_dedupe":
			if _, err = tx.Exec("UPDATE insights SET status='inferred' WHERE id=? AND status='superseded'", ev.InsightID); err != nil {
				return err
			}
			if ev.RelatedID != "" {
				if _, err = tx.Exec("UPDATE insights SET support_count=max(1,support_count-1) WHERE id=?", ev.RelatedID); err != nil {
					return err
				}
			}
		default:
			return errors.New("不支持撤销此类变更")
		}
		_, err = tx.Exec("UPDATE insight_events SET reverted=1 WHERE id=?", eventID)
		return err
	})
}

func (s *Store) recordMemoryAccess(id string) {
	if id == "" {
		return
	}
	_, _ = s.db.Exec("UPDATE memories SET access_count=access_count+1,last_accessed_at=?,tier='hot' WHERE id=? AND archived=0", stamp(), id)
}

func (s *Store) recordInsightAccess(ids []string) {
	if len(ids) == 0 {
		return
	}
	now := stamp()
	for _, id := range ids {
		if id == "" {
			continue
		}
		_, _ = s.db.Exec("UPDATE insights SET access_count=access_count+1,last_accessed_at=?,stale=0 WHERE id=?", now, id)
	}
}

type MemoryHealth struct {
	MemoriesHot          int    `json:"memories_hot"`
	MemoriesCold         int    `json:"memories_cold"`
	MemoriesArchived     int    `json:"memories_archived"`
	MemoriesAutoArchived int    `json:"memories_auto_archived"`
	InsightsLocked    int    `json:"insights_locked"`
	InsightsConfirmed int    `json:"insights_confirmed"`
	InsightsInferred  int    `json:"insights_inferred"`
	InsightsCandidate int    `json:"insights_candidate"`
	InsightsSuperseded int   `json:"insights_superseded"`
	InsightsStale     int    `json:"insights_stale"`
	InsightsEmbedded  int    `json:"insights_embedded"`
	InsightsActive    int    `json:"insights_active"`
	PendingJobs       int    `json:"pending_jobs"`
	FailedJobs        int    `json:"failed_jobs"`
	ProjectBriefs     int    `json:"project_briefs"`
	VectorCacheModel  string `json:"vector_cache_model,omitempty"`
	VectorCacheItems  int    `json:"vector_cache_items"`
	VectorCacheKB     int64  `json:"vector_cache_kb"`
	HookCalls         int64  `json:"hook_calls"`
	HookHits          int64  `json:"hook_hits"`
	HookSemanticHits  int64  `json:"hook_semantic_hits"`
	AutoRecallCalls   int64  `json:"auto_recall_calls"`
	AutoRecallHits    int64  `json:"auto_recall_hits"`
	AutoSemanticHits  int64  `json:"auto_semantic_hits"`
	ConsolidateRuns   int64  `json:"consolidate_runs"`
	AutoAdded         int64  `json:"auto_added"`
	AutoReinforced    int64  `json:"auto_reinforced"`
	AutoSuperseded    int64  `json:"auto_superseded"`
	AutoConflicts     int64  `json:"auto_conflicts"`
	CompactionRuns    int64  `json:"compaction_runs"`
	ColdDemoted       int64  `json:"cold_demoted"`
	AutoArchived      int64  `json:"auto_archived"`
	BackupStatus
	Worker WorkerStatus `json:"worker"`
}

func (s *Store) memoryHealth(ctx context.Context) (MemoryHealth, error) {
	var h MemoryHealth
	err := s.db.QueryRowContext(ctx, `SELECT
 count(DISTINCT fingerprint) FILTER(WHERE archived=0 AND tier='hot'),
 count(DISTINCT fingerprint) FILTER(WHERE archived=0 AND tier='cold'),
 count(DISTINCT fingerprint) FILTER(WHERE archived=1),
 count(DISTINCT fingerprint) FILTER(WHERE archived=1 AND auto_archived=1)
 FROM memories`).Scan(&h.MemoriesHot, &h.MemoriesCold, &h.MemoriesArchived, &h.MemoriesAutoArchived)
	if err != nil {
		return h, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT
 count(*) FILTER(WHERE i.valid=1 AND i.locked=1 AND i.status='confirmed'),
 count(*) FILTER(WHERE i.valid=1 AND i.status='confirmed'),
 count(*) FILTER(WHERE i.valid=1 AND i.status='inferred'),
 count(*) FILTER(WHERE i.valid=1 AND i.status='candidate'),
 count(*) FILTER(WHERE i.status='superseded'),
 count(*) FILTER(WHERE i.valid=1 AND i.stale=1)
 FROM insights i JOIN memories m ON m.id=i.memory WHERE m.archived=0`).Scan(
		&h.InsightsLocked, &h.InsightsConfirmed, &h.InsightsInferred, &h.InsightsCandidate, &h.InsightsSuperseded, &h.InsightsStale)
	if err != nil {
		return h, err
	}
	h.InsightsActive = h.InsightsConfirmed + h.InsightsInferred
	if e := s.embedder(); e != nil {
		_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM insights i JOIN memories m ON m.id=i.memory
 JOIN vectors v ON v.key=i.vector_key AND v.model=?
 WHERE m.archived=0 AND i.valid=1 AND i.status IN ('confirmed','inferred')`, e.model).Scan(&h.InsightsEmbedded)
	}
	_ = s.db.QueryRowContext(ctx, "SELECT count(*),count(*) FILTER(WHERE tries>=3) FROM knowledge_jobs").Scan(&h.PendingJobs, &h.FailedJobs)
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM project_briefs").Scan(&h.ProjectBriefs)
	model, items, bytes := s.vcache.stats()
	h.VectorCacheModel, h.VectorCacheItems, h.VectorCacheKB = model, items, bytes/1024
	if s.metrics != nil {
		h.HookCalls = s.metrics.hookCalls.Load()
		h.HookHits = s.metrics.hookHits.Load()
		h.HookSemanticHits = s.metrics.hookSemanticHits.Load()
		h.AutoRecallCalls = s.metrics.autoRecallCalls.Load()
		h.AutoRecallHits = s.metrics.autoRecallHits.Load()
		h.AutoSemanticHits = s.metrics.autoSemanticHits.Load()
		h.ConsolidateRuns = s.metrics.consolidateRuns.Load()
		h.AutoAdded = s.metrics.autoAdded.Load()
		h.AutoReinforced = s.metrics.autoReinforced.Load()
		h.AutoSuperseded = s.metrics.autoSuperseded.Load()
		h.AutoConflicts = s.metrics.autoConflicts.Load()
		h.CompactionRuns = s.metrics.compactionRuns.Load()
		h.ColdDemoted = s.metrics.coldDemoted.Load()
		h.AutoArchived = s.metrics.autoArchived.Load()
	}
	h.BackupStatus = s.backupStatus()
	h.Worker = s.workerStatus(ctx)
	return h, nil
}

type CompactReport struct {
	AutoArchived     int `json:"auto_archived"`
	ColdDemoted      int `json:"cold_demoted"`
	Deduplicated     int `json:"deduplicated"`
	StaleMarked      int `json:"stale_marked"`
	BriefsUpdated    int `json:"briefs_updated"`
	OrphanVecCleaned int `json:"orphan_vectors_cleaned"`
}

// compact runs long-term memory maintenance: auto-archiving cooldown-expired
// ephemeral auto-captured memories, cold-tiering low-signal stale turns,
// merging duplicate inferred insights, flagging stale goals, and refreshing
// cached L0 project briefs. Originals are never deleted or altered.
func (s *Store) compact(ctx context.Context) (CompactReport, error) {
	var rep CompactReport
	cutoffAutoArchive := time.Now().UTC().AddDate(0, 0, -autoArchiveCooldownDays).Format(time.RFC3339Nano)
	cutoffCold := time.Now().UTC().AddDate(0, 0, -60).Format(time.RFC3339Nano)
	cutoffStale := time.Now().UTC().AddDate(0, 0, -90).Format(time.RFC3339Nano)
	err := s.transact(func(tx *sql.Tx) error {
		// 0. Auto-archive cooldown-expired ephemeral auto-captured memories that
		// produced no active insights and were never manually touched or revisited.
		res, err := tx.ExecContext(ctx, `UPDATE memories SET archived=1,auto_archived=1
 WHERE archived=0 AND favorite=0 AND edited=0 AND access_count=0
 AND retention='ephemeral' AND channel IN ('hook','clip','inbox')
 AND coalesce(nullif(at,''),saved)<?
 AND NOT EXISTS(SELECT 1 FROM insights i WHERE i.memory=memories.id AND i.valid=1 AND i.status IN ('confirmed','inferred','candidate'))
 AND NOT EXISTS(SELECT 1 FROM entity_links l WHERE l.memory=memories.id AND l.state='linked' AND l.origin='manual')`, cutoffAutoArchive)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			rep.AutoArchived = int(n)
		}

		// 1. Demote low-signal old unaccessed memories without insights to cold tier.
		res, err = tx.ExecContext(ctx, `UPDATE memories SET tier='cold'
 WHERE archived=0 AND tier='hot' AND favorite=0 AND access_count=0
 AND count<=2 AND length(body)<=900
 AND coalesce(nullif(at,''),saved)<?
 AND NOT EXISTS(SELECT 1 FROM insights i WHERE i.memory=memories.id AND i.valid=1 AND i.status IN ('confirmed','inferred','candidate'))`, cutoffCold)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			rep.ColdDemoted = int(n)
		}

		// 2. Flag unlocked unverified old goals as stale.
		res, err = tx.ExecContext(ctx, `UPDATE insights SET stale=1
 WHERE kind='goal' AND locked=0 AND stale=0 AND valid=1 AND status IN ('confirmed','inferred')
 AND coalesce(nullif(last_accessed_at,''),coalesce(nullif(last_verified_at,''),saved))<?`, cutoffStale)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			rep.StaleMarked = int(n)
		}

		// 3. Deduplicate near-identical inferred insights in the same project.
		all, err := insights(tx, `m.archived=0 AND i.valid=1 AND i.status IN ('confirmed','inferred')
 ORDER BY (i.status='confirmed') DESC,i.locked DESC,i.support_count DESC,i.saved DESC,i.id`)
		if err != nil {
			return err
		}
		byScope := map[string][]Insight{}
		for _, item := range all {
			// "未分类" lacks a shared project boundary; never merge unrelated uncategorized chats.
			if item.Project == defaultProject {
				continue
			}
			key := item.Project + "\x00" + item.Type + "\x00" + normalizedTopic(item.Topic)
			byScope[key] = append(byScope[key], item)
		}
		for _, group := range byScope {
			if len(group) < 2 {
				continue
			}
			keep := group[0]
			for _, dup := range group[1:] {
				if dup.Status != "inferred" || dup.Locked {
					continue
				}
				if insightOverlap(keep.Statement, dup.Statement) >= 0.72 {
					if _, err = tx.ExecContext(ctx, "UPDATE insights SET status='superseded',supersedes=? WHERE id=?", keep.ID, dup.ID); err != nil {
						return err
					}
					if _, err = tx.ExecContext(ctx, "UPDATE insights SET support_count=support_count+?,last_verified_at=max(last_verified_at,?) WHERE id=?", dup.SupportCount, dup.Saved, keep.ID); err != nil {
						return err
					}
					if err = recordInsightEvent(tx, dup.ID, dup.Project, "auto_dedupe", "inferred", "superseded", keep.ID, "与已有同主题结论高度重复，已合并证据计数"); err != nil {
						return err
					}
					rep.Deduplicated++
				}
			}
		}

		// 4. Clean any unreferenced vectors.
		res, err = tx.ExecContext(ctx, `DELETE FROM vectors
 WHERE NOT EXISTS(SELECT 1 FROM parts p WHERE p.vector_key=vectors.key)
 AND NOT EXISTS(SELECT 1 FROM insights i WHERE i.vector_key=vectors.key)
 AND NOT EXISTS(SELECT 1 FROM handoffs h WHERE h.vector_key=vectors.key)`)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			rep.OrphanVecCleaned = int(n)
			s.vectorRevision.Add(1)
		}

		// 5. Refresh compact deterministic L0 briefs per project.
		n, err := rebuildBriefsTx(ctx, tx)
		if err != nil {
			return err
		}
		rep.BriefsUpdated = n
		return nil
	})
	if err == nil && s.metrics != nil {
		s.metrics.compactionRuns.Add(1)
		s.metrics.coldDemoted.Add(int64(rep.ColdDemoted))
		s.metrics.autoArchived.Add(int64(rep.AutoArchived))
		if rep.OrphanVecCleaned > 0 || rep.AutoArchived > 0 {
			s.vcache.invalidate()
		}
	}
	return rep, err
}

func insightOverlap(a, b string) float64 {
	ta := topicTokens(a)
	tb := topicTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		if strings.TrimSpace(a) == strings.TrimSpace(b) {
			return 1
		}
		return 0
	}
	set := make(map[string]bool, len(ta))
	for _, x := range ta {
		set[x] = true
	}
	shared := 0
	for _, y := range tb {
		if set[y] {
			shared++
		}
	}
	return float64(2*shared) / float64(len(ta)+len(tb))
}

func formatBrief(project string, items []Insight, maxBytes int) string {
	if len(items) == 0 {
		return ""
	}
	var lines []string
	var topics []string
	seenTopic := map[string]bool{}
	used := 0
	for _, f := range items {
		if privateText(f.Topic) || privateText(f.Statement) {
			continue
		}
		norm := normalizedTopic(f.Topic)
		if !seenTopic[norm] && len(topics) < 16 {
			seenTopic[norm] = true
			topics = append(topics, f.Topic)
		}
		if len(lines) >= 8 {
			continue
		}
		tag := ""
		if f.Status == "inferred" {
			tag = "[自动] "
		}
		line := fmt.Sprintf("%s%s · %s", tag, f.Topic, excerpt(strings.Join(strings.Fields(f.Statement), " "), 90))
		if used+len(line)+2 > maxBytes-140 {
			continue
		}
		lines = append(lines, line)
		used += len(line) + 2
	}
	if len(lines) == 0 {
		return ""
	}
	if len(topics) > len(lines) {
		lines = append(lines, "更多主题："+strings.Join(topics, "、"))
	}
	return strings.Join(lines, "\n")
}

func rebuildBriefsTx(ctx context.Context, tx *sql.Tx) (int, error) {
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT project FROM memories WHERE archived=0")
	if err != nil {
		return 0, err
	}
	var projects []string
	for rows.Next() {
		var p string
		if err = rows.Scan(&p); err != nil {
			rows.Close()
			return 0, err
		}
		projects = append(projects, p)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, err
	}
	updated := 0
	now := stamp()
	for _, project := range projects {
		fs, err := insights(tx, `m.archived=0 AND i.valid=1 AND i.stale=0 AND i.status IN ('confirmed','inferred')
 AND (m.project=? OR (i.scope='global' AND i.kind IN ('preference','fact','goal')))
 ORDER BY i.locked DESC,(i.status='confirmed') DESC,i.support_count DESC,i.access_count DESC,i.saved DESC LIMIT 40`, project)
		if err != nil {
			return updated, err
		}
		content := formatBrief(project, fs, 950)
		if content == "" {
			_, _ = tx.ExecContext(ctx, "DELETE FROM project_briefs WHERE project=?", project)
			continue
		}
		h := digest(content)
		var oldHash string
		if err = tx.QueryRowContext(ctx, "SELECT digest FROM project_briefs WHERE project=?", project).Scan(&oldHash); err == nil && oldHash == h {
			continue
		}
		if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO project_briefs(project,content,digest,updated_at) VALUES(?,?,?,?)", project, content, h, now); err != nil {
			return updated, err
		}
		updated++
	}
	return updated, nil
}

func (s *Store) lifecycleLoop(ctx context.Context) {
	timer := time.NewTicker(6 * time.Hour)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_, _ = s.compact(ctx)
		}
	}
}

// lifecycleScoreModifier computes a bounded ranking adjustment for raw hits
// based on tier, superseded/stale status, access reinforcement, and gentle
// recency decay. Exact quotes keep priority; superseded and cold memories sink.
func lifecycleScoreModifier(h Hit, hasSuperseded bool, now time.Time) float64 {
	if h.Field == "text" || h.Field == "insight" {
		return 0
	}
	var delta float64
	if hasSuperseded {
		delta -= 0.16
	}
	if h.Tier == "cold" {
		delta -= 0.14
	}
	if h.AccessCount > 0 {
		delta += min(0.05, 0.015*math.Log1p(float64(h.AccessCount)))
	}
	// Gentle recency tie-break (bounded <= +0.025) so historical benchmarks remain accurate.
	at := h.MessageAt
	if at == "" {
		at = h.At
	}
	if at != "" {
		if _, sec := parseTime(at); sec > 0 {
			ageDays := max(0, now.Sub(time.Unix(int64(sec), 0)).Hours()/24)
			delta += 0.025 * math.Exp(-ageDays/90.0)
		}
	}
	return delta
}

func insightVectorKey(topic, statement string) string {
	return digest("insight\x00" + strings.TrimSpace(topic) + "\x00" + strings.TrimSpace(statement))
}

func insightEmbedText(topic, statement string) string {
	t := strings.TrimSpace(topic)
	s := strings.TrimSpace(statement)
	if t == "" || strings.HasPrefix(s, t) {
		return excerpt(s, 300)
	}
	return excerpt(t+"："+s, 360)
}

func utf8RuneLen(s string) int { return utf8.RuneCountInString(s) }
