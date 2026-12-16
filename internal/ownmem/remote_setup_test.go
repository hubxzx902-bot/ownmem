package ownmem

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutoBindingOnSyncAndMCPSave(t *testing.T) {
	s := testStore(t, nil)

	// 1. First sync from an unbound remote workspace creates project + binding with recall enabled.
	r1, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device:    "macbook",
		BatchKey:  "auto-bind-1",
		Client:    "Codex",
		SessionID: "codex-auto-bind-001",
		Workspace: "/Users/alice/projects/helios",
		Messages: []Message{
			{Role: "user", Text: "我决定统一用 Go 单二进制部署", At: "2026-12-16T08:00:00Z"},
			{Role: "assistant", Text: "已记录 Go 单二进制部署方案", At: "2026-12-16T08:00:05Z"},
		},
	})
	if err != nil || r1.Added != 1 || r1.Project != "helios" {
		t.Fatalf("r1=%+v err=%v", r1, err)
	}
	b, ok := s.bindingFor("/Users/alice/projects/helios/sub")
	if !ok || b.Project != "helios" || !b.Recall || !b.Capture || !b.Extract {
		t.Fatalf("expected auto binding with recall/capture/extract, got %+v ok=%v", b, ok)
	}
	ov, err := s.overview(localBase, OverviewInput{Workspace: "/Users/alice/projects/helios/sub"})
	if err != nil || ov.Resolved != "helios" {
		t.Fatalf("expected workspace overview to resolve helios, got %+v err=%v", ov, err)
	}

	// 2. Scratch and home directories must not create bindings.
	for i, ws := range []string{"/Users/alice/projects/new-chat", "/Users/alice"} {
		_, err := s.syncSession(t.Context(), SyncSessionRequest{
			Device:    "macbook",
			BatchKey:  "scratch-" + string(rune('a'+i)),
			Client:    "Codex",
			SessionID: "codex-scratch-00" + string(rune('1'+i)),
			Workspace: ws,
			Messages:  []Message{{Role: "user", Text: "随手记一条临时想法", At: "2026-12-16T08:05:00Z"}},
		})
		if err != nil {
			t.Fatalf("scratch sync failed: %v", err)
		}
		if _, exists := s.bindingFor(ws); exists {
			t.Fatalf("scratch/home workspace %q must not persist binding", ws)
		}
	}

	// 3. Existing manual bindings (including disabled recall or capture) are preserved.
	if err := s.bindWorkspaceMode(Binding{Root: "/Users/alice/projects/orion", Project: "OrionCore", Recall: false, Capture: true, Extract: true}, false, true); err != nil {
		t.Fatal(err)
	}
	r2, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device:    "macbook",
		BatchKey:  "orion-sub-1",
		Client:    "Codex",
		SessionID: "codex-orion-sub-001",
		Workspace: "/Users/alice/projects/orion/backend",
		Messages:  []Message{{Role: "user", Text: "在子目录继续开发 Orion", At: "2026-12-16T08:10:00Z"}},
	})
	if err != nil || r2.Project != "OrionCore" {
		t.Fatalf("r2=%+v err=%v", r2, err)
	}
	wsList, _ := s.bindings()
	for _, item := range wsList {
		if item.Root == "/Users/alice/projects/orion/backend" {
			t.Fatalf("must not create redundant child binding: %+v", wsList)
		}
		if item.Root == "/Users/alice/projects/orion" && item.Recall {
			t.Fatalf("manual recall=false must be preserved: %+v", item)
		}
	}

	// Disabling capture on an auto-bound workspace blocks subsequent syncs.
	b.Capture = false
	if err := s.updateBinding(b); err != nil {
		t.Fatal(err)
	}
	r3, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device:    "macbook",
		BatchKey:  "helios-disabled-1",
		Client:    "Codex",
		SessionID: "codex-helios-disabled-001",
		Workspace: "/Users/alice/projects/helios",
		Messages:  []Message{{Role: "user", Text: "禁用采集后不应入库", At: "2026-12-16T08:15:00Z"}},
	})
	if err != nil || !r3.Skipped || r3.Added != 0 {
		t.Fatalf("expected skipped when capture=false, got %+v err=%v", r3, err)
	}

	// 4. MCP memory_save with workspace also persists binding with recall enabled.
	srv := httptest.NewServer(s.handler(localBase))
	defer srv.Close()
	keyRaw, _ := os.ReadFile(filepath.Join(s.cfg.dir, "auth", "settings.json"))
	var kf keyFile
	_ = json.Unmarshal(keyRaw, &kf)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_save","arguments":{"workspace":"/Users/alice/projects/vega","project":"Vega","title":"Vega 选型","text":"决定使用 SQLite 存储状态。","type":"decision","status":"confirmed"}}}`
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", bytes.NewBufferString(call))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+kf.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("mcp memory_save failed: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	vb, ok := s.bindingFor("/Users/alice/projects/vega")
	if !ok || vb.Project != "Vega" || !vb.Recall || !vb.Capture {
		t.Fatalf("expected MCP memory_save auto-binding, got %+v ok=%v", vb, ok)
	}
	ovVega, err := s.overview(localBase, OverviewInput{Workspace: "/Users/alice/projects/vega"})
	if err != nil || ovVega.Resolved != "Vega" {
		t.Fatalf("expected overview to resolve Vega, got %+v err=%v", ovVega, err)
	}
}

func TestRemoteStopHookAndFlushSpool(t *testing.T) {
	s := testStore(t, nil)
	srv := httptest.NewServer(s.handler(localBase))
	defer srv.Close()

	home, _ := filepath.EvalSymlinks(t.TempDir())
	spoolDir, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("OWNMEM_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))
	t.Setenv("OWNMEM_REMOTE_SPOOL_DIR", spoolDir)
	t.Setenv("OWNMEM_DISABLE_AUTO_FLUSH", "1")

	// Create a fake Git repo with nested cwd.
	repo := filepath.Join(home, "work", "comet")
	nested := filepath.Join(repo, "pkg", "api")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}

	// Synthetic Codex transcript.
	codexSid := "remote-codex-001"
	codexPath := filepath.Join(home, ".codex", "sessions", "rollout-2026-"+codexSid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0700); err != nil {
		t.Fatal(err)
	}
	codexRaw := `{"type":"session_meta","payload":{"id":"` + codexSid + `","cwd":"` + nested + `"}}
{"type":"event_msg","timestamp":"2026-12-16T09:00:00Z","payload":{"type":"user_message","message":"把缓存策略切换为内存 LRU"}}
{"type":"event_msg","timestamp":"2026-12-16T09:00:05Z","payload":{"type":"agent_message","message":"已确认切换为内存 LRU"}}
`
	if err := os.WriteFile(codexPath, []byte(codexRaw), 0600); err != nil {
		t.Fatal(err)
	}

	// Synthetic Antigravity transcript (workspacePaths carries repo).
	agSid := "remote-ag-001"
	agPath := filepath.Join(home, ".gemini", "antigravity", "brain", agSid, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agPath), 0700); err != nil {
		t.Fatal(err)
	}
	agRaw := `{"type":"USER_INPUT","content":"采用异步 Stop Hook 直推云端","created_at":"2026-12-16T09:01:00Z"}
{"type":"PLANNER_RESPONSE","content":"已按异步队列方案设计","created_at":"2026-12-16T09:01:05Z"}
`
	if err := os.WriteFile(agPath, []byte(agRaw), 0600); err != nil {
		t.Fatal(err)
	}

	// Trigger global remote Stop hook (workspace == "") for both Codex and Antigravity.
	out1 := remoteHook(HookInput{
		Session: codexSid,
		Root:    nested,
		Event:   "Stop",
		File:    codexPath,
	}, "codex", "", srv.URL, 0)
	if out1 != (struct{}{}) {
		t.Fatalf("expected empty hook response, got %#v", out1)
	}
	out2 := remoteHook(HookInput{
		AGSession:  agSid,
		AGEvent:    "Stop",
		AGFile:     agPath,
		Workspaces: []string{nested},
	}, "antigravity", "", srv.URL, 0)
	if out2 != (struct{}{}) {
		t.Fatalf("expected empty hook response, got %#v", out2)
	}

	// Flush spool deterministically without waiting.
	pushed, skipped, failed, err := flushRemoteSpool(t.Context(), home, srv.URL, "codex", spoolDir, 0, 0)
	if err != nil || pushed != 2 || failed != 0 {
		t.Fatalf("flushRemoteSpool pushed=%d skipped=%d failed=%d err=%v", pushed, skipped, failed, err)
	}
	entries, _ := os.ReadDir(spoolDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			t.Fatalf("spool file not cleaned up: %s", e.Name())
		}
	}
	// Verify auto-created binding points to Git root "comet" with recall=true.
	b, ok := s.bindingFor(nested)
	if !ok || b.Root != repo || b.Project != "comet" || !b.Recall {
		t.Fatalf("expected git-root auto binding, got %+v ok=%v", b, ok)
	}
	if query(t, s, Filter{Q: "内存 LRU", Project: "comet"}).Total != 1 {
		t.Fatal("expected Codex remote Stop transcript in comet project")
	}
	if query(t, s, Filter{Q: "异步 Stop Hook", Project: "comet"}).Total != 1 {
		t.Fatal("expected Antigravity remote Stop transcript in comet project")
	}

	// Save a confirmed insight and verify global remote SessionStart hook recalls it!
	if _, err := s.capture(Capture{
		Project: "comet",
		Title:   "缓存决定",
		Text:    "统一采用内存 LRU 缓存策略。",
		Type:    "decision",
		Status:  "confirmed",
	}); err != nil {
		t.Fatal(err)
	}
	recalled := remoteHook(HookInput{
		Session: "recall-session-001",
		Root:    nested,
		Event:   "SessionStart",
	}, "codex", "", srv.URL, 0)
	rawRecall, _ := json.Marshal(recalled)
	if !strings.Contains(string(rawRecall), "内存 LRU") {
		t.Fatalf("expected global remote SessionStart to recall confirmed insight, got %s", string(rawRecall))
	}
}

