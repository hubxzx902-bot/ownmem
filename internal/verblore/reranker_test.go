package verblore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fuzzy = "以前如何安排雨天出行？"

func TestRerankContextBoundaries(t *testing.T) {
	s := testStore(t, nil)
	m := Memory{Meta: Meta{ID: "source", Title: "保密标题", Source: "Codex"}}
	for i := range 25 {
		m.Messages = append(m.Messages, Message{Text: fmt.Sprintf("第%02d行", i), Role: "user"})
	}
	m.Messages[23].Text = strings.Repeat("长", passageSize+1)
	if err := s.transact(func(tx *sql.Tx) error { return saveMemory(tx, &m, &Change{}) }); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	h := Hit{Meta: m.Meta, Seq: 10, Preview: "第10行", MessageAt: "2026-05-01"}
	h.At, h.Saved = "2026-04-30", "2026-06-01"
	doc := rerankDocuments(t.Context(), tx, []Hit{h})[0]
	if !strings.HasPrefix(doc, "2026-05-01\n第06行") || !strings.HasSuffix(doc, "第14行") ||
		strings.Count(doc, "\n") != 9 || strings.Contains(doc, "保密标题") {
		t.Fatal("incorrect context window or timestamp", doc)
	}
	h.Seq, h.Offset, h.Preview = 23, passageSize-overlapSize, "命中的片段"
	h.At, h.MessageAt = "", ""
	if got := rerankDocuments(t.Context(), tx, []Hit{h})[0]; got != h.Preview {
		t.Fatal("used a different chunk or saved time", got)
	}
}

func rankFixture(t *testing.T, n int) *Store {
	t.Helper()
	embedding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		vec := make([][]float32, len(in.Input))
		for i := range vec {
			vec[i] = []float32{1, 0}
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": vec})
	}))
	t.Cleanup(embedding.Close)
	e, err := newEngine(embedding.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, e)
	for i := range n {
		addExample(t, s, Capture{Project: "Verblore", Title: "隐去标题", Tags: []string{"隐去标签"}, Source: "Codex", Text: fmt.Sprintf("雨天出行可以乘坐第 %02d 路公交车。", i), OccurredAt: fmt.Sprintf("2026-04-%02d", i+1)})
	}
	indexRankFixture(t, s)
	return s
}

func indexRankFixture(t *testing.T, s *Store) {
	t.Helper()
	for {
		n, err := s.embedBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
}

func enableRanker(t *testing.T, s *Store, handler http.HandlerFunc, timeout int) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cfg := s.cfg.active.Load().Settings
	cfg.Reranker = RerankSettings{Enabled: true, Port: srv.Listener.Addr().(*net.TCPAddr).Port, TimeoutMS: timeout}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
}

func rankHandler(score http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/health" {
			json.NewEncoder(w).Encode(map[string]any{"model": rerankModel, "ready": true})
			return
		}
		score(w, r)
	}
}

