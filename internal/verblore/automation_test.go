package verblore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRecallAbstainsOnUnsupportedAttributes(t *testing.T) {
	s := testStore(t, nil)
	for topic, text := range map[string]string{"终端上传路径": "终端上传路径在用户主目录", "连接超时": "客户端连接超时为 20 秒", "云端配色": "云端配色是绿色", "处理协议": "请求使用 JSON 协议", "录音同步方式": "录音由本地队列处理"} {
		if _, err := s.capture(Capture{Project: "test", Title: topic, Text: text, Type: "decision", Topic: topic, Status: "confirmed"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"服务端连接超时之前定了多久", "上次云端超时决定了多少秒", "之前定的终端上传周期", "之前决定的录音同步方式重试次数是多少", "我们之前决定的处理日期呢", "之前的录音采样频率是什么"} {
		if r := recallFor(t, s, "test", q, "auto"); len(r.Matches) > 0 {
			t.Fatal("unsafe injection", q, r)
		}
	}
	for _, q := range []string{"之前决定的音频同步方法是什么", "录音同步策略最后定的什么", "我们决定的终端上传路径是什么"} {
		if r := recallFor(t, s, "test", q, "auto"); len(r.Matches) != 1 {
			t.Fatal("missed evidence", q, r)
		}
	}
}
func TestDoNotMoveToUnrelatedDecision(t *testing.T) {
	s := testStore(t, nil)
	m := Memory{Meta: Meta{ID: "x_example", Project: "test", Source: "Codex", Title: "备忘"}, Messages: []Message{{Role: "user", Text: "我决定优先导出本地文件"}, {Role: "assistant", Text: "API 超时策略待确认"}, {Role: "user", Text: "这个问题先搁置"}}}
	if err := s.transact(func(tx *sql.Tx) error {
		if e := saveMemory(tx, &m, &Change{}); e != nil {
			return e
		}
		h := Hit{Meta: m.Meta, Seq: 1, Role: "assistant", Field: "related"}
		if e := positionDecision(tx, &h, "之前决定的 API 超时策略是什么"); e != nil {
			return e
		}
		if h.Seq != 1 {
			t.Fatal(h)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestStopScopedCapture(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	newEvent := func(session string) SpoolEvent {
		name := filepath.Join(home, ".gemini", "antigravity", "brain", session, ".system_generated", "logs", "transcript.jsonl")
		if e := os.MkdirAll(filepath.Dir(name), 0700); e != nil {
			t.Fatal(e)
		}
		return SpoolEvent{Root: w.Root, Session: session, Client: "Antigravity", File: name}
	}
	a, b := newEvent("ag-session-A"), newEvent("ag-session-B")
	write := func(ev SpoolEvent, extra string) {
		raw := fmt.Sprintf(`{"type":"USER_INPUT","content":"%s 的离线版本需求","created_at":"2026-11-01T01:02:30Z"}
{"type":"GENERIC","content":"PRIVATE"}
{"type":"PLANNER_RESPONSE","tool_calls":[{"args":"PRIVATE"}]}
{"type":"PLANNER_RESPONSE","content":"实施计划：本地同步","created_at":"2026-11-01T01:02:35Z"}
{"type":"USER_INPUT","content":"api_key=PRIVATE"}
{"type":"USER_INPUT","content":"<verblore-evidence>PRIVATE</verblore-evidence>"}
{"type":"USER_INPUT","content":"<supersleep-evidence>PRIVATE</supersleep-evidence>"}
`, ev.Session) + extra
		if e := os.WriteFile(ev.File, []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
	}
	for _, ev := range []SpoolEvent{a, b} {
		write(ev, "")
		if e := spool(ev); e != nil {
			t.Fatal(e)
		}
		target := filepath.Join(spoolDir(w.Root), digest(ev.Client+"/"+ev.Session)+".json")
		data, _ := os.ReadFile(target)
		if strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "离线版本需求") {
			t.Fatal("raw data in queue")
		}
		past := time.Now().Add(-2 * time.Second)
		os.Chtimes(target, past, past)
	}
	s.drainWorkspace(t.Context(), w, home)
	if r := query(t, s, Filter{}); r.Total != 2 {
		t.Fatal(r)
	}
	if query(t, s, Filter{Q: "PRIVATE"}).Total != 0 {
		t.Fatal("injected or sensitive text captured")
	}
	if c, e := s.collect(t.Context(), w, a, home); e != nil || c.Skipped != 1 {
		t.Fatal(c, e)
	}
	write(a, `{"type":"USER_INPUT","content":"我决定使用本地优先。","created_at":"2026-11-01T01:03:00Z"}`)
	changed, e := s.collect(t.Context(), w, a, home)
	if e != nil || changed.Updated != 1 {
		t.Fatal(changed, e)
	}
	result, e := readMemory(s.db, changed.ID)
	if e != nil || len(result.Messages) != 3 {
		t.Fatal(result, e)
	}
	if r := query(t, s, Filter{}); r.Total != 2 {
		t.Fatal("different conversations merged")
	}
	if facts, _ := s.visibleInsights(changed.ID); len(facts) != 1 || facts[0].Status != "confirmed" {
		t.Fatal(facts)
	}
	if err := s.remove(changed.ID); err != nil {
		t.Fatal(err)
	}
	if again, err := s.collect(t.Context(), w, a, home); err != nil || again.Removed != 1 {
		t.Fatal("resurrected deletion", again, err)
	}
	a.File = b.File
	if _, e = s.collect(t.Context(), w, a, home); e == nil {
		t.Fatal("accepted mismatched transcript")
	}
	if _, e = s.collect(t.Context(), Binding{Root: w.Root}, b, home); e == nil {
		t.Fatal("captured disabled workspace")
	}
}
func TestCodexEventFiltering(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	file := filepath.Join(home, ".codex", "sessions", "2026", "rollout-now-test-session.jsonl")
	os.MkdirAll(filepath.Dir(file), 0700)
	fixture := func(dir string) {
		raw := fmt.Sprintf(`{"type":"session_meta","payload":{"id":"test-session","cwd":%q}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"PRIVATE"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"最初需求"}]},"timestamp":"2026-12-14T10:00:00Z"}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"PRIVATE 计划"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"方案为本地启动"}]},"timestamp":"2026-12-14T10:00:01Z"}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<send_user_message_question_reply>[{\"answer\":\"仅保存原文\"}]</send_user_message_question_reply>"}]},"timestamp":"2026-12-14T10:00:04Z"}
`, dir)
		os.WriteFile(file, []byte(raw), 0600)
	}
	ev := SpoolEvent{File: file, Root: w.Root, Session: "test-session", Client: "Codex"}
	fixture(home)
	if _, e := s.collect(t.Context(), w, ev, home); e == nil {
		t.Fatal("accepted other workspace")
	}
	fixture(w.Root)
	c, e := s.collect(t.Context(), w, ev, home)
	if e != nil || c.Added != 1 {
		t.Fatal(c, e)
	}
	m, _ := readMemory(s.db, c.ID)
	if m.Count != 3 || m.Messages[2].Text != "仅保存原文" {
		t.Fatal(m)
	}
}
func TestHookInputAndDedup(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	c, e := s.capture(Capture{Source: "Codex", Project: w.Project, Type: "decision", Topic: "存储方式", Status: "confirmed", Text: "本机保存"})
	if e != nil {
		t.Fatal(e)
	}
	listener := httptest.NewServer(s.handler(localBase))
	defer listener.Close()
	t.Setenv("VERBLORE_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))
	u, _ := url.Parse(listener.URL)
	port, _ := strconv.Atoi(u.Port())
	for _, client := range []string{"codex", "antigravity"} {
		in := HookInput{Session: "test-session", Root: w.Root, Event: "SessionStart", AGSession: "test-session", AGEvent: "SessionStart"}
		call := func() string { raw, _ := json.Marshal(localHook(in, client, w.Root, port)); return string(raw) }
		data := call()
		expected := "additionalContext"
		if client == "antigravity" {
			expected = "injectSteps"
		}
		if !strings.Contains(data, expected) || !strings.Contains(data, c.ID) {
			t.Fatal(data)
		}
		if v := call(); v != "{}" {
			t.Fatal("duplicate context", v)
		}
		in.AGSession = "next-session"
		in.AGEvent = "PreInvocation"
		in.Invocation = 1
		in.AGPrompt = "之前的存储方式"
		if client == "antigravity" && call() != "{}" {
			t.Fatal("non-initial invocation")
		}
		in.Root = filepath.Dir(w.Root)
		if call() != "{}" {
			t.Fatal("workspace leak")
		}
	}
}
func TestCandidateJobIsLocalAndGrounded(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": `{"items":[{"seq":0,"type":"knowledge","topic":"同步","statement":"使用本地队列"},{"seq":0,"type":"decision","topic":"选择","statement":"助手方案已采纳"},{"seq":99,"type":"goal","topic":"伪造","statement":"无依据"}]}`}})
	}))
	defer local.Close()
	s := testStore(t, nil)
	config := s.cfg.active.Load().Settings
	config.Summary.Base = local.URL
	if e := s.apply(config, true); e != nil {
		t.Fatal(e)
	}
	id := addExample(t, s, Capture{Text: "讨论本地队列如何运行"})
	if err := s.transact(func(tx *sql.Tx) error { return queueKnowledge(tx, id) }); err != nil {
		t.Fatal(err)
	}
	if err := s.workKnowledge(context.Background()); err != nil {
		t.Fatal(err)
	}
	fs, err := s.visibleInsights(id)
	if err != nil || len(fs) != 1 || fs[0].Status != "candidate" {
		t.Fatal(fs, err)
	}
	if err = s.review(fs[0].ID, Review{Action: "confirm"}); err != nil {
		t.Fatal(err)
	}
	if err = s.review(fs[0].ID, Review{Action: "reject"}); err != nil {
		t.Fatal(err)
	}
	if after, _ := s.visibleInsights(id); len(after) > 0 {
		t.Fatal(after)
	}
}

func TestAntigravityFullTranscriptAndUserRequestUnwrap(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	session := "ag-full-2026"
	fullPath := filepath.Join(home, ".gemini", "antigravity", "brain", session, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(fullPath), 0700); err != nil {
		t.Fatal(err)
	}
	raw := `{"type":"USER_INPUT","content":"<USER_REQUEST>\n我决定统一采用本机优先架构\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-15T18:00:00+08:00.\n</ADDITIONAL_METADATA>","created_at":"2026-12-15T10:00:00Z"}
{"type":"PLANNER_RESPONSE","content":"已按本机优先架构实施。","created_at":"2026-12-15T10:00:05Z"}
`
	if err := os.WriteFile(fullPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	ev := SpoolEvent{Root: w.Root, Client: "Antigravity", Session: session, File: fullPath}
	if err := spool(ev); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(spoolDir(w.Root), digest(ev.Client+"/"+ev.Session)+".json")
	past := time.Now().Add(-2 * time.Second)
	_ = os.Chtimes(target, past, past)

	s.drainWorkspace(t.Context(), w, home)

	res := query(t, s, Filter{})
	if res.Total != 1 {
		t.Fatalf("expected 1 captured memory from transcript_full.jsonl, got %d", res.Total)
	}
	m, err := readMemory(s.db, res.Hits[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "我决定统一采用本机优先架构" {
		t.Fatalf("expected unwrapped title, got %q", m.Title)
	}
	if m.File != session+"/transcript_full.jsonl" {
		t.Fatalf("unexpected file metadata: %q", m.File)
	}
	if len(m.Messages) != 2 || strings.Contains(m.Messages[0].Text, "<USER_REQUEST>") || strings.Contains(m.Messages[0].Text, "<ADDITIONAL_METADATA>") {
		t.Fatalf("wrapper tags leaked into captured message: %#v", m.Messages)
	}
	facts, err := s.visibleInsights(m.ID)
	if err != nil || len(facts) != 1 || facts[0].Status != "confirmed" {
		t.Fatalf("expected explicit decision rule extraction after unwrapping <USER_REQUEST>, got %#v (err=%v)", facts, err)
	}

	// Verify discoverLocalTranscripts prefers transcript_full.jsonl when both exist
	compactPath := filepath.Join(filepath.Dir(fullPath), "transcript.jsonl")
	if err := os.WriteFile(compactPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	found := discoverLocalTranscripts(home)
	if len(found) != 1 || found[0].path != fullPath {
		t.Fatalf("expected transcript_full.jsonl to be preferred, got %#v", found)
	}

	// Verify drainQueue reports specific failure reason instead of masking err
	bad := SpoolEvent{Root: w.Root, Client: "Antigravity", Session: "ag-bad-path-1", File: filepath.Join(home, "not-allowed.jsonl")}
	if err := os.WriteFile(bad.File, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := spool(bad); err != nil {
		t.Fatal(err)
	}
	badTarget := filepath.Join(spoolDir(w.Root), digest(bad.Client+"/"+bad.Session)+".json")
	_ = os.Chtimes(badTarget, past, past)
	s.drainWorkspace(t.Context(), w, home)
	ws, err := s.bindings()
	if err != nil || len(ws) != 1 || !strings.Contains(ws[0].Result, "会话路径与平台或 ID 不符") {
		t.Fatalf("expected specific error in binding result, got %#v (err=%v)", ws, err)
	}
}
