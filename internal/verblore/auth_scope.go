package verblore

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"
	"strings"
)

const (
	spaceUnassigned = ""
	spaceWork       = "work"
	spacePersonal   = "personal"
	spaceCasual     = "casual"
	spaceVault      = "vault"
)

var (
	allSpaces          = []string{spaceWork, spacePersonal, spaceCasual, spaceVault}
	defaultGrantSpaces = []string{spaceWork, spacePersonal, spaceCasual}
)

func normalizeSpace(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "unassigned", "none", "待分类", "未分类":
		return spaceUnassigned, true
	case "work", "工作", "工程", "研发":
		return spaceWork, true
	case "personal", "个人", "生活", "成长", "研究", "投资":
		return spacePersonal, true
	case "casual", "闲聊", "侃大山", "随想", "吹水":
		return spaceCasual, true
	case "vault", "私密", "隐私", "保密", "保险库":
		return spaceVault, true
	default:
		return "", false
	}
}

func spaceLabel(space string) string {
	switch space {
	case spaceWork:
		return "工作"
	case spacePersonal:
		return "个人"
	case spaceCasual:
		return "闲聊"
	case spaceVault:
		return "私密"
	default:
		return "待分类"
	}
}

func normalizeSpaceList(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		sp, ok := normalizeSpace(raw)
		if !ok || sp == spaceUnassigned {
			return nil, errors.New("空间必须为 work、personal、casual 或 vault")
		}
		if !seen[sp] {
			seen[sp] = true
			out = append(out, sp)
		}
	}
	return out, nil
}

// authScope carries per-request visibility constraints derived from an OAuth
// grant or write-only capture token. Unrestricted is true for signed-in web
// browser sessions and direct in-process Store calls.
type authScope struct {
	GrantID      string
	Spaces       []string
	Projects     []string
	WriteOnly    bool
	Unrestricted bool
}

type authScopeCtxKey struct{}

func withAuthScope(ctx context.Context, sc authScope) context.Context {
	return context.WithValue(ctx, authScopeCtxKey{}, sc)
}

func authScopeFromContext(ctx context.Context) authScope {
	if ctx == nil {
		return authScope{Unrestricted: true}
	}
	if sc, ok := ctx.Value(authScopeCtxKey{}).(authScope); ok {
		return sc
	}
	return authScope{Unrestricted: true}
}

func grantToAuthScope(g mcpGrant) authScope {
	spaces := g.AllowedSpaces
	if len(spaces) == 0 && !g.WriteOnly {
		spaces = append([]string(nil), defaultGrantSpaces...)
	}
	return authScope{
		GrantID:   g.ID,
		Spaces:    append([]string(nil), spaces...),
		Projects:  append([]string(nil), g.AllowedProjects...),
		WriteOnly: g.WriteOnly,
	}
}

func (sc authScope) allowsVault() bool {
	return sc.Unrestricted || slices.Contains(sc.Spaces, spaceVault)
}

func (sc authScope) allowsSpace(space, project string) bool {
	if sc.Unrestricted {
		return true
	}
	if sc.WriteOnly {
		return false
	}
	if len(sc.Projects) > 0 && !slices.Contains(sc.Projects, project) {
		return false
	}
	sp, ok := normalizeSpace(space)
	if !ok {
		return false
	}
	if sp == spaceUnassigned {
		// Legacy / unclassified records remain visible to grants that have at
		// least one non-vault space, while vault-only grants stay isolated.
		for _, allowed := range sc.Spaces {
			if allowed != spaceVault {
				return true
			}
		}
		return false
	}
	return slices.Contains(sc.Spaces, sp)
}

func (sc authScope) cacheKey() string {
	if sc.Unrestricted {
		return "all"
	}
	if sc.WriteOnly {
		return "wo"
	}
	sp := append([]string(nil), sc.Spaces...)
	sort.Strings(sp)
	pr := append([]string(nil), sc.Projects...)
	sort.Strings(pr)
	return "s:" + strings.Join(sp, ",") + "|p:" + strings.Join(pr, ",")
}

