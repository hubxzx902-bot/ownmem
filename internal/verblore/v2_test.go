package verblore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchemaV5ToV6Migration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Create a genuine v5 database by running v0..v5 init without v6.
	if _, err = db.Exec(schema + knowledgeSchema + workspaceSchema); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("BEGIN; ALTER TABLE memories ADD COLUMN file TEXT NOT NULL DEFAULT ''; PRAGMA user_version = 2; COMMIT;"); err != nil {
		t.Fatal(err)
	}
	if err = initVersions(db); err != nil {
		t.Fatal(err)
	}
	if err = initIndex(db); err != nil {
		t.Fatal(err)
	}
	if err = initTimeline(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO memories(id,title,source,project,kind,tags,at,saved,url,file,count,body,digest,revision,fingerprint,first_saved,source_updated,time_source,channel,writer)
 VALUES('m_old','旧标题','Codex','Verblore','开发','[]','2026-01-01','2026-01-01T00:00:00Z','','',1,'[{"role":"user","text":"保留旧数据"}]','d1',1,'fp1','2026-01-01T00:00:00Z','','source','manual','')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO insights(id,memory,kind,topic,statement,status,locked,start_seq,end_seq,anchor,valid,origin,saved,scope)
 VALUES('k_old','m_old','decision','数据策略','保留旧数据','confirmed',0,0,0,'a1',1,'manual','2026-01-01T00:00:00Z','project')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := openStore(path, nil)
	if err != nil {
		t.Fatal("v5->v6 upgrade failed:", err)
	}
	defer s.db.Close()
	var ver int
	if err = s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != 16 {
		t.Fatalf("user_version=%d err=%v", ver, err)
	}
	var oldSpace string
	if err = s.db.QueryRow("SELECT space FROM memories WHERE id='m_old'").Scan(&oldSpace); err != nil || oldSpace != "" {
		t.Fatalf("expected legacy space to remain unassigned, got %q err=%v", oldSpace, err)
	}
	for _, tbl := range []string{"project_spaces", "decision_reviews", "media_jobs", "resume_intents"} {
		var name string
		if err = s.db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", tbl).Scan(&name); err != nil || name != tbl {
			t.Fatalf("table %s missing after migration: %v", tbl, err)
		}
	}
	var previewCol string
	if err = s.db.QueryRow("SELECT preview FROM memories WHERE id='m_old'").Scan(&previewCol); err != nil {
		t.Fatalf("v13 preview column missing: %v", err)
	}
	var entitiesDigest string
	if err = s.db.QueryRow("SELECT entities_digest FROM memories WHERE id='m_old'").Scan(&entitiesDigest); err != nil || entitiesDigest != "" {
		t.Fatalf("entities_digest=%q err=%v", entitiesDigest, err)
	}
	if _, err = s.db.Exec("INSERT INTO knowledge_jobs(memory,digest,mode,claimed_by,claimed_until) VALUES('m_old','d1','entities','mac','')"); err != nil {
		t.Fatalf("knowledge_jobs v12 columns missing: %v", err)
	}
	_, _ = s.db.Exec("DELETE FROM knowledge_jobs WHERE memory='m_old'")
	var wsCount int
	if err = s.db.QueryRow("SELECT count(*) FROM worker_state WHERE id=1").Scan(&wsCount); err != nil || wsCount != 1 {
		t.Fatalf("worker_state row missing: count=%d err=%v", wsCount, err)
	}
	var mfTable string
	if err = s.db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='memory_files'").Scan(&mfTable); err != nil || mfTable != "memory_files" {
		t.Fatalf("memory_files table missing: %q err=%v", mfTable, err)
	}
	var tier, vkey, verified string
	if err = s.db.QueryRow("SELECT tier FROM memories WHERE id='m_old'").Scan(&tier); err != nil || tier != "hot" {
		t.Fatalf("tier=%q err=%v", tier, err)
	}
	if err = s.db.QueryRow("SELECT vector_key,last_verified_at FROM insights WHERE id='k_old'").Scan(&vkey, &verified); err != nil || vkey == "" || verified == "" {
		t.Fatalf("vkey=%q verified=%q err=%v", vkey, verified, err)
	}
	snap := filepath.Join(t.TempDir(), "v6-backup.sqlite")
	if err = s.backup(snap); err != nil {
		t.Fatal(err)
	}
	restored, err := openStore(snap, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.db.Close()
	m, err := readMemory(restored.db, "m_old")
	if err != nil || m.Tier != "hot" || m.Title != "旧标题" {
		t.Fatalf("restored=%+v err=%v", m, err)
	}
}

