package verblore

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsSetupAndInstallPS1(t *testing.T) {
	home := t.TempDir()
	report, err := runSetup(context.Background(), setupOptions{
		Server:        "https://mem.example.com",
		Client:        "all",
		SkipLogin:     true,
		SkipSchedule:  true,
		Home:          home,
		Binary:        `C:\Users\alice\AppData\Local\Verblore\bin\verblore.exe`,
		WorkerBackend: "auto",
		PlatformOS:    "windows",
	})
	if err != nil {
		t.Fatalf("windows runSetup failed: %v", err)
	}
	if !strings.HasSuffix(report.WorkerSchedule, ".cmd") {
		t.Fatalf("expected windows worker .cmd script, got %q", report.WorkerSchedule)
	}
	rawCmd, err := os.ReadFile(report.WorkerSchedule)
	if err != nil {
		t.Fatalf("read worker cmd: %v", err)
	}
	if !strings.Contains(string(rawCmd), "-worker-once") || !strings.Contains(string(rawCmd), "https://mem.example.com") {
		t.Fatalf("unexpected worker cmd content: %s", string(rawCmd))
	}
	// Verify Windows hooks.json does not use POSIX single quotes.
	codexHooks, err := os.ReadFile(filepath.Join(home, ".codex", "hooks.json"))
	if err != nil {
		t.Fatalf("read codex hooks: %v", err)
	}
	if strings.Contains(string(codexHooks), "'C:\\") {
		t.Fatalf("windows hook command must not use POSIX single quotes: %s", string(codexHooks))
	}

	// Verify GET /install.ps1 works without login cookie on public HTTPS origin.
	s := testStore(t, nil)
	auth, err := openAccess(s.cfg.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.setPublicURL("https://mem.example.com"); err != nil {
		t.Fatal(err)
	}
	h := s.serverHandler("https://mem.example.com", auth)
	req := httptest.NewRequest(http.MethodGet, "https://mem.example.com/install.ps1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /install.ps1 status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"https://mem.example.com", "verblore_windows_${arch}.zip", "verblore.exe", "-setup"} {
		if !strings.Contains(body, want) {
			t.Fatalf("install.ps1 missing %q", want)
		}
	}
}

func TestCrossOSGitRepoAlignmentAndPathUnder(t *testing.T) {
	if !pathUnder(`C:\Work\OwnMem`, `c:/work/ownmem/sub`) {
		t.Fatalf("expected case-insensitive Windows pathUnder match")
	}
	if pathUnder(`C:\Work\OwnMem`, `D:\Work\OwnMem`) {
		t.Fatalf("different drive letters must not match")
	}
	if !sameLocalPath(`C:\Users\Alice\.codex\sessions\rollout-1.jsonl`, `c:/users/alice/.codex/sessions/rollout-1.jsonl`) {
		t.Fatalf("expected sameLocalPath to match Windows drive paths case-insensitively")
	}
	if got := decodeLocalFileTarget("file:///C:/Users/Alice/plan.md", false); !strings.HasSuffix(filepath.ToSlash(got), "C:/Users/Alice/plan.md") {
		t.Fatalf("decodeLocalFileTarget windows file URI = %q", got)
	}
	if isSafeLocalRefPath(`C:\Users\Alice\AppData\Roaming\secret.txt`, `C:\Users\Alice\AppData\Roaming\secret.txt`, "", "", `C:\Users\Alice`) {
		t.Fatalf("AppData must be blocked from local ref collection")
	}
	if got := parseGitOriginRepoName("[remote \"origin\"]\n\turl = git@github.com:alice/verblore.git\n"); got != "verblore" {
		t.Fatalf("parseGitOriginRepoName ssh = %q, want verblore", got)
	}
	if got := parseGitOriginRepoName("[remote \"origin\"]\n\turl = https://github.com/alice/verblore/\n"); got != "verblore" {
		t.Fatalf("parseGitOriginRepoName https = %q, want verblore", got)
	}

	// Simulate macOS binding -> Windows sync + hook recall aligned via Git repo name.
	s := testStore(t, nil)
	ctx := context.Background()
	if err := s.bindWorkspaceMode(Binding{
		Root:    "/Users/alice/App/ownmem",
		Project: "Verblore",
		Aliases: "ownmem",
		Recall:  true,
		Capture: true,
		Extract: true,
	}, false, true); err != nil {
		t.Fatal(err)
	}
	rec, err := s.syncSession(ctx, SyncSessionRequest{
		Device:    "win-home",
		BatchKey:  "win-batch-1",
		Client:    "Codex",
		SessionID: "win-session-001",
		Workspace: `D:\code\ownmem-win`,
		Repo:      "verblore",
		Title:     "Windows 跨端续聊验证",
		Messages: []Message{
			{Role: "user", Text: "验证 Windows 电脑通过 Git 仓库名自动归入公司 Mac 的 Verblore 项目"},
			{Role: "assistant", Text: "已对齐到 Verblore 项目，后续检索与续聊互通。"},
		},
	})
	if err != nil {
		t.Fatalf("syncSession failed: %v", err)
	}
	if rec.Project != "Verblore" {
		t.Fatalf("expected Windows sync to align to project Verblore, got %q", rec.Project)
	}

	// Verify hookContext from a fresh Windows path with Repo="verblore" resolves the project.
	if _, err := s.addInsight(rec.ID, InsightInput{
		Type:      "decision",
		Topic:     "同步策略",
		Statement: "跨系统通过 Git origin 仓库名自动对齐项目",
		Start:     0,
		End:       1,
		Status:    "confirmed",
	}, "manual"); err != nil {
		t.Fatal(err)
	}
	hookOut, err := s.hookContext(ctx, "http://127.0.0.1:17836", HookRequest{
		Session: "win-hook-session-002",
		Root:    `E:\fresh-clone\ownmem-2`,
		Repo:    "verblore",
		Client:  "Codex",
		Event:   "SessionStart",
	})
	if err != nil {
		t.Fatalf("hookContext failed: %v", err)
	}
	if !strings.Contains(hookOut.Context, "Git origin") {
		t.Fatalf("expected hookContext to recall Verblore insight via repo alignment, got: %q", hookOut.Context)
	}
}

func TestSessionCloudAPIAndMCPTool(t *testing.T) {
	s := testStore(t, nil)
	ctx := context.Background()
	_, err := s.syncSession(ctx, SyncSessionRequest{
		Device:    "mac-office",
		BatchKey:  "b1",
		Client:    "Codex",
		SessionID: "codex-office-1",
		Project:   "Verblore",
		Title:     "白天在公司 Codex 讨论数据库索引",
		Messages: []Message{
			{Role: "user", Text: "在公司用 Codex 讨论如何给 memories 表增加复合索引"},
			{Role: "assistant", Text: "建议新增 memories_browse_saved 和 preview 列。"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.syncSession(ctx, SyncSessionRequest{
		Device:    "win-home",
		BatchKey:  "b2",
		Client:    "Antigravity",
		SessionID: "agy-home-2",
		Project:   "Verblore",
		Title:     "晚上回家在 Windows Antigravity 续聊",
		Messages: []Message{
			{Role: "user", Text: "回家用 Windows Antigravity 查看白天 Codex 会话并继续优化"},
			{Role: "assistant", Text: "已经拉取到白天 Codex 会话，继续完成前端平板适配。"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	h := s.handler("http://127.0.0.1:17836")

	// 1. Check GET /api/sync/status
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17836/api/sync/status", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sync/status code=%d body=%s", rec.Code, rec.Body.String())
	}
	var st SyncStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Devices) != 2 {
		t.Fatalf("expected 2 synced devices, got %+v", st.Devices)
	}

	// 2. Check GET /api/sessions with source & device filters
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17836/api/sessions?source=Codex&device=mac-office", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions code=%d body=%s", rec.Code, rec.Body.String())
	}
	var list SessionList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || len(list.Sessions) != 1 || list.Sessions[0].Device != "mac-office" || list.Sessions[0].Source != "Codex" {
		t.Fatalf("unexpected filtered sessions: %+v", list)
	}

	// 3. Verify MCP tool memory_sessions is discoverable and works
	mcpBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_sessions","arguments":{"source":"Codex,Antigravity","limit":10}}}`
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17836/mcp", strings.NewReader(mcpBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "白天在公司 Codex") || !strings.Contains(rec.Body.String(), "晚上回家在 Windows Antigravity") {
		t.Fatalf("MCP memory_sessions failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHTTPGzipETagAndCacheInvalidation(t *testing.T) {
	s := testStore(t, nil)
	_, err := s.capture(Capture{
		SessionID: "cache-test-1",
		Title:   "缓存与压缩验证会话",
		Project: "Verblore",
		Source:  "Codex",
		Messages: []Message{
			{Role: "user", Text: strings.Repeat("验证 HTTP gzip 压缩与修订号缓存即时失效。", 20)},
			{Role: "assistant", Text: strings.Repeat("确认压缩响应与 ETag 304 正常生效。", 20)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	h := s.handler("http://127.0.0.1:17836")

	// 1. Gzip on /api/memories + Cache-Control: no-store
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17836/api/memories", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected API Cache-Control no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("invalid gzip body: %v", err)
	}
	plain, err := io.ReadAll(gr)
	gr.Close()
	if err != nil {
		t.Fatal(err)
	}
	var res1 Results
	if err := json.Unmarshal(plain, &res1); err != nil || res1.Total != 1 {
		t.Fatalf("unexpected decoded results: err=%v total=%d", err, res1.Total)
	}

	// 2. Mutation immediately invalidates readCache
	_, err = s.capture(Capture{
		SessionID: "cache-test-2",
		Title:   "第二条会话验证缓存即时失效",
		Project: "Verblore",
		Source:  "Antigravity",
		Messages: []Message{
			{Role: "user", Text: "新增一条会话验证缓存立刻更新"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := s.search(context.Background(), Filter{View: "all", Limit: 60})
	if err != nil || res2.Total != 2 {
		t.Fatalf("readCache failed to invalidate after capture: err=%v total=%d", err, res2.Total)
	}

	// 3. Static JS asset ETag + 304 Not Modified
	reqJS := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17836/app.js", nil)
	recJS := httptest.NewRecorder()
	h.ServeHTTP(recJS, reqJS)
	etag := recJS.Header().Get("ETag")
	if recJS.Code != http.StatusOK || etag == "" {
		t.Fatalf("expected 200 with ETag for /app.js, code=%d etag=%q", recJS.Code, etag)
	}
	req304 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17836/app.js", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for /app.js, got %d", rec304.Code)
	}
}
