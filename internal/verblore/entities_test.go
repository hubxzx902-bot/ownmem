package verblore

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestP0SafetyFixes(t *testing.T) {
	s := testStore(t, nil)
	base := "http://127.0.0.1:17836"

	// 1. Global fact & goal pass validation and are shared across projects.
	if _, err := s.capture(Capture{
		Source:  "Gemini",
		Project: "个人档案",
		Title:   "长期目标",
		Topic:   "年度目标",
		Type:    "goal",
		Scope:   "global",
		Status:  "confirmed",
		Text:    "今年完成跨端个人外脑落地。",
	}); err != nil {
		t.Fatalf("expected global goal accepted, got %v", err)
	}
	root := t.TempDir()
	if err := s.bind(Binding{Root: root, Project: "Verblore", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}
	ov, err := s.overviewContext(t.Context(), base, OverviewInput{Workspace: root})
	if err != nil {
		t.Fatal(err)
	}
	hasGlobalGoal := false
	for _, c := range ov.Context {
		if strings.Contains(c.Passage, "跨端个人外脑") {
			hasGlobalGoal = true
		}
	}
	if !hasGlobalGoal {
		t.Fatalf("expected global goal shared in another project overview, got %+v", ov.Context)
	}

	// 2. Two unrelated "未分类" sessions with the same topic must NOT supersede or compact-merge.
	c1, err := s.capture(Capture{
		Source:  "Gemini",
		Project: defaultProject,
		Title:   "项目A部署",
		Topic:   "部署方案",
		Type:    "decision",
		Status:  "inferred",
		Text:    "采用单机 SQLite 部署。",
	})
	if err != nil {
		t.Fatal(err)
	}
	m2 := Memory{
		Meta:     Meta{ID: "x_uncat_2", Title: "项目B部署", Source: "ChatGPT", Project: defaultProject, Kind: "开发"},
		Messages: []Message{{Role: "user", Text: "我决定采用 Kubernetes 集群部署。"}},
	}
	if err := s.transact(func(tx *sql.Tx) error {
		if err := saveMemory(tx, &m2, &Change{}); err != nil {
			return err
		}
		return s.applyConsolidationItem(tx, m2, consolidationItem{
			Action: "supersede",
			Input:  InsightInput{Start: 0, End: 0, Topic: "部署方案", Statement: "采用 Kubernetes 集群部署。", Type: "decision", Scope: "project"},
			UserQuote: true,
		}, true)
	}); err != nil {
		t.Fatal(err)
	}
	var st1 string
	if err := s.db.QueryRow("SELECT status FROM insights WHERE id=?", c1.InsightID).Scan(&st1); err != nil || st1 != "inferred" {
		t.Fatalf("uncategorized insight was wrongly superseded: status=%s err=%v", st1, err)
	}

	// 3. Manually confirmed insight (even unlocked) is NEVER auto-superseded; suspends as conflict.
	man, err := s.capture(Capture{
		Source:  "Codex",
		Project: "Verblore",
		Title:   "前端框架",
		Topic:   "前端技术栈",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "坚持原生 HTML/CSS/ESM JS，不引入 React。",
	})
	if err != nil {
		t.Fatal(err)
	}
	m3 := Memory{
		Meta:     Meta{ID: "x_manual_guard", Title: "讨论前端", Source: "Gemini", Project: "Verblore", Kind: "开发"},
		Messages: []Message{{Role: "user", Text: "改用 React 重写前端。"}},
	}
	if err := s.transact(func(tx *sql.Tx) error {
		if err := saveMemory(tx, &m3, &Change{}); err != nil {
			return err
		}
		return s.applyConsolidationItem(tx, m3, consolidationItem{
			Action:    "supersede",
			TargetID:  man.InsightID,
			Input:     InsightInput{Start: 0, End: 0, Topic: "前端技术栈", Statement: "改用 React 重写前端。", Type: "decision", Scope: "project"},
			UserQuote: true,
		}, true)
	}); err != nil {
		t.Fatal(err)
	}
	var manStatus string
	if err := s.db.QueryRow("SELECT status FROM insights WHERE id=?", man.InsightID).Scan(&manStatus); err != nil || manStatus != "confirmed" {
		t.Fatalf("manually confirmed insight was auto-superseded! status=%s err=%v", manStatus, err)
	}

	// 4. Exploratory user question ("要不要...") must NOT trigger auto-supersede even on inferred insight.
	inf, err := s.capture(Capture{
		Source:  "Codex",
		Project: "Verblore",
		Title:   "存储选择",
		Topic:   "存储引擎",
		Type:    "decision",
		Status:  "inferred",
		Text:    "继续使用 SQLite 存储。",
	})
	if err != nil {
		t.Fatal(err)
	}
	mQ := Memory{
		Meta:     Meta{ID: "x_question_guard", Title: "探讨存储", Source: "ChatGPT", Project: "Verblore", Kind: "开发"},
		Messages: []Message{{Role: "user", Text: "我们要不要把 SQLite 换成 PostgreSQL？"}},
	}
	if err := s.transact(func(tx *sql.Tx) error {
		if err := saveMemory(tx, &mQ, &Change{}); err != nil {
			return err
		}
		return s.applyConsolidationItem(tx, mQ, consolidationItem{
			Action:    "supersede",
			TargetID:  inf.InsightID,
			Input:     InsightInput{Start: 0, End: 0, Topic: "存储引擎", Statement: "换成 PostgreSQL", Type: "decision", Scope: "project"},
			UserQuote: true,
		}, true)
	}); err != nil {
		t.Fatal(err)
	}
	var infStatus string
	if err := s.db.QueryRow("SELECT status FROM insights WHERE id=?", inf.InsightID).Scan(&infStatus); err != nil || infStatus != "inferred" {
		t.Fatalf("question wrongly auto-superseded inferred insight: status=%s err=%v", infStatus, err)
	}
}

func TestHookSingleSharedEmbedding(t *testing.T) {
	var embedCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embedCalls.Add(1)
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		vecs := make([][]float32, len(req.Input))
		for i := range vecs {
			vecs[i] = []float32{0.6, 0.8}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
	}))
	defer srv.Close()

	eng, err := newEngine(srv.URL, "mock-embed")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, eng)
	root := t.TempDir()
	if err := s.bind(Binding{Root: root, Project: "Verblore", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:    "Gemini",
		SessionID: "gem_embed_01",
		Project:   "Verblore",
		Title:     "向量缓存优化",
		Messages:  []Message{{Role: "user", Text: "接着优化内存向量缓存的刷新延迟。"}, {Role: "assistant", Text: "好的，按分片缓存。"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.embedBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	embedCalls.Store(0)

	// One PrePrompt hook hitting both matchAutoInsightsWithVec and matchHookHandoffsWithVec
	// must issue at most ONE query embedding request.
	_, err = s.hookContext(t.Context(), localBase, HookRequest{
		Root:    root,
		Client:  "Codex",
		Session: "single-vec-01",
		Event:   "UserPromptSubmit",
		Query:   "接着刚才聊的那个缓存延迟问题继续改",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := embedCalls.Load(); got > 1 {
		t.Fatalf("expected at most 1 embedding call per hook, got %d", got)
	}
}

func TestEntityAggregationPrecisionRecallAndTimeline(t *testing.T) {
	s, auth, key := authFixture(t)
	base := "http://127.0.0.1:17836"
	h := s.serverHandler(base, auth)

	verbloreRoot := t.TempDir()
	if err := s.bind(Binding{Root: verbloreRoot, Project: "Verblore", Aliases: "SuperSleep", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}
	otherRoot := t.TempDir()
	if err := s.bind(Binding{Root: otherRoot, Project: "MemoryOS", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}

	// Seed active entities via bound projects.
	if _, err := s.capture(Capture{
		Source:  "Codex",
		Project: "Verblore",
		Title:   "Verblore 架构边界",
		Topic:   "内置聊天边界",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "Verblore 不做内置聊天，只做记忆与溯源。",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:  "Codex",
		Project: "MemoryOS",
		Title:   "MemoryOS 调研",
		Topic:   "MemoryOS 存储引擎",
		Type:    "fact",
		Status:  "confirmed",
		Text:    "MemoryOS 使用独立图数据库存储。",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Multi-entity comparison conversation in Gemini "未分类":
	// Verblore's conclusion must attach ONLY to Verblore, never MemoryOS!
	compRes, err := s.capture(Capture{
		Source:    "Gemini",
		SessionID: "gem_compare_01",
		Project:   defaultProject,
		Title:     "对比 Verblore 和 MemoryOS",
		OccurredAt: "2026-12-15",
		Messages: []Message{
			{Role: "user", Text: "我们来对比 Verblore 和 MemoryOS 的部署策略。"},
			{Role: "assistant", Text: "Verblore 面向单机 150 MiB，MemoryOS 需要多容器。"},
			{Role: "user", Text: "我决定 Verblore 坚持单机轻量部署，不引入外部图库。"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Confirm an insight specifically about Verblore on that comparison memory.
	insID, err := s.addInsight(compRes.ID, InsightInput{
		Start:     2,
		End:       2,
		Type:      "decision",
		Topic:     "Verblore 部署策略",
		Statement: "Verblore 坚持单机轻量部署，不引入外部图库。",
		Status:    "confirmed",
	}, "manual")
	if err != nil || insID == "" {
		t.Fatalf("addInsight failed: %v", err)
	}

	// Verify Verblore entity has the decision, and MemoryOS entity does NOT get Verblore's decision!
	ents, err := s.listEntities(t.Context(), "", false)
	if err != nil || len(ents) < 2 {
		t.Fatalf("expected Verblore and MemoryOS active entities, got %+v err=%v", ents, err)
	}
	var verbloreID, memOSID string
	for _, e := range ents {
		if e.Name == "Verblore" {
			verbloreID = e.ID
		} else if e.Name == "MemoryOS" {
			memOSID = e.ID
		}
	}
	if verbloreID == "" || memOSID == "" {
		t.Fatalf("missing expected entities: %+v", ents)
	}
	ownDetail, err := s.entityDetail(t.Context(), base, verbloreID)
	if err != nil {
		t.Fatal(err)
	}
	memOSDetail, err := s.entityDetail(t.Context(), base, memOSID)
	if err != nil {
		t.Fatal(err)
	}
	foundOwn := false
	for _, f := range ownDetail.Current {
		if f.ID == insID {
			foundOwn = true
		}
	}
	if !foundOwn {
		t.Fatalf("expected Verblore decision linked to Verblore entity, got %+v", ownDetail.Current)
	}
	for _, f := range memOSDetail.Current {
		if f.ID == insID {
			t.Fatalf("multi-entity leak: Verblore decision wrongly linked to MemoryOS: %+v", f)
		}
	}

	// 2. Cross-project identity-first recall in Hook from MemoryOS workspace asking about Verblore!
	hookOut, err := s.hookContext(t.Context(), base, HookRequest{
		Root:    otherRoot,
		Client:  "Codex",
		Session: "entity-hook-01",
		Event:   "UserPromptSubmit",
		Query:   "之前 Verblore 的部署策略怎么定的？",
	})
	if err != nil || !strings.Contains(hookOut.Context, "单机轻量部署") {
		t.Fatalf("expected entity-first hook recall for Verblore, got %+v err=%v", hookOut, err)
	}

	// 3. MCP memory_search with explicit entity_id returns Verblore decisions across projects.
	ev, err := s.evidence(t.Context(), base, SearchInput{
		Mode:     "manual",
		Query:    "部署策略",
		EntityID: verbloreID,
	})
	if err != nil || len(ev.Matches) == 0 || ev.Matches[0].EntityID != verbloreID {
		t.Fatalf("expected entity_id search hits, got %+v err=%v", ev, err)
	}

	// 4. Generic tech words ("SQLite", "Docker") are suppressed from auto-activation.
	if err := s.transact(func(tx *sql.Tx) error {
		seq0 := 0
		m, _ := readMemory(tx, compRes.ID)
		return applyModelMentionsTx(tx, m, []modelEntityMention{
			{Name: "SQLite", Seq: &seq0, Kind: "object"},
			{Name: "Docker", Seq: &seq0, Kind: "object"},
		})
	}); err != nil {
		t.Fatal(err)
	}
	allEnts, _ := s.listEntities(t.Context(), "", true)
	for _, e := range allEnts {
		if strings.EqualFold(e.Name, "SQLite") || strings.EqualFold(e.Name, "Docker") {
			t.Fatalf("generic tech term should not become entity: %+v", e)
		}
	}

	// 5. HTTP API: create custom entity, merge into Verblore, unlink + restore, block.
	req := httptest.NewRequest(http.MethodPost, base+"/api/entities", bytes.NewBufferString(`{"name":"个人外脑","kind":"custom","aliases":["外脑系统"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("create entity status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created EntitySummary
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("bad create response: %s", rec.Body.String())
	}

	// Merge custom entity into Verblore.
	mReq := httptest.NewRequest(http.MethodPost, base+"/api/entities/"+created.ID+"/merge", bytes.NewBufferString(`{"target_id":"`+verbloreID+`"}`))
	mReq.Header.Set("Content-Type", "application/json")
	mReq.Header.Set("Authorization", "Bearer "+key)
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != 200 {
		t.Fatalf("merge status=%d body=%s", mRec.Code, mRec.Body.String())
	}
	mergedDetail, err := s.entityDetail(t.Context(), base, verbloreID)
	if err != nil {
		t.Fatal(err)
	}
	hasAlias := false
	for _, a := range mergedDetail.Entity.Aliases {
		if a.Display == "个人外脑" {
			hasAlias = true
		}
	}
	if !hasAlias {
		t.Fatalf("expected merged alias on Verblore, got %+v", mergedDetail.Entity.Aliases)
	}

	// Unlink compRes from Verblore, re-run deriveEntities, ensure rejected link stays rejected!
	if err := s.unlinkEntityMemory(verbloreID, compRes.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.transact(func(tx *sql.Tx) error {
		m, err := readMemory(tx, compRes.ID)
		if err != nil {
			return err
		}
		return deriveEntities(tx, &m)
	}); err != nil {
		t.Fatal(err)
	}
	afterUnlink, err := s.entityDetail(t.Context(), base, verbloreID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range afterUnlink.Timeline {
		if tl.Memory == compRes.ID {
			t.Fatalf("unlinked memory resurrected after re-derive: %+v", tl)
		}
	}

	// Restore works cleanly.
	if err := s.restoreEntityMemory(verbloreID, compRes.ID, ""); err != nil {
		t.Fatal(err)
	}
	afterRestore, err := s.entityDetail(t.Context(), base, verbloreID)
	if err != nil {
		t.Fatal(err)
	}
	restored := false
	for _, tl := range afterRestore.Timeline {
		if tl.Memory == compRes.ID {
			restored = true
		}
	}
	if !restored {
		t.Fatal("expected restored memory in timeline")
	}

	// 6. Cross-project entity conflict NEVER auto-supersedes; suspends as candidate conflict!
	crossLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":"{\"items\":[{\"action\":\"supersede\",\"target_id\":\"` + insID + `\",\"seq\":0,\"type\":\"decision\",\"scope\":\"project\",\"entity\":\"Verblore\",\"topic\":\"Verblore 部署策略\",\"statement\":\"改用多机分布式集群部署。\"}],\"mentions\":[{\"name\":\"Verblore\",\"seq\":0,\"kind\":\"object\"}]}"}}`))
	}))
	defer crossLLM.Close()
	cfg := s.cfg.active.Load().Settings
	cfg.Summary = Provider{Mode: "local", Base: crossLLM.URL, Model: "qwen3:4b"}
	cfg.AutoConsolidate = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	crossMem := Memory{
		Meta:     Meta{ID: "x_cross_conflict_01", Title: "其他项目改部署", Source: "ChatGPT", Project: "AI第二大脑", Kind: "开发"},
		Messages: []Message{{Role: "user", Text: "我决定 Verblore 改用多机分布式集群部署。"}},
	}
	if err := s.transact(func(tx *sql.Tx) error {
		if err := saveMemory(tx, &crossMem, &Change{}); err != nil {
			return err
		}
		return queueKnowledge(tx, crossMem.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.workKnowledge(t.Context()); err != nil {
		t.Fatal(err)
	}
	var origStatus string
	if err := s.db.QueryRow("SELECT status FROM insights WHERE id=?", insID).Scan(&origStatus); err != nil || origStatus != "confirmed" {
		t.Fatalf("cross-project conflict wrongly auto-superseded original: status=%s err=%v", origStatus, err)
	}
	var conflictCnt int
	if err := s.db.QueryRow("SELECT count(*) FROM insights WHERE memory=? AND status='candidate' AND auto_action='conflict'", crossMem.ID).Scan(&conflictCnt); err != nil || conflictCnt != 1 {
		t.Fatalf("expected 1 candidate cross-project conflict, got %d err=%v", conflictCnt, err)
	}
}