func TestRemoteWorkspaceBindingAndPublicHTTPS(t *testing.T) {
	s := testStore(t, nil)
	remotePath := "/Users/alice/projects/apollo"
	if err := s.bindWorkspaceMode(Binding{Root: remotePath, Project: "Apollo", Recall: true, Capture: true, Extract: true}, false, false); err == nil {
		t.Fatal("local bind accepted non-existent path")
	}
	if err := s.bindWorkspaceMode(Binding{Root: "/Users/alice", Project: "Home", Recall: true}, false, true); err == nil {
		t.Fatal("remote bind accepted home directory")
	}
	if err := s.bindWorkspaceMode(Binding{Root: remotePath, Project: "Apollo", Recall: true, Capture: true, Extract: true}, false, true); err != nil {
		t.Fatal("remote bind failed:", err)
	}
	b, ok := s.bindingFor("/Users/alice/projects/apollo/backend")
	if !ok || b.Project != "Apollo" {
		t.Fatalf("binding=%+v ok=%v", b, ok)
	}
	inferred, bound := s.writeBinding("/Users/alice/projects/mars-app")
	if bound || inferred.Project != "mars-app" {
		t.Fatalf("inferred=%+v bound=%v", inferred, bound)
	}
	homeFallback, _ := s.writeBinding("/Users/alice")
	if homeFallback.Project != defaultProject {
		t.Fatalf("expected fallback for home dir, got %+v", homeFallback)
	}

	// Verify -public-url HTTPS Host/Origin/OAuth behavior without loosening local defaults.
	auth, err := openAccess(s.cfg.dir)
	if err != nil {
		t.Fatal(err)
	}
	if auth.setPublicURL("http://mem.example.com") == nil {
		t.Fatal("accepted non-https public URL")
	}
	if err = auth.setPublicURL("https://mem.example.com"); err != nil {
		t.Fatal(err)
	}
	handler := s.serverHandler("https://mem.example.com", auth)
	req := httptest.NewRequest("GET", "https://mem.example.com/.well-known/oauth-authorization-server", nil)
	req.Host = "mem.example.com"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"issuer":"https://mem.example.com"`) {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	bad := httptest.NewRequest("GET", "http://evil.example/.well-known/oauth-authorization-server", nil)
	bad.Host = "evil.example"
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, bad)
	if w2.Code != 403 {
		t.Fatalf("expected 403 for untrusted host, got %d", w2.Code)
	}
	// Remote HTTPS OAuth callback allowed ONLY in public-url mode.
	if !validRedirectURI("https://chatgpt.com/connector_platform_oauth_redirect", true) {
		t.Fatal("rejected valid HTTPS redirect in public mode")
	}
	if validRedirectURI("https://chatgpt.com/connector_platform_oauth_redirect", false) {
		t.Fatal("accepted remote HTTPS redirect in local loopback mode")
	}
}

func TestExternalRerankerAndBudget(t *testing.T) {
	var calls atomic.Int32
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" || r.Header.Get("Authorization") != "Bearer ext-rerank-secret" {
			w.WriteHeader(401)
			return
		}
		calls.Add(1)
		var in struct {
			Model     string   `json:"model"`
			Query     string   `json:"query"`
			Documents []string `json:"documents"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		results := make([]map[string]any, len(in.Documents))
		for i, doc := range in.Documents {
			score := 0.2
			if strings.Contains(doc, "北京") || strings.Contains(doc, "第 14 路") {
				score = 0.96
			}
			results[i] = map[string]any{"index": i, "relevance_score": score}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"results": results,
			"usage":   map[string]int{"prompt_tokens": 50},
		})
	}))
	defer ext.Close()

	s := rankFixture(t, 15)
	cfg := s.cfg.active.Load().Settings
	cfg.Reranker = RerankSettings{
		Mode:          "external",
		ExternalBase:  ext.URL + "/v1",
		ExternalModel: "Qwen/Qwen3-Reranker-0.6B",
		Key:           "ext-rerank-secret",
		InputRate:     1.0,
		TimeoutMS:     3000,
	}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	if err := s.testReranker(t.Context(), s.cfg.active.Load().ranker); err != nil {
		t.Fatal("external reranker probe failed:", err)
	}
	got := query(t, s, Filter{Q: fuzzy, Project: "Verblore"})
	if got.Rerank != "applied" || !strings.Contains(got.Hits[0].Preview, "第 14 路") {
		t.Fatalf("rerank=%q top=%q", got.Rerank, got.Hits[0].Preview)
	}
	// Secret must never leak from /api/settings.
	h := s.handler("http://localhost")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/settings", nil))
	if strings.Contains(w.Body.String(), "ext-rerank-secret") || !strings.Contains(w.Body.String(), `"mode":"external"`) {
		t.Fatalf("settings leaked or missing mode: %s", w.Body.String())
	}
	// Zero budget stops external rerank cleanly and falls back.
	zero := masked(s.cfg.active.Load().Settings)
	zero.Monthly = 0
	if err := s.apply(zero, true); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	fb := query(t, s, Filter{Q: fuzzy, Project: "Verblore"})
	if fb.Rerank != "budget" || calls.Load() != before {
		t.Fatalf("expected budget fallback without calling API, rerank=%q calls=%d->%d", fb.Rerank, before, calls.Load())
	}
}

