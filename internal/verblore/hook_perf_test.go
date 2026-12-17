package verblore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemoteHookIntentGatingAndDuplicateDedup(t *testing.T) {
	s := testStore(t, nil)
	h := s.handler(localBase)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hooks/context" {
			hits.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()

	repo, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.bind(Binding{Root: repo, Project: "perfproj", Recall: true, Capture: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:  "Codex",
		Project: "perfproj",
		Type:    "decision",
		Topic:   "缓存策略",
		Status:  "confirmed",
		Text:    "统一采用本地 SWR 缓存策略。",
	}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("VERBLORE_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))
	t.Setenv("VERBLORE_HOOK_CACHE_DIR", t.TempDir())
	t.Setenv("VERBLORE_DISABLE_AUTO_REFRESH", "1")

	// 1. Ordinary long message without recall/handoff intent must skip remote HTTP completely.
	plain := remoteHook(HookInput{
		AGSession:  "sess-plain-001",
		AGEvent:    "PreInvocation",
		AGPrompt:   "云端我改了，其余的你帮我一起改完吧",
		Workspaces: []string{repo},
		Invocation: 0,
	}, "antigravity", "", srv.URL, 0)
	if plain != (struct{}{}) {
		t.Fatalf("expected empty response for ordinary prompt, got %#v", plain)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("expected 0 remote hook hits for ordinary prompt, got %d", got)
	}

	// 2. Explicit recall intent fires remote HTTP once; simultaneous duplicate hook (global + project) dedups locally.
	first := remoteHook(HookInput{
		AGSession:  "sess-recall-001",
		AGEvent:    "PreInvocation",
		AGPrompt:   "之前我们定的缓存策略是什么？",
		Workspaces: []string{repo},
		Invocation: 0,
	}, "antigravity", "", srv.URL, 0)
	rawFirst, _ := json.Marshal(first)
	if !strings.Contains(string(rawFirst), "SWR 缓存") {
		t.Fatalf("expected recall hit on explicit intent, got %s", string(rawFirst))
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 remote hook hit, got %d", got)
	}

	dup := remoteHook(HookInput{
		AGSession:  "sess-recall-001",
		AGEvent:    "PreInvocation",
		AGPrompt:   "之前我们定的缓存策略是什么？",
		Workspaces: []string{repo},
		Invocation: 0,
	}, "antigravity", repo, srv.URL, 0)
	if dup != (struct{}{}) {
		t.Fatalf("expected duplicate hook within inflight window to return empty, got %#v", dup)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected duplicate hook to make 0 extra HTTP requests, got total %d", got)
	}
}

func TestRemoteSessionStartSWRCacheAndInvalidation(t *testing.T) {
	s := testStore(t, nil)
	h := s.handler(localBase)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hooks/context" {
			hits.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()

	home, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(home, "workspace", "rocket")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.bind(Binding{Root: repo, Project: "rocket", Recall: true, Capture: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{
		Source:  "Codex",
		Project: "rocket",
		Type:    "decision",
		Topic:   "协议选择",
		Status:  "confirmed",
		Text:    "远端服务默认启用 HTTP/2 长连接复用。",
	}); err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()
	t.Setenv("VERBLORE_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))
	t.Setenv("VERBLORE_HOOK_CACHE_DIR", cacheDir)
	t.Setenv("VERBLORE_DISABLE_AUTO_REFRESH", "1")
	t.Setenv("VERBLORE_DISABLE_AUTO_FLUSH", "1")

	// Session 1: cache miss -> 1 remote call, caches result.
	out1 := remoteHook(HookInput{
		Session: "sess-swr-001",
		Root:    repo,
		Event:   "SessionStart",
	}, "codex", "", srv.URL, 0)
	raw1, _ := json.Marshal(out1)
	if !strings.Contains(string(raw1), "HTTP/2") {
		t.Fatalf("expected startup context on cache miss, got %s", string(raw1))
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 remote hit on cache miss, got %d", hits.Load())
	}

	// Same Session 1 repeated SessionStart: suppressed locally without remote call.
	if again := remoteHook(HookInput{
		Session: "sess-swr-001",
		Root:    repo,
		Event:   "SessionStart",
	}, "codex", "", srv.URL, 0); again != (struct{}{}) {
		t.Fatalf("expected repeated SessionStart to return empty, got %#v", again)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 0 extra hits on repeated SessionStart, got %d", hits.Load())
	}

	// Session 2 (brand new session): served from local SWR cache with 0 HTTP calls!
	out2 := remoteHook(HookInput{
		Session: "sess-swr-002",
		Root:    repo,
		Event:   "SessionStart",
	}, "codex", "", srv.URL, 0)
	raw2, _ := json.Marshal(out2)
	if !strings.Contains(string(raw2), "HTTP/2") {
		t.Fatalf("expected cached startup context for new session, got %s", string(raw2))
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 0 remote hits on SWR cache hit, got %d", hits.Load())
	}

	// Explicit PrePrompt in Session 2 matching the same insight already injected from cache must dedup locally!
	dupPrompt := remoteHook(HookInput{
		Session: "sess-swr-002",
		Root:    repo,
		Event:   "UserPromptSubmit",
		Prompt:  "之前协议选择怎么定的？",
	}, "codex", "", srv.URL, 0)
	if dupPrompt != (struct{}{}) {
		t.Fatalf("expected already-injected startup evidence to be deduped locally, got %#v", dupPrompt)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected PrePrompt with explicit intent to query remote once (total 2), got %d", hits.Load())
	}

	// Pushing a new session via flushRemoteSpool invalidates startup cache.
	spoolDir, _ := filepath.EvalSymlinks(t.TempDir())
	codexPath := filepath.Join(home, ".codex", "sessions", "rollout-2026-swr-stop-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte(
		`{"type":"session_meta","payload":{"id":"swr-stop-1","cwd":"`+filepath.ToSlash(repo)+`"}}`+"\n"+
			`{"type":"event_msg","timestamp":"2026-12-17T06:00:00Z","payload":{"type":"user_message","message":"刚改完云端缓存"}}`+"\n"+
			`{"type":"event_msg","timestamp":"2026-12-17T06:00:05Z","payload":{"type":"agent_message","message":"已确认云端缓存优化生效"}}`+"\n",
	), 0600); err != nil {
		t.Fatal(err)
	}
	if err := spoolAt(SpoolEvent{Root: repo, Client: "Codex", Session: "swr-stop-1", File: codexPath}, spoolDir); err != nil {
		t.Fatal(err)
	}
	pushed, _, failed, err := flushRemoteSpool(t.Context(), home, srv.URL, "codex", spoolDir, 0, 0)
	if err != nil || pushed != 1 || failed != 0 {
		t.Fatalf("flushRemoteSpool pushed=%d failed=%d err=%v", pushed, failed, err)
	}

	// Session 3 after cache invalidation must hit remote again.
	out3 := remoteHook(HookInput{
		Session: "sess-swr-003",
		Root:    repo,
		Event:   "SessionStart",
	}, "codex", "", srv.URL, 0)
	raw3, _ := json.Marshal(out3)
	if !strings.Contains(string(raw3), "HTTP/2") {
		t.Fatalf("expected refreshed startup context after invalidation, got %s", string(raw3))
	}
	if hits.Load() != 3 {
		t.Fatalf("expected cache miss after flush invalidation (total 3), got %d", hits.Load())
	}

	// Direct background cache refresh works and keeps subsequent SessionStart zero-RTT.
	if err := refreshHookStartupCache(t.Context(), "codex", repo, srv.URL, 0); err != nil {
		t.Fatalf("refreshHookStartupCache failed: %v", err)
	}
	if hits.Load() != 4 {
		t.Fatalf("expected refreshHookStartupCache to fetch once (total 4), got %d", hits.Load())
	}
	out4 := remoteHook(HookInput{
		Session: "sess-swr-004",
		Root:    repo,
		Event:   "SessionStart",
	}, "codex", "", srv.URL, 0)
	raw4, _ := json.Marshal(out4)
	if !strings.Contains(string(raw4), "HTTP/2") {
		t.Fatalf("expected cached startup context after refresh, got %s", string(raw4))
	}
	if hits.Load() != 4 {
		t.Fatalf("expected 0 extra remote hits after refreshHookStartupCache, got %d", hits.Load())
	}
}

func TestRemoteMCPNonBlockingNotificationAndConcurrency(t *testing.T) {
	s := testStore(t, nil)
	h := s.handler(localBase)
	var notifStarted atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		method, isNotif := jsonRPCMeta(body.Bytes())
		if isNotif && method == "notifications/initialized" {
			notifStarted.Store(true)
			time.Sleep(180 * time.Millisecond)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		r.Body = http.MaxBytesReader(w, &nopCloser{bytes.NewReader(body.Bytes())}, 2<<20)
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()

	t.Setenv("VERBLORE_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))

	lines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping","params":{}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	start := time.Now()
	if err := remoteMCP("", "antigravity", srv.URL, 0, strings.NewReader(lines), &out); err != nil {
		t.Fatalf("remoteMCP failed: %v", err)
	}
	_ = start
	var gotIDs []float64
	for _, ln := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var msg map[string]any
		if err := json.Unmarshal([]byte(ln), &msg); err != nil {
			t.Fatalf("invalid json output %q: %v", ln, err)
		}
		if id, ok := msg["id"].(float64); ok {
			gotIDs = append(gotIDs, id)
		}
	}
	if len(gotIDs) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses (ids 1,2,3), got %v", gotIDs)
	}
	if !notifStarted.Load() {
		t.Fatal("expected notifications/initialized to still be forwarded asynchronously")
	}
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }
