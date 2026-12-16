package verblore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAliasFamilyRecallAndWriteNormalization(t *testing.T) {
	s := testStore(t, nil)
	// Historical web chat saved before workspace binding existed, under a Chinese alias.
	if _, err := s.capture(Capture{
		Source:  "ChatGPT",
		Project: "个人记忆库",
		Title:   "历史网页讨论",
		Topic:   "云端数据库",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "云端数据库坚持单文件 SQLite，不引入外部数据库。",
	}); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := s.bind(Binding{
		Root:    root,
		Project: "Verblore",
		Aliases: "个人记忆库,个人记忆系统",
		Recall:  true,
		Capture: true,
		Extract: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Hook in Verblore workspace must recall the historical insight stored under its alias.
	out, err := s.hookContext(t.Context(), localBase, HookRequest{
		Root:    root,
		Client:  "Codex",
		Session: "alias-session-1",
		Event:   "UserPromptSubmit",
		Query:   "我们之前定的云端数据库是什么？",
	})
	if err != nil || !strings.Contains(out.Context, "SQLite") {
		t.Fatalf("expected alias family recall in hook, got %+v err=%v", out, err)
	}
	// Alias family belongs to current project, so no foreign project tag is added.
	if strings.Contains(out.Context, "[个人记忆库]") {
		t.Fatalf("unexpected foreign tag for alias family: %s", out.Context)
	}

	// New clip saved under an alias normalizes into the canonical project name.
	if _, err := s.capture(Capture{
		Source:  "ChatGPT",
		Project: "个人记忆系统",
		Title:   "新增网页摘录",
		Text:    "容器内置每日明文快照。",
	}); err != nil {
		t.Fatal(err)
	}
	var gotProject string
	if err := s.db.QueryRow("SELECT project FROM memories WHERE title=?", "新增网页摘录").Scan(&gotProject); err != nil || gotProject != "Verblore" {
		t.Fatalf("expected alias normalized to Verblore, got %q err=%v", gotProject, err)
	}
}

func TestIngestAutoProjectInference(t *testing.T) {
	// Mock embedder returning controlled 3D unit vectors for semantic inference.
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		vecs := make([][]float32, len(req.Input))
		for i, text := range req.Input {
			switch {
			case strings.Contains(text, "SQLite") || strings.Contains(text, "单文件记忆"):
				vecs[i] = []float32{1, 0, 0}
			case strings.Contains(text, "餐饮账单") || strings.Contains(text, "记账分类"):
				vecs[i] = []float32{0, 1, 0}
			case strings.Contains(text, "折中混合语义"):
				// Equally similar to both projects -> must not guess.
				vecs[i] = []float32{0.707, 0.707, 0}
			default:
				vecs[i] = []float32{0, 0, 1}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
	}))
	defer embedSrv.Close()

	eng, err := newEngine(embedSrv.URL, "mock-embed")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, eng)
	root := t.TempDir()
	if err := s.bind(Binding{Root: root, Project: "Verblore", Aliases: "个人记忆库", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Project: "Verblore",
		Title:   "记忆库基础",
		Topic:   "存储架构",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "单文件记忆库使用 SQLite。",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Project: "LifeLedger",
		Title:   "账本基础",
		Topic:   "记账分类",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "餐饮账单自动归入生活支出。",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		n, err := s.embedBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}

	// 1. Mention match in title -> Verblore.
	if _, err := s.capture(Capture{Title: "Verblore 备份周期", Text: "每天定时备份一次。"}); err != nil {
		t.Fatal(err)
	}
	// 2. Ambiguous mention of two projects -> stays 未分类.
	if _, err := s.capture(Capture{Title: "Verblore 和 LifeLedger 架构对比", Text: "两者都用 Go。"}); err != nil {
		t.Fatal(err)
	}
	// 3. No mention, but high-margin semantic match to Verblore -> Verblore.
	if _, err := s.capture(Capture{Title: "本地持久化思考", Text: "为什么单文件记忆方案比独立数据库更容易备份？"}); err != nil {
		t.Fatal(err)
	}
	// 4. Ambiguous semantic tie -> stays 未分类.
	if _, err := s.capture(Capture{Title: "混合讨论", Text: "这是一段折中混合语义的随手笔记。"}); err != nil {
		t.Fatal(err)
	}
	// 5. Unrelated chat -> stays 未分类.
	if _, err := s.capture(Capture{Title: "周末安排", Text: "明天下午去公园散步。"}); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"Verblore 备份周期":               "Verblore",
		"Verblore 和 LifeLedger 架构对比": "未分类",
		"本地持久化思考":                   "Verblore",
		"混合讨论":                      "未分类",
		"周末安排":                      "未分类",
	}
	for title, expected := range want {
		var got string
		if err := s.db.QueryRow("SELECT project FROM memories WHERE title=?", title).Scan(&got); err != nil || got != expected {
			t.Fatalf("title=%q project=%q want %q err=%v", title, got, expected, err)
		}
	}

	// 6. Batch import without explicit project infers by mention.
	chatJSON := `[{"id":"chat-auto-1","title":"个人记忆库讨论","create_time":1700000000,"current_node":"n2","mapping":{"n1":{"message":{"author":{"role":"user"},"content":{"content_type":"text","parts":["聊聊个人记忆库的备份策略"]}}},"n2":{"parent":"n1","message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["建议内置每日明文快照"]}}}}}]`
	if _, err := s.importChats(t.Context(), bytes.NewReader([]byte(chatJSON)), int64(len(chatJSON)), "", "研究"); err != nil {
		t.Fatal(err)
	}
	var batchProj string
	if err := s.db.QueryRow("SELECT project FROM memories WHERE title=?", "个人记忆库讨论").Scan(&batchProj); err != nil || batchProj != "Verblore" {
		t.Fatalf("batch import inferred=%q want Verblore err=%v", batchProj, err)
	}
}

