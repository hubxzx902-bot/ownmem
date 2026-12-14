package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestClockAndWriter(t *testing.T) {
	s := testStore(t, nil)
	c := Capture{Source: "ChatGPT", Project: "项目一", Text: "校验分享菜单来源平台与入库方式", channel: "mcp", writer: "Codex", Tags: []string{"常用"}}
	id := addExample(t, s, c)
	before, err := readMemory(s.db, id)
	if err != nil || before.At != "" || before.Saved == "" || before.FirstSaved != before.Saved || before.Channel != "mcp" || before.Writer != "Codex" || before.Source != "ChatGPT" {
		t.Fatal(before, err)
	}
	c.OccurredAt = "2024-04-03T07:08:09.125+08:00"
	c.UpdatedAt = "2024-04-01"
	if _, err = s.capture(c); err == nil {
		t.Fatal("inverted times accepted")
	}
	c.UpdatedAt = "2024-04-04"
	if r, e := s.capture(c); e != nil || r.Skipped != 1 || r.ID != id {
		t.Fatal(r, e)
	}
	after, err := readMemory(s.db, id)
	if err != nil || after.At != "2024-04-02T23:08:09.125Z" || after.Saved != before.Saved || after.UpdatedAt != "2024-04-04" {
		t.Fatal(after, err)
	}
	for _, ts := range []string{"1683605168", "1683605168000", "1683605168000000", "1683605168000000000", "2023-05-09T12:06:08+08:00"} {
		if v, _ := parseTime(ts); v != "2023-05-09T04:06:08Z" {
			t.Fatal(ts, v)
		}
	}
	for _, ts := range []string{"今天", "2025-02-29", "2026-12-01T18:00:00"} {
		if _, e := declaredTime(ts); e == nil {
			t.Fatal("bad timestamp", ts)
		}
	}
	date := "2022-07-01"
	if err = s.edit(id, Edit{OccurredAt: &date}); err != nil {
		t.Fatal(err)
	}
	addExample(t, s, c)
	c.Source = "Gemini"
	c.channel = "manual"
	c.writer = ""
	c.OccurredAt = "2021-02-01"
	c.Tags = []string{"关联"}
	c.Text += "有更新"
	next := addExample(t, s, c)
	c.Source = "Codex"
	c.UpdatedAt = ""
	c.OccurredAt = ""
	c.Text += "没有时间"
	other := addExample(t, s, c)
	c.Project = "项目二"
	c.Text += "其他"
	c.Tags = []string{"不在范围"}
	addExample(t, s, c)
	for _, tc := range []struct{ sort, first, last string }{{"newest", id, other}, {"oldest", next, other}, {"saved", other, id}} {
		got := query(t, s, Filter{Project: "项目一", Sort: tc.sort})
		if len(got.Hits) != 3 || got.Hits[0].ID != tc.first || got.Hits[2].ID != tc.last {
			t.Fatal(tc.sort, got)
		}
	}
	f := Filter{Project: "项目一", Source: "ChatGPT,Gemini"}
	if r := query(t, s, f); r.Total != 2 || r.Hits[0].At != date || r.Hits[0].TimeSource != "manual" {
		t.Fatal(r)
	}
	opts, e := s.options(f)
	if e != nil || len(opts.Tags) != 2 || len(opts.Sources) != 3 || opts.Channels["mcp"] != 1 || opts.Tags["不在范围"] != 0 {
		t.Fatal(opts, e)
	}
	f.Channel = "mcp"
	if r := query(t, s, f); r.Total != 1 || r.Hits[0].ID != id {
		t.Fatal(r)
	}
}

