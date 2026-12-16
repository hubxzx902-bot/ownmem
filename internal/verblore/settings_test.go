package verblore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestModelsAndBudget(t *testing.T) {
	var requests atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload object
		if json.NewDecoder(r.Body).Decode(&payload) != nil {
			t.Error("bad request")
		}
		if r.Header.Get("Authorization") != "Bearer not-a-real-key" {
			t.Error("missing credential")
		}
		switch r.URL.Path {
		case "/v1/embeddings":
			input := list(payload["input"])
			vectors := make([]object, len(input))
			for i := range input {
				vectors[i] = object{"index": len(input) - 1 - i, "embedding": []float32{3, 4}}
			}
			json.NewEncoder(w).Encode(object{"data": vectors, "usage": object{"prompt_tokens": 10}})
		case "/v1/chat/completions":
			if len(list(payload["messages"])) != 2 || str(payload["model"]) != "notes" {
				t.Error("wrong summary request")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"确认的方案"}}],"usage":{"prompt_tokens":100,"completion_tokens":30}}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer fake.Close()
	local, err := newEngine("http://127.0.0.1:11434", "locally-installed")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, local)
	id := addExample(t, s, Capture{Text: "本机原文不允许改写"})
	cfg := s.cfg.active.Load().Settings
	if cfg.Embedding.Mode != "local" || cfg.Summary.Mode != "local" || requests.Load() != 0 {
		t.Fatal("unsafe defaults")
	}
	cfg.Embedding = Provider{Mode: "external", ExternalBase: fake.URL + "/v1", ExternalModel: "embed", InputRate: 1, Key: "not-a-real-key"}
	cfg.Summary = Provider{Mode: "external", ExternalBase: fake.URL + "/v1", ExternalModel: "notes", InputRate: 1, OutputRate: 4, Key: "not-a-real-key"}
	if err := s.apply(cfg, true); err == nil {
		t.Fatal("unconsented background indexing")
	}
	cfg.Confirm = true
	if err = s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("configuration validation sent data")
	}
	fi, err := os.Stat(filepath.Join(s.cfg.dir, "settings.json"))
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("insecure settings file permissions", err)
	}
	if n, err := s.embedBatch(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	hits := query(t, s, Filter{Q: "与原文完全不同"})
	if hits.Mode != "hybrid" || hits.Total != 1 || hits.Hits[0].Match != "semantic" {
		t.Fatal(hits)
	}
	v, err := s.summary(t.Context(), id)
	if err != nil || v != "确认的方案" {
		t.Fatal(v, err)
	}
	m, _ := readMemory(s.db, id)
	if s.enrich(&m) != nil || m.Summary != v || m.Messages[0].Text != "本机原文不允许改写" {
		t.Fatal("raw document changed")
	}
	var used int64
	if err := s.db.QueryRow("SELECT amount FROM spend WHERE month=?", month()).Scan(&used); err != nil || used != 240 {
		t.Fatal(used, err)
	}
	h := s.handler("http://localhost")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/settings", nil))
	if strings.Contains(w.Body.String(), "not-a-real-key") || !strings.Contains(w.Body.String(), `"hasKey":true`) {
		t.Fatal("credential returned from API")
	}
	withoutKey := masked(s.cfg.active.Load().Settings)
	withoutKey.Monthly = 0
	if err := s.apply(withoutKey, true); err != nil {
		t.Fatal(err)
	}
	before := requests.Load()
	if _, err = s.summary(t.Context(), id); err == nil {
		t.Fatal("ignored cap")
	}
	if got := query(t, s, Filter{Q: "本机原文"}); got.Mode != "keyword" || got.Total != 1 {
		t.Fatal(got)
	}
	if requests.Load() != before {
		t.Fatal("made a model request over budget")
	}
	// Secrets may be reused only with the exact same endpoint.
	withoutKey.Summary.ExternalBase = "https://different.example/v1"
	if err := s.apply(withoutKey, true); err == nil {
		t.Fatal("changed endpoint reused a previous API key")
	}
	withoutKey.Summary.Mode = "local"
	withoutKey.Summary.Model = "test"
	withoutKey.Summary.Base = "http://127.0.0.1:11434"
	withoutKey.Embedding.Mode = "off"
	if err = s.apply(withoutKey, true); err != nil {
		t.Fatal(err)
	}
	if s.cfg.active.Load().Summary.Key != "" {
		t.Fatal("retained previous endpoint secret")
	}
	if s.embedder() != nil {
		t.Fatal("failed to disable external embeddings")
	}
}

