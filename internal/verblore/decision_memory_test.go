package verblore

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSpacesGrantIsolationAndWriteOnlyToken(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()

	// Seed memories across work, personal, casual, vault, and legacy unassigned.
	items := []Capture{
		{Title: "工作架构决策", Text: "微服务拆分采用单体优先策略", Project: "工作项目", Space: "work"},
		{Title: "个人成长计划", Text: "每周坚持阅读两小时深度书", Project: "个人成长", Space: "personal"},
		{Title: "晚饭侃大山", Text: "今晚火锅底料微辣刚刚好", Project: "随手记", Space: "casual"},
		{Title: "私密体检报告", Text: "高敏体检指标与家庭资产明细", Project: "健康隐私", Space: "vault"},
		{Title: "老数据未分类", Text: "这是一条历史遗留未分类讨论", Project: "旧项目", Space: ""},
	}
	ids := map[string]string{}
	for _, it := range items {
		ch, err := s.capture(it)
		if err != nil {
			t.Fatalf("capture %q: %v", it.Title, err)
		}
		ids[it.Space] = ch.ID
	}

	// Vault memory must never be sent to third-party external APIs, while normal spaces are allowed.
	if s.allowExternalAPIForMemory(ids["vault"]) {
		t.Fatal("vault memory must be blocked from third-party external APIs")
	}
	if !s.allowExternalAPIForMemory(ids["work"]) || !s.allowExternalAPIForMemory(ids["casual"]) {
		t.Fatal("work and casual memories should allow external APIs by default")
	}

	// Work-only grant context: sees work + legacy unassigned, NEVER vault / personal / casual.
	workCtx := withAuthScope(context.Background(), authScope{
		GrantID: "g_work",
		Spaces:  []string{spaceWork},
	})
	res, err := s.search(workCtx, Filter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range res.Hits {
		if h.Space == spaceVault || h.Space == spacePersonal || h.Space == spaceCasual {
			t.Fatalf("work-only scope leaked %s memory: %s", h.Space, h.Title)
		}
	}
	if _, err := s.buildResumeBundle(workCtx, "http://127.0.0.1:17836", ResumeInput{ID: ids["vault"]}); err == nil {
		t.Fatal("work-only scope must not resume vault memory")
	}

	// Default legacy grant (empty AllowedSpaces) allows non-vault spaces, never vault.
	legacyScope := grantToAuthScope(mcpGrant{grantView: grantView{ID: "g_legacy"}})
	if legacyScope.allowsVault() {
		t.Fatal("legacy grant must not implicitly allow vault")
	}
	if !legacyScope.allowsSpace(spaceWork, "工作项目") || !legacyScope.allowsSpace(spaceCasual, "随手记") || !legacyScope.allowsSpace(spaceUnassigned, "旧项目") {
		t.Fatal("legacy grant should allow work/casual/unassigned")
	}

	// HTTP-level check for write-only capture token: can POST /api/capture/quick, denied on POST /mcp.
	auth, err := openAccess(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner := ownerRecord{Email: "me@example.com", Salt: randomSecret(16), Hash: make([]byte, 32), Iterations: passwordIterations}
	if err := createPrivate(auth.ownerPath, &owner); err != nil {
		t.Fatal(err)
	}
	auth.owner = &owner
	_, woToken, err := auth.oauth.createWriteOnly("http://127.0.0.1:17836", digest(string(owner.Salt)), "iPhone 快捷指令", []string{spacePersonal, spaceVault})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.serverHandler("http://127.0.0.1:17836", auth)

	// Write-only token succeeds on /api/capture/quick
	body := `{"title":"手机随手记","text":"路上想到一个好点子","space":"vault"}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17836/api/capture/quick", strings.NewReader(body))
	req.Host = "127.0.0.1:17836"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+woToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("write-only quick capture failed: HTTP %d %s", rec.Code, rec.Body.String())
	}

	// Write-only token rejected on /mcp
	mcpReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17836/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	mcpReq.Host = "127.0.0.1:17836"
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Authorization", "Bearer "+woToken)
	mcpRec := httptest.NewRecorder()
	handler.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusUnauthorized {
		t.Fatalf("write-only token must be rejected on /mcp, got HTTP %d", mcpRec.Code)
	}
}

func TestEncryptedBackupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()

	if _, err := s.capture(Capture{Title: "重要隐私备忘", Text: "需要加密备份的内容", Space: "vault"}); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "backup.key")
	if err := generateBackupKeyFile(keyPath); err != nil {
		t.Fatal(err)
	}
	cfg := BackupConfig{Dir: filepath.Join(dir, "backups"), Interval: time.Hour, Keep: 3, KeyFile: keyPath}
	encPath, err := s.runScheduledBackup(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(encPath, ".sqlite.enc") {
		t.Fatalf("expected .sqlite.enc backup, got %s", encPath)
	}
	rawEnc, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawEnc, []byte("需要加密备份的内容")) {
		t.Fatal("encrypted backup must not contain plaintext")
	}

	// Wrong key must fail decryption.
	wrongKey := filepath.Join(dir, "wrong.key")
	if err := generateBackupKeyFile(wrongKey); err != nil {
		t.Fatal(err)
	}
	if err := decryptBackupFile(encPath, filepath.Join(dir, "bad.sqlite"), wrongKey); err == nil {
		t.Fatal("expected decryption failure with wrong key")
	}

	// Correct key restores a valid SQLite database.
	restoredPath := filepath.Join(dir, "restored.sqlite")
	if err := decryptBackupFile(encPath, restoredPath, keyPath); err != nil {
		t.Fatal(err)
	}
	restored, err := openStore(restoredPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.db.Close()
	res, err := restored.search(context.Background(), Filter{Q: "需要加密备份的内容"})
	if err != nil || len(res.Hits) != 1 {
		t.Fatalf("expected 1 restored hit, got %d err=%v", len(res.Hits), err)
	}
}

func TestProfileDecisionReviewsBriefAndCLISpaceClassify(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	ctx := context.Background()

	// 1. User declares a locked principle in Living Self-Model.
	locked := true
	p1, err := s.createProfileStatement(ctx, ProfileStatementInput{
		Type:      "principle",
		Topic:     "投资杠杆底线",
		Statement: "任何标的绝不加杠杆，优先保留长期可逆性与现金安全垫",
		Space:     "personal",
		Locked:    &locked,
	})
	if err != nil || p1.InsightID == "" {
		t.Fatalf("create principle failed: %v", err)
	}

	// 2. Override principle -> old becomes superseded, chain preserved.
	p2, err := s.createProfileStatement(ctx, ProfileStatementInput{
		Type:       "principle",
		Topic:      "投资杠杆底线",
		Statement:  "绝不加杠杆，且单一成长股仓位不超过总资产 20%",
		Space:      "personal",
		Supersedes: p1.InsightID,
		Locked:     &locked,
	})
	if err != nil || p2.InsightID == "" {
		t.Fatalf("override principle failed: %v", err)
	}

	// 3. Record a decision and later review it as regretted + promote lesson to principle.
	decCh, err := s.capture(Capture{
		Title:   "高估追高某概念股讨论",
		Text:    "我决定满仓追高某热门概念股，押注短期翻倍",
		Project: "投资研究",
		Space:   "personal",
		Type:    "decision",
		Topic:   "概念股满仓策略",
		Status:  "confirmed",
	})
	if err != nil || decCh.InsightID == "" {
		t.Fatalf("create decision failed: %v", err)
	}
	regretted := "regretted"
	actual := "回撤 35%，心态严重受影响"
	lesson := "情绪高涨期绝不追高满仓，买入前先写反方清单"
	rev, err := s.upsertDecisionReview(ctx, decCh.InsightID, DecisionReviewInput{
		OutcomeStatus: &regretted,
		ActualOutcome: &actual,
		Lesson:        &lesson,
		PromoteLesson: true,
		PromoteType:   "principle",
	})
	if err != nil || rev.LessonInsight == "" {
		t.Fatalf("decision review failed: %+v err=%v", rev, err)
	}

	// 4. Decision Brief surfaces locked principles, regretted past decision, evolution & counter-evidence.
	brief, err := s.buildDecisionBrief(ctx, "http://127.0.0.1:17836", DecisionBriefInput{
		Question: "现在市场很热，要不要加杠杆满仓追高热门概念股？",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(brief.Constitution) == 0 {
		t.Fatal("expected locked principles in constitution")
	}
	if len(brief.PastDecisions) == 0 || brief.PastDecisions[0].Review.OutcomeStatus != "regretted" {
		t.Fatalf("expected regretted past decision surfaced, got %+v", brief.PastDecisions)
	}
	if len(brief.Evolution) < 2 {
		t.Fatalf("expected evolution steps from superseded principle, got %d", len(brief.Evolution))
	}
	if len(brief.CounterEvidence) == 0 {
		t.Fatal("expected counter-evidence / superseded history")
	}
	if !strings.Contains(brief.PromptText, "<verblore-evidence>") || !strings.Contains(brief.PromptText, "魔鬼代言人") {
		t.Fatal("decision brief prompt text missing evidence guard or devil's advocate framing")
	}

	// 5. Space auto-classification via CLI Worker (mode="classify"), respecting manual space_locked=1.
	unassignedCh, err := s.capture(Capture{Title: "周末吹水", Text: "跟朋友侃大山聊电影和美食", Project: "未分类"})
	if err != nil {
		t.Fatal(err)
	}
	lockedCh, err := s.capture(Capture{Title: "人工锁定的工作项", Text: "虽然语气像闲聊但我手动锁成工作", Project: "工作", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := s.enqueueSpaceClassification(50)
	if err != nil || queued < 1 {
		t.Fatalf("expected >=1 queued space classify job, got %d err=%v", queued, err)
	}
	cfg := s.cfg.active.Load().Settings
	cfg.Summary.Mode = "worker"
	if err := s.apply(cfg, false); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.claimWorkerJob(ctx, WorkerClaimRequest{Worker: "mac-cli", Backend: "codex"})
	if err != nil || claimed.Job == nil || claimed.Job.JobMode != "classify" {
		t.Fatalf("expected classify job claimed, got %+v err=%v", claimed, err)
	}
	if claimed.Job.MemoryID == lockedCh.ID {
		t.Fatal("manually locked memory must not be queued for space classification")
	}
	rawJSON, _ := json.Marshal(map[string]string{"space": "casual", "reason": "日常闲聊侃大山"})
	if _, err := s.completeWorkerJob(ctx, WorkerCompleteRequest{
		Worker:    "mac-cli",
		Backend:   "codex",
		MemoryID:  claimed.Job.MemoryID,
		Digest:    claimed.Job.Digest,
		JobMode:   "classify",
		RawOutput: string(rawJSON),
	}); err != nil {
		t.Fatal(err)
	}
	mAfter, err := readMemory(s.db, unassignedCh.ID)
	if err != nil || mAfter.Space != spaceCasual {
		t.Fatalf("expected unassigned memory classified as casual, got %q err=%v", mAfter.Space, err)
	}
}

func TestAudioTranscriptionQueueVaultGuardAndDocumentSync(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	ctx := context.Background()

	// Upload a vault audio recording via quickCapture.
	fakeAudio := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 32)...)
	ch, err := s.quickCapture(ctx, QuickCaptureRequest{
		Title: "私密语音反思",
		Space: "vault",
	}, "note.wav", "audio/wav", fakeAudio)
	if err != nil || ch.ID == "" {
		t.Fatalf("quickCapture audio failed: %v", err)
	}

	// External transcribe mode must mark vault audio skipped_vault without calling any external HTTP endpoint.
	cfg := s.cfg.active.Load().Settings
	cfg.Transcribe = TranscribeSettings{
		Mode:          "external",
		ExternalBase:  "https://127.0.0.1:1/unreachable",
		ExternalModel: "whisper-1",
		Key:           "sk-test",
	}
	if err := s.apply(cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := s.workMedia(ctx); err != nil {
		t.Fatalf("workMedia should skip vault cleanly, got err=%v", err)
	}
	var mStatus string
	if err := s.db.QueryRow("SELECT status FROM media_jobs WHERE memory=?", ch.ID).Scan(&mStatus); err != nil || mStatus != "skipped_vault" {
		t.Fatalf("expected skipped_vault status, got %q err=%v", mStatus, err)
	}

	// Local/remote Worker can still claim skipped_vault audio and write back transcript while keeping attachment intact.
	job, err := s.claimMediaWorkerJob(ctx, "mac-whisper", 120)
	if err != nil || job == nil || job.MemoryID != ch.ID {
		t.Fatalf("expected worker to claim vault audio job, got %+v err=%v", job, err)
	}
	if err := s.applyTranscript(ctx, job.JobID, job.MemoryID, "今天复盘了家庭财务规划，决定增加应急现金比例。"); err != nil {
		t.Fatal(err)
	}
	hits, err := s.search(ctx, Filter{Q: "应急现金比例"})
	if err != nil || len(hits.Hits) != 1 || hits.Hits[0].ID != ch.ID {
		t.Fatalf("expected transcribed audio to be searchable, got %+v err=%v", hits.Hits, err)
	}
	m, err := readMemory(s.db, ch.ID)
	if err != nil || s.enrich(&m) != nil || m.Attachment == nil {
		t.Fatalf("original audio attachment must remain linked after transcription: %+v", m.Attachment)
	}

	// External document incremental sync: creates versions on update and respects removed tombstone.
	t1 := "2026-12-10T10:00:00Z"
	t2 := "2026-12-11T10:00:00Z"
	d1, err := s.syncDocument(ctx, SyncDocumentRequest{
		ExternalID: "gdoc-nvda-living",
		Source:     "文档",
		Project:    "投资研究",
		Space:      "personal",
		Title:      "NVDA 研究笔记",
		Markdown:   "第一版核心结论：关注数据中心毛利率。",
		UpdatedAt:  t1,
	})
	if err != nil || d1.Added != 1 {
		t.Fatalf("first syncDocument failed: %+v err=%v", d1, err)
	}
	d2, err := s.syncDocument(ctx, SyncDocumentRequest{
		ExternalID: "gdoc-nvda-living",
		Source:     "文档",
		Project:    "投资研究",
		Space:      "personal",
		Title:      "NVDA 研究笔记",
		Markdown:   "第二版核心结论：增加供应链产能跟踪。",
		UpdatedAt:  t2,
	})
	if err != nil || d2.Updated != 1 || d2.ID != d1.ID {
		t.Fatalf("second syncDocument should update in place: %+v err=%v", d2, err)
	}
	docMem, err := readMemory(s.db, d1.ID)
	if err != nil || s.enrich(&docMem) != nil || len(docMem.Versions) < 1 {
		t.Fatalf("expected version history on updated synced document, got %d", len(docMem.Versions))
	}
	if err := s.remove(d1.ID); err != nil {
		t.Fatal(err)
	}
	d3, err := s.syncDocument(ctx, SyncDocumentRequest{
		ExternalID: "gdoc-nvda-living",
		Source:     "文档",
		Project:    "投资研究",
		Space:      "personal",
		Title:      "NVDA 研究笔记",
		Markdown:   "旧重放内容",
		UpdatedAt:  t2,
	})
	if err != nil || d3.Removed != 1 {
		t.Fatalf("deleted synced document must not resurrect on replay: %+v err=%v", d3, err)
	}
}