func TestAutonomousConsolidationAndRevert(t *testing.T) {
	var stage atomic.Int32
	var seenExisting atomic.Bool
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role, Content string
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) >= 2 && strings.Contains(body.Messages[1].Content, "项目已有记忆") {
			seenExisting.Store(true)
		}
		var reply string
		switch stage.Load() {
		case 1:
			reply = `{"items":[{"action":"add","seq":0,"type":"decision","topic":"云端数据库","statement":"采用 SQLite 单库部署","reason":"首次定案"}]}`
		case 2:
			reply = `{"items":[{"action":"reinforce","seq":0,"type":"decision","topic":"云端数据库","statement":"采用 SQLite 单库部署","reason":"再次印证"}]}`
		case 3:
			reply = `{"items":[{"action":"supersede","seq":0,"type":"decision","topic":"云端数据库","statement":"改为 PostgreSQL 托管部署","reason":"用户明确切换"}]}`
		case 4:
			reply = `{"items":[{"action":"supersede","seq":0,"type":"decision","topic":"云端数据库","statement":"切回内存数据库","reason":"尝试覆盖已锁定项"}]}`
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": reply}}},
			"usage":   map[string]int{"prompt_tokens": 120, "completion_tokens": 40},
		})
	}))
	defer llm.Close()

	s := testStore(t, nil)
	w := workspace(t, s)
	cfg := s.cfg.active.Load().Settings
	cfg.Summary = Provider{Mode: "external", ExternalBase: llm.URL + "/v1", ExternalModel: "mini", Key: "test-key", InputRate: 1, OutputRate: 2}
	cfg.AutoConsolidate = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	enqueueUser := func(id, text string) {
		t.Helper()
		m := Memory{Meta: Meta{ID: id, Title: text, Project: w.Project, Source: "Codex", Kind: "开发"}, Messages: []Message{{Role: "user", Text: text}}, revision: float64(time.Now().UnixNano())}
		if err := s.transact(func(tx *sql.Tx) error {
			if err := saveMemory(tx, &m, &Change{}); err != nil {
				return err
			}
			return queueKnowledge(tx, m.ID)
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.workKnowledge(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	// Stage 1: ADD -> inferred insight immediately live in Hook & auto-recall.
	stage.Store(1)
	enqueueUser("x_c1", "云端数据库采用 SQLite 单库部署")
	fs, _ := s.visibleInsights("x_c1")
	if len(fs) != 1 || fs[0].Status != "inferred" || fs[0].SupportCount != 1 {
		t.Fatalf("stage1=%+v", fs)
	}
	firstID := fs[0].ID
	hookOut, err := s.hookContext(t.Context(), localBase, HookRequest{Root: w.Root, Client: "Codex", Session: "s-auto-1", Event: "UserPromptSubmit", Query: "之前的云端数据库怎么定"})
	if err != nil || !strings.Contains(hookOut.Context, "[自动整理]") || !strings.Contains(hookOut.Context, "SQLite") {
		t.Fatalf("inferred insight not recalled in hook: %+v err=%v", hookOut, err)
	}

	// Stage 2: REINFORCE from 2nd independent conversation -> auto-promotes to confirmed!
	stage.Store(2)
	enqueueUser("x_c2", "确认继续用 SQLite 单库部署云端数据库")
	if !seenExisting.Load() {
		t.Fatal("consolidation prompt did not include existing project insights")
	}
	fs, _ = s.visibleInsights("x_c1")
	if len(fs) != 1 || fs[0].Status != "confirmed" || fs[0].SupportCount != 2 || fs[0].Origin != "auto_confirmed" {
		t.Fatalf("stage2 expected auto-promotion to confirmed, got %+v", fs)
	}

	// Stage 3: SUPERSEDE unlocked confirmed insight -> replaces + audit event + 1-click revert!
	stage.Store(3)
	enqueueUser("x_c3", "云端数据库改为 PostgreSQL 托管部署")
	oldRows, _ := s.visibleInsights("x_c1")
	newRows, _ := s.visibleInsights("x_c3")
	if len(oldRows) != 1 || oldRows[0].Status != "superseded" || len(newRows) != 1 || newRows[0].Status != "inferred" || newRows[0].Supersedes != firstID {
		t.Fatalf("stage3 old=%+v new=%+v", oldRows, newRows)
	}
	events, err := s.recentInsightEvents(10)
	if err != nil || len(events) < 3 || events[0].Action != "auto_supersede" {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	// 1-click revert restores old insight back to confirmed and rejects the new one!
	if err = s.revertInsightEvent(events[0].ID); err != nil {
		t.Fatal("revert failed:", err)
	}
	oldRows, _ = s.visibleInsights("x_c1")
	newRows, _ = s.visibleInsights("x_c3")
	if len(oldRows) != 1 || oldRows[0].Status != "confirmed" || len(newRows) != 0 {
		t.Fatalf("after revert old=%+v new=%+v", oldRows, newRows)
	}

	// Stage 4: Lock old insight -> auto-supersede MUST NOT overwrite, creates candidate conflict!
	if err = s.review(firstID, Review{Action: "lock"}); err != nil {
		t.Fatal(err)
	}
	stage.Store(4)
	enqueueUser("x_c4", "云端数据库切回内存数据库")
	oldRows, _ = s.visibleInsights("x_c1")
	conflictRows, _ := s.visibleInsights("x_c4")
	if len(oldRows) != 1 || !oldRows[0].Locked || oldRows[0].Status != "confirmed" {
		t.Fatalf("locked insight mutated: %+v", oldRows)
	}
	if len(conflictRows) != 1 || conflictRows[0].Status != "candidate" || conflictRows[0].AutoAction != "conflict" {
		t.Fatalf("expected conflict candidate, got %+v", conflictRows)
	}
}

func TestSemanticInsightRecallAndAntiFalsePositiveGuard(t *testing.T) {
	// Deterministic semantic mock: maps conceptual clusters to distinct unit vectors
	// so paraphrases and contrastive near-misses both get high cosine similarity,
	// testing BOTH Int8 vector recall AND semanticInsightGuard's veto precision.
	embed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		vecs := make([][]float32, len(in.Input))
		for i, text := range in.Input {
			switch {
			case strings.Contains(text, "图片") || strings.Contains(text, "一张图") || strings.Contains(text, "视频"):
				vecs[i] = []float32{0.98, 0.19, 0, 0}
			case strings.Contains(text, "西区") || strings.Contains(text, "西边") || strings.Contains(text, "东区"):
				vecs[i] = []float32{0, 0.98, 0.19, 0}
			case strings.Contains(text, "重试") || strings.Contains(text, "没跑通"):
				vecs[i] = []float32{0, 0, 0.98, 0.19}
			default:
				vecs[i] = []float32{0.1, 0.1, 0.1, 0.98}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
	}))
	defer embed.Close()

	// Quantization fidelity check.
	orig := []float32{0.12, -0.09, 0.15, -0.11}
	normed, _ := normalize([][]float32{append([]float32(nil), orig...)})
	qv := quantizeFloat32(normed[0])
	exact := cosine(normed[0], floats(normed[0]))
	approx := dotQuantized(normed[0], qv)
	if math.Abs(exact-approx) > 0.005 {
		t.Fatalf("quantization error too large: exact=%f approx=%f", exact, approx)
	}

	eng, err := newEngine(embed.URL, "mock-embed")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, eng)
	w := workspace(t, s)
	for topic, text := range map[string]string{
		"图片上传大小上限": "单张图片最多上传 15 MB。",
		"西区配送费":    "西区配送费用每单九元。",
		"任务失败重试次数": "任务失败后最多重试三次。",
	} {
		if _, err := s.capture(Capture{Project: w.Project, Title: topic, Topic: topic, Text: text, Type: "decision", Status: "confirmed"}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		n, err := s.embedBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}

	// Colloquial paraphrases MUST succeed in both auto-recall and Hook!
	for _, tc := range []struct {
		q, want string
	}{
		{"上次说一张图最大能传多大的文件？", "15 MB"},
		{"之前送到西边每单运费收多少？", "九元"},
		{"按我们之前的约定，任务没跑通能再试几回？", "三次"},
	} {
		r := recallFor(t, s, w.Project, tc.q, "auto")
		if len(r.Matches) != 1 || !strings.Contains(r.Matches[0].Passage, tc.want) || r.Matches[0].Match != "semantic_structured" {
			t.Fatalf("paraphrase missed: q=%q got=%+v", tc.q, r)
		}
		h, err := s.hookContext(t.Context(), localBase, HookRequest{Root: w.Root, Client: "Codex", Session: "sem-" + digest(tc.q)[:8], Event: "UserPromptSubmit", Query: tc.q})
		if err != nil || !strings.Contains(h.Context, tc.want) {
			t.Fatalf("hook paraphrase missed: q=%q got=%+v err=%v", tc.q, h, err)
		}
	}

	// Contrastive near-misses & unsupported facets MUST abstain!
	for _, neg := range []string{
		"之前的视频上传大小上限是多少？",
		"之前定的东区配送费是多少？",
		"以前定的任务失败重试间隔是多少？",
	} {
		r := recallFor(t, s, w.Project, neg, "auto")
		if len(r.Matches) > 0 {
			t.Fatalf("contrastive false positive for %q: %+v", neg, r.Matches)
		}
	}
}

func TestLifecycleCompactionColdTierAndBriefs(t *testing.T) {
	s := testStore(t, nil)
	oldDate := time.Now().UTC().AddDate(0, 0, -100).Format(time.RFC3339Nano)
	// Insert one low-signal old memory (should become cold) and one insight-backed old memory (stays hot).
	coldID := addExample(t, s, Capture{Project: "Verblore", Title: "临时问句", Text: "临时查个小报错"})
	hotID := addExample(t, s, Capture{Project: "Verblore", Title: "架构定案", Topic: "存储引擎", Text: "采用纯 Go SQLite", Type: "decision", Status: "confirmed"})
	goalID := addExample(t, s, Capture{Project: "Verblore", Title: "旧目标", Topic: "上线计划", Text: "年底前完成灰度", Type: "goal", Status: "confirmed"})
	_, _ = s.db.Exec("UPDATE memories SET at=?,saved=? WHERE id IN (?,?,?)", oldDate, oldDate, coldID, hotID, goalID)
	_, _ = s.db.Exec("UPDATE insights SET saved=?,last_verified_at=? WHERE memory=?", oldDate, oldDate, goalID)

	// Add two near-duplicate inferred insights to verify deduplication.
	m1 := addExample(t, s, Capture{Project: "Verblore", Title: "讨论1", Text: "统一使用 JSON 日志格式"})
	m2 := addExample(t, s, Capture{Project: "Verblore", Title: "讨论2", Text: "统一使用 JSON 日志格式方便排查"})
	_, _ = s.addInsight(m1, InsightInput{Type: "knowledge", Topic: "日志格式", Statement: "后端服务统一输出 JSON 日志格式", Status: "inferred"}, "auto")
	_, _ = s.addInsight(m2, InsightInput{Type: "knowledge", Topic: "日志格式", Statement: "后端服务统一输出 JSON 日志格式便于检索", Status: "inferred"}, "auto")

	rep, err := s.compact(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rep.ColdDemoted != 1 || rep.StaleMarked != 1 || rep.Deduplicated != 1 || rep.BriefsUpdated != 1 {
		t.Fatalf("unexpected compact report: %+v", rep)
	}
	cm, _ := readMemory(s.db, coldID)
	hm, _ := readMemory(s.db, hotID)
	if cm.Tier != "cold" || hm.Tier != "hot" {
		t.Fatalf("cold=%q hot=%q", cm.Tier, hm.Tier)
	}
	// Accessing a cold memory warms it back to hot!
	s.recordMemoryAccess(coldID)
	cm, _ = readMemory(s.db, coldID)
	if cm.Tier != "hot" || cm.AccessCount != 1 {
		t.Fatalf("expected warmed memory, got %+v", cm)
	}
	ov, err := s.overview(localBase, OverviewInput{Project: "Verblore"})
	if err != nil || !strings.Contains(ov.Brief, "存储引擎") {
		t.Fatalf("expected cached project brief, got %+v err=%v", ov, err)
	}
	health, err := s.memoryHealth(t.Context())
	if err != nil || health.ProjectBriefs != 1 || health.InsightsStale != 1 || health.CompactionRuns != 1 {
		t.Fatalf("health=%+v err=%v", health, err)
	}
}

func TestCrossDeviceSyncAndClaudeCodeScanner(t *testing.T) {
	s := testStore(t, nil)
	if err := s.bindWorkspaceMode(Binding{Root: "/Users/dev/work/nova", Project: "Nova", Capture: true, Recall: true, Extract: true}, false, true); err != nil {
		t.Fatal(err)
	}
	req := SyncSessionRequest{
		Device:    "macbook-pro",
		BatchKey:  "batch-001",
		Client:    "Claude",
		SessionID: "claude-session-123456",
		Workspace: "/Users/dev/work/nova/api",
		Messages: []Message{
			{Role: "user", Text: "我决定接口限流使用令牌桶", At: "2026-12-15T10:00:00Z"},
			{Role: "user", Text: "api_key=sk-secret-must-not-be-saved", At: "2026-12-15T10:00:01Z"},
			{Role: "assistant", Text: "已按令牌桶方案实现", At: "2026-12-15T10:00:05Z"},
		},
	}
	r1, err := s.syncSession(t.Context(), req)
	if err != nil || r1.Added != 1 || r1.Project != "Nova" || r1.Turns != 2 {
		t.Fatalf("r1=%+v err=%v", r1, err)
	}
	// Duplicate batch_key is idempotent.
	r2, err := s.syncSession(t.Context(), req)
	if err != nil || !r2.Duplicate || r2.ID != r1.ID {
		t.Fatalf("r2=%+v err=%v", r2, err)
	}
	// Incremental append adds only new turns.
	req.BatchKey = "batch-002"
	req.Messages = append(req.Messages, Message{Role: "user", Text: "补充：单用户每秒 20 次", At: "2026-12-15T10:01:00Z"})
	r3, err := s.syncSession(t.Context(), req)
	if err != nil || r3.Updated != 1 || r3.Turns != 3 {
		t.Fatalf("r3=%+v err=%v", r3, err)
	}
	// Delete tombstone prevents resurrection on subsequent sync.
	if err = s.remove(r1.ID); err != nil {
		t.Fatal(err)
	}
	req.BatchKey = "batch-003"
	r4, err := s.syncSession(t.Context(), req)
	if err != nil || !r4.Removed {
		t.Fatalf("tombstone violated: r4=%+v err=%v", r4, err)
	}

	// Verify Claude Code JSONL scanner + syncOnce against HTTP server.
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude", "projects", "demo")
	if err = os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(claudeDir, "claude-sync-999999.jsonl")
	raw := `{"type":"user","sessionId":"claude-sync-999999","cwd":"/Users/dev/work/nova","timestamp":"2026-12-15T11:00:00Z","message":{"role":"user","content":"开始规划跨设备同步"}}
{"type":"assistant","sessionId":"claude-sync-999999","cwd":"/Users/dev/work/nova","timestamp":"2026-12-15T11:00:05Z","message":{"role":"assistant","content":[{"type":"thinking","text":"SECRET"},{"type":"text","text":"建议使用幂等批次接口"}]}}
`
	if err = os.WriteFile(transcript, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-5 * time.Second)
	_ = os.Chtimes(transcript, past, past)

	srv := httptest.NewServer(s.handler(localBase))
	defer srv.Close()
	t.Setenv("VERBLORE_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))
	statePath := filepath.Join(t.TempDir(), "sync-state.json")

	pushed, _, failed, err := syncOnce(t.Context(), home, srv.URL, "codex", statePath, 0)
	if err != nil || pushed != 1 || failed != 0 {
		t.Fatalf("syncOnce pushed=%d failed=%d err=%v", pushed, failed, err)
	}
	// Second run skips unchanged file cleanly.
	pushed2, skipped2, failed2, err := syncOnce(t.Context(), home, srv.URL, "codex", statePath, 0)
	if err != nil || pushed2 != 0 || skipped2 != 1 || failed2 != 0 {
		t.Fatalf("second syncOnce pushed=%d skipped=%d failed=%d err=%v", pushed2, skipped2, failed2, err)
	}
	if query(t, s, Filter{Q: "幂等批次接口", Project: "Nova"}).Total != 1 || query(t, s, Filter{Q: "SECRET"}).Total != 0 {
		t.Fatal("claude transcript sync mismatch or thinking leaked")
	}
	// Verify /api/clip/search works for Chrome extension recall.
	keyRaw, _ := os.ReadFile(filepath.Join(s.cfg.dir, "auth", "settings.json"))
	var kf keyFile
	_ = json.Unmarshal(keyRaw, &kf)
	searchReq, _ := http.NewRequest("POST", srv.URL+"/api/clip/search", bytes.NewBufferString(`{"query":"幂等批次接口","project":"Nova"}`))
	searchReq.Header.Set("Content-Type", "application/json")
	searchReq.Header.Set("Authorization", "Bearer "+kf.Token)
	resp, err := http.DefaultClient.Do(searchReq)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("clip search failed: resp=%v err=%v", resp, err)
	}
	var evList EvidenceList
	_ = json.NewDecoder(resp.Body).Decode(&evList)
	resp.Body.Close()
	if len(evList.Matches) == 0 || !strings.Contains(evList.Matches[0].Passage, "幂等批次接口") {
		t.Fatalf("unexpected clip search result: %+v", evList)
	}
}

func TestScratchWorkspaceNames(t *testing.T) {
	scratch := []string{
		"new-chat", "new-chat-1", "new-chat-3", "new_chat_2", "newchat",
		"chat", "chat-2", "chats", "tmp", "tmp-01", "temp_3",
		"scratch", "scratch-2", "untitled", "untitled (2)", "draft-1",
		"workspace", "default", "session-9", "conv_4",
	}
	for _, name := range scratch {
		if !isScratchWorkspaceName(name) {
			t.Fatalf("expected %q to be scratch workspace name", name)
		}
		if _, ok := autoBindRoot("/Users/dev/work/" + name); ok {
			t.Fatalf("expected autoBindRoot to skip scratch workspace %q", name)
		}
	}
	real := []string{"finance", "verblore", "chat-engine", "my-workspace", "tmp-tools", "project-1"}
	for _, name := range real {
		if isScratchWorkspaceName(name) {
			t.Fatalf("expected %q NOT to be scratch workspace name", name)
		}
		if root, ok := autoBindRoot("/Users/dev/work/" + name); !ok || root == "" {
			t.Fatalf("expected autoBindRoot to accept real project %q", name)
		}
	}
}

func TestEphemeralAutoArchiveAndRestorePin(t *testing.T) {
	s := testStore(t, nil)

	// Mock external consolidation model returning ephemeral for a stock lookup and keep for a decision.
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		segment := string(raw)
		if _, after, ok := strings.Cut(segment, "本次对话片段"); ok {
			segment = after
		}
		resp := `{"items":[],"retention":"ephemeral","retention_reason":"一次性当日行情查询"}`
		if strings.Contains(segment, "长期定投") {
			resp = `{"items":[{"action":"add","seq":0,"type":"decision","topic":"投资策略","statement":"坚持指数长期定投"}],"retention":"ephemeral","retention_reason":"误标测试"}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": resp}}},
		})
	}))
	defer ai.Close()
	cfg := s.cfg.active.Load().Settings
	cfg.Summary.Mode = "external"
	cfg.Summary.ExternalBase = ai.URL
	cfg.Summary.ExternalModel = "mock-consolidator"
	cfg.Summary.Key = "sk-test"
	cfg.Summary.InputRate = 1.0
	cfg.Summary.OutputRate = 2.0
	cfg.AutoConsolidate = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	oldAt := time.Now().UTC().AddDate(0, 0, -10).Format(time.RFC3339)
	recentAt := time.Now().UTC().Add(-6 * time.Hour).Format(time.RFC3339)

	// 1. Old hook-synced ephemeral market lookup -> should be tagged ephemeral and auto-archived by compact.
	rOld, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "ep-1", Client: "Codex", SessionID: "ep-old-1",
		Project: "finance", Title: "小米今天咋回事", At: oldAt,
		Messages: []Message{
			{Role: "user", Text: "小米今天咋回事", At: oldAt},
			{Role: "assistant", Text: strings.Repeat("今日港股震荡回调，资金面承压。", 40), At: oldAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 2. Recent hook-synced ephemeral lookup (< 3 days) -> tagged ephemeral, stays active during cooldown.
	rRecent, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "ep-2", Client: "Codex", SessionID: "ep-recent-2",
		Project: "finance", Title: "黄金大涨，突破了吗", At: recentAt,
		Messages: []Message{
			{Role: "user", Text: "黄金大涨，突破了吗", At: recentAt},
			{Role: "assistant", Text: "现货黄金今日突破关键阻力位。", At: recentAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 3. Old hook-synced conversation that yields an insight -> forced to retention='keep', never auto-archived.
	rDecision, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "ep-3", Client: "Codex", SessionID: "ep-keep-3",
		Project: "finance", Title: "长期定投原则", At: oldAt,
		Messages: []Message{
			{Role: "user", Text: "我决定以后坚持指数长期定投", At: oldAt},
			{Role: "assistant", Text: "好的，已记录。", At: oldAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 4. Old manual memory even if marked ephemeral -> never auto-archived because channel='manual'.
	manualChange, err := s.capture(Capture{
		Project: "finance", Title: "手动记录行情备注", Text: "手动记一下当天观察", OccurredAt: oldAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE memories SET retention='ephemeral',retention_reason='测试' WHERE id=?", manualChange.ID); err != nil {
		t.Fatal(err)
	}

	// Process all queued consolidation jobs.
	for i := 0; i < 4; i++ {
		if err := s.workKnowledge(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	mOld, _ := readMemory(s.db, rOld.ID)
	mRecent, _ := readMemory(s.db, rRecent.ID)
	mDec, _ := readMemory(s.db, rDecision.ID)
	if mOld.Retention != "ephemeral" || mOld.RetentionReason == "" {
		t.Fatalf("expected old lookup to be ephemeral, got %+v", mOld)
	}
	if mRecent.Retention != "ephemeral" {
		t.Fatalf("expected recent lookup to be ephemeral, got %+v", mRecent)
	}
	if mDec.Retention != "keep" {
		t.Fatalf("expected memory with insights to be forced keep, got %+v", mDec)
	}

	rep, err := s.compact(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rep.AutoArchived != 1 {
		t.Fatalf("expected exactly 1 auto-archived memory, got %+v", rep)
	}
	mOld, _ = readMemory(s.db, rOld.ID)
	mRecent, _ = readMemory(s.db, rRecent.ID)
	mManual, _ := readMemory(s.db, manualChange.ID)
	if !mOld.Archived || !mOld.AutoArchived {
		t.Fatalf("expected old ephemeral memory to be auto-archived, got archived=%v auto=%v", mOld.Archived, mOld.AutoArchived)
	}
	if mRecent.Archived || mManual.Archived {
		t.Fatalf("recent or manual memory should not be auto-archived: recent=%v manual=%v", mRecent.Archived, mManual.Archived)
	}

	// Restore manually -> retention becomes 'pinned' and subsequent compact will never re-archive it.
	unarchive := false
	if err := s.edit(rOld.ID, Edit{Archived: &unarchive}); err != nil {
		t.Fatal(err)
	}
	mOld, _ = readMemory(s.db, rOld.ID)
	if mOld.Archived || mOld.AutoArchived || mOld.Retention != "pinned" {
		t.Fatalf("expected restored memory to be pinned, got %+v", mOld)
	}
	rep2, err := s.compact(t.Context())
	if err != nil || rep2.AutoArchived != 0 {
		t.Fatalf("pinned memory should not be re-archived: rep=%+v err=%v", rep2, err)
	}
}

func TestBatchMemoriesAndPurgeAutoArchived(t *testing.T) {
	s := testStore(t, nil)

	r1, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "b-1", Client: "Codex", SessionID: "batch-1",
		Project: "finance", Title: "噪音一",
		Messages: []Message{{Role: "user", Text: "临时问一句1"}, {Role: "assistant", Text: "回答1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "b-2", Client: "Codex", SessionID: "batch-2",
		Project: "finance", Title: "噪音二",
		Messages: []Message{{Role: "user", Text: "临时问一句2"}, {Role: "assistant", Text: "回答2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r3, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "b-3", Client: "Codex", SessionID: "batch-3",
		Project: "finance", Title: "手动归档保留",
		Messages: []Message{{Role: "user", Text: "需要手动归档"}, {Role: "assistant", Text: "收到"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mark r1 as auto-archived, batch-archive r2 and r3 manually.
	if _, err := s.db.Exec("UPDATE memories SET archived=1,auto_archived=1,retention='ephemeral' WHERE id=?", r1.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.batchMemories(BatchMemoryRequest{Action: "archive", IDs: []string{r2.ID, r3.ID}})
	if err != nil || n != 2 {
		t.Fatalf("batch archive affected=%d err=%v", n, err)
	}
	f, err := s.facets()
	if err != nil || f.Archived != 3 || f.AutoArchived != 1 {
		t.Fatalf("unexpected facets: %+v err=%v", f, err)
	}

	// Purge auto-archived -> only r1 deleted and tombstoned; r2 & r3 preserved.
	deleted, err := s.purgeAutoArchived()
	if err != nil || deleted != 1 {
		t.Fatalf("purgeAutoArchived deleted=%d err=%v", deleted, err)
	}
	var tomb bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM removed WHERE id=?)", r1.ID).Scan(&tomb); err != nil || !tomb {
		t.Fatalf("expected tombstone for purged auto-archived memory %s", r1.ID)
	}

	// Batch unarchive r3 -> pinned, batch move r3 to another project, batch delete r2 -> deleted + tombstoned.
	if n, err = s.batchMemories(BatchMemoryRequest{Action: "unarchive", IDs: []string{r3.ID}}); err != nil || n != 1 {
		t.Fatalf("batch unarchive affected=%d err=%v", n, err)
	}
	m3, _ := readMemory(s.db, r3.ID)
	if m3.Archived || m3.Retention != "pinned" {
		t.Fatalf("expected r3 pinned after batch unarchive, got %+v", m3)
	}
	if n, err = s.batchMemories(BatchMemoryRequest{Action: "move", IDs: []string{r3.ID}, Project: "新投资研究"}); err != nil || n != 1 {
		t.Fatalf("batch move affected=%d err=%v", n, err)
	}
	m3, _ = readMemory(s.db, r3.ID)
	if m3.Project != "新投资研究" {
		t.Fatalf("expected r3 moved to 新投资研究, got %+v", m3)
	}
	if got := query(t, s, Filter{Project: "新投资研究"}); got.Total != 1 || got.Hits[0].ID != r3.ID {
		t.Fatalf("moved memory not indexed in new project: %+v", got)
	}
	// Moving again to the same project is a no-op.
	if n, err = s.batchMemories(BatchMemoryRequest{Action: "move", IDs: []string{r3.ID}, Project: "新投资研究"}); err != nil || n != 0 {
		t.Fatalf("same-project move affected=%d err=%v", n, err)
	}
	if n, err = s.batchMemories(BatchMemoryRequest{Action: "delete", IDs: []string{r2.ID}}); err != nil || n != 1 {
		t.Fatalf("batch delete affected=%d err=%v", n, err)
	}
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM removed WHERE id=?)", r2.ID).Scan(&tomb); err != nil || !tomb {
		t.Fatalf("expected tombstone for batch-deleted memory %s", r2.ID)
	}
}