func TestRerankPageFilteringAndEvidence(t *testing.T) {
	s := rankFixture(t, 19)
	f := Filter{Project: "Verblore", Source: "Codex", Channel: "manual", Tag: "隐去标签", Q: fuzzy, WithInsights: true}
	// Same text from another origin must never consume a candidate slot.
	h := query(t, s, f).Hits[0]
	addExample(t, s, Capture{Project: f.Project, Source: "Gemini", Text: h.Preview, Tags: []string{f.Tag}})
	addExample(t, s, Capture{Project: "Other", Source: "Codex", Text: "跨项目内容", Tags: []string{f.Tag}})
	addExample(t, s, Capture{Project: f.Project, Source: "Codex", Text: "标签外内容"})
	addExample(t, s, Capture{Project: f.Project, Source: "ChatGPT", Text: "来源外内容", Tags: []string{f.Tag}})
	addExample(t, s, Capture{Project: f.Project, Source: "Codex", channel: "mcp", Text: "其他渠道", Tags: []string{f.Tag}})
	archived := addExample(t, s, Capture{Project: f.Project, Source: "Codex", Text: "归档内容", Tags: []string{f.Tag}})
	yes := true
	if err := s.edit(archived, Edit{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	indexRankFixture(t, s)
	f.Source = "Codex,Gemini"
	base := query(t, s, f)
	if base.Mode != "hybrid" || base.Total != 19 || base.Rerank != "" || s.cfg.active.Load().ranker != nil {
		t.Fatal("bad baseline", base.Total, base.Mode)
	}
	var requests atomic.Int32
	enableRanker(t, s, rankHandler(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var in struct {
			Query     string
			Documents []string
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if r.Method != "POST" || r.URL.Path != "/rerank" || r.Header.Get("Authorization") != "" || dec.Decode(&in) != nil || in.Query != fuzzy || len(in.Documents) != 15 {
			t.Error("invalid request", r.Method, r.URL, len(in.Documents))
			return
		}
		scores := make([]float64, len(in.Documents))
		seen := map[string]bool{}
		for i, doc := range in.Documents {
			if !strings.Contains(doc, "路公交车") || strings.Contains(doc, "隐去") || strings.Contains(doc, "Verblore") || seen[doc] {
				t.Errorf("unexpected candidate %d: %s", i, doc)
			}
			seen[doc] = true
		}
		scores[3] = 1
		json.NewEncoder(w).Encode(map[string]any{"model": rerankModel, "scores": scores})
	}), 0)
	all := query(t, s, f)
	if all.Rerank != "applied" || all.Total != base.Total || reflect.DeepEqual(base.Hits, all.Hits) || !reflect.DeepEqual(base.Hits[15:], all.Hits[15:]) {
		t.Fatal("window not applied as expected", all.Rerank)
	}
	for _, after := range all.Hits {
		if !slices.ContainsFunc(base.Hits, func(b Hit) bool { return reflect.DeepEqual(b, after) }) {
			t.Fatal("hit or citation was modified")
		}
	}
	var pages []Hit
	for start := 0; start < all.Total; start += 5 {
		f.Offset, f.Limit = start, 5
		pages = append(pages, query(t, s, f).Hits...)
	}
	if !reflect.DeepEqual(pages, all.Hits) || requests.Load() != 4 {
		t.Fatal("pagination changed order, tail made a request or candidates were lost", requests.Load())
	}
	// Use the same supported source/channel/project scope on both entry points.
	f.Tag = ""
	f.Offset = 0
	f.Limit = 1
	web := query(t, s, f)
	mcp, err := s.evidence(t.Context(), localBase, SearchInput{Query: f.Q, Project: f.Project, Source: f.Source, Channel: f.Channel, Limit: 1})
	if err != nil || mcp.Rerank != "applied" || len(mcp.Matches) != 1 || mcp.Matches[0].ID != web.Hits[0].ID || mcp.Matches[0].Link != link(localBase, web.Hits[0].ID, web.Hits[0].Seq, web.Hits[0].Offset) {
		t.Fatal("manual MCP and Web diverged", err, mcp)
	}
}

func TestRerankBypassAndProtection(t *testing.T) {
	s := rankFixture(t, 3)
	binding := workspace(t, s)
	var calls atomic.Int32
	enableRanker(t, s, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }, 0)
	for _, f := range []Filter{{}, {Q: "雨天"}, {Q: fuzzy, Lexical: true}, {Q: fuzzy, Strict: true}, {Q: fuzzy, View: "archive"}, {Q: "之前怎么说的“雨天出行”？"}, {Q: "雨天出行的原话是什么？"}, {Q: "以前如何安排雨天出行？password=123"}, {Q: "APR-567x"}, {Q: fuzzy, Offset: 3}} {
		if got := query(t, s, f); got.Rerank != "" {
			t.Errorf("did not skip %#v", f)
		}
	}
	auto := recallFor(t, s, "Verblore", fuzzy, "auto")
	if auto.Rerank != "" {
		t.Fatal("reranked auto recall")
	}
	if _, err := s.hookContext(t.Context(), localBase, HookRequest{Client: "Codex", Session: "rank-check", Event: "UserPromptSubmit", Root: binding.Root, Query: fuzzy}); err != nil {
		t.Fatal(err)
	}
	addExample(t, s, Capture{Project: "Verblore", Text: fuzzy, Title: "原始问题"})
	indexRankFixture(t, s)
	if got := query(t, s, Filter{Q: fuzzy}); got.Rerank != "" {
		t.Error("literal hit reranked")
	}
	old, err := s.capture(Capture{Project: "Verblore", Type: "decision", Topic: "同步方式", Status: "confirmed", Text: "同步方式先用云端"})
	if err != nil {
		t.Fatal(err)
	}
	id := addExample(t, s, Capture{Project: "Verblore", Type: "decision", Topic: "同步方式", Status: "confirmed", Text: "同步方式只用本机", Supersedes: old.InsightID})
	indexRankFixture(t, s)
	q := "之前的同步方式是怎么定的？"
	web := query(t, s, Filter{Project: "Verblore", Q: q, WithInsights: true})
	mcp := recallFor(t, s, "Verblore", q, "manual")
	if len(web.Hits) == 0 || web.Hits[0].ID != id || web.Hits[0].Field != "insight" || len(mcp.Matches) == 0 || mcp.Matches[0].ID != id || mcp.Matches[0].Status != "confirmed" || calls.Load() != 0 {
		t.Fatal("protected search invoked ranker or moved a decision", calls.Load(), mcp)
	}
}

func TestRerankFallback(t *testing.T) {
	s := rankFixture(t, 3)
	f := Filter{Q: fuzzy}
	base := query(t, s, f)
	var leaked atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Store(true) }))
	defer target.Close()
	for _, tc := range []struct {
		name, want string
		code       int
		payload    string
	}{
		{"tie", "applied", 200, "[0.5,0.5,0.5]"},
		{"empty", "invalid", 200, "null"},
		{"missing", "invalid", 200, "[0.3,0.2]"},
		{"extra", "invalid", 200, "[0,0,1,0]"},
		{"null", "invalid", 200, "[0,null,1]"},
		{"negative", "invalid", 200, "[0,-0.1,1]"},
		{"range", "invalid", 200, "[0,1.1,1]"},
		{"overflow", "invalid", 200, "[1e400,0,1]"},
		{"nan", "invalid", 200, "[NaN,0,1]"},
		{"partial", "invalid", 200, "[0,1,"},
		{"trailing", "invalid", 200, "[0,0,1]}{}"},
		{"size", "invalid", 200, "[0,0,1]" + strings.Repeat(" ", 4097)},
		{"busy", "busy", 429, "[]"},
		{"failure", "offline", 500, "[]"},
		{"redirect", "offline", 307, "[]"},
		{"timeout", "timeout", 200, "[0,0,1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enableRanker(t, s, rankHandler(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if tc.name == "timeout" {
					time.Sleep(300 * time.Millisecond)
				}
				if tc.code == 307 {
					http.Redirect(w, r, target.URL, 307)
					return
				}
				w.WriteHeader(tc.code)
				fmt.Fprintf(w, `{"model":%q,"scores":%s}`, rerankModel, tc.payload)
			}), 100)
			got := query(t, s, f)
			if got.Rerank != tc.want || !reflect.DeepEqual(got.Hits, base.Hits) || got.Total != base.Total || got.Mode != base.Mode || leaked.Load() {
				t.Fatal("unsafe fallback", got.Rerank, tc.want)
			}
		})
	}
	enableRanker(t, s, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/health" || r.ContentLength > 0 {
			t.Error("text sent to an unrecognized service")
		}
		fmt.Fprint(w, `{"model":"other","ready":true}`)
	}, 0)
	if got := query(t, s, f); got.Rerank != "invalid" || !reflect.DeepEqual(got.Hits, base.Hits) {
		t.Fatal(got)
	}
}

