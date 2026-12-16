package verblore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// initV9 upgrades schema from v8 to v9 idempotently with lightweight entity
// aggregation tables (entities, entity_aliases, entity_links) and cascade rules.
func initV9(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS entities(
		  id TEXT PRIMARY KEY,
		  name TEXT NOT NULL,
		  kind TEXT NOT NULL DEFAULT 'object' CHECK(kind IN ('object','thread','custom')),
		  state TEXT NOT NULL DEFAULT 'candidate' CHECK(state IN ('candidate','active','blocked','merged')),
		  merged_into TEXT REFERENCES entities(id),
		  created_at TEXT NOT NULL,
		  updated_at TEXT NOT NULL,
		  CHECK(merged_into IS NULL OR merged_into <> id)
		)`,
		`CREATE INDEX IF NOT EXISTS entities_state ON entities(state, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS entity_aliases(
		  entity TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
		  normalized TEXT NOT NULL,
		  display TEXT NOT NULL,
		  origin TEXT NOT NULL DEFAULT 'rule',
		  trust TEXT NOT NULL DEFAULT 'hint' CHECK(trust IN ('hint','verified','blocked')),
		  PRIMARY KEY(entity, normalized)
		)`,
		`CREATE INDEX IF NOT EXISTS entity_alias_lookup ON entity_aliases(normalized, trust, entity)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS insight_owner ON insights(memory, id)`,
		`CREATE TABLE IF NOT EXISTS entity_links(
		  entity TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
		  memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
		  insight TEXT,
		  seq INTEGER NOT NULL DEFAULT 0,
		  anchor TEXT NOT NULL DEFAULT '',
		  origin TEXT NOT NULL DEFAULT 'rule',
		  state TEXT NOT NULL DEFAULT 'linked' CHECK(state IN ('suggested','linked','rejected','invalid')),
		  rank_at INTEGER NOT NULL DEFAULT 0,
		  FOREIGN KEY(memory, insight) REFERENCES insights(memory, id) ON DELETE CASCADE
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS entity_fact_link ON entity_links(entity, insight) WHERE insight IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS entity_mention_link ON entity_links(entity, memory, anchor, seq) WHERE insight IS NULL`,
		`CREATE INDEX IF NOT EXISTS entity_link_source ON entity_links(memory, insight)`,
		`CREATE INDEX IF NOT EXISTS entity_link_recall ON entity_links(entity, rank_at DESC, insight) WHERE state='linked' AND insight IS NOT NULL`,
		`CREATE TRIGGER IF NOT EXISTS recheck_entity_links AFTER UPDATE OF body ON memories BEGIN
		  UPDATE entity_links SET state='invalid'
		   WHERE memory=old.id AND insight IS NULL AND origin<>'manual' AND state='linked';
		 END`,
		`PRAGMA user_version=9`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// initV11 upgrades schema from v10 to v11 idempotently with job mode
// ('full' vs 'entities') and per-memory model entity scan watermark.
func initV11(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`ALTER TABLE knowledge_jobs ADD COLUMN mode TEXT NOT NULL DEFAULT 'full'`,
		`ALTER TABLE memories ADD COLUMN entities_digest TEXT NOT NULL DEFAULT ''`,
		`PRAGMA user_version=11`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type EntityAlias struct {
	Entity     string `json:"entity,omitempty"`
	Normalized string `json:"normalized"`
	Display    string `json:"display"`
	Origin     string `json:"origin"`
	Trust      string `json:"trust"`
}

type EntitySummary struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Kind         string        `json:"kind"`
	State        string        `json:"state"`
	Aliases      []EntityAlias `json:"aliases,omitempty"`
	Sources      []string      `json:"sources,omitempty"`
	Projects     []string      `json:"projects,omitempty"`
	MemoryCount  int           `json:"memory_count"`
	InsightCount int           `json:"insight_count"`
	LatestAt     string        `json:"latest_at,omitempty"`
	UpdatedAt    string        `json:"updated_at,omitempty"`
}

type EntityTimelineItem struct {
	Memory     string `json:"memory"`
	Title      string `json:"title"`
	Source     string `json:"source"`
	Project    string `json:"project"`
	Writer     string `json:"writer,omitempty"`
	At         string `json:"at"`
	TimeSource string `json:"time_source,omitempty"`
	Saved      string `json:"saved"`
	Seq        int    `json:"seq"`
	Anchor     string `json:"anchor"`
	Excerpt    string `json:"excerpt"`
	Link       string `json:"link"`
	Origin     string `json:"origin"`
}

type EntityDetail struct {
	Entity   EntitySummary        `json:"entity"`
	Current  []Insight            `json:"current"`
	Pending  []Insight            `json:"pending"`
	History  []Insight            `json:"history"`
	Timeline []EntityTimelineItem `json:"timeline"`
}

type modelEntityMention struct {
	Name string `json:"name"`
	Seq  *int   `json:"seq"`
	Kind string `json:"kind"`
}

// genericEntityTerms suppresses overly broad technology/process words from
// auto-activating as cross-project entities (preventing false collisions across
// unrelated repositories that happen to share a tool like SQLite or Docker).
var genericEntityTerms = map[string]bool{
	"sqlite": true, "postgres": true, "postgresql": true, "mysql": true, "redis": true,
	"docker": true, "kubernetes": true, "k8s": true, "nginx": true, "caddy": true,
	"linux": true, "macos": true, "windows": true, "python": true, "golang": true,
	"go": true, "javascript": true, "typescript": true, "node": true, "nodejs": true,
	"react": true, "vue": true, "html": true, "css": true, "json": true, "yaml": true,
	"http": true, "https": true, "api": true, "rest": true, "mcp": true, "hook": true,
	"hooks": true, "llm": true, "ai": true, "rag": true, "git": true, "github": true,
	"ssh": true, "oauth": true, "jwt": true, "cdn": true, "dns": true, "vpc": true,
	"aws": true, "cli": true, "sdk": true, "sql": true, "fts": true, "fts5": true,
	"数据库": true, "日志": true, "部署": true, "测试": true, "生产": true, "本地": true,
	"云端": true, "缓存": true, "向量": true, "重排": true, "配置": true, "接口": true,
	"前端": true, "后端": true, "脚本": true, "文档": true, "文件": true, "总结": true,
	"方案": true, "需求": true, "项目": true, "问题": true, "优化": true, "记忆": true,
	"系统": true, "默认": true, "未分类": true, "记忆库": true, "通用": true, "功能": true,
	"架构": true, "设计": true, "代码": true, "模型": true, "工具": true, "插件": true,
}

func normalizeEntityName(raw string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	return strings.ToLower(s)
}

func validEntityName(raw string, allowGeneric bool) (string, string, bool) {
	display := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if display == "" || privateText(display) {
		return "", "", false
	}
	norm := normalizeEntityName(display)
	runes := utf8.RuneCountInString(norm)
	if runes < 2 || runes > 48 {
		return "", "", false
	}
	if isASCIIWord(norm) && len(norm) < 3 {
		return "", "", false
	}
	if !allowGeneric && (genericEntityTerms[norm] || isScratchWorkspaceName(norm)) {
		return "", "", false
	}
	return display, norm, true
}

func entityIDFor(norm string) string {
	return "e_" + digest("entity\x00"+norm)[:16]
}

func resolveMergedEntity(q interface{ QueryRow(string, ...any) *sql.Row }, id string) string {
	curr := strings.TrimSpace(id)
	for depth := 0; depth < 8 && curr != ""; depth++ {
		var next sql.NullString
		if err := q.QueryRow("SELECT merged_into FROM entities WHERE id=?", curr).Scan(&next); err != nil || !next.Valid || next.String == "" || next.String == curr {
			break
		}
		curr = next.String
	}
	return curr
}

func entityRankAt(m *Memory) int64 {
	if t, ok := parseHandoffStamp(m.UpdatedAt); ok {
		return t.Unix()
	}
	if t, ok := parseHandoffStamp(m.At); ok {
		return t.Unix()
	}
	if t, ok := parseHandoffStamp(m.Saved); ok {
		return t.Unix()
	}
	return time.Now().UTC().Unix()
}

func upsertEntityTx(tx *sql.Tx, display, kind, origin, initialState, aliasTrust string, allowGeneric bool) (string, bool, error) {
	disp, norm, ok := validEntityName(display, allowGeneric)
	if !ok {
		return "", false, nil
	}
	if kind != "object" && kind != "thread" && kind != "custom" {
		kind = "object"
	}
	if initialState == "" {
		initialState = "candidate"
	}
	if aliasTrust == "" {
		aliasTrust = "hint"
	}

	// Check if this normalized name is already blocked globally.
	var blocked bool
	if err := tx.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM entity_aliases a JOIN entities e ON e.id=a.entity
		WHERE a.normalized=? AND (a.trust='blocked' OR e.state='blocked')
	)`, norm).Scan(&blocked); err != nil {
		return "", false, err
	}
	if blocked && !allowGeneric {
		return "", false, nil
	}

	// Match existing active/candidate entity by verified or exact normalized alias.
	rows, err := tx.Query(`SELECT a.entity, e.state, a.trust FROM entity_aliases a JOIN entities e ON e.id=a.entity
 WHERE a.normalized=? AND e.state IN ('active','candidate','merged')
 ORDER BY (e.state='active') DESC, (a.trust='verified') DESC`, norm)
	if err != nil {
		return "", false, err
	}
	var matchedIDs []string
	for rows.Next() {
		var eid, st, tr string
		if err = rows.Scan(&eid, &st, &tr); err != nil {
			rows.Close()
			return "", false, err
		}
		canon := resolveMergedEntity(tx, eid)
		if !slices.Contains(matchedIDs, canon) {
			matchedIDs = append(matchedIDs, canon)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return "", false, err
	}
	if len(matchedIDs) > 1 {
		// Ambiguous alias shared across multiple distinct entities -> do not auto-guess.
		return "", false, nil
	}
	now := stamp()
	if len(matchedIDs) == 1 {
		id := matchedIDs[0]
		if initialState == "active" {
			_, _ = tx.Exec("UPDATE entities SET state='active',updated_at=? WHERE id=? AND state='candidate'", now, id)
		}
		if aliasTrust == "verified" {
			_, _ = tx.Exec("UPDATE entity_aliases SET trust='verified' WHERE entity=? AND normalized=? AND trust<>'blocked'", id, norm)
		}
		return id, false, nil
	}

	id := entityIDFor(norm)
	if _, err = tx.Exec(`INSERT OR IGNORE INTO entities(id,name,kind,state,created_at,updated_at) VALUES(?,?,?,?,?,?)`,
		id, disp, kind, initialState, now, now); err != nil {
		return "", false, err
	}
	if _, err = tx.Exec(`INSERT OR IGNORE INTO entity_aliases(entity,normalized,display,origin,trust) VALUES(?,?,?,?,?)`,
		id, norm, disp, origin, aliasTrust); err != nil {
		return "", false, err
	}
	return id, true, nil
}

func linkEntityMentionTx(tx *sql.Tx, entityID, memoryID string, seq int, anchor, origin string, rankAt int64) error {
	if entityID == "" || memoryID == "" {
		return nil
	}
	// Never recreate a link the user explicitly unlinked (rejected).
	var rejected bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM entity_links WHERE entity=? AND memory=? AND insight IS NULL AND anchor=? AND state='rejected')`,
		entityID, memoryID, anchor).Scan(&rejected); err != nil || rejected {
		return err
	}
	_, err := tx.Exec(`INSERT INTO entity_links(entity,memory,insight,seq,anchor,origin,state,rank_at)
 VALUES(?,?,NULL,?,?,?,'linked',?)
 ON CONFLICT(entity,memory,anchor,seq) WHERE insight IS NULL DO UPDATE SET
  state=CASE WHEN entity_links.state='rejected' THEN 'rejected' ELSE 'linked' END,
  rank_at=max(entity_links.rank_at,excluded.rank_at)`,
		entityID, memoryID, seq, anchor, origin, rankAt)
	return err
}

func linkEntityInsightTx(tx *sql.Tx, entityID, memoryID, insightID string, seq int, anchor, origin string, rankAt int64) error {
	if entityID == "" || memoryID == "" || insightID == "" {
		return nil
	}
	var rejected bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM entity_links WHERE entity=? AND insight=? AND state='rejected')`,
		entityID, insightID).Scan(&rejected); err != nil || rejected {
		return err
	}
	_, err := tx.Exec(`INSERT INTO entity_links(entity,memory,insight,seq,anchor,origin,state,rank_at)
 VALUES(?,?,?,?,?,?,'linked',?)
 ON CONFLICT(entity,insight) WHERE insight IS NOT NULL DO UPDATE SET
  state=CASE WHEN entity_links.state='rejected' THEN 'rejected' ELSE 'linked' END,
  rank_at=max(entity_links.rank_at,excluded.rank_at)`,
		entityID, memoryID, insightID, seq, anchor, origin, rankAt)
	return err
}