func TestOriginalMessageTimes(t *testing.T) {
	s := testStore(t, nil)
	raw := "# 设备策略\n**原始对话时间**：2021-03-04T07:30:00+08:00\n## 用户 · 2021-03-04T07:31:00+08:00\n我决定仅启用本地队列。\n## 助手（2021-03-04T07:32:00+08:00）\n已确认。\n更新时间：2026-03-02"
	change, err := importFiles(s, "", map[string]string{"Codex-demo.md": raw})
	if err != nil {
		t.Fatal(err)
	}
	m, err := readMemory(s.db, change.ID)
	if err != nil || m.At != "2021-03-03T23:30:00Z" || m.UpdatedAt != "2021-03-03T23:32:00Z" || m.Channel != "file" || len(m.Messages) != 2 || !strings.Contains(m.Messages[1].Text, "2026-03-02") {
		t.Fatal(err, m)
	}
	rawHit := recallFor(t, s, m.Project, "我决定仅启用本地队列。", "manual")
	if len(rawHit.Matches) != 1 || rawHit.Matches[0].At != "2021-03-03T23:31:00Z" || rawHit.Matches[0].ConversationAt != m.At || rawHit.Matches[0].Count != 2 {
		t.Fatal(rawHit)
	}
	e := s.transact(func(tx *sql.Tx) error {
		_, e := putInsight(tx, m, InsightInput{Type: "decision", Topic: "本地队列", Statement: m.Messages[0].Text, Status: "confirmed"}, "manual")
		return e
	})
	if e != nil {
		t.Fatal(e)
	}
	f := recallFor(t, s, m.Project, "我们之前决定的本地队列是什么？", "auto")
	if len(f.Matches) != 1 || f.Matches[0].At != m.Messages[0].At || f.Matches[0].Saved != m.Saved || f.Matches[0].Count != 2 {
		t.Fatal(f)
	}
	buf := new(bytes.Buffer)
	enc, e := zstd.NewWriter(buf)
	if e != nil {
		t.Fatal(e)
	}
	enc.Write([]byte(`{"type":"session_meta","payload":{"id":"codex-time","timestamp":"2024-03-01T02:00Z"}}
{"type":"response_item","timestamp":"2024-03-01T02:01:00.111Z","payload":{"type":"message","role":"user","content":"压缩文件的时间"}}
{"type":"response_item","timestamp":"2024-03-01T02:01:13Z","payload":{"type":"message","role":"assistant","phase":"commentary","content":"临时进展"}}`))
	if e = enc.Close(); e != nil {
		t.Fatal(e)
	}
	out, e := importFiles(s, "", map[string]string{"rollout-foo.jsonl.zst": buf.String()})
	if e != nil {
		t.Fatal(e)
	}
	log, e := readMemory(s.db, out.ID)
	if e != nil || log.At != "2024-03-01T02:00:00Z" || log.Source != "Codex" || log.Count != 1 || log.Messages[0].At != "2024-03-01T02:01:00.111Z" {
		t.Fatal(log, e)
	}
}

func TestTimeRepairOnlyFillsMissing(t *testing.T) {
	s := testStore(t, nil)
	id := addExample(t, s, Capture{Text: "长期保留原始正文和关联版本", Source: "Codex"})
	var hash string
	if e := s.db.QueryRow("SELECT digest FROM memories WHERE id=?", id).Scan(&hash); e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec("INSERT INTO summaries VALUES(?,?)", id, "用户核对后的摘要"); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(t.TempDir(), "manifest.json")
	item := timeRecord{Source: "codex-log", Thread: "valid", Expected: hash, ID: id, At: "2025-01-01", Times: map[int]string{0: "2025-01-02"}}
	run := func(v timeRecord) repairCount {
		data, _ := json.Marshal([]timeRecord{v})
		if e := os.WriteFile(file, data, 0600); e != nil {
			t.Fatal(e)
		}
		n, e := s.repairTimes(file)
		if e != nil {
			t.Fatal(e)
		}
		return n
	}
	stale := item
	stale.Expected = "different"
	if run(stale).Skipped != 1 || run(item).Messages != 1 || run(item).Skipped != 1 {
		t.Fatal("repair was not conditional and idempotent")
	}
	m, e := readMemory(s.db, id)
	if e != nil || m.Messages[0].At != "2025-01-02" || m.At != "2025-01-01" || s.enrich(&m) != nil || m.Summary == "" {
		t.Fatal(e, m)
	}
	var unchanged bool
	if e = s.db.QueryRow("SELECT digest=? AND json_extract(cast(body AS text),'$[0].at') IS NULL FROM memories WHERE id=?", hash, id).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal(e)
	}
}

