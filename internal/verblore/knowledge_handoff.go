package verblore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// initV7 upgrades schema from v6 to v7 idempotently by adding the lightweight
// cross-tool working handoff table and updating vector cleanup triggers.
func initV7(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS handoffs(
		  memory TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
		  goal TEXT NOT NULL DEFAULT '',
		  decisions TEXT NOT NULL DEFAULT '',
		  next_steps TEXT NOT NULL DEFAULT '',
		  keywords TEXT NOT NULL DEFAULT '',
		  origin TEXT NOT NULL DEFAULT 'rule',
		  vector_key TEXT NOT NULL DEFAULT '',
		  updated_at INTEGER NOT NULL DEFAULT 0,
		  dismissed INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS handoffs_recent ON handoffs(dismissed, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS handoffs_vector_key ON handoffs(vector_key)`,
		`DROP TRIGGER IF EXISTS clean_vectors`,
		`CREATE TRIGGER clean_vectors AFTER DELETE ON parts BEGIN
		  DELETE FROM vectors WHERE key=old.vector_key
		   AND NOT EXISTS(SELECT 1 FROM parts WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM insights WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM handoffs WHERE vector_key=old.vector_key);
		 END`,
		`DROP TRIGGER IF EXISTS clean_insight_vectors`,
		`CREATE TRIGGER clean_insight_vectors AFTER DELETE ON insights BEGIN
		  DELETE FROM vectors WHERE key=old.vector_key
		   AND NOT EXISTS(SELECT 1 FROM parts WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM insights WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM handoffs WHERE vector_key=old.vector_key);
		 END`,
		`CREATE TRIGGER IF NOT EXISTS clean_handoff_vectors AFTER DELETE ON handoffs BEGIN
		  DELETE FROM vectors WHERE key=old.vector_key
		   AND NOT EXISTS(SELECT 1 FROM parts WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM insights WHERE vector_key=old.vector_key)
		   AND NOT EXISTS(SELECT 1 FROM handoffs WHERE vector_key=old.vector_key);
		 END`,
		`PRAGMA user_version=7`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type Handoff struct {
	Memory       string   `json:"memory"`
	Project      string   `json:"project"`
	Source       string   `json:"source"`
	Device       string   `json:"device,omitempty"`
	Title        string   `json:"title"`
	Goal         string   `json:"goal"`
	Decisions    string   `json:"decisions,omitempty"`
	NextSteps    string   `json:"next_steps,omitempty"`
	Keywords     []string `json:"keywords,omitempty"`
	Origin       string   `json:"origin"`
	UpdatedAt    int64    `json:"updated_at"`
	AgeText      string   `json:"age_text,omitempty"`
	Link         string   `json:"link,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	GitHead      string   `json:"git_head,omitempty"`
	GitDirty     int      `json:"git_dirty,omitempty"`
	ParentMemory string   `json:"parent_memory,omitempty"`
	ThreadID     string   `json:"thread_id,omitempty"`
	ThreadCount  int      `json:"thread_count,omitempty"`
	SupersededBy string   `json:"superseded_by,omitempty"`
	Artifacts    []string `json:"artifacts,omitempty"`
	vectorKey    string
}

type HandoffQuery struct {
	Project           string `json:"project,omitempty"`
	Workspace         string `json:"workspace,omitempty"`
	Remote            string `json:"remote,omitempty"`
	ExcludeSource     string `json:"exclude_source,omitempty"`
	CurrentDevice     string `json:"current_device,omitempty"`
	Device            string `json:"device,omitempty"`
	ExcludeDevice     string `json:"exclude_device,omitempty"`
	ExcludeMemory     string `json:"exclude_memory,omitempty"`
	IncludeSuperseded bool   `json:"include_superseded,omitempty"`
	Query             string `json:"query,omitempty"`
	WindowHours       int    `json:"window_hours,omitempty"`
	Limit             int    `json:"limit,omitempty"`
}

type modelHandoff struct {
	Goal      string   `json:"goal"`
	Decisions string   `json:"decisions"`
	NextSteps string   `json:"next_steps"`
	Keywords  []string `json:"keywords"`
}

type AliasSuggestion struct {
	Project      string   `json:"project"`
	Candidate    string   `json:"candidate"`
	Root         string   `json:"root"`
	SharedTerms  []string `json:"shared_terms"`
	MemoryCount  int      `json:"memory_count"`
}

var (
	handoffEvidenceTag    = regexp.MustCompile(`(?s)<(?:verblore|ownmem|supersleep)-evidence>.*?</(?:verblore|ownmem|supersleep)-evidence>`)
	handoffNextStepCue    = regexp.MustCompile(`(?i)下一步|待办|待确认|待验证|接下来|计划|先做|后面|需要确认|还没|是否|\b(?:next|todo|tbd|follow[- ]?up|remaining)\b`)
	handoffContinueIntent = regexp.MustCompile(`(?i)刚才|刚刚|接着|继续|上次|上一个|前面聊|刚刚聊|刚聊|刚才在|继续做|接上|交接|白天|昨晚|昨天|公司|家里|另一台|换电脑|接棒|\b(?:continue|resume|earlier|just now|handoff|pick up)\b`)
	handoffPlatformCue    = regexp.MustCompile(`(?i)\b(gemini|chatgpt|codex|antigravity|claude|deepseek|notebooklm)\b`)
)

func handoffEmbedText(title, goal, decisions, nextSteps, keywords string) string {
	parts := []string{}
	for _, s := range []string{title, goal, decisions, nextSteps, keywords} {
		s = strings.TrimSpace(s)
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func handoffVectorKey(title, goal, decisions, nextSteps, keywords string) string {
	text := handoffEmbedText(title, goal, decisions, nextSteps, keywords)
	if text == "" {
		return ""
	}
	return digest("handoff\x00" + text)
}

func cleanHandoffLine(raw string) string {
	s := handoffEvidenceTag.ReplaceAllString(raw, " ")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

func parseHandoffStamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func extractHandoffKeywords(parts ...string) []string {
	raw := strings.Join(parts, " ")
	toks := topicTokens(raw)
	out := make([]string, 0, 8)
	for _, tok := range toks {
		tok = strings.TrimSpace(tok)
		if tok == "" || utf8.RuneCountInString(tok) < 2 || slices.Contains(out, tok) {
			continue
		}
		out = append(out, tok)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func firstSentence(raw string, maxRunes int) string {
	s := cleanHandoffLine(raw)
	if s == "" {
		return ""
	}
	for _, sep := range []string{"。", "！", "？", "\n", ". "} {
		if idx := strings.Index(s, sep); idx > 0 {
			cand := strings.TrimSpace(s[:idx+len(sep)])
			if utf8.RuneCountInString(cand) >= 6 && utf8.RuneCountInString(cand) <= maxRunes {
				return cand
			}
		}
	}
	return excerpt(s, maxRunes)
}

// deriveHandoff creates or refreshes a lightweight rule-based working handoff
// immediately on memory write (0 ms, no LLM call), so switching between tools
// works instantaneously even without an active background consolidation model.
func deriveHandoff(tx *sql.Tx, m *Memory) error {
	if m == nil || m.Archived || len(m.Messages) == 0 {
		return nil
	}
	now := time.Now().UTC()
	updatedAt := now.Unix()
	origTime, hasOrig := parseHandoffStamp(m.UpdatedAt)
	if !hasOrig {
		origTime, hasOrig = parseHandoffStamp(m.At)
	}
	if m.Channel == "file" || m.Channel == "inbox" {
		if hasOrig && now.Sub(origTime) > 7*24*time.Hour {
			return nil
		}
		if hasOrig && origTime.Before(now) {
			updatedAt = origTime.Unix()
		}
	} else if m.Channel == "manual" && hasOrig && now.Sub(origTime) > 7*24*time.Hour {
		updatedAt = origTime.Unix()
	}

	var cleanMsgs []Message
	for _, msg := range m.Messages {
		txt := cleanHandoffLine(msg.Text)
		if txt == "" || privateText(txt) {
			continue
		}
		cleanMsgs = append(cleanMsgs, Message{Role: msg.Role, Text: txt, At: msg.At})
	}
	if len(cleanMsgs) == 0 {
		return nil
	}

	goal := ""
	var decisionParts []string
	nextSteps := ""
	var lastUser string
	var lastAssistant string

	for _, msg := range cleanMsgs {
		if msg.Role == "user" || msg.Role == "excerpt" {
			if goal == "" && utf8.RuneCountInString(msg.Text) >= 4 {
				goal = excerpt(msg.Text, 110)
			}
			lastUser = msg.Text
			if (explicitDecision.MatchString(msg.Text) || explicitPreference.MatchString(msg.Text) || chosenWords.MatchString(msg.Text)) && !uncertain.MatchString(msg.Text) {
				line := excerpt(msg.Text, 95)
				if !slices.Contains(decisionParts, line) && len(decisionParts) < 2 {
					decisionParts = append(decisionParts, line)
				}
			}
			if handoffNextStepCue.MatchString(msg.Text) {
				nextSteps = excerpt(msg.Text, 130)
			}
		} else if msg.Role == "assistant" {
			lastAssistant = msg.Text
			if handoffNextStepCue.MatchString(msg.Text) {
				nextSteps = firstSentence(msg.Text, 130)
			}
		}
	}
	if goal == "" {
		goal = excerpt(cleanHandoffLine(m.Title), 110)
	}
	if privateText(goal) {
		return nil
	}
	decisions := strings.Join(decisionParts, "；")
	if decisions == "" && lastAssistant != "" {
		decisions = firstSentence(lastAssistant, 160)
	}
	if nextSteps == "" && lastUser != "" && lastUser != goal && utf8.RuneCountInString(lastUser) >= 6 {
		nextSteps = excerpt(lastUser, 130)
	}
	if decisions == goal {
		decisions = ""
	}
	if nextSteps == goal || nextSteps == decisions {
		nextSteps = ""
	}
	kws := extractHandoffKeywords(m.Title, goal, decisions, nextSteps)
	kwText := strings.Join(kws, ",")
	// Reuse the memory's existing passage vector_key for rule-based handoffs so
	// zero extra embedding calls are incurred while still supporting Int8 semantic recall.
	var vkey string
	_ = tx.QueryRow("SELECT vector_key FROM parts WHERE memory=? ORDER BY id DESC LIMIT 1", m.ID).Scan(&vkey)

	_, err := tx.Exec(`INSERT INTO handoffs(memory,goal,decisions,next_steps,keywords,origin,vector_key,updated_at,dismissed,git_branch,git_head,git_dirty)
 VALUES(?,?,?,?,?,'rule',?,?,0,?,?,?)
 ON CONFLICT(memory) DO UPDATE SET
  goal=excluded.goal,
  decisions=excluded.decisions,
  next_steps=excluded.next_steps,
  keywords=excluded.keywords,
  origin='rule',
  vector_key=excluded.vector_key,
  updated_at=excluded.updated_at,
  dismissed=0,
  git_branch=CASE WHEN excluded.git_branch<>'' THEN excluded.git_branch ELSE handoffs.git_branch END,
  git_head=CASE WHEN excluded.git_head<>'' THEN excluded.git_head ELSE handoffs.git_head END,
  git_dirty=CASE WHEN excluded.git_branch<>'' OR excluded.git_dirty>0 THEN excluded.git_dirty ELSE handoffs.git_dirty END`, m.ID, goal, decisions, nextSteps, kwText, vkey, updatedAt, m.GitBranch, m.GitHead, m.GitDirty)
	return err
}

func applyModelHandoff(tx *sql.Tx, m Memory, h modelHandoff) error {
	goal := excerpt(cleanHandoffLine(h.Goal), 120)
	decisions := excerpt(cleanHandoffLine(h.Decisions), 220)
	nextSteps := excerpt(cleanHandoffLine(h.NextSteps), 160)
	if goal == "" || privateText(goal+" "+decisions+" "+nextSteps) {
		return nil
	}
	var kws []string
	for _, k := range h.Keywords {
		k = strings.TrimSpace(k)
		if k != "" && utf8.RuneCountInString(k) >= 2 && utf8.RuneCountInString(k) <= 24 && !privateText(k) && !slices.Contains(kws, k) {
			kws = append(kws, k)
		}
		if len(kws) >= 8 {
			break
		}
	}
	if len(kws) == 0 {
		kws = extractHandoffKeywords(m.Title, goal, decisions, nextSteps)
	}
	kwText := strings.Join(kws, ",")
	vkey := handoffVectorKey(m.Title, goal, decisions, nextSteps, kwText)
	now := time.Now().UTC().Unix()
	_, err := tx.Exec(`INSERT INTO handoffs(memory,goal,decisions,next_steps,keywords,origin,vector_key,updated_at,dismissed)
 VALUES(?,?,?,?,?,'model',?,?,0)
 ON CONFLICT(memory) DO UPDATE SET
  goal=excluded.goal,
  decisions=excluded.decisions,
  next_steps=excluded.next_steps,
  keywords=excluded.keywords,
  origin='model',
  vector_key=excluded.vector_key,
  updated_at=CASE WHEN handoffs.updated_at>0 THEN handoffs.updated_at ELSE excluded.updated_at END`, m.ID, goal, decisions, nextSteps, kwText, vkey, now)
	return err
}

func formatAgeText(updatedAt int64, now time.Time) string {
	if updatedAt <= 0 {
		return ""
	}
	diff := now.Unix() - updatedAt
	if diff < 90 {
		return "刚刚"
	}
	if diff < 3600 {
		return fmt.Sprintf("%d分钟前", diff/60)
	}
	if diff < 48*3600 {
		return fmt.Sprintf("%d小时前", diff/3600)
	}
	return fmt.Sprintf("%d天前", diff/(24*3600))
}

func splitHandoffKeywords(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func handoffTextOverlap(query string, h Handoff) (shared int, score float64) {
	qTokens := topicTokens(query)
	if len(qTokens) == 0 {
		return 0, 0
	}
	hay := canonical(h.Title + " " + h.Goal + " " + h.Decisions + " " + h.NextSteps + " " + strings.Join(h.Keywords, " "))
	if hay == "" {
		return 0, 0
	}
	for _, tok := range qTokens {
		if utf8.RuneCountInString(tok) < 2 {
			continue
		}
		if strings.Contains(hay, tok) {
			shared++
			score += 0.35
			if slices.ContainsFunc(h.Keywords, func(k string) bool { return strings.EqualFold(k, tok) }) {
				score += 0.25
			}
		}
	}
	return shared, score
}

func (s *Store) recentHandoffs(ctx context.Context, base string, q HandoffQuery) ([]Handoff, error) {
	windowHours := q.WindowHours
	if windowHours <= 0 {
		windowHours = 24
	}
	if windowHours > 168 {
		windowHours = 168
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 3
	}
	if limit > 20 {
		limit = 20
	}
	project := strings.TrimSpace(q.Project)
	if project == "" && (strings.TrimSpace(q.Workspace) != "" || strings.TrimSpace(q.Remote) != "") {
		if resolved, err := s.resolve(OverviewInput{Workspace: q.Workspace, Remote: q.Remote}); err == nil {
			project = resolved
		}
	}
	var family []string
	if project != "" {
		family = s.projectFamily(project)
	}

	now := time.Now().UTC()
	cutoff := now.Unix() - int64(windowHours)*3600
	scCond, scArgs := scopeSQL(ctx)
	extraCond := ""
	if !q.IncludeSuperseded {
		extraCond += " AND h.superseded_by=''"
	}
	qArgs := append([]any{cutoff}, scArgs...)
	rows, err := s.db.QueryContext(ctx, `SELECT h.memory,m.project,m.source,
 coalesce(nullif(h.device,''), (SELECT sr.device FROM sync_receipts sr WHERE sr.memory_id=h.memory ORDER BY sr.created_at DESC LIMIT 1), ''),
 m.title,h.goal,h.decisions,h.next_steps,h.keywords,h.origin,h.updated_at,h.vector_key,m.count,
 coalesce(nullif(h.git_branch,''), m.git_branch, ''),
 coalesce(nullif(h.git_head,''), m.git_head, ''),
 CASE WHEN h.git_dirty>0 THEN h.git_dirty ELSE m.git_dirty END,
 coalesce(m.parent_memory,''),
 coalesce(m.thread_id,''),
 coalesce(h.superseded_by,''),
 CASE WHEN m.thread_id<>'' THEN (SELECT count(*) FROM memories mt WHERE mt.thread_id=m.thread_id AND mt.archived=0) ELSE 0 END,
 coalesce((SELECT group_concat(mf.name, ',') FROM memory_files mf WHERE mf.memory=h.memory AND (mf.source_path LIKE 'artifact/%' OR lower(mf.name) IN ('task.md','implementation_plan.md','design.md','walkthrough.md'))), '')
 FROM handoffs h JOIN memories m ON m.id=h.memory
 WHERE m.archived=0 AND h.dismissed=0 AND h.updated_at>=?`+extraCond+scCond+`
  AND NOT (EXISTS(SELECT 1 FROM bindings b WHERE b.project=m.project) AND NOT EXISTS(SELECT 1 FROM bindings b WHERE b.project=m.project AND b.recall=1))
 ORDER BY h.updated_at DESC LIMIT 80`, qArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type candidate struct {
		h     Handoff
		score float64
	}
	var cands []candidate
	wantDevice := sanitizeDeviceName(q.Device)
	exclDevice := sanitizeDeviceName(q.ExcludeDevice)
	curDevice := sanitizeDeviceName(q.CurrentDevice)
	for rows.Next() {
		var h Handoff
		var kwRaw, artRaw string
		var msgCount int
		if err = rows.Scan(&h.Memory, &h.Project, &h.Source, &h.Device, &h.Title, &h.Goal, &h.Decisions, &h.NextSteps, &kwRaw, &h.Origin, &h.UpdatedAt, &h.vectorKey, &msgCount, &h.GitBranch, &h.GitHead, &h.GitDirty, &h.ParentMemory, &h.ThreadID, &h.SupersededBy, &h.ThreadCount, &artRaw); err != nil {
			return nil, err
		}
		if q.ExcludeMemory != "" && h.Memory == q.ExcludeMemory {
			continue
		}
		if wantDevice != "" && !strings.EqualFold(h.Device, wantDevice) {
			continue
		}
		if exclDevice != "" && h.Device != "" && strings.EqualFold(h.Device, exclDevice) {
			continue
		}
		if privateText(h.Goal + " " + h.Decisions + " " + h.NextSteps) {
			continue
		}
		h.Keywords = splitHandoffKeywords(kwRaw)
		if artRaw != "" {
			for _, a := range strings.Split(artRaw, ",") {
				a = strings.TrimSpace(a)
				if a != "" && !slices.Contains(h.Artifacts, a) {
					h.Artifacts = append(h.Artifacts, a)
				}
			}
		}
		h.AgeText = formatAgeText(h.UpdatedAt, now)
		seq := 0
		if msgCount > 0 {
			seq = msgCount - 1
		}
		h.Link = link(base, h.Memory, seq, 0)

		age := float64(max(int64(0), now.Unix()-h.UpdatedAt))
		windowSec := float64(windowHours * 3600)
		recency := max(0.0, 2.0*(1.0-age/windowSec))
		sc := recency
		if len(family) > 0 && slices.ContainsFunc(family, func(p string) bool { return strings.EqualFold(p, h.Project) }) {
			sc += 3.0
		} else if h.Project == defaultProject {
			sc += 0.4
		}
		if curDevice != "" && h.Device != "" && !strings.EqualFold(h.Device, curDevice) {
			sc += 2.2
		}
		if q.ExcludeSource != "" && !strings.EqualFold(h.Source, q.ExcludeSource) {
			sc += 1.4
		}
		if len(h.Artifacts) > 0 {
			sc += 0.35
		}
		if h.Origin == "model" {
			sc += 0.25
		}
		cands = append(cands, candidate{h: h, score: sc})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		return []Handoff{}, nil
	}

	query := strings.TrimSpace(q.Query)
	if query != "" {
		var qvec []float32
		var snap map[string]quantizedVec
		if s.embedder() != nil && utf8.RuneCountInString(query) >= 4 {
			qvec, snap = s.prepareSemanticQuery(ctx, query, 220*time.Millisecond)
		}
		platformMatch := handoffPlatformCue.FindStringSubmatch(query)
		platformHint := ""
		if len(platformMatch) > 1 {
			platformHint = strings.ToLower(platformMatch[1])
		}
		for i := range cands {
			shared, lit := handoffTextOverlap(query, cands[i].h)
			cands[i].score += lit
			if shared >= 2 {
				cands[i].score += 1.0
			}
			if platformHint != "" && strings.EqualFold(cands[i].h.Source, platformHint) {
				cands[i].score += 2.5
			}
			if len(qvec) > 0 && cands[i].h.vectorKey != "" {
				if qv, ok := snap[cands[i].h.vectorKey]; ok {
					sim := dotQuantized(qvec, qv)
					if sim >= 0.62 {
						cands[i].score += sim * 4.0
					}
				}
			}
		}
	}

	slices.SortStableFunc(cands, func(a, b candidate) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		if a.h.UpdatedAt > b.h.UpdatedAt {
			return -1
		}
		if a.h.UpdatedAt < b.h.UpdatedAt {
			return 1
		}
		return 0
	})

	out := make([]Handoff, 0, min(limit, len(cands)))
	for _, c := range cands {
		out = append(out, c.h)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// matchHookHandoffs selects concise recent cross-tool or cross-device handoffs
// for SessionStart or PrePrompt hooks without ever running raw full-text scans
// or blocking LLMs.
func (s *Store) matchHookHandoffs(ctx context.Context, base, project, client, query string, startup bool) ([]Handoff, bool, error) {
	return s.matchHookHandoffsForDevice(ctx, base, project, client, "", query, startup, &sharedQueryVec{})
}

func (s *Store) matchHookHandoffsWithVec(ctx context.Context, base, project, client, query string, startup bool, vecCache *sharedQueryVec) ([]Handoff, bool, error) {
	return s.matchHookHandoffsForDevice(ctx, base, project, client, "", query, startup, vecCache)
}

func (s *Store) matchHookHandoffsForDevice(ctx context.Context, base, project, client, currentDevice, query string, startup bool, vecCache *sharedQueryVec) ([]Handoff, bool, error) {
	family := s.projectFamily(project)
	now := time.Now().UTC()
	curDevice := sanitizeDeviceName(currentDevice)
	if startup {
		winHours := 12
		if curDevice != "" {
			winHours = 72
		}
		cands, err := s.recentHandoffs(ctx, base, HandoffQuery{
			Project:       project,
			ExcludeSource: client,
			CurrentDevice: curDevice,
			WindowHours:   winHours,
			Limit:         8,
		})
		if err != nil || len(cands) == 0 {
			return nil, false, err
		}
		var out []Handoff
		crossAdded := false
		for _, h := range cands {
			isCrossPlatform := !strings.EqualFold(h.Source, client)
			isCrossDevice := curDevice != "" && h.Device != "" && !strings.EqualFold(h.Device, curDevice)
			// SessionStart surfaces cross-device handoffs (even on the same Agent,
			// e.g. office Antigravity -> home Antigravity) as well as cross-tool
			// handoffs, while skipping same-device same-tool noise.
			if !isCrossPlatform && !isCrossDevice {
				continue
			}
			sameProj := slices.ContainsFunc(family, func(p string) bool { return strings.EqualFold(p, h.Project) })
			ageSec := now.Unix() - h.UpdatedAt
			if sameProj {
				out = append(out, h)
			} else if !crossAdded && h.Project == defaultProject && ((isCrossDevice && ageSec <= 12*3600) || (isCrossPlatform && ageSec <= 2*3600)) {
				out = append(out, h)
				crossAdded = true
			}
			if len(out) >= 2 {
				break
			}
		}
		return out, false, nil
	}

	query = strings.TrimSpace(query)
	if query == "" {
		return nil, false, nil
	}
	continueCue := handoffContinueIntent.MatchString(query)
	platformMatch := handoffPlatformCue.FindStringSubmatch(query)
	platformHint := ""
	if len(platformMatch) > 1 {
		platformHint = strings.ToLower(platformMatch[1])
	}
	windowHours := 72
	if continueCue {
		windowHours = 48
	}
	cands, err := s.recentHandoffs(ctx, base, HandoffQuery{
		Project:       project,
		ExcludeSource: client,
		CurrentDevice: curDevice,
		WindowHours:   windowHours,
		Limit:         12,
	})
	if err != nil || len(cands) == 0 {
		return nil, false, err
	}

	var qvec []float32
	var snap map[string]quantizedVec
	semanticUsed := false
	if s.embedder() != nil && utf8.RuneCountInString(query) >= 6 {
		qvec, snap = s.ensureQueryVec(ctx, vecCache, query, 180*time.Millisecond)
	}

	type scored struct {
		h        Handoff
		score    float64
		semantic bool
	}
	var hits []scored
	for _, h := range cands {
		if platformHint != "" && !strings.EqualFold(h.Source, platformHint) {
			continue
		}
		shared, lit := handoffTextOverlap(query, h)
		sim := 0.0
		if len(qvec) > 0 && h.vectorKey != "" {
			if qv, ok := snap[h.vectorKey]; ok {
				sim = dotQuantized(qvec, qv)
			}
		}
		sameProj := slices.ContainsFunc(family, func(p string) bool { return strings.EqualFold(p, h.Project) })
		otherClient := !strings.EqualFold(h.Source, client)
		otherDevice := curDevice != "" && h.Device != "" && !strings.EqualFold(h.Device, curDevice)
		ageSec := now.Unix() - h.UpdatedAt

		matched := false
		sem := false
		sc := lit
		if shared >= 2 || (shared >= 1 && (sameProj || continueCue || platformHint != "" || otherDevice)) {
			matched = true
		} else if sim >= 0.68 || (sim >= 0.62 && (sameProj || continueCue || otherDevice)) {
			matched = true
			sem = true
			sc += sim * 3.0
		} else if continueCue && (platformHint != "" || (otherDevice && ageSec <= 48*3600) || (otherClient && ageSec <= 4*3600) || (sameProj && ageSec <= 12*3600)) {
			matched = true
			sc += 1.0
		}
		if !matched {
			continue
		}
		if sameProj {
			sc += 1.5
		}
		if otherDevice {
			sc += 1.2
		}
		if otherClient {
			sc += 0.8
		}
		hits = append(hits, scored{h: h, score: sc, semantic: sem})
	}
	if len(hits) == 0 {
		return nil, false, nil
	}
	slices.SortStableFunc(hits, func(a, b scored) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		if a.h.UpdatedAt > b.h.UpdatedAt {
			return -1
		}
		return 1
	})
	out := []Handoff{hits[0].h}
	semanticUsed = hits[0].semantic
	return out, semanticUsed, nil
}

func formatHandoffSummary(h Handoff) string {
	var parts []string
	if h.Goal != "" {
		parts = append(parts, "目标："+excerpt(h.Goal, 70))
	}
	if h.Decisions != "" {
		parts = append(parts, "要点："+excerpt(h.Decisions, 90))
	}
	if h.NextSteps != "" {
		parts = append(parts, "下一步："+excerpt(h.NextSteps, 70))
	}
	if len(parts) == 0 {
		return excerpt(h.Title, 90)
	}
	return strings.Join(parts, "；")
}

func handoffLine(h Handoff, primaryFamily []string) string {
	meta := "近期交接"
	if h.Device != "" {
		meta += " · 来自 " + h.Device
	}
	if h.Source != "" {
		meta += " · " + h.Source
	}
	if h.Project != "" && (len(primaryFamily) == 0 || !slices.ContainsFunc(primaryFamily, func(p string) bool { return strings.EqualFold(p, h.Project) })) {
		meta += " · " + h.Project
	}
	if h.GitBranch != "" {
		branchMeta := "分支 " + h.GitBranch
		if h.GitDirty > 0 {
			branchMeta += fmt.Sprintf("(%d未提交)", h.GitDirty)
		}
		meta += " · " + branchMeta
	}
	if len(h.Artifacts) > 0 {
		meta += " · 含 " + strings.Join(h.Artifacts[:min(2, len(h.Artifacts))], "/")
	}
	if h.AgeText != "" {
		meta += " · " + h.AgeText
	}
	body := formatHandoffSummary(h)
	clean := strings.NewReplacer("<", "《", ">", "》").Replace(strings.Join(strings.Fields("["+meta+"] "+body), " "))
	return clean + " " + h.Link + "\n"
}

func handoffEvidence(h Handoff) Evidence {
	return Evidence{
		ID:         h.Memory,
		Title:      excerpt(h.Title, 60),
		Project:    h.Project,
		Source:     h.Source,
		At:         time.Unix(h.UpdatedAt, 0).UTC().Format(time.RFC3339),
		Topic:      "近期交接 · " + h.Source + func() string { if h.AgeText != "" { return " · " + h.AgeText }; return "" }(),
		Passage:    formatHandoffSummary(h),
		Field:      "handoff",
		Link:       h.Link,
		Match:      "handoff",
		Confidence: "high",
		Status:     "handoff",
	}
}

func (s *Store) dismissHandoff(memoryID string) error {
	memoryID = strings.TrimSpace(memoryID)
	if memoryID == "" {
		return errors.New("无效的记忆 ID")
	}
	res, err := s.db.Exec("UPDATE handoffs SET dismissed=1 WHERE memory=?", memoryID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	s.libraryRevision.Add(1)
	return nil
}

// suggestProjectAliases finds non-bound projects whose recent handoffs or titles
// share strong entity/keyword overlap with a bound project, helping users merge
// fragmented cross-tool project names with one click.
func (s *Store) suggestProjectAliases(ctx context.Context) ([]AliasSuggestion, error) {
	ws, err := s.bindings()
	if err != nil || len(ws) == 0 {
		return []AliasSuggestion{}, err
	}
	type boundProfile struct {
		binding Binding
		family  []string
		terms   map[string]int
	}
	profiles := make([]boundProfile, 0, len(ws))
	allBound := map[string]bool{}
	for _, w := range ws {
		if w.Project == "" || w.Project == defaultProject {
			continue
		}
		fam := s.projectFamily(w.Project)
		for _, p := range fam {
			allBound[strings.ToLower(p)] = true
		}
		terms := map[string]int{}
		rows, qErr := s.db.QueryContext(ctx, `SELECT m.title,coalesce(h.keywords,'') FROM memories m LEFT JOIN handoffs h ON h.memory=m.id
 WHERE m.archived=0 AND m.project=? ORDER BY m.saved DESC LIMIT 40`, w.Project)
		if qErr != nil {
			continue
		}
		for rows.Next() {
			var title, kws string
			if rows.Scan(&title, &kws) == nil {
				for _, t := range extractHandoffKeywords(title, kws) {
					terms[strings.ToLower(t)]++
				}
			}
		}
		rows.Close()
		if len(terms) > 0 {
			profiles = append(profiles, boundProfile{binding: w, family: fam, terms: terms})
		}
	}
	if len(profiles) == 0 {
		return []AliasSuggestion{}, nil
	}

	projRows, err := s.db.QueryContext(ctx, `SELECT m.project,m.title,coalesce(h.keywords,'') FROM memories m LEFT JOIN handoffs h ON h.memory=m.id
 WHERE m.archived=0 AND m.project<>? ORDER BY m.saved DESC LIMIT 200`, defaultProject)
	if err != nil {
		return nil, err
	}
	defer projRows.Close()

	candTerms := map[string]map[string]int{}
	candCounts := map[string]int{}
	for projRows.Next() {
		var proj, title, kws string
		if projRows.Scan(&proj, &title, &kws) != nil {
			continue
		}
		if allBound[strings.ToLower(proj)] {
			continue
		}
		candCounts[proj]++
		if candTerms[proj] == nil {
			candTerms[proj] = map[string]int{}
		}
		for _, t := range extractHandoffKeywords(title, kws) {
			candTerms[proj][strings.ToLower(t)]++
		}
	}
	if err = projRows.Err(); err != nil {
		return nil, err
	}

	var out []AliasSuggestion
	for cand, terms := range candTerms {
		bestIdx := -1
		var bestShared []string
		for idx, prof := range profiles {
			var shared []string
			for t := range terms {
				if prof.terms[t] > 0 && ((!isASCIIWord(t) && utf8.RuneCountInString(t) >= 2) || len(t) >= 3) {
					shared = append(shared, t)
				}
			}
			slices.Sort(shared)
			if len(shared) >= 2 && len(shared) > len(bestShared) {
				bestShared = shared
				bestIdx = idx
			}
		}
		if bestIdx >= 0 {
			if len(bestShared) > 4 {
				bestShared = bestShared[:4]
			}
			out = append(out, AliasSuggestion{
				Project:     profiles[bestIdx].binding.Project,
				Candidate:   cand,
				Root:        profiles[bestIdx].binding.Root,
				SharedTerms: bestShared,
				MemoryCount: candCounts[cand],
			})
		}
	}
	slices.SortFunc(out, func(a, b AliasSuggestion) int {
		if len(a.SharedTerms) != len(b.SharedTerms) {
			return len(b.SharedTerms) - len(a.SharedTerms)
		}
		return strings.Compare(a.Candidate, b.Candidate)
	})
	if len(out) > 5 {
		out = out[:5]
	}
	return out, nil
}