// effectiveSpaceExpr computes a memory's effective space inside SQL queries:
// explicit memories.space takes precedence, falling back to project_spaces.space.
const effectiveSpaceExpr = `coalesce(nullif(m.space,''), (SELECT ps.space FROM project_spaces ps WHERE ps.project=m.project), '')`

// scopeSQL appends fail-closed space/project predicates for table alias "m".
func scopeSQL(ctx context.Context) (string, []any) {
	sc := authScopeFromContext(ctx)
	if sc.Unrestricted {
		return "", nil
	}
	if sc.WriteOnly {
		return " AND 0", nil
	}
	var cond strings.Builder
	var args []any
	if len(sc.Projects) > 0 {
		cond.WriteString(" AND m.project IN (?" + strings.Repeat(",?", len(sc.Projects)-1) + ")")
		for _, p := range sc.Projects {
			args = append(args, p)
		}
	}
	if len(sc.Spaces) == 0 {
		return " AND 0", nil
	}
	allowed := make([]string, 0, len(sc.Spaces)+1)
	hasNonVault := false
	for _, sp := range sc.Spaces {
		allowed = append(allowed, sp)
		if sp != spaceVault {
			hasNonVault = true
		}
	}
	if hasNonVault {
		allowed = append(allowed, spaceUnassigned)
	}
	cond.WriteString(" AND " + effectiveSpaceExpr + " IN (?" + strings.Repeat(",?", len(allowed)-1) + ")")
	for _, sp := range allowed {
		args = append(args, sp)
	}
	return cond.String(), args
}

func (s *Store) effectiveSpaceFor(q reader, memSpace, project string) string {
	if sp, ok := normalizeSpace(memSpace); ok && sp != spaceUnassigned {
		return sp
	}
	if q == nil || strings.TrimSpace(project) == "" {
		return spaceUnassigned
	}
	var projSpace string
	if err := q.QueryRow("SELECT space FROM project_spaces WHERE project=?", project).Scan(&projSpace); err == nil {
		if sp, ok := normalizeSpace(projSpace); ok {
			return sp
		}
	}
	return spaceUnassigned
}

// allowExternalAPIForMemory enforces the vault/no_external hard boundary:
// vault memories (and projects with no_external=1) never leave the host via
// third-party external APIs, while local Ollama and local/host CLI workers
// remain allowed per user preference.
func (s *Store) allowExternalAPIForMemory(memoryID string) bool {
	if s == nil || s.db == nil {
		return true
	}
	return allowExternalAPIForMemoryOn(s.db, memoryID)
}

func allowExternalAPIForMemoryOn(q reader, memoryID string) bool {
	if q == nil || strings.TrimSpace(memoryID) == "" {
		return true
	}
	var eff string
	var noExt bool
	err := q.QueryRow(`SELECT `+effectiveSpaceExpr+`, coalesce((SELECT ps.no_external FROM project_spaces ps WHERE ps.project=m.project), 0)
 FROM memories m WHERE m.id=?`, memoryID).Scan(&eff, &noExt)
	if err != nil {
		return true
	}
	return eff != spaceVault && !noExt
}

func (s *Store) allowMemoryInContext(ctx context.Context, m Memory) bool {
	sc := authScopeFromContext(ctx)
	if sc.Unrestricted {
		return true
	}
	eff := s.effectiveSpaceFor(s.db, m.Space, m.Project)
	return sc.allowsSpace(eff, m.Project)
}

func (s *Store) allowMemoryIDInContext(ctx context.Context, memoryID string) bool {
	sc := authScopeFromContext(ctx)
	if sc.Unrestricted {
		return true
	}
	if sc.WriteOnly || strings.TrimSpace(memoryID) == "" {
		return false
	}
	var eff, project string
	err := s.db.QueryRowContext(ctx, `SELECT `+effectiveSpaceExpr+`, m.project FROM memories m WHERE m.id=?`, memoryID).Scan(&eff, &project)
	if err != nil {
		return false
	}
	return sc.allowsSpace(eff, project)
}