// maybeActivateEntityTx promotes a candidate entity to active once it has been
// independently supported by >= 2 distinct conversation fingerprints.
func maybeActivateEntityTx(tx *sql.Tx, entityID string) error {
	var state string
	if err := tx.QueryRow("SELECT state FROM entities WHERE id=?", entityID).Scan(&state); err != nil || state != "candidate" {
		return nil
	}
	var independent int
	if err := tx.QueryRow(`SELECT count(DISTINCT m.fingerprint)
 FROM entity_links l JOIN memories m ON m.id=l.memory
 WHERE l.entity=? AND l.state='linked' AND m.archived=0`, entityID).Scan(&independent); err != nil {
		return err
	}
	if independent >= 2 {
		_, err := tx.Exec("UPDATE entities SET state='active',updated_at=? WHERE id=? AND state='candidate'", stamp(), entityID)
		return err
	}
	return nil
}

// deriveEntities runs at memory write time (0 ms, no LLM) to keep bound project
// entities and verified-alias mentions linked immediately across all 4 tools.
func deriveEntities(tx *sql.Tx, m *Memory) error {
	if m == nil || m.Archived || len(m.Messages) == 0 {
		return nil
	}
	rankAt := entityRankAt(m)
	now := stamp()

	// 1. Ensure bound project (and its configured aliases) exists as an active object entity.
	projectEntityID := ""
	if m.Project != "" && m.Project != defaultProject {
		var aliasesRaw string
		var isBound bool
		if err := tx.QueryRow("SELECT aliases FROM bindings WHERE project=? LIMIT 1", m.Project).Scan(&aliasesRaw); err == nil {
			isBound = true
		}
		if isBound {
			eid, _, err := upsertEntityTx(tx, m.Project, "object", "binding", "active", "verified", false)
			if err != nil {
				return err
			}
			if eid != "" {
				projectEntityID = eid
				for _, al := range splitAliases(aliasesRaw) {
					if disp, norm, ok := validEntityName(al, false); ok {
						_, _ = tx.Exec(`INSERT OR IGNORE INTO entity_aliases(entity,normalized,display,origin,trust) VALUES(?,?,?,'binding','verified')`,
							eid, norm, disp)
					}
				}
				anchor := anchorOf(m.Messages[:1])
				if err := linkEntityMentionTx(tx, eid, m.ID, 0, anchor, "binding", rankAt); err != nil {
					return err
				}
				_, _ = tx.Exec("UPDATE entities SET updated_at=? WHERE id=?", now, eid)
			}
		}
	}

	// 2. Match title & early messages against existing active/verified entity aliases.
	rows, err := tx.Query(`SELECT e.id, a.normalized, a.display
 FROM entity_aliases a JOIN entities e ON e.id=a.entity
 WHERE e.state='active' AND a.trust='verified'`)
	if err != nil {
		return err
	}
	type aliasTerm struct {
		entity string
		term   string
	}
	byTerm := map[string][]string{}
	var allTerms []aliasTerm
	for rows.Next() {
		var eid, norm, disp string
		if err = rows.Scan(&eid, &norm, &disp); err != nil {
			rows.Close()
			return err
		}
		if !slices.Contains(byTerm[norm], eid) {
			byTerm[norm] = append(byTerm[norm], eid)
		}
		allTerms = append(allTerms, aliasTerm{entity: eid, term: disp})
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(allTerms) == 0 {
		return nil
	}

	// Only match unambiguous aliases (aliases pointing uniquely to one active entity).
	var uniqueTerms []aliasTerm
	seenPair := map[string]bool{}
	for _, at := range allTerms {
		norm := normalizeEntityName(at.term)
		if len(byTerm[norm]) != 1 {
			continue
		}
		key := at.entity + "\x00" + norm
		if seenPair[key] {
			continue
		}
		seenPair[key] = true
		uniqueTerms = append(uniqueTerms, at)
	}

	titleLower := strings.ToLower(m.Title)
	matchedEntities := map[string]bool{}
	if projectEntityID != "" {
		matchedEntities[projectEntityID] = true
	}
	for _, at := range uniqueTerms {
		if titleLower != "" && containsProjectTerm(titleLower, at.term) {
			if err := linkEntityMentionTx(tx, at.entity, m.ID, 0, anchorOf(m.Messages[:1]), "rule", rankAt); err != nil {
				return err
			}
			matchedEntities[at.entity] = true
			continue
		}
		for seq, msg := range m.Messages {
			if seq >= 20 {
				break
			}
			if msg.Text == "" || privateText(msg.Text) {
				continue
			}
			cleaned := strings.ToLower(cleanHandoffLine(msg.Text))
			if containsProjectTerm(cleaned, at.term) {
				if err := linkEntityMentionTx(tx, at.entity, m.ID, seq, anchorOf(m.Messages[seq:seq+1]), "rule", rankAt); err != nil {
					return err
				}
				matchedEntities[at.entity] = true
				break
			}
		}
	}

	// 3. Bind valid insights on this memory accurately to their specific entity:
	// if an insight explicitly mentions a unique verified entity, bind to that entity;
	// otherwise if the memory has a single bound project entity and no competing entities, bind to it.
	insRows, err := tx.Query(`SELECT id,topic,statement,end_seq,anchor FROM insights WHERE memory=? AND valid=1 AND status IN ('confirmed','inferred')`, m.ID)
	if err != nil {
		return err
	}
	type insRef struct {
		id, topic, stmt, anchor string
		seq                     int
	}
	var insList []insRef
	for insRows.Next() {
		var r insRef
		if err = insRows.Scan(&r.id, &r.topic, &r.stmt, &r.seq, &r.anchor); err != nil {
			insRows.Close()
			return err
		}
		insList = append(insList, r)
	}
	insRows.Close()
	if err = insRows.Err(); err != nil {
		return err
	}
	for _, ins := range insList {
		hay := strings.ToLower(ins.topic + " " + ins.stmt)
		var hits []string
		for _, at := range uniqueTerms {
			if containsProjectTerm(hay, at.term) && !slices.Contains(hits, at.entity) {
				hits = append(hits, at.entity)
			}
		}
		if len(hits) == 1 {
			if err := linkEntityInsightTx(tx, hits[0], m.ID, ins.id, ins.seq, ins.anchor, "rule", rankAt); err != nil {
				return err
			}
		} else if len(hits) == 0 && projectEntityID != "" && len(matchedEntities) == 1 {
			if err := linkEntityInsightTx(tx, projectEntityID, m.ID, ins.id, ins.seq, ins.anchor, "binding", rankAt); err != nil {
				return err
			}
		}
	}
	return nil
}

// linkSingleInsightToEntities binds a newly created/confirmed insight to its
// unambiguous verified entity (or bound project entity when no competing entity is mentioned).
func linkSingleInsightToEntities(tx *sql.Tx, m Memory, insightID string, in InsightInput, explicitEntity string) error {
	rankAt := entityRankAt(&m)
	insAnchor := anchorOf(m.Messages[in.Start : in.End+1])
	if explicitEntity != "" {
		eid, _, err := upsertEntityTx(tx, explicitEntity, "object", "model", "candidate", "hint", false)
		if err != nil {
			return err
		}
		if eid != "" {
			if err := linkEntityInsightTx(tx, eid, m.ID, insightID, in.End, insAnchor, "model", rankAt); err != nil {
				return err
			}
			if err := maybeActivateEntityTx(tx, eid); err != nil {
				return err
			}
			return nil
		}
	}
	// Check active verified aliases in insight text.
	rows, err := tx.Query(`SELECT e.id, a.normalized, a.display
 FROM entity_aliases a JOIN entities e ON e.id=a.entity
 WHERE e.state='active' AND a.trust='verified'`)
	if err != nil {
		return err
	}
	byTerm := map[string][]string{}
	type pair struct{ eid, disp string }
	var pairs []pair
	for rows.Next() {
		var eid, norm, disp string
		if err = rows.Scan(&eid, &norm, &disp); err != nil {
			rows.Close()
			return err
		}
		if !slices.Contains(byTerm[norm], eid) {
			byTerm[norm] = append(byTerm[norm], eid)
		}
		pairs = append(pairs, pair{eid, disp})
	}
	rows.Close()
	hay := strings.ToLower(in.Topic + " " + in.Statement)
	var hits []string
	for _, p := range pairs {
		if len(byTerm[normalizeEntityName(p.disp)]) == 1 && containsProjectTerm(hay, p.disp) && !slices.Contains(hits, p.eid) {
			hits = append(hits, p.eid)
		}
	}
	if len(hits) == 1 {
		return linkEntityInsightTx(tx, hits[0], m.ID, insightID, in.End, insAnchor, "rule", rankAt)
	}
	if len(hits) == 0 && m.Project != "" && m.Project != defaultProject {
		var projEID string
		if err := tx.QueryRow(`SELECT e.id FROM entities e JOIN entity_aliases a ON a.entity=e.id
 WHERE e.state='active' AND a.normalized=? AND a.trust='verified' LIMIT 1`, normalizeEntityName(m.Project)).Scan(&projEID); err == nil && projEID != "" {
			return linkEntityInsightTx(tx, projEID, m.ID, insightID, in.End, insAnchor, "binding", rankAt)
		}
	}
	return nil
}

// applyModelMentionsTx persists validated model-extracted entity mentions
// (bounded to at most 3 new candidate entities per consolidation run).
func applyModelMentionsTx(tx *sql.Tx, m Memory, mentions []modelEntityMention) error {
	if len(mentions) == 0 {
		return nil
	}
	rankAt := entityRankAt(&m)
	created := 0
	for _, men := range mentions {
		if men.Seq == nil || *men.Seq < 0 || *men.Seq >= len(m.Messages) {
			continue
		}
		msg := m.Messages[*men.Seq]
		if privateText(msg.Text) {
			continue
		}
		disp, norm, ok := validEntityName(men.Name, false)
		if !ok {
			continue
		}
		// Require grounding: entity display must appear in the referenced message or title,
		// OR already match a verified alias in the database.
		grounded := containsProjectTerm(strings.ToLower(cleanHandoffLine(msg.Text)), disp) ||
			containsProjectTerm(strings.ToLower(m.Title), disp)
		if !grounded {
			var known bool
			_ = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM entity_aliases a JOIN entities e ON e.id=a.entity WHERE a.normalized=? AND a.trust='verified' AND e.state='active')`, norm).Scan(&known)
			if !known {
				continue
			}
		}
		kind := "object"
		if men.Kind == "thread" {
			kind = "thread"
		}
		// Bound new candidate creation to 3 per memory.
		var exists bool
		_ = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM entity_aliases WHERE normalized=?)`, norm).Scan(&exists)
		if !exists && created >= 3 {
			continue
		}
		eid, isNew, err := upsertEntityTx(tx, disp, kind, "model", "candidate", "hint", false)
		if err != nil {
			return err
		}
		if eid == "" {
			continue
		}
		if isNew {
			created++
		}
		if err := linkEntityMentionTx(tx, eid, m.ID, *men.Seq, anchorOf(m.Messages[*men.Seq:*men.Seq+1]), "model", rankAt); err != nil {
			return err
		}
		if err := maybeActivateEntityTx(tx, eid); err != nil {
			return err
		}
	}
	return nil
}

