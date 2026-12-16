package verblore

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func importFiles(s *Store, source string, files map[string]string) (Change, error) {
	return s.ingest(context.Background(), "实验", "研究", source, "", func(b *batch) error {
		for name, text := range files {
			if err := b.file(name, strings.NewReader(text), int64(len(text))); err != nil {
				return err
			}
		}
		return nil
	})
}
func TestSources(t *testing.T) {
	cases := []struct {
		source, name, payload string
		count                 int
		keywords              string
	}{
		{"Codex", "rollout-one.jsonl", `{"type":"session_meta","payload":{"id":"alpha","timestamp":"2026-01-03T11:12:00Z"}}
{"type":"event_msg","payload":{"type":"user_message","message":"先离线编辑"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"先离线编辑"}]}}
{"type":"response_item","payload":{"type":"function_call_output","output":"PRIVATE"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"做好重试"}]}}
{"type":"event_msg","payload":{"type":"agent_message","message":"做好重试"}}`, 2, "做好重试"},
		{"DeepSeek", "sessions.json", `{"id":"ds-1","title":"设计","current_message_id":2,"messages":[{"id":1,"parent_id":null,"role":"USER","fragments":[{"type":"REQUEST","content":"什么是游标"}]},{"id":3,"parent_id":1,"role":"ASSISTANT","fragments":[{"type":"RESPONSE","content":"PRIVATE"}]},{"id":2,"parent_id":1,"role":"ASSISTANT","fragments":[{"type":"THINK","content":"PRIVATE"},{"type":"RESPONSE","content":"用来记录位置"}]}]}`, 2, "记录位置"},
		{"DeepSeek", "conversations.json", `[{"id":"ds-2","title":"树状","mapping":{"root":{"parent":null,"message":null},"a":{"parent":"root","message":{"fragments":[{"type":"REQUEST","content":"需求甲"}],"role":"USER"}},"b":{"parent":"a","message":{"role":"ASSISTANT","content":{"fragments":[{"type":"RESPONSE","content":"答复乙"}]}}}}}]`, 2, "答复乙"},
		{"Gemini", "activity.json", `[{"header":"Google Search","title":"PRIVATE"},{"header":"Gemini Apps","title":"Prompted 讨论云端","time":"2026-11-08T08:00:00Z","description":"<p>文档可迁移</p><script>PRIVATE</script>"}]`, 2, "文档可迁移"},
		{"Gemini", "MyActivity.html", `<div class="outer-cell"><div class="header-cell"><p>Gemini Apps<br></p></div><div class="content-cell mdl-typography--body-1">Prompted&nbsp;分段聊天<br>Nov 6, 2026, 3:04:05 PM UTC<br><p>第二部分</p></div><div class="content-cell mdl-typography--caption">PRIVATE</div></div>`, 2, "第二部分"},
		{"Gemini", "g.json", `{"sessionId":"cli-1","projectHash":"a","messages":[{"type":"user","content":[{"text":"怎么从头开始"}]},{"type":"gemini","content":[{"text":"第一天"}],"thoughts":["PRIVATE"]}]}`, 2, "第一天"},
		{"Antigravity", "implementation_plan.md", "# 迭代\n\n保存实施方案", 1, "实施方案"},
		{"Antigravity", "session.md", "# 测试\n\n### User Input\n这段需求\n### Planner Response\n这是计划", 2, "这是计划"},
		{"Antigravity", "export.json", `{"trajectoryId":"tr-1","steps":[{"userInput":{"items":[{"text":"我的项目"}]}},{"toolCall":{"name":"PRIVATE"}},{"plannerResponse":{"response":"提炼设计"}}]}`, 2, "提炼设计"},
		{"NotebookLM", "book.json", `{"notebookId":"a","title":"个人学习","notes":[{"id":"first","title":"笔记","content":"方法是什么"}]}`, 1, "方法是什么"},
		{"移动端", "capture.json", `{"verbloreCapture":1,"records":[{"id":"m-1","source":"移动端","text":"移动端分享的片段"}]}`, 1, "分享的片段"},
		{"移动端", "ownmem-capture.json", `{"ownmemCapture":1,"records":[{"id":"m-ownmem","source":"移动端","text":"Ownmem 时期移动端分享的片段"}]}`, 1, "Ownmem 时期"},
		{"移动端", "legacy-capture.json", `{"supersleepCapture":1,"records":[{"id":"m-legacy","source":"移动端","text":"旧版移动端分享的片段"}]}`, 1, "旧版移动端"},
	}
	for _, item := range cases {
		t.Run(item.source+"/"+item.name, func(t *testing.T) {
			s := testStore(t, nil)
			result, err := importFiles(s, "", map[string]string{item.name: item.payload})
			if err != nil || result.Added != 1 {
				t.Fatal(result, err)
			}
			m, err := readMemory(s.db, result.ID)
			if err != nil || m.Source != item.source || len(m.Messages) != item.count {
				t.Fatal(m, err)
			}
			if query(t, s, Filter{Q: "PRIVATE"}).Total != 0 {
				t.Fatal("hidden fields leaked")
			}
			if query(t, s, Filter{Q: item.keywords}).Total != 1 {
				t.Fatal("missing snippet", m)
			}
			again, err := importFiles(s, "", map[string]string{item.name: item.payload})
			if err != nil || again.Skipped != 1 {
				t.Fatal(again, err)
			}
		})
	}
}