func TestRecallAutoProjectRouting(t *testing.T) {
	s := testStore(t, nil)
	appRoot := t.TempDir()
	if err := s.bind(Binding{Root: appRoot, Project: "AppA", Recall: true, Capture: true, Extract: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Project: "AppA",
		Title:   "本地端口",
		Topic:   "本地端口",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "AppA 默认监听 8080 端口。",
	}); err != nil {
		t.Fatal(err)
	}
	// Web chats stored under a different project name and under 未分类.
	if _, err := s.capture(Capture{
		Source:  "ChatGPT",
		Project: "WebCloud",
		Title:   "云端内存预算",
		Topic:   "云端部署内存预算",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "云端部署内存预算控制在 150 MiB 以内。",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:  "ChatGPT",
		Project: "未分类",
		Title:   "备用域名",
		Topic:   "备用域名配置",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "备用域名配置使用 mem.example.net。",
	}); err != nil {
		t.Fatal(err)
	}
	// Competing multi-project topic to verify collision suppression.
	if _, err := s.capture(Capture{
		Project: "WebCloud",
		Title:   "数据库选型A",
		Topic:   "数据库选型",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "WebCloud 数据库选型为 SQLite。",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Project: "WebOther",
		Title:   "数据库选型B",
		Topic:   "数据库选型",
		Type:    "decision",
		Status:  "confirmed",
		Text:    "WebOther 数据库选型为 Postgres。",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Explicit mention of WebCloud routes even when AutoRouteProject is off.
	hookMention, err := s.hookContext(t.Context(), localBase, HookRequest{
		Root:    appRoot,
		Client:  "Codex",
		Session: "route-explicit",
		Event:   "UserPromptSubmit",
		Query:   "之前 WebCloud 的云端部署内存预算怎么定的？",
	})
	if err != nil || !strings.Contains(hookMention.Context, "[WebCloud]") || !strings.Contains(hookMention.Context, "150 MiB") {
		t.Fatalf("expected explicit cross-project route with label, got %+v err=%v", hookMention, err)
	}

	// 2. Uncategorized ("未分类") web clip is recalled as fallback with [未分类] label.
	hookUncat, err := s.hookContext(t.Context(), localBase, HookRequest{
		Root:    appRoot,
		Client:  "Codex",
		Session: "route-uncat",
		Event:   "UserPromptSubmit",
		Query:   "之前的备用域名配置是什么？",
	})
	if err != nil || !strings.Contains(hookUncat.Context, "[未分类]") || !strings.Contains(hookUncat.Context, "mem.example.net") {
		t.Fatalf("expected uncategorized fallback with label, got %+v err=%v", hookUncat, err)
	}

	// 3. Without AutoRouteProject, implicit cross-project query stays isolated.
	cfgOff := s.cfg.active.Load().Settings
	cfgOff.AutoRouteProject = false
	if err := s.apply(cfgOff, true); err != nil {
		t.Fatal(err)
	}
	isolated, err := s.evidence(t.Context(), localBase, SearchInput{
		Mode:      "auto",
		Workspace: appRoot,
		Query:     "之前的云端部署内存预算是什么？",
	})
	if err != nil || len(isolated.Matches) != 0 {
		t.Fatalf("expected isolation when AutoRouteProject=false, got %+v err=%v", isolated, err)
	}

	// 4. Enable AutoRouteProject: unique cross-project match auto-routes and labels [WebCloud].
	cfg := s.cfg.active.Load().Settings
	cfg.AutoRouteProject = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	routed, err := s.evidence(t.Context(), localBase, SearchInput{
		Mode:      "auto",
		Workspace: appRoot,
		Query:     "之前的云端部署内存预算是什么？",
	})
	if err != nil || len(routed.Matches) == 0 || routed.Matches[0].Project != "WebCloud" || routed.Project != "WebCloud" {
		t.Fatalf("expected AutoRouteProject hit from WebCloud, got %+v err=%v", routed, err)
	}
	hookAuto, err := s.hookContext(t.Context(), localBase, HookRequest{
		Root:    appRoot,
		Client:  "Codex",
		Session: "route-auto",
		Event:   "UserPromptSubmit",
		Query:   "之前的云端部署内存预算是什么？",
	})
	if err != nil || !strings.Contains(hookAuto.Context, "[WebCloud]") {
		t.Fatalf("expected hook AutoRouteProject label [WebCloud], got %+v err=%v", hookAuto, err)
	}

	// 5. Competing multi-project literal topic must NOT guess even with AutoRouteProject=true.
	collide, err := s.evidence(t.Context(), localBase, SearchInput{
		Mode:      "auto",
		Workspace: appRoot,
		Query:     "之前的数据库选型是什么？",
	})
	if err != nil || len(collide.Matches) != 0 {
		t.Fatalf("expected multi-project collision suppressed, got %+v err=%v", collide, err)
	}

	// 6. Disabling recall on current workspace still suppresses everything.
	w, ok := s.bindingFor(appRoot)
	if !ok {
		t.Fatal("binding missing")
	}
	w.Recall = false
	if err := s.updateBinding(w); err != nil {
		t.Fatal(err)
	}
	disabled, err := s.evidence(t.Context(), localBase, SearchInput{
		Mode:      "auto",
		Workspace: appRoot,
		Query:     "之前的云端部署内存预算是什么？",
	})
	if err != nil || len(disabled.Matches) != 0 {
		t.Fatalf("expected disabled workspace to suppress auto recall, got %+v err=%v", disabled, err)
	}
}

func TestIngestAutoEnqueueAndBackfill(t *testing.T) {
	s := testStore(t, nil)
	countJobs := func(project string) int {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM knowledge_jobs j JOIN memories m ON m.id=j.memory WHERE m.project=?`, project).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. AutoConsolidate=false: historical import & capture stay out of knowledge_jobs.
	histJSON := `[{"id":"ivk-hist-1","title":"ivk 旧讨论","create_time":1700000001,"current_node":"n2","mapping":{"n1":{"message":{"author":{"role":"user"},"content":{"content_type":"text","parts":["ivk 第一版采用单机模式"]}}},"n2":{"parent":"n1","message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["好的，记录单机模式"]}}}}}]`
	if _, err := s.importChats(t.Context(), bytes.NewReader([]byte(histJSON)), int64(len(histJSON)), "ivk", "开发"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{Project: "ivk", Title: "ivk 手动摘录", Text: "我决定 ivk 使用固定协议头。"}); err != nil {
		t.Fatal(err)
	}
	if n := countJobs("ivk"); n != 0 {
		t.Fatalf("expected 0 jobs when AutoConsolidate=false, got %d", n)
	}

	// 2. Enable AutoConsolidate with local summary model (no real network needed for queueing).
	cfg := s.cfg.active.Load().Settings
	cfg.AutoConsolidate = true
	cfg.Summary = Provider{Mode: "local", Base: "http://127.0.0.1:11434", Model: "qwen3:4b"}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	// Backfill historical ivk records via HTTP API.
	h := s.handler(localBase)
	req := httptest.NewRequest(http.MethodPost, localBase+"/api/maintenance/extract", strings.NewReader(`{"project":"ivk"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", localBase)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("backfill HTTP %d: %s", w.Code, w.Body.String())
	}
	var rep ExtractBackfillReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil || rep.Queued != 2 {
		t.Fatalf("expected 2 backfilled ivk jobs, got %+v err=%v", rep, err)
	}
	if n := countJobs("ivk"); n != 2 {
		t.Fatalf("expected 2 queued ivk jobs, got %d", n)
	}
	// Repeating backfill skips already-queued items.
	rep2, err := s.enqueueBackfill("ivk", false)
	if err != nil || rep2.Queued != 0 || rep2.Skipped != 2 {
		t.Fatalf("repeat backfill=%+v err=%v", rep2, err)
	}

	// 3. New batch import and new single capture auto-enqueue when AutoConsolidate=true.
	newJSON := `[{"id":"ivk-new-1","title":"ivk 新导入","create_time":1700000005,"current_node":"n2","mapping":{"n1":{"message":{"author":{"role":"user"},"content":{"content_type":"text","parts":["ivk 日志保留 30 天"]}}},"n2":{"parent":"n1","message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["已记录"]}}}}}]`
	if _, err := s.importChats(t.Context(), bytes.NewReader([]byte(newJSON)), int64(len(newJSON)), "ivk", "研究"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{Project: "ivk", Title: "ivk 网页摘录", Text: "ivk 告警阈值定为 5 分钟。"}); err != nil {
		t.Fatal(err)
	}
	// Explicit insight save (Type != "") must not enqueue a redundant job.
	if _, err := s.capture(Capture{Project: "ivk", Title: "显式决定", Topic: "显式主题", Type: "decision", Status: "confirmed", Text: "已经手动确认。"}); err != nil {
		t.Fatal(err)
	}
	if n := countJobs("ivk"); n != 4 {
		t.Fatalf("expected 4 ivk jobs (2 backfilled + 1 new import + 1 new clip), got %d", n)
	}

	// 4. Respect bindings.extract=false opt-out.
	optOutRoot := t.TempDir()
	if err := s.bind(Binding{Root: optOutRoot, Project: "MutedProj", Recall: true, Capture: true, Extract: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{Project: "MutedProj", Title: "静默记录", Text: "不要自动提炼这条。"}); err != nil {
		t.Fatal(err)
	}
	if n := countJobs("MutedProj"); n != 0 {
		t.Fatalf("expected 0 jobs for extract=false project, got %d", n)
	}

	// 5. Verify modelConsolidations extracts knowledge from Role="excerpt" while blocking decision from non-user roles.
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"content": `{"items":[` +
						`{"action":"add","seq":0,"type":"knowledge","topic":"协议版本","statement":"项目采用 v2 协议"},` +
						`{"action":"add","seq":1,"type":"decision","topic":"助手建议","statement":"助手建议改用 v3"}` +
						`]}`,
				},
			}},
		})
	}))
	defer chatSrv.Close()
	cfg.Summary = Provider{Mode: "external", ExternalBase: chatSrv.URL, ExternalModel: "mock-chat", InputRate: 1, OutputRate: 1}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	items, err := s.modelConsolidations(t.Context(), Memory{
		Meta: Meta{ID: "m_excerpt_test", Project: "ivk", Title: "摘录测试"},
		Messages: []Message{
			{Role: "excerpt", Text: "项目采用 v2 协议"},
			{Role: "assistant", Text: "助手建议改用 v3"},
		},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Input.Topic != "协议版本" || items[0].Input.Type != "knowledge" {
		t.Fatalf("expected only excerpt knowledge accepted and assistant decision blocked, got %+v", items)
	}
}