// detectQueryEntities returns unambiguous active entities explicitly named in a query.
func (s *Store) detectQueryEntities(ctx context.Context, query string) []EntitySummary {
	qLower := strings.ToLower(strings.TrimSpace(query))
	if qLower == "" {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.name, e.kind, e.state, a.normalized, a.display
 FROM entity_aliases a JOIN entities e ON e.id=a.entity
 WHERE e.state='active' AND a.trust='verified'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type rec struct {
		id, name, kind, state, norm, disp string
	}
	var all []rec
	byNorm := map[string][]string{}
	for rows.Next() {
		var r rec
		if rows.Scan(&r.id, &r.name, &r.kind, &r.state, &r.norm, &r.disp) == nil {
			all = append(all, r)
			if !slices.Contains(byNorm[r.norm], r.id) {
				byNorm[r.norm] = append(byNorm[r.norm], r.id)
			}
		}
	}
	var out []EntitySummary
	seen := map[string]bool{}
	for _, r := range all {
		if len(byNorm[r.norm]) != 1 || seen[r.id] {
			continue
		}
		if containsProjectTerm(qLower, r.disp) {
			seen[r.id] = true
			out = append(out, EntitySummary{ID: r.id, Name: r.name, Kind: r.kind, State: r.state})
		}
	}
	return out
}

// entityActiveInsights returns active structured insights precisely linked to an
// entity (never pulling unrelated conclusions from multi-entity conversations).
func (s *Store) entityActiveInsights(ctx context.Context, entityID string, filter Filter, includeHistory bool) ([]Insight, error) {
	entityID = resolveMergedEntity(s.db, entityID)
	if entityID == "" {
		return nil, nil
	}
	cond, args := filter.where()
	statusSQL := "i.status IN ('confirmed','inferred') AND i.stale=0"
	if includeHistory {
		statusSQL = "i.status IN ('confirmed','inferred','superseded')"
	}
	where := `EXISTS(SELECT 1 FROM entity_links l WHERE l.entity=? AND l.insight=i.id AND l.memory=i.memory AND l.state='linked')
  AND i.valid=1 AND ` + statusSQL + ` AND ` + cond + `
  AND NOT (EXISTS(SELECT 1 FROM bindings b WHERE b.project=m.project) AND NOT EXISTS(SELECT 1 FROM bindings b WHERE b.project=m.project AND b.recall=1))
 ORDER BY (i.status='confirmed') DESC, i.locked DESC, i.saved DESC LIMIT 120`
	fullArgs := append([]any{entityID}, args...)
	return insights(s.db, where, fullArgs...)
}

func (s *Store) listEntities(ctx context.Context, query string, includeCandidates bool) ([]EntitySummary, error) {
	states := "e.state='active'"
	if includeCandidates {
		states = "e.state IN ('active','candidate')"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.name, e.kind, e.state, e.updated_at,
  count(DISTINCT CASE WHEN l.state='linked' AND m.archived=0 THEN l.memory END) AS mem_cnt,
  count(DISTINCT CASE WHEN l.state='linked' AND l.insight IS NOT NULL AND m.archived=0 AND i.valid=1 AND i.status IN ('confirmed','inferred') THEN l.insight END) AS ins_cnt,
  coalesce(max(CASE WHEN l.state='linked' AND m.archived=0 THEN nullif(m.at,'') END),'') AS latest_at
 FROM entities e
 LEFT JOIN entity_links l ON l.entity=e.id
 LEFT JOIN memories m ON m.id=l.memory
 LEFT JOIN insights i ON i.id=l.insight
 WHERE `+states+`
 GROUP BY e.id
 HAVING mem_cnt > 0 OR e.kind='custom'
 ORDER BY (e.state='active') DESC, ins_cnt DESC, mem_cnt DESC, e.updated_at DESC
 LIMIT 120`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	qLower := strings.ToLower(strings.TrimSpace(query))
	out := []EntitySummary{}
	for rows.Next() {
		var es EntitySummary
		if err = rows.Scan(&es.ID, &es.Name, &es.Kind, &es.State, &es.UpdatedAt, &es.MemoryCount, &es.InsightCount, &es.LatestAt); err != nil {
			return nil, err
		}
		out = append(out, es)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	filtered := make([]EntitySummary, 0, len(out))
	for i := range out {
		es := &out[i]
		es.Aliases = s.entityAliases(ctx, es.ID)
		es.Sources, es.Projects = s.entityFacets(ctx, es.ID)
		if qLower != "" {
			match := strings.Contains(strings.ToLower(es.Name), qLower)
			if !match {
				for _, al := range es.Aliases {
					if strings.Contains(al.Normalized, qLower) {
						match = true
						break
					}
				}
			}
			if !match {
				continue
			}
		}
		filtered = append(filtered, *es)
	}
	return filtered, nil
}

func (s *Store) entityAliases(ctx context.Context, entityID string) []EntityAlias {
	rows, err := s.db.QueryContext(ctx, `SELECT entity, normalized, display, origin, trust FROM entity_aliases WHERE entity=? AND trust<>'blocked' ORDER BY (trust='verified') DESC, display`, entityID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []EntityAlias{}
	for rows.Next() {
		var a EntityAlias
		if rows.Scan(&a.Entity, &a.Normalized, &a.Display, &a.Origin, &a.Trust) == nil {
			out = append(out, a)
		}
	}
	return out
}

func (s *Store) entityFacets(ctx context.Context, entityID string) (sources []string, projects []string) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT m.source, m.project
 FROM entity_links l JOIN memories m ON m.id=l.memory
 WHERE l.entity=? AND l.state='linked' AND m.archived=0`, entityID)
	if err != nil {
		return nil, nil
	}
	defer rows.Close()
	for rows.Next() {
		var src, proj string
		if rows.Scan(&src, &proj) == nil {
			if src != "" && !slices.Contains(sources, src) {
				sources = append(sources, src)
			}
			if proj != "" && !slices.Contains(projects, proj) {
				projects = append(projects, proj)
			}
		}
	}
	slices.Sort(sources)
	slices.Sort(projects)
	return sources, projects
}

func (s *Store) entityDetail(ctx context.Context, base, entityID string) (EntityDetail, error) {
	entityID = resolveMergedEntity(s.db, entityID)
	if entityID == "" {
		return EntityDetail{}, sql.ErrNoRows
	}
	var es EntitySummary
	if err := s.db.QueryRowContext(ctx, `SELECT id, name, kind, state, updated_at FROM entities WHERE id=?`, entityID).
		Scan(&es.ID, &es.Name, &es.Kind, &es.State, &es.UpdatedAt); err != nil {
		return EntityDetail{}, err
	}
	es.Aliases = s.entityAliases(ctx, es.ID)
	es.Sources, es.Projects = s.entityFacets(ctx, es.ID)

	detail := EntityDetail{
		Entity:   es,
		Current:  []Insight{},
		Pending:  []Insight{},
		History:  []Insight{},
		Timeline: []EntityTimelineItem{},
	}

	// Linked insights across all projects and tools.
	linkedInsights, err := insights(s.db, `EXISTS(SELECT 1 FROM entity_links l WHERE l.entity=? AND l.insight=i.id AND l.memory=i.memory AND l.state='linked')
 AND m.archived=0 AND i.valid=1 AND i.status<>'rejected'
 ORDER BY (i.status='confirmed') DESC, i.locked DESC, i.saved DESC LIMIT 200`, es.ID)
	if err != nil {
		return detail, err
	}
	for _, f := range linkedInsights {
		switch f.Status {
		case "confirmed", "inferred":
			detail.Current = append(detail.Current, f)
		case "candidate":
			detail.Pending = append(detail.Pending, f)
		case "superseded":
			detail.History = append(detail.History, f)
		}
	}

	// Linked original conversations sorted by original occurrence time DESC.
	mRows, err := s.db.QueryContext(ctx, `SELECT l.memory, m.title, m.source, m.project, m.writer, m.at, m.time_source, m.saved,
  l.seq, l.anchor, l.origin, coalesce(json_extract(CAST(m.body AS TEXT),'$['||l.seq||'].text'), '')
 FROM entity_links l JOIN memories m ON m.id=l.memory
 WHERE l.entity=? AND l.state='linked' AND l.insight IS NULL AND m.archived=0
 ORDER BY (m.at<>'') DESC, m.at DESC, l.rank_at DESC, m.saved DESC LIMIT 120`, es.ID)
	if err != nil {
		return detail, err
	}
	seenMem := map[string]bool{}
	for mRows.Next() {
		var item EntityTimelineItem
		var msgText string
		if err = mRows.Scan(&item.Memory, &item.Title, &item.Source, &item.Project, &item.Writer, &item.At, &item.TimeSource, &item.Saved, &item.Seq, &item.Anchor, &item.Origin, &msgText); err != nil {
			mRows.Close()
			return detail, err
		}
		if seenMem[item.Memory] {
			continue
		}
		seenMem[item.Memory] = true
		item.Excerpt = excerpt(cleanHandoffLine(msgText), 160)
		item.Link = link(base, item.Memory, item.Seq, 0)
		detail.Timeline = append(detail.Timeline, item)
	}
	mRows.Close()
	detail.Entity.MemoryCount = len(detail.Timeline)
	detail.Entity.InsightCount = len(detail.Current)
	return detail, mRows.Err()
}

type EntityBackfillReport struct {
	Scanned int `json:"scanned"`
	Linked  int `json:"linked"`
	Queued  int `json:"queued,omitempty"`
	Skipped int `json:"skipped,omitempty"`
}

func (s *Store) createCustomEntity(name, kind string, aliases []string) (EntitySummary, error) {
	disp, norm, ok := validEntityName(name, true)
	if !ok {
		return EntitySummary{}, errors.New("线索名称需为 2～48 字且不含敏感信息")
	}
	if kind == "" {
		kind = "custom"
	}
	var eid string
	err := s.transact(func(tx *sql.Tx) error {
		id, _, err := upsertEntityTx(tx, disp, kind, "manual", "active", "verified", true)
		if err != nil {
			return err
		}
		if id == "" {
			return errors.New("无法创建线索，名称可能与多个已有线索冲突")
		}
		eid = id
		for _, al := range aliases {
			if aDisp, aNorm, aOK := validEntityName(al, true); aOK && aNorm != norm {
				_, _ = tx.Exec(`INSERT INTO entity_aliases(entity,normalized,display,origin,trust) VALUES(?,?,?,'manual','verified')
 ON CONFLICT(entity,normalized) DO UPDATE SET trust='verified',display=excluded.display`, id, aNorm, aDisp)
			}
		}
		_, _, err = backfillEntityRulesTx(tx, nil, id)
		return err
	})
	if err != nil {
		return EntitySummary{}, err
	}
	s.libraryRevision.Add(1)
	return EntitySummary{ID: eid, Name: disp, Kind: kind, State: "active"}, nil
}

func (s *Store) confirmEntity(entityID string) error {
	err := s.transact(func(tx *sql.Tx) error {
		id := resolveMergedEntity(tx, entityID)
		res, err := tx.Exec("UPDATE entities SET state='active',updated_at=? WHERE id=? AND state IN ('candidate','active')", stamp(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		if _, err = tx.Exec("UPDATE entity_aliases SET trust='verified' WHERE entity=? AND trust='hint'", id); err != nil {
			return err
		}
		_, _, err = backfillEntityRulesTx(tx, nil, id)
		return err
	})
	if err == nil {
		s.libraryRevision.Add(1)
	}
	return err
}

func (s *Store) addEntityAlias(entityID, display string) error {
	disp, norm, ok := validEntityName(display, true)
	if !ok {
		return errors.New("别名需为 2～48 字")
	}
	err := s.transact(func(tx *sql.Tx) error {
		id := resolveMergedEntity(tx, entityID)
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM entities WHERE id=? AND state IN ('active','candidate'))", id).Scan(&exists); err != nil || !exists {
			return sql.ErrNoRows
		}
		if _, err := tx.Exec(`INSERT INTO entity_aliases(entity,normalized,display,origin,trust) VALUES(?,?,?,'manual','verified')
 ON CONFLICT(entity,normalized) DO UPDATE SET trust='verified',display=excluded.display`, id, norm, disp); err != nil {
			return err
		}
		_, _ = tx.Exec("UPDATE entities SET state='active',updated_at=? WHERE id=?", stamp(), id)
		_, _, err := backfillEntityRulesTx(tx, nil, id)
		return err
	})
	if err == nil {
		s.libraryRevision.Add(1)
	}
	return err
}

// backfillEntityRulesTx runs deterministic 0-token rule matching across unarchived
// historical memories (optionally scoped to a project family and/or a single entity).
// Existing user-rejected links remain rejected and are never resurrected.
func backfillEntityRulesTx(tx *sql.Tx, projectFamily []string, onlyEntityID string) (scanned int, linked int, err error) {
	var beforeLinked int
	if err = tx.QueryRow("SELECT count(*) FROM entity_links WHERE state='linked'").Scan(&beforeLinked); err != nil {
		return 0, 0, err
	}
	now := stamp()

	// 1. Ensure bound projects (and their configured aliases) exist as active entities.
	boundEntityByProject := map[string]string{}
	if onlyEntityID == "" {
		bRows, bErr := tx.Query("SELECT DISTINCT project, aliases FROM bindings WHERE project<>''")
		if bErr != nil {
			return 0, 0, bErr
		}
		type bRec struct{ project, aliases string }
		var bList []bRec
		for bRows.Next() {
			var r bRec
			if err = bRows.Scan(&r.project, &r.aliases); err != nil {
				bRows.Close()
				return 0, 0, err
			}
			bList = append(bList, r)
		}
		bRows.Close()
		if err = bRows.Err(); err != nil {
			return 0, 0, err
		}
		for _, r := range bList {
			if r.project == "" || r.project == defaultProject {
				continue
			}
			if len(projectFamily) > 0 && !slices.Contains(projectFamily, r.project) {
				continue
			}
			eid, _, uErr := upsertEntityTx(tx, r.project, "object", "binding", "active", "verified", false)
			if uErr != nil {
				return 0, 0, uErr
			}
			if eid == "" {
				continue
			}
			boundEntityByProject[r.project] = eid
			for _, al := range splitAliases(r.aliases) {
				if disp, norm, ok := validEntityName(al, false); ok {
					_, _ = tx.Exec(`INSERT OR IGNORE INTO entity_aliases(entity,normalized,display,origin,trust) VALUES(?,?,?,'binding','verified')`,
						eid, norm, disp)
				}
			}
		}
	}

	// 2. Load unambiguous active verified aliases once for the entire scan.
	aRows, err := tx.Query(`SELECT e.id, a.normalized, a.display
 FROM entity_aliases a JOIN entities e ON e.id=a.entity
 WHERE e.state='active' AND a.trust='verified'`)
	if err != nil {
		return 0, 0, err
	}
	type aliasTerm struct {
		entity string
		term   string
	}
	byTerm := map[string][]string{}
	var allTerms []aliasTerm
	for aRows.Next() {
		var eid, norm, disp string
		if err = aRows.Scan(&eid, &norm, &disp); err != nil {
			aRows.Close()
			return 0, 0, err
		}
		if !slices.Contains(byTerm[norm], eid) {
			byTerm[norm] = append(byTerm[norm], eid)
		}
		allTerms = append(allTerms, aliasTerm{entity: eid, term: disp})
	}
	aRows.Close()
	if err = aRows.Err(); err != nil {
		return 0, 0, err
	}

	var uniqueTerms []aliasTerm
	var targetTerms []aliasTerm
	seenPair := map[string]bool{}
	for _, at := range allTerms {
		norm := normalizeEntityName(at.term)
		if len(byTerm[norm]) != 1 {
			continue
		}
		key := at.entity + "\x00" + norm
		if seenPair[key] {
			continue
		}
		seenPair[key] = true
		uniqueTerms = append(uniqueTerms, at)
		if onlyEntityID == "" || at.entity == onlyEntityID {
			targetTerms = append(targetTerms, at)
		}
	}
	if len(targetTerms) == 0 && len(boundEntityByProject) == 0 {
		return 0, 0, nil
	}

	// 3. Scan unarchived memories in bounded pages to keep memory footprint low.
	cond := "archived=0"
	baseArgs := []any{}
	if len(projectFamily) > 0 {
		placeholders := strings.Repeat("?,", len(projectFamily))
		placeholders = placeholders[:len(placeholders)-1]
		cond += " AND project IN (" + placeholders + ")"
		for _, p := range projectFamily {
			baseArgs = append(baseArgs, p)
		}
	}
	type memRow struct {
		m    Memory
		body []byte
	}
	type insRef struct {
		id, topic, stmt, anchor string
		seq                     int
	}
	const pageSize = 200
	for offset := 0; ; offset += pageSize {
		qArgs := append(append([]any{}, baseArgs...), pageSize, offset)
		mRows, qErr := tx.Query("SELECT id,title,project,at,source_updated,saved,body FROM memories WHERE "+cond+" ORDER BY saved DESC, id LIMIT ? OFFSET ?", qArgs...)
		if qErr != nil {
			return scanned, 0, qErr
		}
		var batch []memRow
		for mRows.Next() {
			var r memRow
			if err = mRows.Scan(&r.m.ID, &r.m.Title, &r.m.Project, &r.m.At, &r.m.UpdatedAt, &r.m.Saved, &r.body); err != nil {
				mRows.Close()
				return scanned, 0, err
			}
			batch = append(batch, r)
		}
		mRows.Close()
		if err = mRows.Err(); err != nil {
			return scanned, 0, err
		}
		if len(batch) == 0 {
			break
		}
		for i := range batch {
			m := &batch[i].m
			if json.Unmarshal(batch[i].body, &m.Messages) != nil || len(m.Messages) == 0 {
				continue
			}
			scanned++
			rankAt := entityRankAt(m)
			projectEntityID := boundEntityByProject[m.Project]
			matchedEntities := map[string]bool{}
			if projectEntityID != "" {
				anchor := anchorOf(m.Messages[:1])
				if err = linkEntityMentionTx(tx, projectEntityID, m.ID, 0, anchor, "binding", rankAt); err != nil {
					return scanned, 0, err
				}
				_, _ = tx.Exec("UPDATE entities SET updated_at=? WHERE id=?", now, projectEntityID)
				matchedEntities[projectEntityID] = true
			}

			titleLower := strings.ToLower(m.Title)
			// Pre-clean up to 20 early non-private messages once per memory.
			type cleanMsg struct {
				seq  int
				text string
			}
			var early []cleanMsg
			for seq, msg := range m.Messages {
				if seq >= 20 {
					break
				}
				if msg.Text == "" || privateText(msg.Text) {
					continue
				}
				early = append(early, cleanMsg{seq: seq, text: strings.ToLower(cleanHandoffLine(msg.Text))})
			}

			termsToScan := targetTerms
			if onlyEntityID == "" {
				termsToScan = uniqueTerms
			}
			for _, at := range termsToScan {
				if titleLower != "" && containsProjectTerm(titleLower, at.term) {
					if err = linkEntityMentionTx(tx, at.entity, m.ID, 0, anchorOf(m.Messages[:1]), "rule", rankAt); err != nil {
						return scanned, 0, err
					}
					matchedEntities[at.entity] = true
					continue
				}
				for _, cm := range early {
					if containsProjectTerm(cm.text, at.term) {
						if err = linkEntityMentionTx(tx, at.entity, m.ID, cm.seq, anchorOf(m.Messages[cm.seq:cm.seq+1]), "rule", rankAt); err != nil {
							return scanned, 0, err
						}
						matchedEntities[at.entity] = true
						break
					}
				}
			}

			// Link valid confirmed/inferred insights on this memory accurately.
			insRows, iErr := tx.Query(`SELECT id,topic,statement,end_seq,anchor FROM insights WHERE memory=? AND valid=1 AND status IN ('confirmed','inferred')`, m.ID)
			if iErr != nil {
				return scanned, 0, iErr
			}
			var insList []insRef
			for insRows.Next() {
				var r insRef
				if err = insRows.Scan(&r.id, &r.topic, &r.stmt, &r.seq, &r.anchor); err != nil {
					insRows.Close()
					return scanned, 0, err
				}
				insList = append(insList, r)
			}
			insRows.Close()
			if err = insRows.Err(); err != nil {
				return scanned, 0, err
			}
			for _, ins := range insList {
				hay := strings.ToLower(ins.topic + " " + ins.stmt)
				var hits []string
				for _, at := range uniqueTerms {
					if containsProjectTerm(hay, at.term) && !slices.Contains(hits, at.entity) {
						hits = append(hits, at.entity)
					}
				}
				if len(hits) == 1 {
					if onlyEntityID == "" || hits[0] == onlyEntityID {
						if err = linkEntityInsightTx(tx, hits[0], m.ID, ins.id, ins.seq, ins.anchor, "rule", rankAt); err != nil {
							return scanned, 0, err
						}
					}
				} else if onlyEntityID == "" && len(hits) == 0 && projectEntityID != "" && len(matchedEntities) == 1 {
					if err = linkEntityInsightTx(tx, projectEntityID, m.ID, ins.id, ins.seq, ins.anchor, "binding", rankAt); err != nil {
						return scanned, 0, err
					}
				}
			}
		}
		if len(batch) < pageSize {
			break
		}
	}

	var afterLinked int
	if err = tx.QueryRow("SELECT count(*) FROM entity_links WHERE state='linked'").Scan(&afterLinked); err != nil {
		return scanned, 0, err
	}
	if afterLinked > beforeLinked {
		linked = afterLinked - beforeLinked
	}
	return scanned, linked, nil
}

func (s *Store) backfillEntityRules(project string) (EntityBackfillReport, error) {
	var rep EntityBackfillReport
	project = strings.TrimSpace(project)
	var family []string
	if project != "" {
		family = s.projectFamily(project)
	}
	err := s.transact(func(tx *sql.Tx) error {
		var e error
		rep.Scanned, rep.Linked, e = backfillEntityRulesTx(tx, family, "")
		return e
	})
	if err == nil && rep.Linked > 0 {
		s.libraryRevision.Add(1)
	}
	return rep, err
}

// enqueueEntityModelBackfill runs 0-token rule matching first and then queues
// unarchived memories whose current digest has not been model-scanned for
// entities yet. Memories without valid insights queue in 'full' mode; memories
// that already have insights queue in lightweight 'entities' mode so existing
// conclusions are never duplicated or overwritten.
func (s *Store) enqueueEntityModelBackfill(project string, retryFailed bool, limit int) (EntityBackfillReport, error) {
	var rep EntityBackfillReport
	cfg := s.cfg.active.Load()
	canModel := cfg != nil && (cfg.Summary.Mode == "local" || (cfg.Summary.Mode == "external" && cfg.AutoConsolidate))
	if !canModel {
		return rep, errors.New("模型补抽线索需要启用本地模型或在设置中开启外部自动整理")
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	project = strings.TrimSpace(project)
	var family []string
	if project != "" {
		family = s.projectFamily(project)
	}
	err := s.transact(func(tx *sql.Tx) error {
		var e error
		rep.Scanned, rep.Linked, e = backfillEntityRulesTx(tx, family, "")
		if e != nil {
			return e
		}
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
		args = append(args, limit)
		rows, err := tx.Query("SELECT m.id,m.digest,m.entities_digest FROM memories m WHERE "+cond+" ORDER BY m.saved DESC LIMIT ?", args...)
		if err != nil {
			return err
		}
		type item struct{ id, digest, scannedDigest string }
		var candidates []item
		for rows.Next() {
			var it item
			if err = rows.Scan(&it.id, &it.digest, &it.scannedDigest); err != nil {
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
			if it.scannedDigest != "" && it.scannedDigest == it.digest {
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
			var hasInsight bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM insights WHERE memory=? AND valid=1 AND status<>'rejected')", it.id).Scan(&hasInsight); err != nil {
				return err
			}
			if hasInsight {
				if err = queueKnowledgeEntities(tx, it.id); err != nil {
					return err
				}
			} else {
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
			}
			rep.Queued++
		}
		return nil
	})
	if err == nil && rep.Linked > 0 {
		s.libraryRevision.Add(1)
	}
	return rep, err
}

func (s *Store) mergeEntities(sourceID, targetID string) error {
	return s.transact(func(tx *sql.Tx) error {
		src := resolveMergedEntity(tx, sourceID)
		dst := resolveMergedEntity(tx, targetID)
		if src == "" || dst == "" || src == dst {
			return errors.New("请选择两个不同的线索进行合并")
		}
		var ok1, ok2 bool
		_ = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM entities WHERE id=? AND state IN ('active','candidate'))", src).Scan(&ok1)
		_ = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM entities WHERE id=? AND state IN ('active','candidate'))", dst).Scan(&ok2)
		if !ok1 || !ok2 {
			return sql.ErrNoRows
		}
		now := stamp()
		if _, err := tx.Exec("UPDATE entities SET state='merged',merged_into=?,updated_at=? WHERE id=?", dst, now, src); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE entities SET state='active',updated_at=? WHERE id=?", now, dst); err != nil {
			return err
		}
		// Copy aliases from source to target as verified aliases.
		if _, err := tx.Exec(`INSERT OR IGNORE INTO entity_aliases(entity,normalized,display,origin,trust)
 SELECT ?, normalized, display, 'merge', 'verified' FROM entity_aliases WHERE entity=? AND trust<>'blocked'`, dst, src); err != nil {
			return err
		}
		// Copy linked mentions and insight links from source to target cleanly.
		if _, err := tx.Exec(`INSERT OR IGNORE INTO entity_links(entity,memory,insight,seq,anchor,origin,state,rank_at)
 SELECT ?, memory, insight, seq, anchor, origin, state, rank_at FROM entity_links WHERE entity=? AND state='linked'`, dst, src); err != nil {
			return err
		}
		return nil
	})
}