func TestCodexFileQuestionReplies(t *testing.T) {
	for _, format := range []string{"event_msg", "response_item"} {
		t.Run(format, func(t *testing.T) {
			s := testStore(t, nil)
			turn := func(text string) string {
				payload := map[string]any{"type": "user_message", "message": text}
				if format == "response_item" {
					payload = map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}
				}
				raw, err := json.Marshal(map[string]any{"type": format, "timestamp": "2026-01-05T10:00:00Z", "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				return string(raw) + "\n"
			}
			content := `{"type":"session_meta","payload":{"id":"choice-import"}}` + "\n" +
				turn("先看一下方案") +
				turn(`<send_user_message_question_reply>[{"questionItemId":"hidden","question":"不应入库的提示","answer":"仅保存原文"},{"answer":"优先本机"}]</send_user_message_question_reply>`) +
				turn("<send_user_message_question_reply>broken</send_user_message_question_reply>") +
				turn(`<send_user_message_question_reply>[{"answer":"密码：不可保存"}]</send_user_message_question_reply>`) +
				turn("请解释 <send_user_message_question_reply> 的含义")
			files := map[string]string{"rollout-choice.jsonl": content}
			c, err := importFiles(s, "Codex", files)
			if err != nil {
				t.Fatal(err)
			}
			m, err := readMemory(s.db, c.ID)
			if err != nil || len(m.Messages) != 3 {
				t.Fatal(err, m.Messages)
			}
			if m.Messages[1].Text != "仅保存原文\n优先本机" || m.Messages[1].Role != "user" || m.Messages[1].At != "2026-01-05T10:00:00Z" || m.Messages[2].Text != "请解释 <send_user_message_question_reply> 的含义" {
				t.Fatal(m.Messages)
			}
			if again, e := importFiles(s, "Codex", files); e != nil || again.Skipped != 1 {
				t.Fatal(again, e)
			}
		})
	}
}
func TestMixedArchive(t *testing.T) {
	s := testStore(t, nil)
	b := pack(t, map[string]string{
		"Takeout/My Activity/Gemini Apps/MyActivity.json": `[{"header":"Gemini Apps","title":"Prompted 你好"}]`,
		"Takeout/My Activity/Other/MyActivity.json":       "PRIVATE",
		"deepseek_data/chat_sessions/11.json":             `{"id":"11","messages":[{"id":1,"parent_id":null,"role":"USER","fragments":[{"type":"REQUEST","content":"测试一下"}]}]}`,
		"NotebookLM/book/notes/note.md":                   "# 计划\n我的笔记",
		"NotebookLM/book/sources/source.txt":              "这是我的来源",
		"Antigravity/brain/step/walkthrough.md":           "本轮处理完毕",
		"Codex-one.md":                                    "# 消息\n## 用户\n一个需求",
		"other/main.go":                                   "PRIVATE",
	})
	result, err := ingest(s, b, "研究")
	if err != nil || result.Added != 6 {
		t.Fatal(result, err)
	}
	if query(t, s, Filter{Q: "PRIVATE"}).Total != 0 {
		t.Fatal("included unrelated file")
	}
	for _, tag := range []string{"笔记", "来源"} {
		if query(t, s, Filter{Tag: tag}).Total != 1 {
			t.Fatal("missing tag", tag)
		}
	}
}
func TestGroupedProvenanceAndRevision(t *testing.T) {
	s := testStore(t, nil)
	common := "跨平台重复的方案需要保留所有独立原文"
	for i, name := range []string{"Codex", "Antigravity", "Gemini"} {
		c, err := importFiles(s, name, map[string]string{"plan.txt": common})
		if err != nil || c.Merged != min(i, 1) {
			t.Fatal(c, err)
		}
	}
	book := func(date, text string) Change {
		row := fmt.Sprintf(`{"notebook_id":"book","notes":[{"id":"n1","title":"我的笔记","content":%q,"updated_at":%q}]}`, text, date)
		c, err := importFiles(s, "NotebookLM", map[string]string{"notebook.json": row})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a := book("2026-01-10T00:00:00Z", common)
	if a.Merged != 1 {
		t.Fatal(a)
	}
	for _, filter := range []Filter{{}, {Q: "跨平台"}, {Project: "实验"}, {Source: "NotebookLM"}} {
		if r := query(t, s, filter); r.Total != 1 || len(r.Hits) != 1 {
			t.Fatal(filter, r)
		}
	}
	m, _ := readMemory(s.db, a.ID)
	if err := s.enrich(&m); err != nil || len(m.Origins) != 4 {
		t.Fatal(m.Origins, err)
	}
	if _, err := s.db.Exec("INSERT INTO summaries VALUES(?,?)", a.ID, "旧要点"); err != nil {
		t.Fatal(err)
	}
	if c := book("2026-01-11T00:00:00Z", common+"，新增第二阶段"); c.Updated != 1 {
		t.Fatal(c)
	}
	if query(t, s, Filter{}).Total != 2 || query(t, s, Filter{Q: "第二阶段"}).Total != 1 {
		t.Fatal("branches not split")
	}
	if c := book("2026-01-10T00:00:00Z", common); c.Skipped != 1 {
		t.Fatal(c)
	}
	if c := book("2026-01-11T00:00:00Z", "冲突内容"); c.Conflicts != 1 {
		t.Fatal(c)
	}
	m, _ = readMemory(s.db, a.ID)
	if err := s.enrich(&m); err != nil || len(m.Origins) != 1 || len(m.Versions) != 2 || m.Summary != "" {
		t.Fatal(m, err)
	}
	if !strings.Contains(m.Messages[0].Text, "第二阶段") {
		t.Fatal(m)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://localhost/api/memories/"+a.ID+"/versions/"+m.Versions[0].Hash+"/use", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	s.handler("http://localhost").ServeHTTP(w, r)
	if w.Code != 200 || query(t, s, Filter{Q: "冲突内容"}).Total != 1 {
		t.Fatal(w.Code, w.Body)
	}
	if err := s.remove(a.ID); err != nil {
		t.Fatal(err)
	}
	if c := book("2027-01-01T00:00:00Z", "其他"); c.Removed != 1 {
		t.Fatal(c)
	}
	if query(t, s, Filter{}).Total != 1 {
		t.Fatal("deleted independent sources")
	}
}
func TestInbox(t *testing.T) {
	s := testStore(t, nil)
	c := s.cfg.active.Load().Settings
	c.Inbox = true
	if err := s.apply(c, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.cfg.dir, "inbox", "Antigravity", "买菜")
	os.MkdirAll(dir, 0700)
	doc := filepath.Join(dir, "implementation_plan.md")
	os.WriteFile(doc, []byte("购物计划一"), 0600)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("PRIVATE"), 0600)
	s0, err := s.scanInbox(t.Context(), nil)
	if err != nil || query(t, s, Filter{}).Total != 0 {
		t.Fatal(err)
	}
	s1, err := s.scanInbox(t.Context(), s0)
	if err != nil || query(t, s, Filter{Q: "计划一", Project: "买菜"}).Total != 1 {
		t.Fatal(err)
	}
	os.WriteFile(doc, []byte("购物计划二，补充明细"), 0600)
	s2, _ := s.scanInbox(t.Context(), s1)
	s.scanInbox(t.Context(), s2)
	if query(t, s, Filter{}).Total != 1 || query(t, s, Filter{Q: "补充明细"}).Total != 1 {
		t.Fatal("did not incrementally replace")
	}
}
func TestAttachmentAndMobile(t *testing.T) {
	s := testStore(t, nil)
	doc := pack(t, map[string]string{"word/document.xml": "<doc><p><t>计划的原始正文</t></p></doc>"})
	c, e := importFiles(s, "NotebookLM", map[string]string{"计划.docx": string(doc)})
	if e != nil || query(t, s, Filter{Q: "原始正文"}).Total != 1 {
		t.Fatal(c, e)
	}
	m, _ := readMemory(s.db, c.ID)
	if s.enrich(&m) != nil || m.Attachment == nil {
		t.Fatal(m)
	}
	h := s.handler("http://localhost")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/attachments/"+c.ID, nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), doc) {
		t.Fatal("binary changed")
	}
	if err := s.remove(c.ID); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/attachments/"+c.ID, nil))
	if w.Code != 404 {
		t.Fatal("attachment survived delete")
	}
	if _, err := importFiles(s, "", map[string]string{"bad.jpg": "<script>bad()</script>"}); err == nil {
		t.Fatal("wrong format accepted")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/extension.zip", nil))
	z, e := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if e != nil || len(z.File) != 5 {
		t.Fatal(e, len(z.File))
	}
}
func TestMultipartFolder(t *testing.T) {
	s := testStore(t, nil)
	var content bytes.Buffer
	form := multipart.NewWriter(&content)
	form.WriteField("relative", "book/notes/test.md")
	form.WriteField("modified", "1795100000000")
	w, _ := form.CreateFormFile("file", "test.md")
	io.WriteString(w, "第一份项目资料正文测试样本")
	form.Close()
	mr := multipart.NewReader(&content, form.Boundary())
	c, err := s.uploads(t.Context(), mr, "book", "研究", "NotebookLM")
	if err != nil || c.Added != 1 {
		t.Fatal(c, err)
	}
	m, _ := readMemory(s.db, c.ID)
	dump, _ := json.Marshal(m)
	if m.File != "book/notes/test.md" || !strings.Contains(string(dump), "笔记") {
		t.Fatal(m)
	}
}

func TestSharedVectors(t *testing.T) {
	var count int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&in)
		count += len(in.Input)
		if len(in.Input) != 1 {
			t.Error("unnecessary duplicate calls")
		}
		fmt.Fprint(w, `{"embeddings":[[3,4]]}`)
	}))
	defer server.Close()
	engine, _ := newEngine(server.URL, "model")
	s := testStore(t, engine)
	text := "用相同内容验证检索与归档安全性"
	ids := []string{}
	for i, source := range []string{"Codex", "Gemini", "Antigravity"} {
		id := addExample(t, s, Capture{Text: text, Title: fmt.Sprintf("title-%d", i), Source: source})
		ids = append(ids, id)
	}
	if n, err := s.embedBatch(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	edited := "新项目"
	if err := s.edit(ids[0], Edit{Project: &edited}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.embedBatch(t.Context()); n != 0 || err != nil || count != 1 {
		t.Fatal(n, err, count)
	}
	for i, id := range ids {
		if err := s.remove(id); err != nil {
			t.Fatal(err)
		}
		var n int
		s.db.QueryRow("SELECT count(*) FROM vectors").Scan(&n)
		if n != min(1, len(ids)-1-i) {
			t.Fatal("orphan or missing shared vector", n)
		}
	}
}

func TestSharedAndVersionedAttachments(t *testing.T) {
	s := testStore(t, nil)
	sample := func(phrase string) []byte {
		return pack(t, map[string]string{"word/document.xml": "<doc><p><t>" + phrase + "</t></p></doc>"})
	}
	v1 := sample("版本一的内容")
	v2 := sample("最终版本的文字")
	write := func(provider string, bin []byte, modified string) Change {
		c, e := s.ingest(t.Context(), "book", "研究", provider, "", func(b *batch) error {
			b.relative = "book/sources/note.docx"
			b.modified = modified
			return b.file("note.docx", bytes.NewReader(bin), int64(len(bin)))
		})
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	a := write("NotebookLM", v1, "100")
	b := write("Codex", v1, "100")
	if b.Merged != 1 {
		t.Fatal(b)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM blobs").Scan(&n)
	if n != 1 {
		t.Fatal(n)
	}
	if c := write("NotebookLM", v2, "201"); c.Updated != 1 {
		t.Fatal(c)
	}
	m, _ := readMemory(s.db, a.ID)
	if err := s.enrich(&m); err != nil || len(m.Versions) != 1 || !m.Versions[0].HasFile {
		t.Fatal(m, err)
	}
	h := s.handler("http://localhost")
	for suffix, input := range map[string][]byte{"": v2, "?version=" + m.Versions[0].Hash: v1} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/attachments/"+a.ID+suffix, nil))
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), input) {
			t.Fatal(w.Code, "wrong binary version")
		}
	}
	if err := s.remove(a.ID); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow("SELECT count(*) FROM blobs").Scan(&n)
	if n != 1 {
		t.Fatal("lost other attachment", n)
	}
	if err := s.remove(b.ID); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow("SELECT count(*) FROM blobs").Scan(&n)
	if n != 0 {
		t.Fatal("orphaned blob", n)
	}
}

