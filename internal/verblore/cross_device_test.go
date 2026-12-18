package verblore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGitRemoteNormalizationAndDeviceConfig(t *testing.T) {
	cases := map[string]string{
		"git@github.com:HubXzx/Verblore.git":                 "github.com/hubxzx/verblore",
		"https://ghp_secret123456@github.com/HubXzx/Verblore.git": "github.com/hubxzx/verblore",
		"https://user:pass@gitlab.example.com/team/app/":     "gitlab.example.com/team/app",
		"ssh://git@github.com:22/Org/Repo.git":               "github.com/org/repo",
	}
	for raw, want := range cases {
		got := normalizeGitRemoteURL(raw)
		if got != want {
			t.Fatalf("normalizeGitRemoteURL(%q) = %q, want %q", raw, got, want)
		}
		if strings.Contains(got, "secret") || strings.Contains(got, "pass") {
			t.Fatalf("credential leaked in normalized remote: %q", got)
		}
	}

	devFile := filepath.Join(t.TempDir(), "device.json")
	t.Setenv("VERBLORE_DEVICE_FILE", devFile)
	t.Setenv("VERBLORE_DEVICE", "")
	t.Setenv("OWNMEM_DEVICE", "")

	saved, err := saveLocalDeviceName("  company-mac  ")
	if err != nil || saved != "company-mac" {
		t.Fatalf("saveLocalDeviceName failed: %q err=%v", saved, err)
	}
	if got := localDeviceName(); got != "company-mac" {
		t.Fatalf("localDeviceName = %q, want company-mac", got)
	}
	t.Setenv("VERBLORE_DEVICE", "home-win")
	if got := localDeviceName(); got != "home-win" {
		t.Fatalf("env override failed: %q", got)
	}

	sh := renderInstallScript("https://mem.example.com")
	if !strings.Contains(sh, "--device") || !strings.Contains(sh, `-device "$DEVICE"`) {
		t.Fatalf("install.sh missing --device support")
	}
	ps := renderPowerShellInstallScript("https://mem.example.com")
	if !strings.Contains(ps, "[string]$Device") || !strings.Contains(ps, `'-device', $Device`) {
		t.Fatalf("install.ps1 missing -Device support")
	}
}