func TestRerankReleasesConnectionAndSkipsBusy(t *testing.T) {
	s := rankFixture(t, 3)
	f := Filter{Q: fuzzy}
	base := query(t, s, f)
	started, release := make(chan struct{}), make(chan struct{})
	enableRanker(t, s, rankHandler(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
			t.Error("parallel scoring request")
			return
		default:
			close(started)
		}
		<-release
		fmt.Fprintf(w, `{"model":%q,"scores":[0,1,0]}`, rerankModel)
	}), 3000)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	done := make(chan Results, 1)
	go func() {
		result, err := s.search(t.Context(), f)
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no rank request")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := s.db.PingContext(ctx); err != nil {
		t.Fatal("database held during inference", err)
	}
	if got, err := s.search(ctx, f); err != nil || got.Rerank != "busy" || !reflect.DeepEqual(got.Hits, base.Hits) {
		t.Fatal("busy search did not fall back", err)
	}
	close(release)
	if got := <-done; got.Rerank != "applied" {
		t.Fatal(got.Rerank)
	}
}

func TestRerankSettings(t *testing.T) {
	s := rankFixture(t, 2)
	for _, cfg := range []RerankSettings{{Enabled: true, Port: 0, TimeoutMS: 0}, {Enabled: true, Port: 65536, TimeoutMS: 500}, {Enabled: true, Port: 80, TimeoutMS: 500}, {Enabled: true, Port: 17838, TimeoutMS: 50}, {Enabled: true, Port: 17838, TimeoutMS: 60000}} {
		c := s.cfg.active.Load().Settings
		c.Reranker = cfg
		if s.apply(c, true) == nil {
			t.Fatal("accepted invalid settings", cfg)
		}
	}
	var calls atomic.Int32
	enableRanker(t, s, rankHandler(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "雨天") {
			t.Error("connection probe sent library contents")
		}
		fmt.Fprintf(w, `{"model":%q,"scores":[1,0]}`, rerankModel)
	}), 0)
	if calls.Load() != 0 || s.cfg.active.Load().ranker.status().State != "idle" {
		t.Fatal("saving sent data")
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(filepath.Join(s.cfg.dir, "test.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", localBase+"/api/settings/test", strings.NewReader(`{"feature":"reranker"}`))
	req.Header.Set("Content-Type", "application/json")
	reopened.handler(localBase).ServeHTTP(w, req)
	if w.Code != 200 || calls.Load() != 1 || reopened.cfg.active.Load().ranker.status().State != "ready" {
		t.Fatal(w.Body.String())
	}
	c := reopened.cfg.active.Load().Settings
	c.Reranker.Enabled = false
	if err := reopened.apply(c, true); err != nil {
		t.Fatal(err)
	}
	if got := query(t, reopened, Filter{Q: fuzzy}); got.Rerank != "" || calls.Load() != 1 {
		t.Fatal("cannot disable reranker")
	}
}

func TestRerankKeepsRankingPriorAndWholeAnchors(t *testing.T) {
	hits := []Hit{
		{Meta: Meta{ID: "a", At: "2025-01-01"}, Seq: 1, Offset: passageSize - overlapSize, Role: "assistant", MessageAt: "2025-03-01"},
		{Meta: Meta{ID: "b", At: "2025-01-02"}, Seq: 2, Offset: 0, Role: "user"},
		{Meta: Meta{ID: "c", At: "2025-01-03"}, Seq: 4, Offset: 2 * (passageSize - overlapSize), Role: "assistant"},
	}
	want := []Hit{hits[2], hits[0], hits[1]}
	orderByRelevance(hits, []float64{0.8, 0.81, 0.99})
	if !reflect.DeepEqual(hits, want) {
		t.Fatal("small differences should not erase fusion rank", hits)
	}
}

func TestRerankSensitiveAndDisputedDocuments(t *testing.T) {
	s := rankFixture(t, 2)
	enableRanker(t, s, func(w http.ResponseWriter, r *http.Request) { t.Error("protected candidate sent for scoring") }, 0)
	id := addExample(t, s, Capture{Text: "雨天出行请确认 password=synthetic-only", Project: "Verblore"})
	indexRankFixture(t, s)
	if got := query(t, s, Filter{Q: fuzzy}); got.Rerank != "" || got.Total != 3 {
		t.Fatal(got)
	}
	if err := s.remove(id); err != nil {
		t.Fatal(err)
	}
	c, err := s.capture(Capture{Project: "Verblore", Text: "雨天出行还可以步行", Topic: "出行方案", Type: "decision", Status: "candidate"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE insights SET status='rejected' WHERE id=?", c.InsightID); err != nil {
		t.Fatal(err)
	}
	indexRankFixture(t, s)
	if got := query(t, s, Filter{Q: fuzzy}); got.Rerank != "" || got.Total != 3 {
		t.Fatal(got)
	}
}

func TestRerankDisableDuringProbe(t *testing.T) {
	s := rankFixture(t, 2)
	f := Filter{Q: fuzzy}
	base := query(t, s, f)
	enableRanker(t, s, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Error("query or candidate sent after disabling")
			return
		}
		cfg := s.cfg.active.Load().Settings
		cfg.Reranker.Enabled = false
		if err := s.apply(cfg, true); err != nil {
			t.Error(err)
		}
		fmt.Fprintf(w, `{"model":%q,"ready":true}`, rerankModel)
	}, 0)
	got := query(t, s, f)
	if got.Rerank != "offline" || !reflect.DeepEqual(base.Hits, got.Hits) {
		t.Fatal(got)
	}
}