func TestScopedSyncFilterAndNewOnly(t *testing.T) {
	s := testStore(t, nil)
	srv := httptest.NewServer(s.handler(localBase))
	defer srv.Close()

	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("OWNMEM_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))

	alpha := filepath.Join(home, "repos", "alpha")
	beta := filepath.Join(home, "repos", "beta")
	for _, d := range []string{alpha, beta} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}

	writeCodex := func(sid, cwd, text string, age time.Duration) string {
		p := filepath.Join(home, ".codex", "sessions", "rollout-2026-"+sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		raw := `{"type":"session_meta","payload":{"id":"` + sid + `","cwd":"` + cwd + `"}}
{"type":"event_msg","timestamp":"2026-12-16T08:00:00Z","payload":{"type":"user_message","message":"` + text + `"}}
`
		if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-age)
		_ = os.Chtimes(p, ts, ts)
		return p
	}
	writeCodex("019b0001-0000-7000-8000-000000000001", alpha, "alpha 历史会话内容", 10*time.Second)
	writeCodex("019b0001-0000-7000-8000-000000000002", beta, "beta 历史会话内容", 10*time.Second)

	// 1. Scoped sync with Workspace=alpha only uploads alpha, never beta.
	stateScoped := filepath.Join(t.TempDir(), "scoped.json")
	pushed, _, failed, err := syncOnceWithOptions(t.Context(), home, srv.URL, "codex", stateScoped, 0, syncOptions{Workspace: alpha})
	if err != nil || pushed != 1 || failed != 0 {
		t.Fatalf("scoped sync pushed=%d failed=%d err=%v", pushed, failed, err)
	}
	if a, b := query(t, s, Filter{Project: "alpha"}).Total, query(t, s, Filter{Project: "beta"}).Total; a != 1 || b != 0 {
		t.Fatalf("scoped workspace sync uploaded wrong sessions: alpha=%d beta=%d", a, b)
	}

	// 2. NewOnly baseline skips existing files, then uploads only a newly created session.
	stateNewOnly := filepath.Join(t.TempDir(), "new-only.json")
	p0, sk0, f0, err := syncOnceWithOptions(t.Context(), home, srv.URL, "codex", stateNewOnly, 0, syncOptions{NewOnly: true})
	if err != nil || p0 != 0 || sk0 != 2 || f0 != 0 {
		t.Fatalf("baseline new-only pushed=%d skipped=%d failed=%d err=%v", p0, sk0, f0, err)
	}
	if query(t, s, Filter{Project: "beta"}).Total != 0 {
		t.Fatal("baseline new-only uploaded historical beta session")
	}
	time.Sleep(10 * time.Millisecond)
	freshPath := writeCodex("019b0001-0000-7000-8000-000000000003", beta, "beta 基线后的新对话", 3*time.Second)
	st, err := loadSyncState(stateNewOnly)
	if err != nil {
		t.Fatal(err)
	}
	st.BaselineNano = time.Now().Add(-5 * time.Second).UnixNano()
	if err := saveSyncState(stateNewOnly, st); err != nil {
		t.Fatal(err)
	}
	_ = freshPath
	p1, _, f1, err := syncOnceWithOptions(t.Context(), home, srv.URL, "codex", stateNewOnly, 0, syncOptions{NewOnly: true})
	if err != nil || p1 != 1 || f1 != 0 {
		t.Fatalf("subsequent new-only pushed=%d failed=%d err=%v", p1, f1, err)
	}
	if got := query(t, s, Filter{Project: "beta"}).Total; got != 1 {
		t.Fatalf("expected new-only post-baseline session to upload into beta, got=%d", got)
	}
}

func TestRunSetupAndInstallScript(t *testing.T) {
	home := t.TempDir()
	// Pre-populate unrelated user configs to ensure non-destructive merge.
	codexDir := filepath.Join(home, ".codex")
	agDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(codexDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agDir, 0700); err != nil {
		t.Fatal(err)
	}
	origTOML := "[features]\nfoo = true\n\n[mcp_servers.other]\ncommand = \"other\"\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(origTOML), 0600); err != nil {
		t.Fatal(err)
	}
	origHooks := `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"aws-tool","timeout":60}]}]}}`
	if err := os.WriteFile(filepath.Join(codexDir, "hooks.json"), []byte(origHooks), 0600); err != nil {
		t.Fatal(err)
	}
	origAGMCP := `{"mcpServers":{"existing":{"command":"foo","args":[]}}}`
	if err := os.WriteFile(filepath.Join(agDir, "mcp_config.json"), []byte(origAGMCP), 0600); err != nil {
		t.Fatal(err)
	}

	opts := setupOptions{
		Server:    "https://mem.example.com",
		Client:    "all",
		SkipLogin: true,
		Binary:    "/usr/local/bin/ownmem",
		Home:      home,
	}
	rep, err := runSetup(t.Context(), opts)
	if err != nil || len(rep.Clients) != 2 || len(rep.Files) != 4 {
		t.Fatalf("runSetup rep=%+v err=%v", rep, err)
	}
	// Idempotent second run.
	if _, err := runSetup(t.Context(), opts); err != nil {
		t.Fatalf("second runSetup failed: %v", err)
	}

	tomlRaw, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if !strings.Contains(string(tomlRaw), "[mcp_servers.other]") || !strings.Contains(string(tomlRaw), "[mcp_servers.ownmem]") || !strings.Contains(string(tomlRaw), "https://mem.example.com") {
		t.Fatalf("unexpected codex config.toml:\n%s", string(tomlRaw))
	}
	hooksRaw, _ := os.ReadFile(filepath.Join(codexDir, "hooks.json"))
	if !strings.Contains(string(hooksRaw), "aws-tool") || strings.Count(string(hooksRaw), "ownmem -hook codex -server https://mem.example.com") != 3 {
		t.Fatalf("unexpected codex hooks.json:\n%s", string(hooksRaw))
	}
	agMCPRaw, _ := os.ReadFile(filepath.Join(agDir, "mcp_config.json"))
	if !strings.Contains(string(agMCPRaw), `"existing"`) || !strings.Contains(string(agMCPRaw), `"-mcp-client",`) || !strings.Contains(string(agMCPRaw), `"https://mem.example.com"`) {
		t.Fatalf("unexpected antigravity mcp_config.json:\n%s", string(agMCPRaw))
	}
	agHooksRaw, _ := os.ReadFile(filepath.Join(agDir, "hooks.json"))
	if strings.Count(string(agHooksRaw), "ownmem -hook antigravity -server https://mem.example.com") != 3 {
		t.Fatalf("unexpected antigravity hooks.json:\n%s", string(agHooksRaw))
	}

	// Verify GET /install.sh works without login cookie on public HTTPS origin and passes sh -n.
	s := testStore(t, nil)
	auth, err := openAccess(s.cfg.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.setPublicURL("https://mem.example.com"); err != nil {
		t.Fatal(err)
	}
	handler := s.serverHandler("https://mem.example.com", auth)
	req := httptest.NewRequest("GET", "https://mem.example.com/install.sh", nil)
	req.Host = "mem.example.com"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "SERVER=https://mem.example.com") || !strings.Contains(rec.Body.String(), "-setup -server") {
		t.Fatalf("unexpected /install.sh response code=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := exec.LookPath("sh"); err == nil {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = bytes.NewReader(rec.Body.Bytes())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install.sh failed POSIX syntax check: %v\n%s", err, string(out))
		}
	}
}
