package verblore

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	workerSubprocessEnv  = "VERBLORE_WORKER_SUBPROCESS"
	workerPromptSentinel = "<!-- verblore-worker-job -->"
	defaultWorkerLease   = 4 * time.Minute
	maxWorkerLease       = 15 * time.Minute
)

func isWorkerTranscript(msgs []Message) bool {
	for _, m := range msgs {
		if m.Role == "user" {
			return strings.Contains(m.Text, workerPromptSentinel)
		}
	}
	return false
}

// initV12 adds lease tracking columns to knowledge_jobs and a small singleton
// worker_state table so local CLI workers (Codex / Antigravity) can safely
// claim, execute, and complete consolidation jobs without colliding.
func initV12(db *sql.DB) error {
	var cols int
	_ = db.QueryRow("SELECT count(*) FROM pragma_table_info('knowledge_jobs') WHERE name='claimed_by'").Scan(&cols)
	var stmts []string
	if cols == 0 {
		stmts = append(stmts,
			`ALTER TABLE knowledge_jobs ADD COLUMN claimed_by TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE knowledge_jobs ADD COLUMN claimed_until TEXT NOT NULL DEFAULT ''`,
		)
	}
	stmts = append(stmts,
		`CREATE TABLE IF NOT EXISTS worker_state(
 id INTEGER PRIMARY KEY CHECK(id=1),
 device TEXT NOT NULL DEFAULT '',
 backend TEXT NOT NULL DEFAULT '',
 last_at TEXT NOT NULL DEFAULT '',
 completed INTEGER NOT NULL DEFAULT 0,
 failed INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT ''
)`,
		`INSERT OR IGNORE INTO worker_state(id) VALUES(1)`,
		`PRAGMA user_version = 12`,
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

type WorkerStatus struct {
	Enabled      bool   `json:"enabled"`
	Device       string `json:"device,omitempty"`
	Backend      string `json:"backend,omitempty"`
	LastAt       string `json:"last_at,omitempty"`
	Completed    int64  `json:"completed"`
	Failed       int64  `json:"failed"`
	LastError    string `json:"last_error,omitempty"`
	PendingJobs  int    `json:"pending_jobs"`
	DueJobs      int    `json:"due_jobs"`
	ActiveLeases int    `json:"active_leases"`
}

func (s *Store) workerStatus(ctx context.Context) WorkerStatus {
	var st WorkerStatus
	if cfg := s.cfg.active.Load(); cfg != nil {
		st.Enabled = cfg.Summary.Mode == "worker" || cfg.Summary.Mode == "cli"
	}
	_ = s.db.QueryRowContext(ctx, `SELECT device,backend,last_at,completed,failed,last_error FROM worker_state WHERE id=1`).Scan(
		&st.Device, &st.Backend, &st.LastAt, &st.Completed, &st.Failed, &st.LastError,
	)
	now := stamp()
	_ = s.db.QueryRowContext(ctx, `SELECT
 count(*) FILTER(WHERE j.tries<3),
 count(*) FILTER(WHERE j.tries<3 AND j.retry_at<=? AND (j.claimed_until='' OR j.claimed_until<=?)),
 count(*) FILTER(WHERE j.tries<3 AND j.claimed_until>?)
 FROM knowledge_jobs j JOIN memories m ON m.id=j.memory WHERE m.archived=0`, now, now, now).Scan(
		&st.PendingJobs, &st.DueJobs, &st.ActiveLeases,
	)
	return st
}

// workerConsolidationSchema returns a strict JSON Schema compatible with both
// OpenAI/Codex (--output-schema) and Antigravity (--json-schema).
func workerConsolidationSchema() map[string]any {
	itemProps := map[string]any{
		"action":           map[string]any{"type": "string", "enum": []string{"add", "reinforce", "supersede", "noop"}},
		"target_id":        map[string]any{"type": "string"},
		"type":             map[string]any{"type": "string", "enum": []string{"decision", "preference", "goal", "fact", "knowledge", "event", "principle", "pattern"}},
		"scope":            map[string]any{"type": "string", "enum": []string{"project", "global"}},
		"entity":           map[string]any{"type": "string"},
		"topic":            map[string]any{"type": "string"},
		"statement":        map[string]any{"type": "string"},
		"reason":           map[string]any{"type": "string"},
		"seq":              map[string]any{"type": "integer"},
		"assumptions":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"expected_outcome": map[string]any{"type": "string"},
		"review_days":      map[string]any{"type": "integer"},
	}
	handoffSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"goal":       map[string]any{"type": "string"},
			"decisions":  map[string]any{"type": "string"},
			"next_steps": map[string]any{"type": "string"},
			"keywords":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required":             []string{"goal", "decisions", "next_steps", "keywords"},
		"additionalProperties": false,
	}
	mentionsSchema := map[string]any{
		"type": "array",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string"},
				"seq":  map[string]any{"type": "integer"},
				"kind": map[string]any{"type": "string", "enum": []string{"object", "thread"}},
			},
			"required":             []string{"name", "seq", "kind"},
			"additionalProperties": false,
		},
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":                 "object",
					"properties":           itemProps,
					"required":             []string{"action", "target_id", "type", "scope", "entity", "topic", "statement", "reason", "seq", "assumptions", "expected_outcome", "review_days"},
					"additionalProperties": false,
				},
			},
			"handoff":          handoffSchema,
			"mentions":         mentionsSchema,
			"space":            map[string]any{"type": "string", "enum": []string{"", spaceWork, spacePersonal, spaceCasual, spaceVault}},
			"retention":        map[string]any{"type": "string", "enum": []string{"keep", "ephemeral"}},
			"retention_reason": map[string]any{"type": "string"},
		},
		"required":             []string{"items", "handoff", "mentions", "space", "retention", "retention_reason"},
		"additionalProperties": false,
	}
}

func workerEntitySchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"mentions": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name": map[string]any{"type": "string"},
						"seq":  map[string]any{"type": "integer"},
						"kind": map[string]any{"type": "string", "enum": []string{"object", "thread"}},
					},
					"required":             []string{"name", "seq", "kind"},
					"additionalProperties": false,
				},
			},
			"insight_entities": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"insight_id": map[string]any{"type": "string"},
						"entity":     map[string]any{"type": "string"},
					},
					"required":             []string{"insight_id", "entity"},
					"additionalProperties": false,
				},
			},
		},
		"required":             []string{"mentions", "insight_entities"},
		"additionalProperties": false,
	}
}

type WorkerClaimRequest struct {
	Worker       string `json:"worker"`
	Backend      string `json:"backend,omitempty"`
	LeaseSeconds int    `json:"lease_seconds,omitempty"`
	Force        bool   `json:"force,omitempty"`
}

type WorkerJob struct {
	MemoryID     string         `json:"memory_id"`
	Digest       string         `json:"digest"`
	JobMode      string         `json:"job_mode"`
	Project      string         `json:"project"`
	Title        string         `json:"title"`
	SystemPrompt string         `json:"system_prompt"`
	UserPrompt   string         `json:"user_prompt"`
	Schema       map[string]any `json:"schema"`
	LeaseUntil   string         `json:"lease_until"`
}

type WorkerClaimResponse struct {
	Enabled bool       `json:"enabled"`
	Mode    string     `json:"mode"`
	Job     *WorkerJob `json:"job,omitempty"`
	Pending int        `json:"pending"`
}

type WorkerCompleteRequest struct {
	Worker    string `json:"worker"`
	Backend   string `json:"backend"`
	MemoryID  string `json:"memory_id"`
	Digest    string `json:"digest"`
	JobMode   string `json:"job_mode"`
	RawOutput string `json:"raw_output"`
}

type WorkerCompleteResponse struct {
	OK       bool `json:"ok"`
	Items    int  `json:"items"`
	Mentions int  `json:"mentions"`
}

type WorkerFailRequest struct {
	Worker      string `json:"worker"`
	Backend     string `json:"backend,omitempty"`
	MemoryID    string `json:"memory_id"`
	Digest      string `json:"digest"`
	Error       string `json:"error,omitempty"`
	ReleaseOnly bool   `json:"release_only,omitempty"`
}

func sanitizeWorkerName(v, fallback string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	return excerpt(v, 64)
}