func TestExternalRerankRequestRouting(t *testing.T) {
	cases := []struct {
		base      string
		wantRoute string
		native    bool
	}{
		{"https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank", "", true},
		{"https://dashscope-intl.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank", "", true},
		{"https://ws1.cn-beijing.maas.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank", "", true},
		{"https://dashscope.aliyuncs.com/api/v1", "/services/rerank/text-rerank/text-rerank", true},
		{"https://dashscope.aliyuncs.com", "/api/v1/services/rerank/text-rerank/text-rerank", true},
		{"https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank", "/text-rerank", true},
		{"https://dashscope.aliyuncs.com/compatible-api/v1", "/reranks", false},
		{"https://dashscope.aliyuncs.com/compatible-api/v1/reranks", "", false},
		{"https://api.siliconflow.cn/v1", "/rerank", false},
		{"https://api.siliconflow.cn/v1/rerank", "", false},
	}
	for _, tc := range cases {
		route, payload := externalRerankRequest(tc.base, "qwen3-rerank", "q", []string{"a", "b"})
		if route != tc.wantRoute {
			t.Errorf("base=%s route=%q want %q", tc.base, route, tc.wantRoute)
		}
		_, hasInput := payload["input"]
		if hasInput != tc.native {
			t.Errorf("base=%s native=%v want %v payload=%#v", tc.base, hasInput, tc.native, payload)
		}
	}
}