func (s *Store) blockEntity(entityID string) error {
	return s.transact(func(tx *sql.Tx) error {
		id := resolveMergedEntity(tx, entityID)
		res, err := tx.Exec("UPDATE entities SET state='blocked',updated_at=? WHERE id=?", stamp(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		if _, err := tx.Exec("UPDATE entity_aliases SET trust='blocked' WHERE entity=?", id); err != nil {
			return err
		}
		_, err = tx.Exec("DELETE FROM entity_links WHERE entity=? AND origin<>'manual'", id)
		return err
	})
}

func (s *Store) unlinkEntityMemory(entityID, memoryID, insightID string) error {
	return s.transact(func(tx *sql.Tx) error {
		id := resolveMergedEntity(tx, entityID)
		if id == "" || memoryID == "" {
			return errors.New("参数无效")
		}
		if insightID != "" {
			_, err := tx.Exec("UPDATE entity_links SET state='rejected' WHERE entity=? AND memory=? AND insight=?", id, memoryID, insightID)
			return err
		}
		_, err := tx.Exec("UPDATE entity_links SET state='rejected' WHERE entity=? AND memory=?", id, memoryID)
		return err
	})
}

func (s *Store) restoreEntityMemory(entityID, memoryID, insightID string) error {
	return s.transact(func(tx *sql.Tx) error {
		id := resolveMergedEntity(tx, entityID)
		if id == "" || memoryID == "" {
			return errors.New("参数无效")
		}
		if insightID != "" {
			_, err := tx.Exec("UPDATE entity_links SET state='linked' WHERE entity=? AND memory=? AND insight=? AND state='rejected'", id, memoryID, insightID)
			return err
		}
		_, err := tx.Exec("UPDATE entity_links SET state='linked' WHERE entity=? AND memory=? AND state='rejected'", id, memoryID)
		return err
	})
}