func TestSettingsPersistenceAndLocalSummary(t *testing.T) {
	var testData string
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.Path != "/api/chat" {
			t.Error("unexpected request to local model")
		}
		body, _ := io.ReadAll(r.Body)
		testData = string(body)
		fmt.Fprint(w, `{"message":{"content":"{\"用户需求\":\"本地结果\",\"明确决定\":\"\",\"助手建议\":\"\",\"待确认事项\":\"\"}"}}`)
	}))
	defer local.Close()
	s := testStore(t, nil)
	config := s.cfg.active.Load().Settings
	config.Summary.Base = local.URL
	config.Summary.ExternalBase = "https://example.org/v1"
	config.Summary.Key = "offline-value"
	config.Summary.Model = "local-model"
	config.Inbox = true
	if err := s.apply(config, true); err != nil {
		t.Fatal(err)
	}
	id := addExample(t, s, Capture{Text: "这段文字只用来做机器测试"})
	if _, err := s.summary(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(testData, "这段文字只用来做机器测试") {
		t.Fatal("unexpected local content")
	}
	snapshot := filepath.Join(t.TempDir(), "backup.sqlite")
	if err := s.backup(snapshot); err != nil {
		t.Fatal(err)
	}
	bytes, _ := os.ReadFile(snapshot)
	if strings.Contains(string(bytes), "offline-value") {
		t.Fatal("secret included in database snapshot")
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(filepath.Join(s.cfg.dir, "test.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if !reopened.cfg.active.Load().Inbox || reopened.cfg.active.Load().Summary.Model != "local-model" {
		t.Fatal("settings not restored")
	}
}

func TestExternalNoRedirect(t *testing.T) {
	var redirected atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Store(true) }))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 307) }))
	defer first.Close()
	s := testStore(t, nil)
	cfg := s.cfg.active.Load().Settings
	cfg.Summary = Provider{Mode: "external", ExternalModel: "test", ExternalBase: first.URL, InputRate: 2, OutputRate: 5}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	id := addExample(t, s, Capture{Text: "合成测试"})
	if _, err := s.summary(t.Context(), id); err == nil || redirected.Load() {
		t.Fatal("redirected request", err)
	}
}

func TestPendingEvidence(t *testing.T) {
	if got := confirmedOnly("保留副本；重试时间待定"); got != "保留副本" {
		t.Fatal(got)
	}
	turns := []Message{
		{Role: "user", Text: "离线策略待定。"},
		{Role: "assistant", Text: "我建议采用自动合并。重试时间待定。"},
		{Role: "user", Text: "采用冲突副本，第一版不自动合并。"},
		{Role: "assistant", Text: "是否合并待确认。"},
	}
	if text := pendingQuotes(turns); text != "" {
		t.Fatal("inferred open item", text)
	}
	turns = append(turns, Message{Role: "user", Text: "按刚才的决定执行。重试时间还没定。"})
	if got := pendingQuotes(turns); got != "重试时间还没定" {
		t.Fatal(got)
	}
}