func TestCrossDeviceSameAgentContinuityArtifactsAndThreadChain(t *testing.T) {
	s := testStore(t, nil)
	base := "https://mem.example.com"
	ctx := t.Context()

	// 1. Simulate Antigravity brain directory with transcript + task.md + implementation_plan.md.
	home := t.TempDir()
	sessionID := "ag-office-session-001"
	brainDir := filepath.Join(home, ".gemini", "antigravity", "brain", sessionID)
	logDir := filepath.Join(brainDir, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(logDir, "transcript.jsonl")
	if err := os.WriteFile(transcriptPath, []byte(`{"type":"USER_INPUT","content":"推进跨设备续聊改造"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, "task.md"), []byte("# 任务清单\n- [x] Schema v16\n- [ ] 补齐跨设备单测\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, "implementation_plan.md"), []byte("# 实施方案\n核心目标：支持同 Agent 跨设备热交接与计划产物同步。\n"), 0600); err != nil {
		t.Fatal(err)
	}

	officeMsgs := []Message{
		{Role: "user", Text: "我想解决白天公司 Mac 和晚上家里 Windows 都在用 Antigravity 导致的割裂问题。", At: "2026-12-18T02:00:00Z"},
		{Role: "assistant", Text: "我先落地 Schema v16 和跨设备热交接，下一步回家后把单测和前端交接板补齐。", At: "2026-12-18T02:02:00Z"},
	}
	files, _ := collectReferencedFiles(officeMsgs, "Antigravity", sessionID, transcriptPath, "", home)
	if len(files) < 2 {
		t.Fatalf("expected task.md and implementation_plan.md collected, got %+v", files)
	}

	// 2. Office Mac syncs the Antigravity session with git remote, branch, head, dirty count, and artifacts.
	recA, err := s.syncSession(ctx, SyncSessionRequest{
		Device:    "company-mac",
		BatchKey:  "batch-office-1",
		Client:    "Antigravity",
		SessionID: sessionID,
		Workspace: "/Users/xzx/work/verblore-mac",
		Repo:      "verblore-mac",
		Remote:    "git@github.com:hubxzx902-bot/verblore.git",
		GitBranch: "feat/cross-device",
		GitHead:   "a1b2c3d add device handoff",
		GitDirty:  2,
		Project:   "Verblore",
		Messages:  officeMsgs,
		Files:     files,
	})
	if err != nil || recA.Added != 1 || recA.Files < 2 {
		t.Fatalf("office syncSession failed: rec=%+v err=%v", recA, err)
	}

	// Age handoff by 36 hours to verify the 72h cross-device window covers overnight / weekend gaps.
	thirtySixHoursAgo := time.Now().UTC().Unix() - 36*3600
	if _, err := s.db.Exec("UPDATE handoffs SET updated_at=? WHERE memory=?", thirtySixHoursAgo, recA.ID); err != nil {
		t.Fatal(err)
	}

	// 3. Home Windows opens a DIFFERENT local path (D:\code\ownmem) with the same Git remote.
	// SessionStart on home-win Antigravity MUST surface company-mac Antigravity handoff (same agent, cross-device).
	homeStart, err := s.hookContext(ctx, base, HookRequest{
		Session: "ag-home-session-001",
		Root:    `D:\code\ownmem`,
		Repo:    "ownmem",
		Remote:  "github.com/hubxzx902-bot/verblore",
		Device:  "home-win",
		Client:  "Antigravity",
		Event:   "SessionStart",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(homeStart.Context, "来自 company-mac") ||
		!strings.Contains(homeStart.Context, "分支 feat/cross-device(2未提交)") ||
		!strings.Contains(homeStart.Context, "task.md") {
		t.Fatalf("expected cross-device Antigravity handoff in home-win SessionStart, got: %q", homeStart.Context)
	}

	// Same device + same Agent (company-mac Antigravity) must NOT echo its own session as a cross-device handoff.
	officeStart, err := s.hookContext(ctx, base, HookRequest{
		Session: "ag-office-session-002",
		Root:    "/Users/xzx/work/verblore-mac",
		Remote:  "github.com/hubxzx902-bot/verblore",
		Device:  "company-mac",
		Client:  "Antigravity",
		Event:   "SessionStart",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(officeStart.Context, "来自 company-mac") {
		t.Fatalf("same-device same-agent session should not echo in SessionStart, got: %q", officeStart.Context)
	}

	// 4. Home Windows calls memory_resume(latest) with device context -> picks office Antigravity session
	// and embeds task.md + implementation_plan.md + git snapshot into the resume bundle.
	bundle, err := s.buildResumeBundle(ctx, base, ResumeInput{
		ID:            "latest",
		Workspace:     `D:\code\ownmem`,
		Remote:        "github.com/hubxzx902-bot/verblore",
		Client:        "antigravity",
		CurrentDevice: "home-win",
	})
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ID != recA.ID || bundle.Device != "company-mac" || bundle.GitBranch != "feat/cross-device" || bundle.GitDirty != 2 {
		t.Fatalf("unexpected resume bundle metadata: %+v", bundle)
	}
	if len(bundle.Artifacts) < 2 || bundle.Artifacts[0].Name != "task.md" {
		t.Fatalf("expected task.md first in artifacts, got %+v", bundle.Artifacts)
	}
	if !strings.Contains(bundle.Prompt, "[关联计划与任务进度]") || !strings.Contains(bundle.Prompt, "补齐跨设备单测") {
		t.Fatalf("expected artifact contents in resume prompt, got:\n%s", bundle.Prompt)
	}

	// 5. Home Windows pushes new session B (without explicit ParentMemory) -> automatically linked
	// via resume_intents to A, inherits thread_id=A, and supersedes A's handoff!
	recB, err := s.syncSession(ctx, SyncSessionRequest{
		Device:    "home-win",
		BatchKey:  "batch-home-1",
		Client:    "Antigravity",
		SessionID: "ag-home-session-002",
		Workspace: `D:\code\ownmem`,
		Remote:    "github.com/hubxzx902-bot/verblore",
		GitBranch: "feat/cross-device",
		GitHead:   "d4e5f6a finish tests",
		GitDirty:  0,
		Messages: []Message{
			{Role: "user", Text: "接着白天公司的进度，我把跨设备单测补齐了。", At: "2026-12-18T13:00:00Z"},
			{Role: "assistant", Text: "单测已通过，下一步明早回公司做前端验收。", At: "2026-12-18T13:05:00Z"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if recB.ParentMemory != recA.ID || recB.ThreadID != recA.ID {
		t.Fatalf("expected B to auto-link to A via resume intent, got recB=%+v", recB)
	}

	// Verify A's handoff is superseded and no longer returned by active recentHandoffs.
	activeHandoffs, err := s.recentHandoffs(ctx, base, HandoffQuery{Project: "Verblore", WindowHours: 72, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(activeHandoffs) != 1 || activeHandoffs[0].Memory != recB.ID || activeHandoffs[0].ThreadCount != 2 {
		t.Fatalf("expected only B active with thread_count=2, got %+v", activeHandoffs)
	}

	// 6. Back at office Mac, session C starts with embedded resume prompt (memory_id=recB.ID) ->
	// extractConversationParentID picks recB.ID, C inherits thread_id=recA.ID, thread_count becomes 3.
	cTranscript := filepath.Join(t.TempDir(), "transcript.jsonl")
	rawLine, _ := json.Marshal(map[string]any{
		"type":    "USER_INPUT",
		"content": "<verblore-evidence>原文链接：https://mem.example.com/#" + recB.ID + "/0（memory_id=" + recB.ID + "）\n</verblore-evidence>\n开始前端验收",
	})
	if err := os.WriteFile(cTranscript, append(rawLine, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	detectedParent := extractConversationParentID(cTranscript, "Antigravity")
	if detectedParent != recB.ID {
		t.Fatalf("extractConversationParentID = %q, want %q", detectedParent, recB.ID)
	}
	recC, err := s.syncSession(ctx, SyncSessionRequest{
		Device:       "company-mac",
		BatchKey:     "batch-office-2",
		Client:       "Antigravity",
		SessionID:    "ag-office-session-003",
		Workspace:    "/Users/xzx/work/verblore-mac",
		Remote:       "github.com/hubxzx902-bot/verblore",
		GitBranch:    "feat/cross-device",
		ParentMemory: detectedParent,
		Messages: []Message{
			{Role: "user", Text: "回公司继续做前端交接板验收。", At: "2026-12-19T01:30:00Z"},
			{Role: "assistant", Text: "前端验收已完成，准备提交推送。", At: "2026-12-19T01:35:00Z"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if recC.ThreadID != recA.ID || recC.ParentMemory != recB.ID {
		t.Fatalf("expected C to inherit thread %s from B, got %+v", recA.ID, recC)
	}

	// 7. memory_sessions with OtherDevicesOnly + ActiveOnly + ThreadID filters.
	homeCtx := withRequestDevice(ctx, "home-win")
	otherActive, err := s.listSessions(homeCtx, base, SessionListInput{
		OtherDevicesOnly: true,
		ActiveOnly:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(otherActive.Sessions) != 1 || otherActive.Sessions[0].ID != recC.ID || !otherActive.Sessions[0].HandoffActive {
		t.Fatalf("expected only active company-mac session C, got %+v", otherActive.Sessions)
	}

	threadList, err := s.listSessions(homeCtx, base, SessionListInput{ThreadID: recA.ID})
	if err != nil || len(threadList.Sessions) != 3 {
		t.Fatalf("expected 3 sessions in thread %s, got %+v err=%v", recA.ID, threadList.Sessions, err)
	}
}

func TestResumeBatchCLICreatesAntigravityConversations(t *testing.T) {
	var createdTitles []string
	var createdTags [][]string
	agServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/product.v1.ConversationService/CreateConversation" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Title string   `json:"title"`
			Tags  []string `json:"tags"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		createdTitles = append(createdTitles, body.Title)
		createdTags = append(createdTags, body.Tags)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"conversation": map[string]any{"id": "ag-new-" + body.Title},
		})
	}))
	defer agServer.Close()

	verbloreServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/handoffs/recent":
			if r.URL.Query().Get("exclude_device") != "home-win" {
				t.Errorf("expected exclude_device=home-win, got %q", r.URL.Query().Get("exclude_device"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"handoffs": []Handoff{
					{Memory: "x_mem_1", Title: "跨设备认证优化", Project: "Verblore", Source: "Antigravity", Device: "company-mac"},
					{Memory: "x_mem_2", Title: "同步脚本适配", Project: "Verblore", Source: "Antigravity", Device: "company-mac"},
				},
			})
		case "/api/resume":
			var req ResumeInput
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(ResumeBundle{
				ID:      req.ID,
				Title:   "任务 " + req.ID,
				Project: "Verblore",
				Source:  "Antigravity",
				Device:  "company-mac",
				Prompt:  "resume prompt for " + req.ID,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer verbloreServer.Close()

	accessFile := filepath.Join(t.TempDir(), "access.json")
	if err := os.WriteFile(accessFile, []byte(`{"access_token":"sk-verblore-0123456789abcdef0123456789abcdef"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERBLORE_ACCESS_FILE", accessFile)

	var stdout, stderr bytes.Buffer
	results, err := runResumeBatchCLI(t.Context(), ResumeCLIOptions{
		Client:     "antigravity",
		Server:     verbloreServer.URL,
		Device:     "home-win",
		Batch:      3,
		HTTPClient: verbloreServer.Client(),
		Stdout:     &stdout,
		Stderr:     &stderr,
		Getenv: func(k string) string {
			switch k {
			case "ANTIGRAVITY_LS_ADDRESS":
				return strings.TrimPrefix(agServer.URL, "http://")
			case "ANTIGRAVITY_CSRF_TOKEN":
				return "csrf-test"
			case "ANTIGRAVITY_PROJECT_ID":
				return "proj-123"
			default:
				return ""
			}
		},
	})
	if err != nil {
		t.Fatalf("runResumeBatchCLI failed: %v stderr=%s", err, stderr.String())
	}
	if len(results) != 2 || len(createdTitles) != 2 {
		t.Fatalf("expected 2 created conversations, got results=%d titles=%v", len(results), createdTitles)
	}
	if !strings.HasPrefix(createdTitles[0], "[Cont. · company-mac]") {
		t.Fatalf("unexpected conversation title: %q", createdTitles[0])
	}
	if len(createdTags[0]) < 2 || createdTags[0][1] != "from:company-mac" {
		t.Fatalf("unexpected tags: %v", createdTags[0])
	}
}
