package verblore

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
	mux.HandleFunc("GET /api/entities", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list, err := s.listEntities(r.Context(), q.Get("q"), q.Get("candidates") == "1" || q.Get("candidates") == "true")
		respond(w, list, err)
	})
	mux.HandleFunc("POST /api/entities", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name    string   `json:"name"`
			Kind    string   `json:"kind"`
			Aliases []string `json:"aliases"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		es, err := s.createCustomEntity(in.Name, in.Kind, in.Aliases)
		respond(w, es, err)
	})
	mux.HandleFunc("POST /api/entities/backfill", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Project     string `json:"project"`
			Mode        string `json:"mode"`
			RetryFailed bool   `json:"retry_failed"`
			Limit       int    `json:"limit"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		mode := strings.ToLower(strings.TrimSpace(in.Mode))
		if mode == "" || mode == "rules" {
			rep, err := s.backfillEntityRules(in.Project)
			respond(w, rep, err)
			return
		}
		if mode == "model" {
			rep, err := s.enqueueEntityModelBackfill(in.Project, in.RetryFailed, in.Limit)
			respond(w, rep, err)
			return
		}
		respond(w, nil, errors.New("不支持的补跑模式"))
	})
	mux.HandleFunc("GET /api/entities/{id}", func(w http.ResponseWriter, r *http.Request) {
		detail, err := s.entityDetail(r.Context(), base, r.PathValue("id"))
		respond(w, detail, err)
	})
	mux.HandleFunc("POST /api/entities/{id}/confirm", func(w http.ResponseWriter, r *http.Request) {
		respond(w, true, s.confirmEntity(r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/entities/{id}/aliases", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Display string `json:"display"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.addEntityAlias(r.PathValue("id"), in.Display))
	})
	mux.HandleFunc("POST /api/entities/{id}/merge", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TargetID string `json:"target_id"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.mergeEntities(r.PathValue("id"), in.TargetID))
	})
	mux.HandleFunc("POST /api/entities/{id}/block", func(w http.ResponseWriter, r *http.Request) {
		respond(w, true, s.blockEntity(r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/entities/{id}/unlink", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Memory  string `json:"memory"`
			Insight string `json:"insight"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.unlinkEntityMemory(r.PathValue("id"), in.Memory, in.Insight))
	})
	mux.HandleFunc("POST /api/entities/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Memory  string `json:"memory"`
			Insight string `json:"insight"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		respond(w, true, s.restoreEntityMemory(r.PathValue("id"), in.Memory, in.Insight))
	})
	mux.HandleFunc("GET /api/handoffs/recent", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 6
		}
		window, _ := strconv.Atoi(q.Get("window"))
		if window <= 0 {
			window = 72
		}
		curDev := q.Get("current_device")
		if curDev == "" {
			curDev = requestDeviceFromContext(r.Context())
		}
		hs, err := s.recentHandoffs(r.Context(), base, HandoffQuery{
			Project:           q.Get("project"),
			Workspace:         q.Get("workspace"),
			Remote:            q.Get("remote"),
			ExcludeSource:     q.Get("exclude_source"),
			CurrentDevice:     curDev,
			Device:            q.Get("device"),
			ExcludeDevice:     q.Get("exclude_device"),
			IncludeSuperseded: q.Get("include_superseded") == "1" || q.Get("include_superseded") == "true",
			WindowHours:       window,
			Limit:             limit,
		})
		if err != nil {
			respond(w, nil, err)
			return
		}
		suggestions, _ := s.suggestProjectAliases(r.Context())
		var devices []DeviceSyncStatus
		if st, serr := s.syncStatus(r.Context()); serr == nil {
			devices = st.Devices
		}
		respond(w, map[string]any{"handoffs": hs, "alias_suggestions": suggestions, "devices": devices}, nil)
	})
	mux.HandleFunc("POST /api/handoffs/{id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		respond(w, true, s.dismissHandoff(r.PathValue("id")))
	})
	mux.HandleFunc("GET /api/memories/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		turns, _ := strconv.Atoi(q.Get("turns"))
		maxChars, _ := strconv.Atoi(q.Get("max_chars"))
		summaryOnly := q.Get("summary_only") == "1" || q.Get("summary_only") == "true" || (q.Has("turns") && turns == 0)
		bundle, err := s.buildResumeBundle(r.Context(), base, ResumeInput{
			ID:          r.PathValue("id"),
			Client:      q.Get("client"),
			Workspace:   q.Get("workspace"),
			RecentTurns: turns,
			SummaryOnly: summaryOnly,
			MaxChars:    maxChars,
			Note:        q.Get("note"),
		})
		respond(w, bundle, err)
	})
	mux.HandleFunc("POST /api/memories/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		var in ResumeInput
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		in.ID = r.PathValue("id")
		bundle, err := s.buildResumeBundle(r.Context(), base, in)
		respond(w, bundle, err)
	})
	mux.HandleFunc("POST /api/resume", func(w http.ResponseWriter, r *http.Request) {
		var in ResumeInput
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		if strings.TrimSpace(in.CurrentDevice) == "" {
			in.CurrentDevice = requestDeviceFromContext(r.Context())
		}
		bundle, err := s.buildResumeBundle(r.Context(), base, in)
		respond(w, bundle, err)
	})
	mux.HandleFunc("POST /api/projects/alias-suggestions/accept", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Root      string `json:"root"`
			Project   string `json:"project"`
			Candidate string `json:"candidate"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		cand := strings.TrimSpace(in.Candidate)
		if cand == "" || len([]rune(cand)) > 60 {
			respond(w, nil, errors.New("无效的项目别名"))
			return
		}
		ws, err := s.bindings()
		if err != nil {
			respond(w, nil, err)
			return
		}
		var target *Binding
		for i := range ws {
			if (in.Root != "" && ws[i].Root == in.Root) || (in.Project != "" && ws[i].Project == in.Project) {
				target = &ws[i]
				break
			}
		}
		if target == nil {
			respond(w, nil, sql.ErrNoRows)
			return
		}
		existing := splitAliases(target.Aliases)
		found := false
		for _, a := range existing {
			if strings.EqualFold(a, cand) {
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, cand)
		}
		merged := strings.Join(existing, ", ")
		if len(merged) > 400 {
			respond(w, nil, errors.New("项目别名过长"))
			return
		}
		target.Aliases = merged
		respond(w, true, s.updateBinding(*target))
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