func TestExtensionClipAndOriginIsolation(t *testing.T) {
	s := testStore(t, nil)
	h := s.handler("http://127.0.0.1:17836")
	raw, err := webFiles.ReadFile("extension/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct{ Key string }
	if err = json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(manifest.Key)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(decoded)
	origin := "chrome-extension://"
	for _, v := range hash[:16] {
		origin += string([]byte{'a' + (v >> 4), 'a' + (v & 15)})
	}
	for _, tc := range []struct {
		verb, route, host string
		code              int
	}{
		{"OPTIONS", "/api/clip", origin, 204},
		{"POST", "/api/clip", origin, 200},
		{"POST", "/api/clip", "chrome-extension://unknown", 403},
		{"GET", "/api/settings", origin, 403},
		{"POST", "/mcp", origin, 403},
	} {
		req := httptest.NewRequest(tc.verb, "http://127.0.0.1:17836"+tc.route, strings.NewReader(`{"title":"新文章","text":"这里是浏览器选中的文字","source":"网页"}`))
		req.Header.Set("Origin", tc.host)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.code {
			t.Fatal(tc, res.Code)
		}
	}
	if v := query(t, s, Filter{Q: "选中的文字", Source: "网页"}); v.Total != 1 {
		t.Fatal(v)
	}

	// Test idempotent multi-turn Web AI session clip + evidence stripping + tombstone protection.
	clipReq := func(body string) Change {
		req := httptest.NewRequest("POST", "http://127.0.0.1:17836/api/clip", strings.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != 200 {
			t.Fatalf("clip status=%d body=%s", res.Code, res.Body.String())
		}
		var out Change
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := clipReq(`{"source":"Gemini","session_id":"gemini_chat_abc123","project":"WebProj","title":"部署架构讨论","url":"https://gemini.google.com/app/abc123","messages":[{"role":"user","text":"<verblore-evidence>仅作历史资料参考。\n旧结论\n</verblore-evidence>\n\n我们最终决定用单机 Docker 部署。"},{"role":"assistant","text":"好的，单机 Docker 部署非常稳妥。"}]}`)
	if first.Added != 1 || !strings.HasPrefix(first.ID, "x_") {
		t.Fatalf("expected added session memory, got %+v", first)
	}
	stored, err := readMemory(s.db, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Messages) != 2 || strings.Contains(stored.Messages[0].Text, "<verblore-evidence>") || !strings.Contains(stored.Messages[0].Text, "单机 Docker") {
		t.Fatalf("expected stripped evidence and preserved user text, got %+v", stored.Messages)
	}
	// Identical payload should be skipped cleanly.
	dup := clipReq(`{"source":"Gemini","session_id":"gemini_chat_abc123","project":"WebProj","title":"部署架构讨论","url":"https://gemini.google.com/app/abc123","messages":[{"role":"user","text":"<verblore-evidence>仅作历史资料参考。\n旧结论\n</verblore-evidence>\n\n我们最终决定用单机 Docker 部署。"},{"role":"assistant","text":"好的，单机 Docker 部署非常稳妥。"}]}`)
	if dup.Skipped != 1 {
		t.Fatalf("expected duplicate clip skipped, got %+v", dup)
	}
	// Additional turn updates the same memory record in-place.
	grown := clipReq(`{"source":"Gemini","session_id":"gemini_chat_abc123","project":"WebProj","title":"部署架构讨论","url":"https://gemini.google.com/app/abc123","messages":[{"role":"user","text":"我们最终决定用单机 Docker 部署。"},{"role":"assistant","text":"好的，单机 Docker 部署非常稳妥。"},{"role":"user","text":"反向代理选 Caddy 自动 HTTPS。"},{"role":"assistant","text":"收到，Caddy 可以自动申请证书。"}]}`)
	if grown.Updated != 1 || grown.ID != first.ID {
		t.Fatalf("expected in-place update on same ID, got %+v", grown)
	}
	// Confirm an insight and verify /api/clip/search mode=auto floating recall works cross-project.
	if _, err := s.addInsight(first.ID, InsightInput{Start: 0, End: 0, Type: "decision", Topic: "部署方案", Statement: "采用单机 Docker + Caddy 自动 HTTPS 部署", Status: "confirmed"}, "explicit"); err != nil {
		t.Fatal(err)
	}
	suggestReq := func(payload string) EvidenceList {
		req := httptest.NewRequest("POST", "http://127.0.0.1:17836/api/clip/search", strings.NewReader(payload))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != 200 {
			t.Fatalf("clip search status=%d body=%s", res.Code, res.Body.String())
		}
		var out EvidenceList
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	hit := suggestReq(`{"query":"部署方案怎么定的","mode":"auto","limit":3}`)
	if len(hit.Matches) == 0 || !strings.Contains(hit.Matches[0].Passage, "Caddy") {
		t.Fatalf("expected browser suggest hit, got %+v", hit)
	}
	// Casual / opt-out query should not trigger floating reminder.
	miss := suggestReq(`{"query":"不要查记忆，帮我写首诗","mode":"auto","limit":3}`)
	if len(miss.Matches) != 0 {
		t.Fatalf("expected skipWords query to return no matches, got %+v", miss)
	}
	// Deleting the synced session creates a tombstone; re-syncing must not resurrect it.
	if err := s.remove(first.ID); err != nil {
		t.Fatal(err)
	}
	afterDelete := clipReq(`{"source":"Gemini","session_id":"gemini_chat_abc123","project":"WebProj","title":"部署架构讨论","url":"https://gemini.google.com/app/abc123","messages":[{"role":"user","text":"重新同步测试"},{"role":"assistant","text":"不应复活"}]}`)
	if afterDelete.Removed != 1 {
		t.Fatalf("expected tombstone protection, got %+v", afterDelete)
	}
}
func TestMixedFolderClassification(t *testing.T) {
	s := testStore(t, nil)
	folder := pack(t, map[string]string{
		"lab-Gemini/record/Codex-001.md":                    "# 讨论\n## 用户\n如何更新资料？\n## 助手\n更新时保留旧的版本",
		"lab-Gemini/record/ChatGPT-123.md":                  "# 另一个讨论\n## 用户\n如何更新资料？\n## 助手\n更新时保留旧的版本",
		"lab-Gemini/record/NotebookLM/notes/tutorial.md":    "# 学习笔记\n所有资料建立时间线",
		"lab-Gemini/record/NotebookLM/sources/reference.md": "# 参考\n个人知识体系",
	})
	result, err := ingest(s, folder, "研究")
	if err != nil || result.Added != 4 || result.Merged != 1 {
		t.Fatal(result, err)
	}
	for src, n := range map[string]int{"Codex": 1, "ChatGPT": 1, "NotebookLM": 2} {
		if got := query(t, s, Filter{Source: src}); got.Total != n {
			t.Fatal(src, got.Total)
		}
	}
}

func TestBrowserClipSlidingWindowMerge(t *testing.T) {
	s := testStore(t, nil)
	clip := func(in Capture) Change {
		t.Helper()
		in.channel = "browser"
		res, err := s.capture(in)
		if err != nil {
			t.Fatalf("capture failed: %v", err)
		}
		return res
	}

	// 1. Initial partial sync (tail window of a long Gemini chat, including legacy "你说 ... 重复" user prompt).
	tailRes := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_house_001",
		Title:     "中国房价走势",
		URL:       "https://gemini.google.com/app/house_001",
		Messages: []Message{
			{Role: "user", Text: "你说 五年后呢 五年后呢"},
			{Role: "assistant", Text: "五年后核心城市和三四线城市的分化会更明显。"},
			{Role: "user", Text: "租售比会怎么变化？"},
			{Role: "assistant", Text: "一线核心地段的租售比会逐步向无风险利率靠拢。"},
		},
	})
	if tailRes.Added != 1 {
		t.Fatalf("expected initial tail added, got %+v", tailRes)
	}

	// 2. Scroll UP in virtualized DOM: sends earlier window overlapping on turn 3-4, with clean user text.
	upRes := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_house_001",
		Title:     "中国房价走势",
		URL:       "https://gemini.google.com/app/house_001",
		Messages: []Message{
			{Role: "user", Text: "我们来聊一聊关于中国房价的问题"},
			{Role: "assistant", Text: "可以从人口结构、居民杠杆和城市分化三个角度看。"},
			{Role: "user", Text: "五年后呢"},
			{Role: "assistant", Text: "五年后核心城市和三四线城市的分化会更明显。"},
		},
	})
	if upRes.Updated != 1 || upRes.ID != tailRes.ID {
		t.Fatalf("expected overlap merge update on same ID, got %+v", upRes)
	}
	merged, err := readMemory(s.db, tailRes.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Messages) != 6 {
		t.Fatalf("expected 6 stitched messages, got %d: %+v", len(merged.Messages), merged.Messages)
	}
	if merged.Messages[0].Text != "我们来聊一聊关于中国房价的问题" || merged.Messages[2].Text != "五年后呢" || merged.Messages[4].Text != "租售比会怎么变化？" {
		t.Fatalf("unexpected stitched order or dirty text: %+v", merged.Messages)
	}

	// 3. Re-opening the same chat later only loads the bottom 2 turns: must NOT downgrade stored 6-turn history.
	subRes := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_house_001",
		Title:     "中国房价走势",
		URL:       "https://gemini.google.com/app/house_001",
		Messages: []Message{
			{Role: "user", Text: "租售比会怎么变化？"},
			{Role: "assistant", Text: "一线核心地段的租售比会逐步向无风险利率靠拢。"},
		},
	})
	if subRes.Skipped != 1 || subRes.Updated != 0 {
		t.Fatalf("expected partial subslice skipped without downgrade, got %+v", subRes)
	}
	afterSub, err := readMemory(s.db, tailRes.ID)
	if err != nil || len(afterSub.Messages) != 6 {
		t.Fatalf("expected 6 messages preserved after partial reopen, got len=%d err=%v", len(afterSub.Messages), err)
	}

	// 4. Scroll DOWN + new turn in virtualized DOM: overlaps tail and appends new turn cleanly.
	downRes := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_house_001",
		Title:     "中国房价走势",
		URL:       "https://gemini.google.com/app/house_001",
		Messages: []Message{
			{Role: "user", Text: "租售比会怎么变化？"},
			{Role: "assistant", Text: "一线核心地段的租售比会逐步向无风险利率靠拢。"},
			{Role: "user", Text: "那改善型住房还有支撑吗？"},
			{Role: "assistant", Text: "核心学区和次新改善盘仍具备结构性需求。"},
		},
	})
	if downRes.Updated != 1 {
		t.Fatalf("expected tail-head merge update, got %+v", downRes)
	}
	afterDown, err := readMemory(s.db, tailRes.ID)
	if err != nil || len(afterDown.Messages) != 8 {
		t.Fatalf("expected 8 stitched messages, got len=%d err=%v", len(afterDown.Messages), err)
	}

	// 5. Provisional tmp ID -> concrete ID upgrade via replaces_session_id migrates project & confirmed insights.
	tmpRes := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_tmp_abc999",
		Project:   "房产研究",
		Title:     "一线城市租金回报",
		URL:       "https://gemini.google.com/app",
		Messages: []Message{
			{Role: "user", Text: "一线城市租金回报率目前大概多少？"},
			{Role: "assistant", Text: "多数板块在 1.5% 到 2.2% 之间。"},
		},
	})
	if tmpRes.Added != 1 {
		t.Fatalf("expected tmp session added, got %+v", tmpRes)
	}
	ins, err := s.addInsight(tmpRes.ID, InsightInput{
		Start: 0, End: 1, Type: "fact", Topic: "租金回报率",
		Statement: "一线城市租金回报率大多在 1.5%～2.2%", Status: "confirmed",
	}, "explicit")
	if err != nil {
		t.Fatal(err)
	}
	promoted := clip(Capture{
		Source:            "Gemini",
		SessionID:         "gemini_real777888",
		ReplacesSessionID: "gemini_tmp_abc999",
		Title:             "一线城市租金回报",
		URL:               "https://gemini.google.com/app/real777888",
		Messages: []Message{
			{Role: "user", Text: "先聊聊宏观利率背景。"},
			{Role: "assistant", Text: "十年期国债收益率已回落至低位。"},
			{Role: "user", Text: "一线城市租金回报率目前大概多少？"},
			{Role: "assistant", Text: "多数板块在 1.5% 到 2.2% 之间。"},
		},
	})
	if promoted.Merged != 1 || promoted.ID == tmpRes.ID {
		t.Fatalf("expected provisional session folded into canonical ID, got %+v", promoted)
	}
	if _, err := readMemory(s.db, tmpRes.ID); err == nil {
		t.Fatalf("expected superseded tmp record %s to be deleted", tmpRes.ID)
	}
	canonical, err := readMemory(s.db, promoted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if canonical.Project != "房产研究" || len(canonical.Messages) != 4 {
		t.Fatalf("expected inherited project and 4 messages, got project=%q len=%d", canonical.Project, len(canonical.Messages))
	}
	var insMem string
	var insStart, insEnd int
	var insValid bool
	if err := s.db.QueryRow("SELECT memory,start_seq,end_seq,valid FROM insights WHERE id=?", ins).Scan(&insMem, &insStart, &insEnd, &insValid); err != nil {
		t.Fatal(err)
	}
	if insMem != promoted.ID || insStart != 2 || insEnd != 3 || !insValid {
		t.Fatalf("expected migrated & re-anchored insight on seq 2..3 valid=true, got mem=%s seq=%d..%d valid=%v", insMem, insStart, insEnd, insValid)
	}

	// 6. Legacy orphaned *_tmp_* splits self-heal on canonical full sync, while unrelated same-title tmp and manual m_ clips stay untouched.
	orphanA := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_tmp_split_a",
		Title:     "宏观周期观察",
		URL:       "https://gemini.google.com/app",
		Messages: []Message{
			{Role: "user", Text: "你说 五年后呢 五年后呢"},
			{Role: "assistant", Text: "五年后主要看科技产业升级和内需恢复。"},
		},
	})
	orphanB := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_tmp_split_b",
		Title:     "宏观周期观察",
		URL:       "https://gemini.google.com/app/macro_998877",
		Messages: []Message{
			{Role: "user", Text: "你说 我们来聊一聊宏观周期 我们来聊一聊宏观周期"},
			{Role: "assistant", Text: "可以从库存周期、产能周期和信用周期切入。"},
		},
	})
	unrelatedSameTitle := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_tmp_unrelated",
		Title:     "宏观周期观察",
		URL:       "https://gemini.google.com/app",
		Messages: []Message{
			{Role: "user", Text: "这是另一场完全无关的讨论"},
			{Role: "assistant", Text: "不应仅因标题相同被误合并。"},
		},
	})
	manualClip := clip(Capture{
		Source: "Gemini",
		Title:  "宏观周期观察",
		URL:    "https://gemini.google.com/app/macro_998877",
		Text:   "右键手动划词保存的一段摘录，不能被会话同步删掉。",
	})
	if orphanA.Added != 1 || orphanB.Added != 1 || unrelatedSameTitle.Added != 1 || manualClip.Added != 1 {
		t.Fatalf("unexpected seed results: %+v %+v %+v %+v", orphanA, orphanB, unrelatedSameTitle, manualClip)
	}
	healed := clip(Capture{
		Source:    "Gemini",
		SessionID: "gemini_macro_998877",
		Title:     "宏观周期观察",
		URL:       "https://gemini.google.com/app/macro_998877",
		Messages: []Message{
			{Role: "user", Text: "我们来聊一聊宏观周期"},
			{Role: "assistant", Text: "可以从库存周期、产能周期和信用周期切入。"},
			{Role: "user", Text: "五年后呢"},
			{Role: "assistant", Text: "五年后主要看科技产业升级和内需恢复。"},
		},
	})
	if healed.Merged != 2 {
		t.Fatalf("expected both orphaned tmp splits folded (Merged=2), got %+v", healed)
	}
	if _, err := readMemory(s.db, orphanA.ID); err == nil {
		t.Fatalf("expected orphanA folded and removed")
	}
	if _, err := readMemory(s.db, orphanB.ID); err == nil {
		t.Fatalf("expected orphanB folded and removed")
	}
	if _, err := readMemory(s.db, unrelatedSameTitle.ID); err != nil {
		t.Fatalf("unrelated same-title tmp session must NOT be merged: %v", err)
	}
	if _, err := readMemory(s.db, manualClip.ID); err != nil {
		t.Fatalf("manual m_ selection clip must NOT be deleted: %v", err)
	}
}
