package verblore

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCrossToolHandoffAndSoftBoundaries(t *testing.T) {
	s := testStore(t, nil)
	base := "http://127.0.0.1:17836"

	// Default settings now enable AutoRouteProject out of the box.
	if !s.cfg.active.Load().AutoRouteProject {
		t.Fatal("expected AutoRouteProject enabled by default")
	}

	appRoot := t.TempDir()
	if err := s.bind(Binding{Root: appRoot, Project: "Verblore", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}

	// 1. Unlocked global preference from another project is recalled automatically.
	if _, err := s.capture(Capture{
		Source:  "ChatGPT",
		Project: "个人设置",
		Title:   "回复偏好",
		Topic:   "回答风格",
		Type:    "preference",
		Scope:   "global",
		Status:  "confirmed",
		Text:    "我偏好先给结论再展开原因，不要铺垫。",
	}); err != nil {
		t.Fatal(err)
	}
	ov, err := s.overviewContext(t.Context(), base, OverviewInput{Workspace: appRoot})
	if err != nil {
		t.Fatal(err)
	}
	foundGlobal := false
	for _, c := range ov.Context {
		if strings.Contains(c.Passage, "先给结论") {
			foundGlobal = true
		}
	}
	if !foundGlobal {
		t.Fatalf("expected unlocked global preference in overview context, got %+v", ov.Context)
	}

	// 2. Live Gemini chat saved under 未分类 immediately creates a hot handoff.
	gemRes, err := s.capture(Capture{
		Source:    "Gemini",
		SessionID: "gemini_handoff_01",
		Project:   "未分类",
		Title:     "跨端热交接方案",
		channel:   "browser",
		Messages: []Message{
			{Role: "user", Text: "我想解决在 Gemini 聊完方案后切到 Codex 需要重新复述前情的问题。"},
			{Role: "assistant", Text: "建议新增轻量 handoffs 热交接表，并在 SessionStart 和扩展空输入框浮出。"},
			{Role: "user", Text: "我决定先落 SQLite v7 handoffs 表，下一步把 Chrome 扩展空白新对话接续也加上。"},
		},
	})
	if err != nil || gemRes.ID == "" {
		t.Fatalf("capture gemini failed: %+v err=%v", gemRes, err)
	}

	// Historical old file import must NOT pollute hot handoffs.
	oldMem := Memory{
		Meta: Meta{
			ID:      "g_old_archive_01",
			Title:   "两年前的老存档",
			Source:  "ChatGPT",
			Project: "Verblore",
			Kind:    "研究",
			At:      "2023-05-01T10:00:00Z",
			Channel: "file",
		},
		Messages: []Message{
			{Role: "user", Text: "这是一个非常久远的历史导入记录。"},
			{Role: "assistant", Text: "已记录历史内容。"},
		},
	}
	var oldChange Change
	if err := s.transact(func(tx *sql.Tx) error { return saveMemory(tx, &oldMem, &oldChange) }); err != nil {
		t.Fatal(err)
	}

	// 3. Switching to Codex SessionStart automatically injects the recent Gemini handoff.
	startHook, err := s.hookContext(t.Context(), base, HookRequest{
		Root:    appRoot,
		Client:  "Codex",
		Session: "codex-handoff-01",
		Event:   "SessionStart",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(startHook.Context, "近期交接 · Gemini") || !strings.Contains(startHook.Context, "handoffs") {
		t.Fatalf("expected Gemini handoff in Codex SessionStart, got %+v", startHook)
	}
	if strings.Contains(startHook.Context, "两年前的老存档") {
		t.Fatalf("old archive import leaked into hot handoff: %s", startHook.Context)
	}

	// 4. Explicit continuation prompt in a new Codex session retrieves the Gemini handoff.
	promptHook, err := s.hookContext(t.Context(), base, HookRequest{
		Root:    appRoot,
		Client:  "Codex",
		Session: "codex-handoff-02",
		Event:   "UserPromptSubmit",
		Query:   "接着刚才在 Gemini 聊的改",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(promptHook.Context, "近期交接 · Gemini") {
		t.Fatalf("expected continuation prompt to match Gemini handoff, got %+v", promptHook)
	}
	// Repeating in the same session deduplicates via hook_seen.
	repeatHook, err := s.hookContext(t.Context(), base, HookRequest{
		Root:    appRoot,
		Client:  "Codex",
		Session: "codex-handoff-02",
		Event:   "UserPromptSubmit",
		Query:   "接着刚才在 Gemini 聊的改",
	})
	if err != nil || repeatHook.Context != "" {
		t.Fatalf("expected handoff dedup in same session, got %+v err=%v", repeatHook, err)
	}

	// 5. MCP overview includes recent_handoffs even without workspace filter.
	globalOv, err := s.overviewContext(t.Context(), base, OverviewInput{})
	if err != nil || len(globalOv.RecentHandoffs) == 0 {
		t.Fatalf("expected recent_handoffs in overview, got %+v err=%v", globalOv, err)
	}

	// 6. Browser suggest matches handoff when user asks about handoff topic.
	sug, err := s.browserSuggest(t.Context(), base, SearchInput{Query: "接着刚才聊的 Chrome 扩展接续", Mode: "auto", Limit: 3})
	if err != nil || len(sug.Matches) == 0 || sug.Matches[0].Field != "handoff" {
		t.Fatalf("expected browserSuggest to return handoff match, got %+v err=%v", sug, err)
	}

	// 7. Dismissing handoff removes it from hot queries.
	if err := s.dismissHandoff(gemRes.ID); err != nil {
		t.Fatal(err)
	}
	afterDismiss, err := s.recentHandoffs(t.Context(), base, HandoffQuery{WindowHours: 24, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range afterDismiss {
		if h.Memory == gemRes.ID {
			t.Fatalf("dismissed handoff still returned: %+v", h)
		}
	}

	// 8. Deleting a memory cascades and removes its handoff row.
	if err := s.remove(gemRes.ID); err != nil {
		t.Fatal(err)
	}
	var cnt int
	if err := s.db.QueryRow("SELECT count(*) FROM handoffs WHERE memory=?", gemRes.ID).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("expected cascade delete on handoffs, count=%d err=%v", cnt, err)
	}
}

func TestHandoffHTTPAndAliasSuggestions(t *testing.T) {
	s, auth, key := authFixture(t)
	base := "http://127.0.0.1:17836"
	h := s.serverHandler(base, auth)

	appRoot := t.TempDir()
	if err := s.bind(Binding{Root: appRoot, Project: "Verblore", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:  "Codex",
		Project: "Verblore",
		Title:   "SQLite 向量缓存与跨端交接",
		Text:    "优化 SQLite Int8 向量缓存与跨端交接热窗。",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:  "ChatGPT",
		Project: "个人记忆助手",
		Title:   "SQLite 向量缓存与跨端交接思路",
		Text:    "在个人记忆助手里继续讨论 SQLite Int8 向量缓存与跨端交接设计。",
	}); err != nil {
		t.Fatal(err)
	}

	// Extension endpoint CORS & Bearer auth check.
	extOrigin := "chrome-extension://afjolnojhgibafgadcmdmiikfepcdcdf"
	req := httptest.NewRequest(http.MethodPost, base+"/api/clip/handoffs", bytes.NewBufferString(`{"exclude_source":"Gemini","limit":2}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", extOrigin)
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Access-Control-Allow-Origin") != extOrigin {
		t.Fatalf("clip handoffs status=%d cors=%q body=%s", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"), rec.Body.String())
	}
	var clipResp struct {
		Handoffs []Handoff `json:"handoffs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &clipResp); err != nil || len(clipResp.Handoffs) == 0 {
		t.Fatalf("expected handoffs from /api/clip/handoffs, got %s err=%v", rec.Body.String(), err)
	}

	// Unknown extension origin rejected.
	badReq := httptest.NewRequest(http.MethodPost, base+"/api/clip/handoffs", bytes.NewBufferString(`{}`))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("Origin", "chrome-extension://unknown")
	badReq.Header.Set("Authorization", "Bearer "+key)
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != 403 {
		t.Fatalf("expected 403 for unknown extension origin, got %d", badRec.Code)
	}

	// Web API /api/handoffs/recent returns both handoffs and alias_suggestions.
	webReq := httptest.NewRequest(http.MethodGet, base+"/api/handoffs/recent?limit=3", nil)
	webReq.Header.Set("Authorization", "Bearer "+key)
	webRec := httptest.NewRecorder()
	h.ServeHTTP(webRec, webReq)
	if webRec.Code != 200 {
		t.Fatalf("handoffs recent status=%d body=%s", webRec.Code, webRec.Body.String())
	}
	var recentResp struct {
		Handoffs         []Handoff         `json:"handoffs"`
		AliasSuggestions []AliasSuggestion `json:"alias_suggestions"`
	}
	if err := json.Unmarshal(webRec.Body.Bytes(), &recentResp); err != nil {
		t.Fatal(err)
	}
	if len(recentResp.Handoffs) == 0 || len(recentResp.AliasSuggestions) == 0 {
		t.Fatalf("expected handoffs and alias suggestions, got %+v", recentResp)
	}
	if recentResp.AliasSuggestions[0].Candidate != "个人记忆助手" || recentResp.AliasSuggestions[0].Project != "Verblore" {
		t.Fatalf("unexpected alias suggestion: %+v", recentResp.AliasSuggestions[0])
	}

	// Accept alias suggestion via API and verify projectFamily merges them.
	acceptBody, _ := json.Marshal(map[string]string{
		"root":      recentResp.AliasSuggestions[0].Root,
		"project":   recentResp.AliasSuggestions[0].Project,
		"candidate": recentResp.AliasSuggestions[0].Candidate,
	})
	accReq := httptest.NewRequest(http.MethodPost, base+"/api/projects/alias-suggestions/accept", bytes.NewReader(acceptBody))
	accReq.Header.Set("Content-Type", "application/json")
	accReq.Header.Set("Authorization", "Bearer "+key)
	accRec := httptest.NewRecorder()
	h.ServeHTTP(accRec, accReq)
	if accRec.Code != 200 {
		t.Fatalf("accept alias status=%d body=%s", accRec.Code, accRec.Body.String())
	}
	fam := s.projectFamily("Verblore")
	found := false
	for _, p := range fam {
		if p == "个人记忆助手" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected merged alias in projectFamily, got %v", fam)
	}
}

func TestModelConsolidationsGlobalAndHandoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":"{\"items\":[{\"action\":\"add\",\"seq\":0,\"type\":\"preference\",\"scope\":\"global\",\"topic\":\"输出格式\",\"statement\":\"优先简洁中文直接给结论\"}],\"handoff\":{\"goal\":\"完成跨端交接设计\",\"decisions\":\"新增 SQLite v7 handoffs 表并默认开启跨项目路由\",\"next_steps\":\"验证 Chrome 扩展空白新对话浮条\",\"keywords\":[\"SQLite\",\"handoffs\",\"Chrome扩展\"]}}"}}`))
	}))
	defer srv.Close()

	s := testStore(t, nil)
	cfg := s.cfg.active.Load().Settings
	cfg.Summary = Provider{Mode: "local", Base: srv.URL, Model: "qwen3:4b"}
	cfg.AutoConsolidate = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	m := Memory{
		Meta: Meta{
			ID:      "m_model_handoff_01",
			Title:   "跨端交接测试",
			Source:  "Gemini",
			Project: "Verblore",
			Kind:    "开发",
		},
		Messages: []Message{
			{Role: "user", Text: "我偏好回答简洁中文直接给结论，并完成跨端交接设计。"},
			{Role: "assistant", Text: "好的，将新增 SQLite v7 handoffs 表。"},
		},
	}
	var ch Change
	if err := s.transact(func(tx *sql.Tx) error { return saveMemory(tx, &m, &ch) }); err != nil {
		t.Fatal(err)
	}
	items, mh, err := s.modelConsolidationsWithHandoff(t.Context(), m, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Input.Scope != "global" {
		t.Fatalf("expected global scope item, got %+v", items)
	}
	if mh == nil || mh.Goal != "完成跨端交接设计" || len(mh.Keywords) != 3 {
		t.Fatalf("expected model handoff, got %+v", mh)
	}
	if err := s.transact(func(tx *sql.Tx) error { return applyModelHandoff(tx, m, *mh) }); err != nil {
		t.Fatal(err)
	}
	hs, err := s.recentHandoffs(t.Context(), "http://127.0.0.1:17836", HandoffQuery{Project: "Verblore", Limit: 3})
	if err != nil || len(hs) == 0 || hs[0].Origin != "model" || hs[0].Goal != "完成跨端交接设计" {
		t.Fatalf("expected persisted model handoff, got %+v err=%v", hs, err)
	}
}
