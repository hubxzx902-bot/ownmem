package verblore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSyncDebounce(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()

	cfg := s.cfg.active.Load().Settings
	cfg.Summary.Mode = "worker"
	cfg.AutoConsolidate = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	liveAt := now.Add(-5 * time.Second).Format(time.RFC3339)
	rLive, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "db-live-1", Client: "Codex", SessionID: "sess-live",
		Project: "demo", Title: "实时对话防抖", At: liveAt,
		Revision: float64(now.Unix()),
		Messages: []Message{
			{Role: "user", Text: "我决定先用 SQLite 方案", At: liveAt},
			{Role: "assistant", Text: "好的，已记录。", At: liveAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var retryLive string
	if err := s.db.QueryRow("SELECT retry_at FROM knowledge_jobs WHERE memory=?", rLive.ID).Scan(&retryLive); err != nil {
		t.Fatal(err)
	}
	if retryLive == "" || retryLive <= stamp() {
		t.Fatalf("expected live synced session to be debounced into the future, got retry_at=%q", retryLive)
	}

	// Claim should skip the debounced live session.
	claim, err := s.claimWorkerJob(t.Context(), WorkerClaimRequest{Worker: "mac-a"})
	if err != nil {
		t.Fatal(err)
	}
	if !claim.Enabled || claim.Job != nil {
		t.Fatalf("expected debounced live job not to be claimed immediately, got %+v", claim)
	}

	// Historical synced conversation (older than 5 minutes) should be immediately claimable.
	oldAt := now.Add(-2 * time.Hour).Format(time.RFC3339)
	rOld, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "db-old-1", Client: "Antigravity", SessionID: "sess-old",
		Project: "demo", Title: "历史对话立即入队", At: oldAt,
		Messages: []Message{
			{Role: "user", Text: "我决定以后统一走本机 CLI 整理记忆", At: oldAt},
			{Role: "assistant", Text: "收到。", At: oldAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var retryOld string
	if err := s.db.QueryRow("SELECT retry_at FROM knowledge_jobs WHERE memory=?", rOld.ID).Scan(&retryOld); err != nil {
		t.Fatal(err)
	}
	if retryOld != "" {
		t.Fatalf("expected historical synced session to have empty retry_at, got %q", retryOld)
	}
	claim2, err := s.claimWorkerJob(t.Context(), WorkerClaimRequest{Worker: "mac-a"})
	if err != nil || claim2.Job == nil || claim2.Job.MemoryID != rOld.ID {
		t.Fatalf("expected historical job %s to be claimed immediately, got %+v err=%v", rOld.ID, claim2, err)
	}
}

func TestCacheHitBillingAnd5xxRefund(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()

	mode := "deepseek"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "deepseek":
			fmt.Fprint(w, `{"choices":[{"message":{"content":"缓存命中结果"}}],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":90,"completion_tokens":10}}`)
		case "openai":
			fmt.Fprint(w, `{"choices":[{"message":{"content":"OpenAI 缓存结果"}}],"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":80}}}`)
		case "503":
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":"overloaded"}`)
		}
	}))
	defer srv.Close()

	cfg := s.cfg.active.Load().Settings
	cfg.Monthly = 10
	cfg.Summary = Provider{
		Mode:          "external",
		ExternalBase:  srv.URL,
		ExternalModel: "test-model",
		InputRate:     2,
		OutputRate:    8,
	}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	call := providerCall{store: s, config: s.cfg.active.Load(), provider: s.cfg.active.Load().Summary}
	if _, err := call.summarize(t.Context(), "测试缓存计费"); err != nil {
		t.Fatal(err)
	}
	var used int64
	if err := s.db.QueryRow("SELECT amount FROM spend WHERE month=?", month()).Scan(&used); err != nil {
		t.Fatal(err)
	}
	// DeepSeek cache hit: (10 + 90*0.1)*2 + 10*8 = 38 + 80 = 118 micro-yuan (vs 280 without cache)
	if used != 118 {
		t.Fatalf("expected DeepSeek cache-aware spend 118, got %d", used)
	}

	mode = "openai"
	if _, err := call.summarize(t.Context(), "测试 OpenAI 缓存计费"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT amount FROM spend WHERE month=?", month()).Scan(&used); err != nil {
		t.Fatal(err)
	}
	// OpenAI cached_tokens: (20 + 80*0.25)*2 + 10*8 = 80 + 80 = 160; total = 118 + 160 = 278
	if used != 278 {
		t.Fatalf("expected cumulative spend 278, got %d", used)
	}

	mode = "503"
	if _, err := call.summarize(t.Context(), "测试 503 退费"); err == nil {
		t.Fatal("expected 503 error")
	}
	if err := s.db.QueryRow("SELECT amount FROM spend WHERE month=?", month()).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used != 278 {
		t.Fatalf("expected 503 failure to refund pre-reserved spend and stay at 278, got %d", used)
	}
}