func (s *Store) claimWorkerJob(ctx context.Context, req WorkerClaimRequest) (WorkerClaimResponse, error) {
	cfg := s.cfg.active.Load()
	mode := ""
	if cfg != nil {
		mode = cfg.Summary.Mode
	}
	resp := WorkerClaimResponse{Enabled: mode == "worker", Mode: mode}
	if !req.Force && mode != "worker" {
		return resp, nil
	}
	workerID := sanitizeWorkerName(req.Worker, "local-worker")
	lease := defaultWorkerLease
	if req.LeaseSeconds >= 30 && req.LeaseSeconds <= int(maxWorkerLease.Seconds()) {
		lease = time.Duration(req.LeaseSeconds) * time.Second
	}

	// Loop to skip any job whose memory has no extractable text (e.g. only secrets/evidence).
	for attempt := 0; attempt < 8; attempt++ {
		now := time.Now().UTC()
		nowStr := now.Format(time.RFC3339Nano)
		leaseUntil := now.Add(lease).Format(time.RFC3339Nano)

		var id, hash, jobMode string
		err := s.transact(func(tx *sql.Tx) error {
			e := tx.QueryRowContext(ctx, `SELECT j.memory,j.digest,coalesce(nullif(j.mode,''),'full')
 FROM knowledge_jobs j JOIN memories m ON m.id=j.memory
 WHERE m.archived=0 AND j.tries<3 AND j.retry_at<=? AND (j.claimed_until='' OR j.claimed_until<=?)
 ORDER BY j.rowid LIMIT 1`, nowStr, nowStr).Scan(&id, &hash, &jobMode)
			if errors.Is(e, sql.ErrNoRows) {
				id = ""
				return nil
			}
			if e != nil {
				return e
			}
			_, e = tx.ExecContext(ctx, `UPDATE knowledge_jobs SET claimed_by=?,claimed_until=? WHERE memory=? AND digest=?`, workerID, leaseUntil, id, hash)
			return e
		})
		if err != nil {
			return resp, err
		}
		if id == "" {
			_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM knowledge_jobs j JOIN memories m ON m.id=j.memory WHERE m.archived=0 AND j.tries<3`).Scan(&resp.Pending)
			return resp, nil
		}

		m, err := readMemory(s.db, id)
		if err != nil {
			_, _ = s.db.ExecContext(ctx, `DELETE FROM knowledge_jobs WHERE memory=? AND digest=?`, id, hash)
			continue
		}

		var sysPrompt, userPrompt string
		var schema map[string]any
		var ok bool
		if jobMode == "entities" {
			activeIns, _ := insights(s.db, `i.memory=? AND i.valid=1 AND i.status IN ('confirmed','inferred') ORDER BY i.locked DESC,(i.status='confirmed') DESC,i.saved DESC LIMIT 12`, id)
			sysPrompt, userPrompt, _, ok = buildEntityExtractionPrompt(m, activeIns)
			schema = workerEntitySchema()
		} else if jobMode == "classify" {
			sysPrompt, userPrompt, schema, ok = buildSpaceClassifyPrompt(m)
		} else {
			jobMode = "full"
			sysPrompt, userPrompt, _, ok = s.buildConsolidationPrompt(ctx, m)
			schema = workerConsolidationSchema()
		}
		if !ok {
			_, _ = s.db.ExecContext(ctx, `DELETE FROM knowledge_jobs WHERE memory=? AND digest=?`, id, hash)
			continue
		}
		_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM knowledge_jobs j JOIN memories m ON m.id=j.memory WHERE m.archived=0 AND j.tries<3`).Scan(&resp.Pending)
		resp.Job = &WorkerJob{
			MemoryID:     id,
			Digest:       hash,
			JobMode:      jobMode,
			Project:      m.Project,
			Title:        m.Title,
			SystemPrompt: sysPrompt,
			UserPrompt:   userPrompt,
			Schema:       schema,
			LeaseUntil:   leaseUntil,
		}
		return resp, nil
	}
	return resp, nil
}