func TestExternalRerankDashScopeNativeAndBudget(t *testing.T) {
	s := rankFixture(t, 3)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "POST" || r.URL.Path != "/api/v1/services/rerank/text-rerank/text-rerank" {
			t.Errorf("unexpected route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var in struct {
			Model string `json:"model"`
			Input struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			} `json:"input"`
			Parameters struct {
				ReturnDocuments bool `json:"return_documents"`
			} `json:"parameters"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Model != "qwen3-rerank" || len(in.Input.Documents) < 2 || in.Parameters.ReturnDocuments {
			t.Errorf("bad DashScope payload: err=%v in=%#v", err, in)
			w.WriteHeader(400)
			return
		}
		results := make([]map[string]any, 0, len(in.Input.Documents))
		if len(in.Input.Documents) == 2 {
			results = append(results,
				map[string]any{"index": 0, "relevance_score": 0.95},
				map[string]any{"index": 1, "relevance_score": 0.05},
			)
		} else {
			for i := range in.Input.Documents {
				score := 0.1
				if i == len(in.Input.Documents)-1 {
					score = 0.99
				}
				results = append(results, map[string]any{"index": i, "relevance_score": score})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"request_id": "req-1",
			"output":     map[string]any{"results": results},
			"usage":      map[string]any{"total_tokens": 50},
		})
	}))
	defer srv.Close()

	cfg := s.cfg.active.Load().Settings
	cfg.Monthly = 10
	cfg.Reranker = RerankSettings{
		Enabled:       true,
		Mode:          "external",
		ExternalBase:  srv.URL + "/api/v1/services/rerank/text-rerank/text-rerank",
		ExternalModel: "qwen3-rerank",
		InputRate:     1.0,
		TimeoutMS:     3000,
	}
	if err := s.apply(cfg, true); err != nil {
		t.Fatal(err)
	}
	if err := s.testReranker(t.Context(), s.cfg.active.Load().ranker); err != nil {
		t.Fatal("DashScope probe failed:", err)
	}
	f := Filter{Q: fuzzy}
	got := query(t, s, f)
	if got.Rerank != "applied" || hits.Load() != 2 {
		t.Fatalf("expected applied rerank, got rerank=%q hits=%d", got.Rerank, hits.Load())
	}
	var spent int64
	if err := s.db.QueryRow(`SELECT amount FROM spend WHERE month=?`, month()).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	if spent != 100 {
		t.Fatalf("expected settled spend 100 micro-yuan from total_tokens, got %d", spent)
	}
}
