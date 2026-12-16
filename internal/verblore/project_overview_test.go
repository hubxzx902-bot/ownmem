package verblore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

func TestProjectOverviewEvidence(t *testing.T) {
	s := testStore(t, nil)
	project := "移动端 / 笔记 & 同步"
	save := func(in Capture) Change {
		t.Helper()
		if in.Project == "" {
			in.Project = project
		}
		if in.Status == "" {
			in.Status = "confirmed"
		}
		x, err := s.capture(in)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	old := save(Capture{Source: "ChatGPT", Topic: "同步方式", Text: "先试云端同步", Type: "decision"})
	current := save(Capture{Source: "Codex", Topic: "同步 方式", Text: "决定改为离线队列", Type: "decision", Locked: true, Supersedes: old.InsightID, OccurredAt: "2026-05-04"})
	pending := save(Capture{Source: "Gemini", Topic: "同步方式", Text: "考虑支持多设备", Type: "goal", Status: "candidate"})
	save(Capture{Source: "Gemini", Topic: "旁支", Text: "其他项目的全局偏好", Type: "preference", Scope: "global", Project: "别处", Locked: true})
	rejected := save(Capture{Topic: "已否定", Type: "fact", Text: "错误猜测", Status: "candidate"})
	if err := s.review(rejected.InsightID, Review{Action: "reject"}); err != nil {
		t.Fatal(err)
	}
	invalid := save(Capture{Topic: "已改变", Type: "knowledge", Text: "原始内容已变化"})
	if _, err := s.db.Exec("UPDATE insights SET valid=0 WHERE id=?", invalid.InsightID); err != nil {
		t.Fatal(err)
	}

	base := "http://127.0.0.1:17836"
	handler := s.handler(base)
	get := func(name string, code int) []ProjectTopic {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+"/api/projects/overview?project="+url.QueryEscape(name), nil))
		if w.Code != code {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		var topics []ProjectTopic
		if code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &topics); err != nil || topics == nil {
				t.Fatal(err, w.Body.String())
			}
		}
		return topics
	}
	get("", 400)
	if len(get("未知项目", 200)) > 0 {
		t.Fatal("unknown project leaked")
	}
	topics := get(project, 200)
	if len(topics) != 1 || len(topics[0].History) != 1 || len(topics[0].Current) != 1 || len(topics[0].Pending) != 1 {
		t.Fatal(topics)
	}
	topic := topics[0]
	if topic.Name != "同步 方式" || topic.History[0].ID != old.InsightID || topic.Current[0].ID != current.InsightID || !topic.Current[0].Locked || topic.Current[0].Supersedes != old.InsightID || topic.Pending[0].ID != pending.InsightID || topic.Current[0].ConversationAt != "2026-05-04" {
		t.Fatal(topic)
	}
	ai, err := s.overview(base, OverviewInput{Project: project})
	if err != nil || !slices.Equal(ai.Topics, []string{"同步 方式"}) {
		t.Fatal(ai, err)
	}
	for _, x := range ai.Context {
		if x.Status != "confirmed" || x.Project == project && x.InsightID != current.InsightID {
			t.Fatal(x)
		}
	}
	before, err := s.facets()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.review(pending.InsightID, Review{Action: "confirm"}); err != nil {
		t.Fatal(err)
	}
	after, err := s.facets()
	if err != nil || before.LibraryRevision == after.LibraryRevision || before.Insights != after.Insights {
		t.Fatal(err, before, after)
	}
	if got := get(project, 200); len(got) != 1 || len(got[0].Current) != 2 || len(got[0].Pending) != 0 {
		t.Fatal(got)
	}
	yes := true
	if err = s.edit(current.ID, Edit{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if err = s.remove(pending.ID); err != nil {
		t.Fatal(err)
	}
	if got := get(project, 200); len(got) != 1 || len(got[0].Current) != 0 || len(got[0].History) != 1 {
		t.Fatal("old decision revived", got)
	}
	p, err := s.projectPreview(project)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.deleteProject(projectRequest{Project: project, Confirm: project, Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	if len(get(project, 200)) != 0 {
		t.Fatal("deleted project has overview")
	}
}

func TestProjectOverviewSpansPages(t *testing.T) {
	s := testStore(t, nil)
	const name = "跨页"
	for i := 0; i < 70; i++ {
		in := Capture{Project: name, Type: "fact", Status: "confirmed", Topic: fmt.Sprintf("目标%d", i), Text: fmt.Sprintf("已核验的事实 %d", i)}
		if i == 0 || i == 1 {
			in.Topic = "同一主题"
			in.Text = "两处确认的独立依据"
			in.Source = []string{"ChatGPT", "Gemini"}[i]
		}
		addExample(t, s, in)
	}
	m := addExample(t, s, Capture{Project: name, Text: "我决定由规则提取"})
	err := s.transact(func(tx *sql.Tx) error {
		mem, e := readMemory(tx, m)
		if e != nil {
			return e
		}
		_, e = putInsight(tx, mem, InsightInput{Topic: "规则识别", Statement: "我决定由规则提取", Status: "confirmed", Type: "decision"}, "rule")
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.projectOverview(name)
	if err != nil || len(all) != 70 {
		t.Fatal(err, len(all))
	}
	found := false
	for _, topic := range all {
		if topic.Name == "同一主题" {
			found = len(topic.Current) == 2 && topic.Current[0].Memory != topic.Current[1].Memory
		}
	}
	if !found {
		t.Fatal("lost evidence for repeated claim")
	}
	o, err := s.overview(localBase, OverviewInput{Project: name})
	if err != nil || len(o.Context) != 6 || len(o.Topics) != 12 || slices.Contains(o.Topics, "规则识别") {
		t.Fatal(err, o)
	}
}

func TestRevisionsPreserveEvidenceAndRejectStaleChanges(t *testing.T) {
	s := testStore(t, nil)
	const proj = "写作"
	const original = "先说明背景，再给出完整的方案。"
	old, err := s.capture(Capture{
		Project: proj, Source: "Gemini", Type: "preference", Topic: "阅读习惯",
		Text: original, Status: "confirmed", Locked: true, OccurredAt: "2025-05-01",
	})
	if err != nil {
		t.Fatal(err)
	}
	input := RevisionInput{Project: proj, Statement: "以后先给出三句要点。"}
	blocked := func(id string, in RevisionInput) {
		t.Helper()
		before := s.libraryRevision.Load()
		if c, err := s.reviseInsight(id, in); err == nil || c.Added != 0 || c.InsightID != "" {
			t.Fatal("unexpected change", c, err)
		}
		if before != s.libraryRevision.Load() {
			t.Fatal("blocked revision caused a write")
		}
	}
	blocked(old.InsightID, input)
	if err = s.review(old.InsightID, Review{Action: "unlock"}); err != nil {
		t.Fatal(err)
	}
	blocked(old.InsightID, RevisionInput{Project: proj, Statement: " " + original})
	blocked(old.InsightID, RevisionInput{Project: "其他", Statement: input.Statement})
	blocked(old.InsightID, RevisionInput{Project: proj, Statement: "   "})
	blocked(old.InsightID, RevisionInput{Project: proj, Statement: "密码：不可写入"})
	b, err := s.reviseInsight(old.InsightID, input)
	if err != nil || b.Added != 1 || b.InsightID == "" {
		t.Fatal(b, err)
	}
	blocked(old.InsightID, input)
	blocked(old.InsightID, RevisionInput{Project: proj, Statement: "另一端的旧编辑"})
	prev, err := readMemory(s.db, old.ID)
	if err != nil || prev.Messages[0].Text != original || prev.Source != "Gemini" || prev.At != "2025-05-01" {
		t.Fatal(prev, err)
	}
	current, err := readMemory(s.db, b.ID)
	if err != nil || current.Messages[0].Text != input.Statement || current.Messages[0].Role != "user" || current.Channel != "manual" || current.Source != "手动保存" || current.At == "" || current.Messages[0].At != current.At {
		t.Fatal(current, err)
	}
	again, err := s.reviseInsight(b.InsightID, RevisionInput{Project: proj, Statement: original, Locked: true})
	if err != nil || again.ID == old.ID || again.ID == b.ID {
		t.Fatal(again, err)
	}
	list, err := s.projectOverview(proj)
	if err != nil || len(list) != 1 || len(list[0].History) != 2 || len(list[0].Current) != 1 {
		t.Fatal(list, err)
	}
	now := list[0].Current[0]
	if !now.Locked || now.ID != again.InsightID || now.Supersedes != b.InsightID || now.Statement != original {
		t.Fatal(now)
	}
	ov, err := s.overview(localBase, OverviewInput{Project: proj})
	if err != nil || len(ov.Context) != 1 || ov.Context[0].InsightID != now.ID {
		t.Fatal(ov, err)
	}
	if err = s.remove(again.ID); err != nil {
		t.Fatal(err)
	}
	if got, e := s.current(proj, "", false); e != nil || len(got) != 0 {
		t.Fatal("old revision revived", got, e)
	}
	blocked(b.InsightID, input)
}

func TestRevisionGuardsAndRollback(t *testing.T) {
	s := testStore(t, nil)
	const name = "个人项目"
	update := RevisionInput{Project: name, Statement: "一条新确认的内容"}
	for _, test := range []struct {
		kind, status string
		archive      bool
	}{
		{"fact", "confirmed", false}, {"preference", "candidate", false}, {"goal", "confirmed", true},
	} {
		c, err := s.capture(Capture{Project: name, Text: test.kind + "测试", Topic: test.kind, Type: test.kind, Status: test.status})
		if err != nil {
			t.Fatal(err)
		}
		if test.archive {
			if e := s.edit(c.ID, Edit{Archived: &test.archive}); e != nil {
				t.Fatal(e)
			}
		}
		if _, e := s.reviseInsight(c.InsightID, update); e == nil {
			t.Fatal("unsupported or inactive item was updated", test)
		}
	}
	old, err := s.capture(Capture{Project: name, Type: "decision", Topic: "本地方案", Status: "confirmed", Text: "保留当前方案"})
	if err != nil {
		t.Fatal(err)
	}
	before := query(t, s, Filter{}).Total
	if _, err = s.db.Exec(`CREATE TRIGGER block_revision BEFORE INSERT ON insights BEGIN SELECT RAISE(FAIL,'cancel'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, e := s.reviseInsight(old.InsightID, update); e == nil {
		t.Fatal("write failure ignored")
	}
	if n := query(t, s, Filter{}).Total; n != before {
		t.Fatal("new source was committed after failure", n)
	}
	if facts, err := s.current(name, "", false); err != nil || !slices.ContainsFunc(facts, func(f Insight) bool { return f.ID == old.InsightID }) {
		t.Fatal("prior decision lost", facts, err)
	}
}