func (s *Store) completeWorkerJob(ctx context.Context, req WorkerCompleteRequest) (WorkerCompleteResponse, error) {
	id := strings.TrimSpace(req.MemoryID)
	hash := strings.TrimSpace(req.Digest)
	if id == "" || hash == "" {
		return WorkerCompleteResponse{}, errors.New("缺少任务标识")
	}
	workerID := sanitizeWorkerName(req.Worker, "local-worker")
	backend := sanitizeWorkerName(req.Backend, "cli")
	m, err := readMemory(s.db, id)
	if err != nil {
		return WorkerCompleteResponse{}, err
	}
	cfg := s.cfg.active.Load()
	autonomous := cfg != nil && cfg.AutoConsolidate
	jobMode := strings.TrimSpace(req.JobMode)
	if jobMode == "" {
		jobMode = "full"
	}

	var out WorkerCompleteResponse
	if jobMode == "entities" {
		activeIns, _ := insights(s.db, `i.memory=? AND i.valid=1 AND i.status IN ('confirmed','inferred') ORDER BY i.locked DESC,(i.status='confirmed') DESC,i.saved DESC LIMIT 12`, id)
		mentions, insEntities, parseErr := parseEntityExtractionPayload(req.RawOutput)
		if parseErr != nil {
			_ = s.failWorkerJob(ctx, WorkerFailRequest{Worker: workerID, Backend: backend, MemoryID: id, Digest: hash, Error: parseErr.Error()})
			return out, parseErr
		}
		err = s.transact(func(tx *sql.Tx) error {
			if e := s.applyEntityExtractionTx(tx, m, hash, activeIns, mentions, insEntities); e != nil {
				return e
			}
			_, e := tx.ExecContext(ctx, `UPDATE worker_state SET device=?,backend=?,last_at=?,completed=completed+1,last_error='' WHERE id=1`, workerID, backend, stamp())
			return e
		})
		if err != nil {
			return out, err
		}
		if s.metrics != nil {
			s.metrics.consolidateRuns.Add(1)
		}
		s.libraryRevision.Add(1)
		out.OK = true
		out.Mentions = len(mentions)
		return out, nil
	}

	if jobMode == "classify" {
		sp, _, parseErr := parseSpaceClassifyPayload(req.RawOutput)
		if parseErr != nil {
			_ = s.failWorkerJob(ctx, WorkerFailRequest{Worker: workerID, Backend: backend, MemoryID: id, Digest: hash, Error: parseErr.Error()})
			return out, parseErr
		}
		err = s.transact(func(tx *sql.Tx) error {
			if e := s.applySpaceClassifyTx(tx, m, hash, sp); e != nil {
				return e
			}
			_, e := tx.ExecContext(ctx, `UPDATE worker_state SET device=?,backend=?,last_at=?,completed=completed+1,last_error='' WHERE id=1`, workerID, backend, stamp())
			return e
		})
		if err != nil {
			return out, err
		}
		s.libraryRevision.Add(1)
		out.OK = true
		return out, nil
	}

	items, mh, mentions, retention, retentionReason, suggestedSpace, parseErr := parseConsolidationFull(m, req.RawOutput)
	if parseErr != nil {
		_ = s.failWorkerJob(ctx, WorkerFailRequest{Worker: workerID, Backend: backend, MemoryID: id, Digest: hash, Error: parseErr.Error()})
		return out, parseErr
	}
	err = s.transact(func(tx *sql.Tx) error {
		if e := s.applyConsolidationFullTx(tx, m, hash, items, mh, mentions, retention, retentionReason, suggestedSpace, autonomous); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, `UPDATE worker_state SET device=?,backend=?,last_at=?,completed=completed+1,last_error='' WHERE id=1`, workerID, backend, stamp())
		return e
	})
	if err != nil {
		return out, err
	}
	if s.metrics != nil {
		s.metrics.consolidateRuns.Add(1)
	}
	s.libraryRevision.Add(1)
	out.OK = true
	out.Items = len(items)
	out.Mentions = len(mentions)
	return out, nil
}

func (s *Store) failWorkerJob(ctx context.Context, req WorkerFailRequest) error {
	id := strings.TrimSpace(req.MemoryID)
	hash := strings.TrimSpace(req.Digest)
	if id == "" || hash == "" {
		return errors.New("缺少任务标识")
	}
	workerID := sanitizeWorkerName(req.Worker, "local-worker")
	backend := sanitizeWorkerName(req.Backend, "cli")
	msg := excerpt(strings.TrimSpace(req.Error), 160)
	if privateText(msg) {
		msg = "本机 CLI 整理失败"
	}
	if msg == "" {
		msg = "本机 CLI 整理未完成"
	}
	retryAt := time.Now().UTC().Add(2 * time.Minute).Format(time.RFC3339Nano)
	return s.transact(func(tx *sql.Tx) error {
		if req.ReleaseOnly {
			if _, err := tx.ExecContext(ctx, `UPDATE knowledge_jobs SET retry_at=?,claimed_by='',claimed_until=? WHERE memory=? AND digest=?`, retryAt, "", id, hash); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE worker_state SET device=?,backend=?,last_at=?,last_error=? WHERE id=1`, workerID, backend, stamp(), msg)
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE knowledge_jobs SET tries=tries+1,retry_at=?,error=?,claimed_by='',claimed_until='' WHERE memory=? AND digest=?`, retryAt, msg, id, hash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE worker_state SET device=?,backend=?,last_at=?,failed=failed+1,last_error=? WHERE id=1`, workerID, backend, stamp(), msg)
		return err
	})
}

func (s *Store) workerAPI(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/knowledge/worker/claim", func(w http.ResponseWriter, r *http.Request) {
		var in WorkerClaimRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		res, err := s.claimWorkerJob(r.Context(), in)
		respond(w, res, err)
	})
	mux.HandleFunc("POST /api/knowledge/worker/complete", func(w http.ResponseWriter, r *http.Request) {
		var in WorkerCompleteRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		res, err := s.completeWorkerJob(r.Context(), in)
		respond(w, res, err)
	})
	mux.HandleFunc("POST /api/knowledge/worker/fail", func(w http.ResponseWriter, r *http.Request) {
		var in WorkerFailRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.failWorkerJob(r.Context(), in))
	})
}
