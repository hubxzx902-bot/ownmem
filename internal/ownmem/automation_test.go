package ownmem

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
{"type":"USER_INPUT","content":"<ownmem-evidence>PRIVATE</ownmem-evidence>"}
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
	t.Setenv("OWNMEM_ACCESS_FILE", filepath.Join(s.cfg.dir, "auth", "settings.json"))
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