func TestMultipleModelProfilesPreserveAndSwitch(t *testing.T) {
	var seenAuth, seenModel string
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel = str(body["model"])
		fmt.Fprint(w, `{"choices":[{"message":{"content":"来自模型A"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel = str(body["model"])
		fmt.Fprint(w, `{"choices":[{"message":{"content":"来自模型B"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer srvB.Close()

	s := testStore(t, nil)
	id := addExample(t, s, Capture{Text: "多模型配置切换测试原文"})

	// 1. Save two summary profiles (A and B) with distinct keys; activate A.
	cfg := s.cfg.active.Load().Settings
	cfg.Summary = Provider{Mode: "external", ExternalBase: srvA.URL, ExternalModel: "model-a", Key: "secret-key-a", InputRate: 1, OutputRate: 2}
	cfg.Profiles.Summary = []ModelProfile{
		{ID: "p_a", Name: "配置A", Mode: "external", ExternalBase: srvA.URL, ExternalModel: "model-a", Key: "secret-key-a", InputRate: 1, OutputRate: 2},
		{ID: "p_b", Name: "配置B", Mode: "external", ExternalBase: srvB.URL, ExternalModel: "model-b", Key: "secret-key-b", InputRate: 3, OutputRate: 6},
	}
	cfg.Profiles.ActiveSummary = "p_a"
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}

	// Verify GET /api/settings masks keys on BOTH active provider and ALL saved profiles.
	h := s.handler(localBase)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", localBase+"/api/settings", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret-key-a") || strings.Contains(w.Body.String(), "secret-key-b") {
		t.Fatalf("profile secret leaked in API response: %d %s", w.Code, w.Body.String())
	}

	// Active model is A.
	out, err := s.summary(t.Context(), id)
	if err != nil || out != "来自模型A" || seenAuth != "Bearer secret-key-a" || seenModel != "model-a" {
		t.Fatalf("profile A call failed: out=%q auth=%q model=%q err=%v", out, seenAuth, seenModel, err)
	}

	// 2. Switch active profile to B WITHOUT re-sending either key (just like the masked web UI).
	switched := masked(s.cfg.active.Load().Settings)
	switched.Profiles.ActiveSummary = "p_b"
	switched.Summary = Provider{Mode: "external", ExternalBase: srvB.URL, ExternalModel: "model-b", InputRate: 3, OutputRate: 6}
	if err := s.apply(switched, true); err != nil {
		t.Fatalf("switch to profile B failed: %v", err)
	}
	out, err = s.summary(t.Context(), id)
	if err != nil || out != "来自模型B" || seenAuth != "Bearer secret-key-b" || seenModel != "model-b" {
		t.Fatalf("profile B call failed: out=%q auth=%q model=%q err=%v", out, seenAuth, seenModel, err)
	}

	// 3. Switch back to A WITHOUT re-sending key: old profile A and its secret must still be intact.
	back := masked(s.cfg.active.Load().Settings)
	back.Profiles.ActiveSummary = "p_a"
	back.Summary = Provider{Mode: "external", ExternalBase: srvA.URL, ExternalModel: "model-a", InputRate: 1, OutputRate: 2}
	if err := s.apply(back, true); err != nil {
		t.Fatalf("switch back to profile A failed: %v", err)
	}
	out, err = s.summary(t.Context(), id)
	if err != nil || out != "来自模型A" || seenAuth != "Bearer secret-key-a" || seenModel != "model-a" {
		t.Fatalf("switch back to A failed: out=%q auth=%q model=%q err=%v", out, seenAuth, seenModel, err)
	}

	// 4. Changing a profile's ExternalBase must NOT silently reuse its old key.
	tampered := masked(s.cfg.active.Load().Settings)
	tampered.Profiles.Summary[0].ExternalBase = "https://changed.example.com/v1"
	tampered.Summary.ExternalBase = "https://changed.example.com/v1"
	if err := s.apply(tampered, true); err == nil {
		t.Fatal("expected changed ExternalBase on profile to require re-entering API key")
	}

	// 5. Reopen store from disk: both profiles persist across restart.
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(filepath.Join(s.cfg.dir, "test.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	loaded := reopened.cfg.active.Load().Settings
	if len(loaded.Profiles.Summary) != 2 || loaded.Profiles.ActiveSummary != "p_a" || loaded.Profiles.Summary[1].Key != "secret-key-b" {
		t.Fatalf("profiles did not persist cleanly across restart: %+v", loaded.Profiles)
	}
}

func TestDirectDraftSettingsProbeWithoutSaving(t *testing.T) {
	var seenEmbedAuth, seenSummaryAuth, seenRerankAuth string
	var seenRerankLocal atomic.Int32

	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/embeddings":
			seenEmbedAuth = r.Header.Get("Authorization")
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[3,4]}],"usage":{"prompt_tokens":5}}`)
		case "/v1/chat/completions":
			seenSummaryAuth = r.Header.Get("Authorization")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"测试通过"}}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`)
		case "/v1/rerank":
			seenRerankAuth = r.Header.Get("Authorization")
			fmt.Fprint(w, `{"results":[{"index":0,"relevance_score":0.9},{"index":1,"relevance_score":0.1}]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer ext.Close()

	localRank := httptest.NewServer(rankHandler(func(w http.ResponseWriter, r *http.Request) {
		seenRerankLocal.Add(1)
		fmt.Fprintf(w, `{"model":%q,"scores":[0.95,0.05]}`, rerankModel)
	}))
	defer localRank.Close()
	localRankPort := localRank.Listener.Addr().(*net.TCPAddr).Port

	s := testStore(t, nil)
	h := s.handler(localBase)
	postTest := func(body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", localBase+"/api/settings/test", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// 1. Direct test unsaved external embedding without saving or checking confirm.
	w := postTest(map[string]any{
		"feature": "embedding",
		"provider": map[string]any{
			"mode":          "external",
			"externalBase":  ext.URL + "/v1",
			"externalModel": "embed-draft",
			"key":           "draft-embed-key",
			"inputRate":     1,
		},
	})
	if w.Code != 200 || seenEmbedAuth != "Bearer draft-embed-key" {
		t.Fatalf("unsaved embedding probe failed: %d %s auth=%q", w.Code, w.Body.String(), seenEmbedAuth)
	}
	if s.embedder() != nil || s.cfg.active.Load().Embedding.Mode != "off" {
		t.Fatal("unsaved probe mutated active embedding settings")
	}

	// 2. Direct test unsaved local reranker and unsaved external reranker without saving.
	w = postTest(map[string]any{
		"feature": "reranker",
		"reranker": map[string]any{
			"mode":       "local",
			"enabled":    true,
			"port":       localRankPort,
			"timeout_ms": 2000,
		},
	})
	if w.Code != 200 || seenRerankLocal.Load() != 1 {
		t.Fatalf("unsaved local reranker probe failed: %d %s calls=%d", w.Code, w.Body.String(), seenRerankLocal.Load())
	}
	if s.cfg.active.Load().ranker != nil {
		t.Fatal("unsaved probe activated reranker")
	}

	w = postTest(map[string]any{
		"feature": "reranker",
		"reranker": map[string]any{
			"mode":          "external",
			"enabled":       true,
			"externalBase":  ext.URL + "/v1",
			"externalModel": "rerank-draft",
			"key":           "draft-rerank-key",
			"inputRate":     1,
			"timeout_ms":    4000,
		},
	})
	if w.Code != 200 || seenRerankAuth != "Bearer draft-rerank-key" {
		t.Fatalf("unsaved external reranker probe failed: %d %s auth=%q", w.Code, w.Body.String(), seenRerankAuth)
	}

	// 3. Direct test an inactive saved profile by profileId without re-entering its key,
	//    and confirm changing externalBase refuses to reuse the saved key.
	cfg := s.cfg.active.Load().Settings
	cfg.Monthly = 0
	cfg.Profiles.Summary = []ModelProfile{
		{ID: "p_saved_ext", Name: "已存外部", Mode: "external", ExternalBase: ext.URL + "/v1", ExternalModel: "sum-saved", Key: "saved-profile-key", InputRate: 1, OutputRate: 2},
	}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	// Saved monthly is 0, so passing draft monthly=10 should allow the probe.
	w = postTest(map[string]any{
		"feature":   "summary",
		"profileId": "p_saved_ext",
		"monthly":   10,
		"provider": map[string]any{
			"mode":          "external",
			"externalBase":  ext.URL + "/v1",
			"externalModel": "sum-saved",
			"inputRate":     1,
			"outputRate":    2,
		},
	})
	if w.Code != 200 || seenSummaryAuth != "Bearer saved-profile-key" {
		t.Fatalf("saved profile direct probe failed: %d %s auth=%q", w.Code, w.Body.String(), seenSummaryAuth)
	}
	// Changing externalBase to an HTTPS host without key must NOT reuse saved-profile-key.
	w = postTest(map[string]any{
		"feature":   "summary",
		"profileId": "p_saved_ext",
		"monthly":   10,
		"provider": map[string]any{
			"mode":          "external",
			"externalBase":  "https://different.example.com/v1",
			"externalModel": "sum-saved",
			"inputRate":     1,
			"outputRate":    2,
		},
	})
	if w.Code == 200 {
		t.Fatalf("expected changed externalBase without key to fail: %s", w.Body.String())
	}
}