func TestWorkerEndToEndAndDualCLIFailover(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "mem.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()

	var uv int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&uv); err != nil || uv != 16 {
		t.Fatalf("expected schema user_version 16, got %d err=%v", uv, err)
	}

	auth, err := openAccess(dir)
	if err != nil {
		t.Fatal(err)
	}
	token, err := readAccessKey(filepath.Join(dir, "auth", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}

	cfg := s.cfg.active.Load().Settings
	cfg.Summary.Mode = "worker"
	cfg.AutoConsolidate = true
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	if !s.autoExtractEnabled() {
		t.Fatal("expected autoExtractEnabled() to be true in worker mode")
	}

	srv := httptest.NewServer(s.serverHandler("http://127.0.0.1", auth))
	defer srv.Close()

	// Seed 2 historical memories (so both are immediately due).
	oldAt := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	r1, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "wk-1", Client: "Codex", SessionID: "wk-session-1",
		Project: "Verblore", Title: "Codex 整理测试", At: oldAt,
		Messages: []Message{
			{Role: "user", Text: "后续统一改用本机 Codex CLI 免费整理云端记忆，不再调用外部整理 API。", At: oldAt},
			{Role: "assistant", Text: "好的，已确认。", At: oldAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.syncSession(t.Context(), SyncSessionRequest{
		Device: "mac", BatchKey: "wk-2", Client: "Antigravity", SessionID: "wk-session-2",
		Project: "Verblore", Title: "Antigravity 容错切换测试", At: oldAt,
		Messages: []Message{
			{Role: "user", Text: "双端都登录时自动容错切换会更省心，遇到限额就切另一家。", At: oldAt},
			{Role: "assistant", Text: "没问题。", At: oldAt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify lease mutual exclusion directly.
	c1, err := s.claimWorkerJob(t.Context(), WorkerClaimRequest{Worker: "mac-1", LeaseSeconds: 180})
	if err != nil || c1.Job == nil || c1.Job.MemoryID != r1.ID {
		t.Fatalf("expected claim 1 to get %s, got %+v err=%v", r1.ID, c1, err)
	}
	c2, err := s.claimWorkerJob(t.Context(), WorkerClaimRequest{Worker: "mac-2", LeaseSeconds: 180})
	if err != nil || c2.Job == nil || c2.Job.MemoryID != r2.ID {
		t.Fatalf("expected claim 2 to get %s (not duplicate %s), got %+v err=%v", r2.ID, r1.ID, c2, err)
	}
	c3, err := s.claimWorkerJob(t.Context(), WorkerClaimRequest{Worker: "mac-3", LeaseSeconds: 180})
	if err != nil || c3.Job != nil {
		t.Fatalf("expected no remaining unleased jobs, got %+v err=%v", c3, err)
	}
	// Release both leases cleanly before running the CLI worker client.
	_ = s.failWorkerJob(t.Context(), WorkerFailRequest{Worker: "mac-1", MemoryID: r1.ID, Digest: c1.Job.Digest, ReleaseOnly: true})
	_ = s.failWorkerJob(t.Context(), WorkerFailRequest{Worker: "mac-2", MemoryID: r2.ID, Digest: c2.Job.Digest, ReleaseOnly: true})
	// Reset retry_at so worker client can claim them immediately in test.
	if _, err := s.db.Exec("UPDATE knowledge_jobs SET retry_at=''"); err != nil {
		t.Fatal(err)
	}

	// Run Worker client with BOTH codex and antigravity available:
	// - Job 1 succeeds on codex
	// - Job 2 simulates 429 rate limit on codex -> seamlessly fails over to antigravity (agy)!
	codexCalls := 0
	agyCalls := 0
	rep, err := runWorkerOnce(t.Context(), WorkerOptions{
		Server:     srv.URL,
		Backend:    "auto",
		MaxJobs:    5,
		Timeout:    15 * time.Second,
		WorkerName: "macbook-pro",
		StateDir:   filepath.Join(dir, "wstate"),
		Token:      token,
		HTTPClient: srv.Client(),
		LookBinary: func(name string) (string, bool) {
			if name == "codex" {
				return "/fake/codex", true
			}
			if name == "agy" {
				return "/fake/agy", true
			}
			return "", false
		},
		ProbeAGY: func(ctx context.Context, bin string) bool { return bin == "/fake/agy" },
		ExecCommand: func(ctx context.Context, bin string, args []string, workDir, stdin string, env []string) (string, string, error) {
			if !slices.Contains(env, workerSubprocessEnv+"=1") {
				t.Errorf("expected %s=1 in subprocess env", workerSubprocessEnv)
			}
			if bin == "/fake/codex" {
				codexCalls++
				if !slices.Contains(args, "--ephemeral") || !slices.Contains(args, "--ignore-user-config") {
					t.Errorf("expected codex anti-recursion flags, got %v", args)
				}
				if !strings.Contains(stdin, workerPromptSentinel) {
					t.Errorf("expected worker sentinel in codex stdin")
				}
				if codexCalls == 2 {
					return "", "HTTP 429 rate limit exceeded", errors.New("exit status 1")
				}
				// Find -o outPath and write strict JSON response.
				outIdx := slices.Index(args, "-o")
				if outIdx < 0 || outIdx+1 >= len(args) {
					t.Fatalf("missing -o flag in codex args: %v", args)
				}
				payload := `{"items":[{"action":"add","target_id":"","type":"decision","scope":"project","entity":"Verblore","topic":"本机整理策略","statement":"使用本机 Codex CLI 免费整理记忆。","reason":"用户明确决定","seq":0}],"handoff":{"goal":"启用本机 CLI 整理","decisions":"改用本机 Codex CLI","next_steps":"部署验证","keywords":["Verblore","CLI"]},"mentions":[{"name":"Verblore","seq":0,"kind":"object"}],"retention":"keep","retention_reason":""}`
				if err := os.WriteFile(args[outIdx+1], []byte(payload), 0600); err != nil {
					return "", "", err
				}
				return "", "", nil
			}
			if bin == "/fake/agy" {
				agyCalls++
				if !slices.Contains(args, "--output-format") || !slices.Contains(args, "--json-schema") || !slices.Contains(args, "--disable-slash-commands") {
					t.Errorf("expected agy headless flags, got %v", args)
				}
				pIdx := slices.Index(args, "-p")
				if pIdx < 0 || !strings.Contains(args[pIdx+1], workerPromptSentinel) {
					t.Errorf("expected worker sentinel in agy prompt")
				}
				envJSON := map[string]any{
					"conversation_id": "agy-conv-1",
					"status":          "SUCCESS",
					"structured_output": map[string]any{
						"items": []map[string]any{{
							"action": "add", "target_id": "", "type": "preference", "scope": "global",
							"entity": "", "topic": "双端容错切换", "statement": "偏好在 Codex 与 Antigravity 双端都登录时自动容错切换。",
							"reason": "用户偏好", "seq": 0,
						}},
						"handoff": map[string]any{
							"goal": "配置双端容错切换", "decisions": "开启自动降级", "next_steps": "", "keywords": []string{"Antigravity", "Codex"},
						},
						"mentions":         []any{},
						"retention":        "keep",
						"retention_reason": "",
					},
				}
				raw, _ := json.Marshal(envJSON)
				return string(raw), "", nil
			}
			return "", "", fmt.Errorf("unexpected bin %s", bin)
		},
	})
	if err != nil {
		t.Fatalf("runWorkerOnce failed: %v", err)
	}
	if rep.Claimed != 2 || rep.Completed != 2 || rep.Failed != 0 {
		t.Fatalf("unexpected worker report: %+v", rep)
	}
	if codexCalls != 2 || agyCalls != 1 {
		t.Fatalf("expected 2 codex attempts and 1 agy failover, got codex=%d agy=%d", codexCalls, agyCalls)
	}
	if !slices.Equal(rep.Used, []string{"codex", "antigravity"}) {
		t.Fatalf("expected used backends [codex antigravity], got %v", rep.Used)
	}

	// Verify both memories produced inferred insights and worker_state recorded completion.
	ins1, _ := insights(s.db, "i.memory=? AND i.valid=1", r1.ID)
	ins2, _ := insights(s.db, "i.memory=? AND i.valid=1", r2.ID)
	if len(ins1) != 1 || ins1[0].Status != "inferred" || ins1[0].Topic != "本机整理策略" {
		t.Fatalf("unexpected insight from codex worker: %+v", ins1)
	}
	if len(ins2) != 1 || ins2[0].Status != "inferred" || ins2[0].Scope != "global" {
		t.Fatalf("unexpected insight from agy failover worker: %+v", ins2)
	}
	ws := s.workerStatus(t.Context())
	if !ws.Enabled || ws.Completed != 2 || ws.Device != "macbook-pro" || ws.Backend != "antigravity" || ws.PendingJobs != 0 {
		t.Fatalf("unexpected worker status: %+v", ws)
	}
}

func TestWorkerRecursionGuards(t *testing.T) {
	t.Setenv(workerSubprocessEnv, "1")
	out := remoteHook(HookInput{Event: "UserPromptSubmit", Session: "s1", Prompt: "之前怎么定的？"}, "codex", t.TempDir(), "https://mem.example.com", 0)
	if _, ok := out.(struct{}); !ok {
		t.Fatalf("expected empty hook output under %s=1, got %#v", workerSubprocessEnv, out)
	}
	if !isWorkerTranscript([]Message{{Role: "user", Text: workerPromptSentinel + "\n请抽取结论"}}) {
		t.Fatal("expected worker prompt sentinel to be detected")
	}
	if isWorkerTranscript([]Message{{Role: "user", Text: "普通用户问题"}}) {
		t.Fatal("did not expect normal conversation to match worker sentinel")
	}
}

func TestSetupInstallsWorkerSchedule(t *testing.T) {
	macHome := t.TempDir()
	repMac, err := runSetup(t.Context(), setupOptions{
		Server:       "https://mem.example.com",
		Client:       "all",
		SkipLogin:    true,
		SkipSchedule: true,
		Binary:       "/usr/local/bin/verblore",
		Home:         macHome,
		PlatformOS:   "darwin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if repMac.WorkerBackend != "auto" || !strings.HasSuffix(repMac.WorkerSchedule, ".plist") {
		t.Fatalf("expected macOS LaunchAgent plist, got %+v", repMac)
	}
	plistRaw, err := os.ReadFile(repMac.WorkerSchedule)
	if err != nil {
		t.Fatal(err)
	}
	plist := string(plistRaw)
	if !strings.Contains(plist, "-worker-once") || !strings.Contains(plist, "https://mem.example.com") || !strings.Contains(plist, "/opt/homebrew/bin") {
		t.Fatalf("unexpected LaunchAgent plist content:\n%s", plist)
	}

	linuxHome := t.TempDir()
	repLinux, err := runSetup(t.Context(), setupOptions{
		Server:        "https://mem.example.com",
		Client:        "codex",
		SkipLogin:     true,
		SkipSchedule:  true,
		Binary:        "/usr/local/bin/verblore",
		Home:          linuxHome,
		WorkerBackend: "antigravity,codex",
		PlatformOS:    "linux",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(repLinux.WorkerSchedule, ".timer") {
		t.Fatalf("expected linux systemd timer, got %+v", repLinux)
	}
	svcPath := strings.TrimSuffix(repLinux.WorkerSchedule, ".timer") + ".service"
	svcRaw, err := os.ReadFile(svcPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(svcRaw), "-worker-backend 'antigravity,codex'") {
		t.Fatalf("unexpected systemd service content:\n%s", string(svcRaw))
	}

	script := renderInstallScript("https://mem.example.com")
	if !strings.Contains(script, "--worker-backend") || !strings.Contains(script, "--no-worker") || !strings.Contains(script, `-worker-backend "$WORKER_BACKEND"`) {
		t.Fatalf("expected install.sh to forward worker-backend flag")
	}
}

func TestGeminiCLIBackendExecutionAndFailover(t *testing.T) {
	list, err := parseWorkerBackendList("auto")
	if err != nil || !slices.Equal(list, []string{"codex", "gemini", "antigravity"}) {
		t.Fatalf("unexpected auto backend order: %v err=%v", list, err)
	}
	list2, err := parseWorkerBackendList("codex,gemini")
	if err != nil || !slices.Equal(list2, []string{"codex", "gemini"}) {
		t.Fatalf("unexpected explicit backend list: %v err=%v", list2, err)
	}

	job := WorkerJob{
		MemoryID:     "m_gem",
		Digest:       "d_gem",
		JobMode:      "full",
		Project:      "demo",
		Title:        "Gemini Worker 测试",
		SystemPrompt: "extract json",
		UserPrompt:   "hello",
		Schema:       workerConsolidationSchema(),
	}
	var gotArgs []string
	var gotStdin string
	raw, err := executeJobWithBackend(t.Context(), resolvedBackend{Name: "gemini", Bin: "/usr/bin/gemini"}, job, "gemini-2.5-flash", 30*time.Second, func(_ context.Context, _ string, args []string, _ string, stdin string, _ []string) (string, string, error) {
		gotArgs = args
		gotStdin = stdin
		return `{"response":"{\"items\":[],\"handoff\":{\"goal\":\"\",\"decisions\":\"\",\"next_steps\":\"\",\"keywords\":[]},\"mentions\":[],\"retention\":\"keep\",\"retention_reason\":\"\"}"}`, "", nil
	})
	if err != nil {
		t.Fatalf("gemini backend failed: %v", err)
	}
	if !slices.Contains(gotArgs, "-o") || !slices.Contains(gotArgs, "json") || !slices.Contains(gotArgs, "plan") || !slices.Contains(gotArgs, "gemini-2.5-flash") {
		t.Fatalf("unexpected gemini args: %v", gotArgs)
	}
	if !strings.Contains(gotStdin, workerPromptSentinel) || !strings.Contains(gotStdin, "JSON Schema") {
		t.Fatalf("expected worker prompt sentinel and schema in stdin")
	}
	if !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("expected unwrapped response json, got %q", raw)
	}
}
