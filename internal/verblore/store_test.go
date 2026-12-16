package verblore

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testStore(t *testing.T, e *Engine) *Store {
	t.Helper()
	s, err := openStore(filepath.Join(t.TempDir(), "test.sqlite"), e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}
func addExample(t *testing.T, s *Store, c Capture) string {
	t.Helper()
	r, err := s.capture(c)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}
func query(t *testing.T, s *Store, f Filter) Results {
	t.Helper()
	r, err := s.search(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestSearchAndLifecycle(t *testing.T) {
	s := testStore(t, nil)
	c := Capture{Text: "图书馆整理工作采用离线同步策略。APR-907xz", Title: "备忘", Project: "研究", Tags: []string{"方案", "方案"}}
	id := addExample(t, s, c)
	if duplicate, err := s.capture(c); err != nil || duplicate.Skipped != 1 || duplicate.ID != id {
		t.Fatal(duplicate, err)
	}
	for _, q := range []string{"同步", "APR-907xz", "apr", "研究", "图", "方案"} {
		r := query(t, s, Filter{Q: q, Project: c.Project, Tag: "方案"})
		if r.Total != 1 || r.Hits[0].Role != "excerpt" {
			t.Fatal(q, r)
		}
	}
	for _, f := range []Filter{{Q: "图", Project: "不匹配"}, {Q: "同步", Source: "Gemini"}, {Q: "同步", View: "favorites"}, {Tag: "无关"}} {
		if query(t, s, f).Total > 0 {
			t.Fatal(f)
		}
	}
	yes := true
	title := "修订后的方案"
	if err := s.edit(id, Edit{Favorite: &yes, Title: &title}); err != nil {
		t.Fatal(err)
	}
	if query(t, s, Filter{View: "favorites", Q: title}).Total != 1 {
		t.Fatal("missing favorite")
	}
	if err := s.edit(id, Edit{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if query(t, s, Filter{Q: "离线同步"}).Total != 0 || query(t, s, Filter{View: "archive", Q: "离线同步"}).Total != 1 {
		t.Fatal("archive leaked")
	}
	dir := t.TempDir()
	snap := filepath.Join(dir, "snapshot.sqlite")
	if err := s.backup(snap); err != nil {
		t.Fatal(err)
	}
	if err := s.backup(snap); err == nil {
		t.Fatal("overwrote backup")
	}
	restored, err := openStore(snap, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.db.Close()
	m, err := readMemory(restored.db, id)
	if err != nil || m.Title != title || !m.Favorite || !m.Archived || len(m.Tags) != 1 || m.Messages[0].Text != c.Text {
		t.Fatal(m, err)
	}
	if err = s.remove(id); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"memories", "parts", "terms"} {
		var n int
		if err = s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
}
func TestEmbeddingOutageAndModelChange(t *testing.T) {
	fail := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(503)
			return
		}
		var in struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&in)
		var vectors [][]float32
		for _, s := range in.Input {
			if strings.Contains(s, "馒头") || strings.Contains(s, "面食") {
				vectors = append(vectors, []float32{3, 4})
			} else {
				vectors = append(vectors, []float32{4, -3})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": vectors})
	}))
	defer api.Close()
	e, err := newEngine(api.URL, "mock")
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, e)
	a := addExample(t, s, Capture{Title: "早餐", Text: "早上吃馒头"})
	addExample(t, s, Capture{Title: "三月", Text: "梨花开了"})
	if query(t, s, Filter{Q: "馒头"}).Total != 1 {
		t.Fatal("unindexed text unavailable")
	}
	if n, err := s.embedBatch(t.Context()); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	r := query(t, s, Filter{Q: "面食"})
	if r.Mode != "hybrid" || r.Total != 1 || r.Hits[0].ID != a || r.Hits[0].Match != "semantic" {
		t.Fatal(r)
	}
	fail = true
	r = query(t, s, Filter{Q: "馒头"})
	if r.Mode != "keyword" || r.Total != 1 {
		t.Fatal(r)
	}
	e.model = "new-model"
	if query(t, s, Filter{Q: "面食"}).Total != 0 {
		t.Fatal("mixed different embedding models")
	}
	if _, err := newEngine("https://example.org", "x"); err == nil {
		t.Fatal("accepted remote embedding endpoint")
	}
}
func TestLongMessage(t *testing.T) {
	s := testStore(t, nil)
	text := strings.Repeat("雪", 1050) + "火星基地"
	id := addExample(t, s, Capture{Title: "科幻", Text: text})
	r := query(t, s, Filter{Q: "火星基地"})
	if r.Total != 1 || r.Hits[0].Offset != 952 || r.Hits[0].ID != id || !strings.Contains(r.Hits[0].Preview, "火星基地") {
		t.Fatal(r)
	}
}
func pack(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, text := range files {
		r, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func ingest(s *Store, b []byte, kind string) (Change, error) {
	return s.importChats(context.Background(), bytes.NewReader(b), int64(len(b)), "合成", kind)
}
func TestImport(t *testing.T) {
	s := testStore(t, nil)
	data, err := os.ReadFile("../../examples/conversations.json")
	if err != nil {
		t.Fatal(err)
	}
	z := pack(t, map[string]string{"account/conversations-000.json": string(data), "index.html": "ignore", "logs/messages.json": "ignore", "other.json": "ignore"})
	first, err := ingest(s, z, "研究")
	if err != nil || first.Added != 6 {
		t.Fatal(first, err)
	}
	m, err := readMemory(s.db, first.ID)
	if err != nil || len(m.Messages) != 4 || m.Messages[2].Role != "user" || !strings.Contains(m.Messages[2].Text, "冲突副本") {
		t.Fatal(m, err)
	}
	if query(t, s, Filter{Q: "过期分支"}).Total != 0 {
		t.Fatal("wrong branch")
	}
	revised := "手工修订"
	if err = s.edit(m.ID, Edit{Title: &revised}); err != nil {
		t.Fatal(err)
	}
	var raw []map[string]any
	if err = json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw[0]["update_time"] = raw[0]["update_time"].(float64) + 60
	updated, _ := json.Marshal(raw)
	updated = bytes.Replace(updated, []byte("地铁"), []byte("隧道"), 1)
	result, err := ingest(s, updated, "研究")
	if err != nil || result.Updated != 1 || result.Skipped != 5 {
		t.Fatal(result, err)
	}
	result, err = ingest(s, data, "研究")
	if err != nil || result.Skipped != 6 {
		t.Fatal(result, err)
	}
	m, err = readMemory(s.db, m.ID)
	if err != nil || m.Title != revised || !strings.Contains(m.Messages[0].Text, "隧道") {
		t.Fatal("manual change or newer data lost", err)
	}
	if err = s.remove(m.ID); err != nil {
		t.Fatal(err)
	}
	result, err = ingest(s, data, "研究")
	if err != nil || result.Removed != 1 || result.Skipped != 5 {
		t.Fatal(result, err)
	}
	if _, err = readMemory(s.db, m.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}
func TestImportRollback(t *testing.T) {
	s := testStore(t, nil)
	raw, _ := os.ReadFile("../../examples/conversations.json")
	for _, b := range [][]byte{raw[:len(raw)-10], append(raw, '!'), []byte(`[{"id":"c","current_node":"a","mapping":{"a":{"parent":"a"}}}]`), []byte(`[{"id":"missing","mapping":{"a":{},"b":{}}}]`), []byte("PKbroken")} {
		if _, err := ingest(s, b, "开发"); err == nil {
			t.Fatal("bad export succeeded")
		}
		if query(t, s, Filter{}).Total > 0 {
			t.Fatal("partial import persisted")
		}
	}
}
func TestMarkdown(t *testing.T) {
	s := testStore(t, nil)
	sample := "# 标题\n## 用户\n为什么需要原文？\n## 助手\n::browser-complete{title=\"Ok\"}\n## 助手\n我先看看\n## 助手\n实施计划先做查阅\n```go\n## 用户\nfmt.Println(42)\n```\n## 用户\n就按这个方案做"
	z := pack(t, map[string]string{"对话/Codex-09.md": sample, "对话/ChatGPT-1.md": "# 另一篇\n## 用户\n我想看书", "项目文件/AGENTS.md": "should not import"})
	r, err := ingest(s, z, "开发")
	if err != nil || r.Added != 2 {
		t.Fatal(r, err)
	}
	found := query(t, s, Filter{Source: "Codex"})
	if found.Total != 1 {
		t.Fatal(found)
	}
	m, err := readMemory(s.db, found.Hits[0].ID)
	if err != nil || m.File != "Codex-09.md" || m.At != "" || len(m.Messages) != 3 || m.Messages[1].Text != "实施计划先做查阅" {
		t.Fatal(m, err)
	}
	md, err := markdownChat(strings.NewReader(sample), "ChatGPT-3.md", "", "研究")
	if err != nil || len(md.Messages) != 4 || md.Messages[2].Role != "assistant" || md.Messages[1].Role != "assistant" {
		t.Fatal(md, err)
	}
}
func TestFileLauncherBoundary(t *testing.T) {
	s := testStore(t, nil)
	h := s.handler("http://127.0.0.1:17836")
	for _, tc := range []struct {
		path, host, origin, dest string
		code                     int
	}{
		{"/mark.svg", "127.0.0.1:17836", "", "image", 200},
		{"/mark.svg", "127.0.0.1:17836", "null", "image", 200},
		{"/mark.svg", "wrong.test", "null", "image", 403},
		{"/mark.svg", "127.0.0.1:17836", "null", "empty", 403},
		{"/mark.svg", "127.0.0.1:17836", "https://untrusted.test", "image", 403},
		{"/api/memories", "127.0.0.1:17836", "null", "image", 403},
		{"/api/settings", "127.0.0.1:17836", "null", "empty", 403},
		{"/api/status", "127.0.0.1:17836", "", "image", 403},
		{"/mcp", "127.0.0.1:17836", "null", "empty", 403},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.Host = tc.host
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Sec-Fetch-Dest", tc.dest)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal(tc, w.Code, w.Header())
		}
		if tc.code == 200 && !strings.HasPrefix(w.Header().Get("Content-Type"), "image/svg+xml") {
			t.Fatal("expected only a public icon")
		}
	}
}

func TestLocalBoundary(t *testing.T) {
	s := testStore(t, nil)
	h := s.handler("http://127.0.0.1:17836")
	for _, tcase := range []struct {
		method, path, host, origin string
		status                     int
	}{
		{"GET", "/", "localhost:17836", "", 200}, {"GET", "/api/status", "forged.test", "", 403},
		{"POST", "/mcp", "localhost", "https://untrusted.test", 403}, {"GET", "/api/status", "localhost:17836", "http://localhost:17836", 200},
		{"GET", "/api/memories/absent", "localhost", "", 404}, {"POST", "/api/import", "localhost", "", 400},
	} {
		r := httptest.NewRequest(tcase.method, tcase.path, nil)
		r.Host = tcase.host
		r.Header.Set("Origin", tcase.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tcase.status {
			t.Fatal(tcase, w.Code)
		}
	}
	if _, err := s.capture(Capture{Text: "hi", URL: "javascript:bad()"}); err == nil {
		t.Fatal("unsafe URL")
	}
}

func TestDistinguishTitleFromText(t *testing.T) {
	s := testStore(t, nil)
	addExample(t, s, Capture{Title: "离线试验", Text: "关于一项完全不同的结果"})
	addExample(t, s, Capture{Title: "我的观点", Text: "明确决定进行离线试验"})
	r := query(t, s, Filter{Q: "离线试验"})
	if r.Total != 2 || r.Hits[0].Field != "text" || r.Hits[1].Field != "title" {
		t.Fatal(r)
	}
}

func TestChatGPTRoles(t *testing.T) {
	data := []byte(`[{"id":"sample","title":"保留的记忆","current_node":"6","mapping":{
 "1":{"parent":null,"message":{"author":{"role":"user"},"content":{"content_type":"multimodal_text","parts":[{"asset_pointer":"private-file"},"请给出计划"]}}},
 "2":{"parent":"1","message":{"author":{"role":"assistant"},"recipient":"terminal","content":{"content_type":"text","parts":["private input"]}}},
 "3":{"parent":"2","message":{"author":{"role":"tool"},"content":{"content_type":"text","parts":["tool output"]}}},
 "4":{"parent":"3","message":{"author":{"role":"assistant"},"channel":"analysis","content":{"content_type":"text","parts":["not visible"]}}},
 "5":{"parent":"4","message":{"author":{"role":"user"},"metadata":{"is_visually_hidden_from_conversation":true},"content":{"content_type":"text","parts":["hidden"]}}},
 "6":{"parent":"5","message":{"author":{"role":"assistant"},"channel":"final","content":{"content_type":"text","parts":["实施计划"]}}}
 }}]`)
	s := testStore(t, nil)
	c, err := ingest(s, data, "开发")
	if err != nil {
		t.Fatal(err)
	}
	m, err := readMemory(s.db, c.ID)
	if err != nil || len(m.Messages) != 2 || m.Messages[0].Text != "请给出计划" || m.Messages[1].Text != "实施计划" {
		t.Fatal(m, err)
	}
}