func TestProjectDeletionIsAtomicAndExact(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	main := Capture{Project: w.Project, Text: "项目内部的经验内容需要检查权限", Type: "knowledge", Topic: "文档", Status: "confirmed", Locked: true}
	first := addExample(t, s, main)
	old := addExample(t, s, Capture{Project: w.Project, Text: "归档材料仍算入删除范围"})
	outside := addExample(t, s, Capture{Project: "SuperSleep 2", Text: main.Text})
	yes := true
	if err := s.edit(old, Edit{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	blob := pack(t, map[string]string{"word/document.xml": "<doc><p><t>共用的一份文档</t></p></doc>"})
	file := func(project string) Change {
		c, e := s.ingest(t.Context(), project, "研究", "文档", "", func(b *batch) error {
			return b.file("共享.docx", bytes.NewReader(blob), int64(len(blob)))
		})
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	shared := file("SuperSleep 2")
	deleted := file(w.Project)
	if _, err := s.db.Exec("INSERT INTO summaries VALUES(?,?)", first, "临时摘要"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO vectors SELECT DISTINCT vector_key,'test',x'01' FROM parts"); err != nil {
		t.Fatal(err)
	}
	p, err := s.projectPreview(w.Project)
	if err != nil || p.Records != 3 || p.Archived != 1 || p.Insights != 1 || p.Locked != 1 || p.Bindings != 1 || p.Files != 1 || p.Shared != 1 || len(p.Lessons) != 1 {
		t.Fatal(p, err)
	}
	q := projectRequest{Project: p.Project, Token: p.Token}
	if s.deleteProject(q) == nil {
		t.Fatal("name not confirmed")
	}
	q.Confirm = w.Project
	if e := s.edit(old, Edit{Favorite: &yes}); e != nil {
		t.Fatal(e)
	}
	if s.deleteProject(q) == nil {
		t.Fatal("stale preview accepted")
	}
	p, err = s.projectPreview(w.Project)
	if err != nil {
		t.Fatal(err)
	}
	q.Token = p.Token
	q.Keep = p.Lessons
	if s.deleteProject(q) == nil {
		t.Fatal("copied original unchanged")
	}
	q.Keep[0].Text = "定期复核访问控制范围"
	if _, err = s.db.Exec(`CREATE TRIGGER fail_delete BEFORE DELETE ON memories BEGIN SELECT RAISE(FAIL,'test'); END;`); err != nil {
		t.Fatal(err)
	}
	if s.deleteProject(q) == nil {
		t.Fatal("failed SQL must roll back")
	}
	if r := query(t, s, Filter{Project: retainedProject}); r.Total != 0 {
		t.Fatal(r)
	}
	if _, ok := s.bindingFor(w.Root); !ok {
		t.Fatal("removed binding on failure")
	}
	if _, err = s.db.Exec("DROP TRIGGER fail_delete"); err != nil {
		t.Fatal(err)
	}
	if e := s.deleteProject(q); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{first, old, deleted.ID} {
		if _, e := readMemory(s.db, id); !errors.Is(e, sql.ErrNoRows) {
			t.Fatal(id, e)
		}
	}
	if _, ok := s.bindingFor(w.Root); ok {
		t.Fatal("stale hook binding")
	}
	for _, id := range []string{shared.ID, outside} {
		m, e := readMemory(s.db, id)
		if e != nil || m.Project != "SuperSleep 2" || s.enrich(&m) != nil || id == shared.ID && m.Attachment == nil {
			t.Fatal(id, e)
		}
	}
	if c := file(w.Project); c.Removed != 1 {
		t.Fatal(c)
	}
	if r := query(t, s, Filter{Project: retainedProject}); r.Total != 1 || r.Hits[0].Preview != q.Keep[0].Text {
		t.Fatal(r)
	}
	for _, check := range []string{
		"SELECT count(*) FROM insights", "SELECT count(*) FROM summaries", "SELECT count(*) FROM pragma_foreign_key_check",
		"SELECT count(*) FROM vectors WHERE key NOT IN (SELECT vector_key FROM parts)",
		"SELECT count(*) FROM terms WHERE rowid NOT IN (SELECT id FROM parts)",
		"SELECT count(*) FROM blobs WHERE hash NOT IN (SELECT blob FROM asset_links)",
	} {
		var n int
		if e := s.db.QueryRow(check).Scan(&n); e != nil || n != 0 {
			t.Fatal(check, n, e)
		}
	}
}

func TestResponsiblePersonAndOptOut(t *testing.T) {
	s := testStore(t, nil)
	addExample(t, s, Capture{Project: "本地", Text: "我决定审计规则每周检查一次", Type: "decision", Topic: "审计规则", Status: "confirmed"})
	for _, q := range []string{"禁用记忆，之前的审计规则是什么", "别从记忆库里找，之前的审计规则是什么", "忽略以往对话，之前的审计规则是什么"} {
		if r := recallFor(t, s, "本地", q, "auto"); r.Reason != "no_history_intent" || len(r.Matches) != 0 {
			t.Fatal(q, r)
		}
	}
	for _, q := range []string{"之前决定的审计规则谁负责？", "之前审计规则的负责人是谁？"} {
		if r := recallFor(t, s, "本地", q, "auto"); len(r.Matches) != 0 {
			t.Fatal(q, r)
		}
	}
}

func TestLinkedPlatformTakesPriorityOverWriter(t *testing.T) {
	s := testStore(t, nil)
	for _, tc := range []struct{ source, url, want string }{
		{"", "https://gemini.google.com/app/abc", "Gemini"},
		{"", "https://www.chatgpt.com/c/abc", "ChatGPT"},
		{"", "https://chatgpt.com.example.org/?q=gemini.google.com", "Codex"},
		{"", "https://notebooklm.google.com/notebook/abc", "NotebookLM"},
		{"DeepSeek", "https://gemini.google.com/app/abc", "DeepSeek"},
	} {
		id := addExample(t, s, Capture{Project: "来源", Source: tc.source, URL: tc.url, channel: "mcp", writer: "Codex", Text: "完整描述图书借阅归还过程中的异常情况" + tc.want})
		m, e := readMemory(s.db, id)
		if e != nil || m.Source != tc.want || m.Writer != "Codex" || m.Channel != "mcp" {
			t.Fatal(m, e)
		}
	}
	r, e := s.evidence(t.Context(), localBase, SearchInput{Query: "图书借阅", Source: "ChatGPT,Gemini", Channel: "mcp"})
	if e != nil || len(r.Matches) != 2 {
		t.Fatal(r, e)
	}
	r, e = s.evidence(t.Context(), localBase, SearchInput{Query: "图书借阅", Source: "ChatGPT,Gemini", Channel: "hook"})
	if e != nil || len(r.Matches) > 0 {
		t.Fatal(r, e)
	}
}

func TestBoundPlanAndProjectRemovalRace(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(home, ".gemini", "antigravity", "brain", "ag-session")
	transcript := filepath.Join(root, ".system_generated", "logs", "transcript.jsonl")
	if e := os.MkdirAll(filepath.Dir(transcript), 0700); e != nil {
		t.Fatal(e)
	}
	write := func(path, data string) {
		if e := os.WriteFile(path, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	ev := SpoolEvent{Root: w.Root, Client: "Antigravity", File: transcript, Session: "ag-session"}
	write(transcript, `{"type":"USER_INPUT","content":"开发方案如何实施","created_at":"2024-03-04T02:03:04Z"}`)
	write(filepath.Join(root, "implementation_plan.md"), "# 本地索引优化\n```go\nPRIVATE\n```")
	write(filepath.Join(root, "design.md"), "# 不可采集\napi_key=PRIVATE")
	write(filepath.Join(home, "noise"), "PRIVATE")
	if e := os.Symlink(filepath.Join(home, "noise"), filepath.Join(root, "walkthrough.md")); e != nil {
		t.Fatal(e)
	}
	c, e := s.collect(t.Context(), w, ev, home)
	if e != nil || c.Added != 2 {
		t.Fatal(c, e)
	}
	r := query(t, s, Filter{Q: "索引优化", Channel: "hook"})
	if r.Total != 1 || r.Hits[0].At != "" || r.Hits[0].File != "ag-session/implementation_plan.md" || query(t, s, Filter{Q: "PRIVATE"}).Total != 0 {
		t.Fatal(r)
	}
	p, e := s.projectPreview(w.Project)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.deleteProject(projectRequest{Project: w.Project, Confirm: w.Project, Token: p.Token}); e != nil {
		t.Fatal(e)
	}
	// An event parsed before the project was deleted must not re-create it.
	c, e = s.collect(t.Context(), w, ev, home)
	if e != nil || c.Added != 0 || query(t, s, Filter{}).Total != 0 {
		t.Fatal(e, c)
	}
}

func TestAdditionalTimeFormatsAndSourceMissing(t *testing.T) {
	s := testStore(t, nil)
	for _, tc := range []struct{ filename, body, at, msgAt string }{
		{"conversations.json", `[{"id":"numeric-string","create_time":"2023-09-02T00:01:02+08:00","mapping":{"x":{"message":{"create_time":"1693584081000","author":{"role":"user"},"content":{"content_type":"text","parts":["首条信息"]}}}}}]`, "2023-09-01T16:01:02Z", "2023-09-01T16:01:21Z"},
		{"Antigravity.json", `{"trajectoryId":"eg","createdAt":"2025-01-01","steps":[{"metadata":{"createdAt":"2025-01-01T03:00:00Z"},"userInput":{"text":"时间保留"}}]}`, "2025-01-01", "2025-01-01T03:00:00Z"},
		{"capture.json", `{"supersleepCapture":1,"records":[{"source":"Gemini","id":"mobile-abcdef","text":"旧移动端导出","createdAt":"2025-01-01T01:02:03Z"}]}`, "", ""},
		{"capture2.json", `{"supersleepCapture":1,"records":[{"source":"Gemini","id":"mobile-6789","text":"新移动端导出","capturedAt":"2026-01-01T01:02:03Z","occurred_at":"2024-01-01"}]}`, "2024-01-01", ""},
	} {
		c, e := importFiles(s, "", map[string]string{tc.filename: tc.body})
		if e != nil {
			t.Fatal(tc.filename, e)
		}
		m, e := readMemory(s.db, c.ID)
		if e != nil || m.At != tc.at || m.Messages[0].At != tc.msgAt {
			t.Fatal(tc.filename, m, e)
		}
	}
	if strings.Join(zhPhrases("之前决定的 CAS-771 版本为何需要离线索引？"), " ") == "" {
		t.Fatal("missing identifiers")
	}
	if len(zhPhrases("“精确检索”是什么？")) > 0 {
		t.Fatal("literal query split")
	}
}