func (s *Store) filterInsightsByScope(ctx context.Context, list []Insight) []Insight {
	sc := authScopeFromContext(ctx)
	if sc.Unrestricted || len(list) == 0 {
		return list
	}
	if sc.WriteOnly {
		return nil
	}
	cache := map[string]bool{}
	out := make([]Insight, 0, len(list))
	for _, f := range list {
		ok, seen := cache[f.Memory]
		if !seen {
			ok = s.allowMemoryIDInContext(ctx, f.Memory)
			cache[f.Memory] = ok
		}
		if ok {
			out = append(out, f)
		}
	}
	return out
}

func (s *Store) filterEvidencesByScope(ctx context.Context, list []Evidence) []Evidence {
	sc := authScopeFromContext(ctx)
	if sc.Unrestricted || len(list) == 0 {
		return list
	}
	if sc.WriteOnly {
		return nil
	}
	cache := map[string]bool{}
	out := make([]Evidence, 0, len(list))
	for _, e := range list {
		ok, seen := cache[e.ID]
		if !seen {
			ok = s.allowMemoryIDInContext(ctx, e.ID)
			cache[e.ID] = ok
		}
		if ok {
			out = append(out, e)
		}
	}
	return out
}

// initV14 adds memory visibility spaces (work / personal / casual / vault / unassigned)
// without forcibly overwriting legacy data into a coarse bucket.
func initV14(db *sql.DB) error {
	var cols int
	_ = db.QueryRow("SELECT count(*) FROM pragma_table_info('memories') WHERE name='space'").Scan(&cols)
	var stmts []string
	if cols == 0 {
		stmts = append(stmts,
			`ALTER TABLE memories ADD COLUMN space TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE memories ADD COLUMN space_locked INTEGER NOT NULL DEFAULT 0`,
		)
	}
	stmts = append(stmts,
		`CREATE TABLE IF NOT EXISTS project_spaces(
 project TEXT PRIMARY KEY,
 space TEXT NOT NULL DEFAULT '',
 no_external INTEGER NOT NULL DEFAULT 0,
 updated_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS mem_space_archived ON memories(space, archived, saved DESC)`,
		`PRAGMA user_version = 14`,
	)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// initV15 adds profile indexes, decision_reviews (outcome/review feedback loop),
// and media_jobs (async audio transcription lease queue).
func initV15(db *sql.DB) error {
	stmts := []string{
		`CREATE INDEX IF NOT EXISTS insight_profile ON insights(scope, kind, status, valid)`,
		`CREATE TABLE IF NOT EXISTS decision_reviews(
 insight_id TEXT PRIMARY KEY REFERENCES insights(id) ON DELETE CASCADE,
 context_summary TEXT NOT NULL DEFAULT '',
 assumptions TEXT NOT NULL DEFAULT '[]',
 expected_outcome TEXT NOT NULL DEFAULT '',
 review_at TEXT NOT NULL DEFAULT '',
 outcome_status TEXT NOT NULL DEFAULT 'pending',
 actual_outcome TEXT NOT NULL DEFAULT '',
 lesson TEXT NOT NULL DEFAULT '',
 lesson_insight TEXT REFERENCES insights(id) ON DELETE SET NULL,
 reviewed_at TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS decision_review_due ON decision_reviews(outcome_status, review_at)`,
		`CREATE TABLE IF NOT EXISTS media_jobs(
 id TEXT PRIMARY KEY,
 memory TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 blob_hash TEXT NOT NULL REFERENCES blobs(hash) ON DELETE CASCADE,
 mime TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'pending',
 tries INTEGER NOT NULL DEFAULT 0,
 retry_at TEXT NOT NULL DEFAULT '',
 claimed_by TEXT NOT NULL DEFAULT '',
 claimed_until TEXT NOT NULL DEFAULT '',
 error TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS media_jobs_due ON media_jobs(status, retry_at, claimed_until)`,
		`PRAGMA user_version = 15`,
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}
