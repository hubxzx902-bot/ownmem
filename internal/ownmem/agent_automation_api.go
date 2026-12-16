package ownmem

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

type RecallPreview struct {
	Output EvidenceList `json:"result"`
}

func (s *Store) automationAPI(mux *http.ServeMux, base string) {
	mux.HandleFunc("GET /api/overview", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v, err := s.overviewContext(r.Context(), base, OverviewInput{Project: q.Get("project"), Workspace: q.Get("workspace"), IncludeDiscussions: q.Get("include_discussions") == "true"})
		respond(w, v, err)
	})
	mux.HandleFunc("GET /api/projects/discussions", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.discussions(r.Context(), base, r.URL.Query().Get("project"), 12, 8)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /api/recall", func(w http.ResponseWriter, r *http.Request) {
		var in SearchInput
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		if in.Mode == "" {
			in.Mode = "auto"
		}
		v, err := s.evidence(r.Context(), base, in)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /api/hooks/context", func(w http.ResponseWriter, r *http.Request) {
		var in HookRequest
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		v, err := s.hookContext(r.Context(), base, in)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /api/automation", func(w http.ResponseWriter, r *http.Request) {
		ws, err := s.bindings()
		if err != nil {
			respond(w, nil, err)
			return
		}
		var jobs, failed int
		err = s.db.QueryRow("SELECT count(*),count(*) FILTER(WHERE tries>=3) FROM knowledge_jobs").Scan(&jobs, &failed)
		respond(w, map[string]any{"bindings": ws, "jobs": jobs, "failed": failed}, err)
	})
	mux.HandleFunc("PUT /api/automation", func(w http.ResponseWriter, r *http.Request) {
		var in Binding
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		if len(in.Aliases) > 400 {
			respond(w, nil, errors.New("项目别名过长"))
			return
		}
		respond(w, true, s.updateBinding(in))
	})
	mux.HandleFunc("POST /api/bindings", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Binding
			Remote      bool `json:"remote"`
			KeepBinding bool `json:"keep_binding"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.bindWorkspaceMode(in.Binding, in.KeepBinding, in.Remote))
	})
	mux.HandleFunc("GET /api/insights/events", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		rows, err := s.recentInsightEvents(limit)
		respond(w, rows, err)
	})
	mux.HandleFunc("POST /api/insights/events/{id}/revert", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			respond(w, nil, errors.New("无效的变更 ID"))
			return
		}
		respond(w, true, s.revertInsightEvent(id))
	})
	mux.HandleFunc("GET /api/health/memory", func(w http.ResponseWriter, r *http.Request) {
		h, err := s.memoryHealth(r.Context())
		respond(w, h, err)
	})
	mux.HandleFunc("POST /api/maintenance/compact", func(w http.ResponseWriter, r *http.Request) {
		rep, err := s.compact(r.Context())
		respond(w, rep, err)
	})
	mux.HandleFunc("POST /api/maintenance/extract", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Project     string `json:"project"`
			RetryFailed bool   `json:"retry_failed"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		rep, err := s.enqueueBackfill(in.Project, in.RetryFailed)
		respond(w, rep, err)
	})
	mux.HandleFunc("GET /api/insights", func(w http.ResponseWriter, r *http.Request) {
		project := strings.TrimSpace(r.URL.Query().Get("project"))
		cond := "m.archived=0 AND i.status<>'rejected'"
		args := []any{}
		if project != "" {
			cond += " AND (m.project=? OR i.scope='global')"
			args = append(args, project)
		}
		rows, err := insights(s.db, cond+" ORDER BY (i.status='candidate') DESC,i.saved DESC LIMIT 500", args...)
		respond(w, rows, err)
	})
	mux.HandleFunc("POST /api/memories/{id}/insights", func(w http.ResponseWriter, r *http.Request) {
		var in InsightInput
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		id, err := s.addInsight(r.PathValue("id"), in, "manual")
		respond(w, map[string]string{"id": id}, err)
	})
	mux.HandleFunc("POST /api/insights/{id}/review", func(w http.ResponseWriter, r *http.Request) {
		var in Review
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.review(r.PathValue("id"), in))
	})
	mux.HandleFunc("POST /api/insights/{id}/revision", func(w http.ResponseWriter, r *http.Request) {
		var in RevisionInput
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		change, err := s.reviseInsight(r.PathValue("id"), in)
		respond(w, change, err)
	})
	mux.HandleFunc("POST /api/memories/{id}/extract", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			LocalModel bool `json:"local_model"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		cfg := s.cfg.active.Load()
		canModel := cfg.Summary.Mode == "local" || (cfg.Summary.Mode == "external" && cfg.AutoConsolidate)
		if in.LocalModel && !canModel {
			respond(w, nil, errors.New("自动提炼需要启用本地模型或在设置中开启外部自动整理"))
			return
		}
		err := s.transact(func(tx *sql.Tx) error {
			m, err := readMemory(tx, r.PathValue("id"))
			if err != nil {
				return err
			}
			if m.Archived {
				return errors.New("归档记忆不能提取")
			}
			if err = deriveRules(tx, m); err != nil {
				return err
			}
			if in.LocalModel {
				return queueKnowledge(tx, m.ID)
			}
			return nil
		})
		respond(w, true, err)
	})
}
