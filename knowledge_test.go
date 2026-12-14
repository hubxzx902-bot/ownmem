package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const localBase = "http://127.0.0.1:17836"

func workspace(t *testing.T, s *Store) Binding {
	t.Helper()
	w := Binding{Root: t.TempDir(), Project: "SuperSleep", Aliases: "知识库, sleep-lab", Capture: true, Recall: true, Extract: true}
	w.Root, _ = filepath.EvalSymlinks(w.Root)
	if err := s.bind(w); err != nil {
		t.Fatal(err)
	}
	return w
}
func recallFor(t *testing.T, s *Store, project, q, mode string) EvidenceList {
	t.Helper()
	v, e := s.evidence(t.Context(), localBase, SearchInput{Project: project, Mode: mode, Query: q})
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestProjectGatingAndLimits(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	addExample(t, s, Capture{Project: w.Project, Text: "只保留用户选择的决策和原文", Tags: []string{"取舍"}})
	addExample(t, s, Capture{Project: "other", Text: "别的项目有重复主题，用户选择的决策和原文"})
	for _, in := range []OverviewInput{{Project: "supersleep"}, {Project: "SuperSleep"}, {Project: "知识库"}, {Project: "SLEEP-lab"}, {Workspace: w.Root}} {
		o, err := s.overview(localBase, in)
		if err != nil || o.Resolved != w.Project || len(o.Projects) != 1 || len(o.Tags) != 1 {
			t.Fatal(in, o, err)
		}
	}
	if r := query(t, s, Filter{Q: "决策和原文", Project: "superSleep"}); r.Total != 1 {
		t.Fatal(r)
	}
	if r := query(t, s, Filter{Q: "决策和原文"}); r.Total != 2 {
		t.Fatal(r)
	}
	for _, scope := range []OverviewInput{{Workspace: filepath.Dir(w.Root)}, {Project: "Unknown"}, {Workspace: w.Root, Project: "other"}} {
		if o, e := s.overview(localBase, scope); e != nil || len(o.Projects) != 0 || o.Resolved != "" {
			t.Fatal(scope, o, e)
		}
	}
	for _, in := range []SearchInput{
		{Query: "之前的决策和原文", Mode: "auto"}, {Query: "之前的决策和原文", Project: "missing", Mode: "auto"},
		{Query: "把按钮移动到右侧", Mode: "auto", Project: w.Project}, {Query: "请不要查历史，之前的决定", Mode: "auto", Project: w.Project}} {
		if out, e := s.evidence(t.Context(), localBase, in); e != nil || len(out.Matches) != 0 {
			t.Fatal(out, e)
		}
	}
	long := strings.Repeat("x", 512)
	if _, e := s.evidence(t.Context(), localBase, SearchInput{Query: long}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.evidence(t.Context(), localBase, SearchInput{Query: long + "y"}); e == nil {
		t.Fatal("long manual query accepted")
	}
	if r := recallFor(t, s, w.Project, long, "auto"); r.Reason != "query_budget" {
		t.Fatal(r)
	}
	if r := recallFor(t, s, w.Project, "之前的决定", "auto"); r.Reason != "no_confirmed_evidence" {
		t.Fatal(r)
	}
	second := Binding{Root: t.TempDir(), Project: "other", Aliases: "sleep-lab"}
	if err := s.bind(second); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.resolve(OverviewInput{Project: "sleep-lab"}); r != "" {
		t.Fatal("ambiguous alias resolved", r)
	}
}
func TestStructuredUpdatesLocksAndArchive(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	save := func(statement, prior string, lock bool) (Change, error) {
		return s.capture(Capture{Project: w.Project, Source: "Codex", Type: "decision", Topic: "部署方式", Text: statement, Locked: lock, Status: "confirmed", Supersedes: prior})
	}
	old, err := save("准备把记忆库部署到云端试用半年", "", true)
	if err != nil || old.InsightID == "" {
		t.Fatal(old, err)
	}
	newer := "改为本机部署，所有资料保存在本机"
	if _, err = save(newer, old.InsightID, false); err == nil {
		t.Fatal("overwrote locked record")
	}
	if query(t, s, Filter{}).Total != 1 {
		t.Fatal("failed writes must roll back")
	}
	if err = s.review(old.InsightID, Review{Action: "unlock"}); err != nil {
		t.Fatal(err)
	}
	updated, err := save(newer, old.InsightID, true)
	if err != nil {
		t.Fatal(err)
	}
	prior, _ := s.visibleInsights(old.ID)
	if len(prior) != 1 || prior[0].Status != "superseded" {
		t.Fatal(prior)
	}
	for _, mode := range []string{"manual", "auto"} {
		r := recallFor(t, s, w.Project, "我们最终怎么决定部署方式", mode)
		if len(r.Matches) == 0 || r.Matches[0].Passage != newer || r.Matches[0].Supersedes != old.InsightID || !r.Matches[0].Locked {
			t.Fatal(r)
		}
		if mode == "auto" && len(r.Matches) != 1 {
			t.Fatal(r)
		}
	}
	_, err = s.addInsight(updated.ID, InsightInput{Type: "decision", Topic: "部署方式", Statement: "应该部署云端", Status: "confirmed"}, "model")
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := s.current(w.Project, "", true)
	if len(cur) != 1 || cur[0].ID != updated.InsightID {
		t.Fatal(cur)
	}
	yes := true
	if err = s.edit(updated.ID, Edit{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if r := recallFor(t, s, w.Project, "上次决定的部署方式", "auto"); len(r.Matches) > 0 {
		t.Fatal("resurrected previous", r)
	}
	if err = s.remove(updated.ID); err != nil {
		t.Fatal(err)
	}
	if f, _ := s.visibleInsights(updated.ID); len(f) != 0 {
		t.Fatal(f)
	}
	if r := recallFor(t, s, w.Project, "上次决定的部署方式", "auto"); len(r.Matches) > 0 {
		t.Fatal(r)
	}
}
func TestChoiceEvidenceAndReanchor(t *testing.T) {
	s := testStore(t, nil)
	seed := Memory{Meta: Meta{ID: "x_abc", Title: "产品定位", Project: "SuperSleep", Source: "Codex", Kind: "研究"}, Messages: []Message{
		{Role: "assistant", Text: "| A. 只做记忆检索 | 不需要内置聊天 |\n| B. 聊天 | 需要内置聊天 |"},
		{Role: "user", Text: "不用，做到A就行"},
		{Role: "assistant", Text: "我更推荐 B，应该有聊天。"},
	}, revision: 1}
	insert := func() error {
		return s.transact(func(tx *sql.Tx) error {
			if e := saveMemory(tx, &seed, &Change{}); e != nil {
				return e
			}
			return deriveRules(tx, seed)
		})
	}
	if err := insert(); err != nil {
		t.Fatal(err)
	}
	all, err := s.visibleInsights(seed.ID)
	if err != nil || len(all) != 1 || all[0].Start != 0 || all[0].End != 1 || all[0].Status != "confirmed" || !strings.Contains(all[0].Statement, "不需要内置聊天") {
		t.Fatal(all, err)
	}
	if err = s.review(all[0].ID, Review{Action: "lock"}); err != nil {
		t.Fatal(err)
	}
	seed.Messages = append([]Message{{Role: "user", Text: "讨论保存方式"}}, seed.Messages...)
	seed.revision = 2
	if err = insert(); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.current("SuperSleep", "", false)
	if len(cur) != 1 || cur[0].End != 2 || !cur[0].Locked {
		t.Fatal(cur)
	}
	seed.Messages[2].Text = "还要想想"
	seed.revision = 3
	if err = insert(); err != nil {
		t.Fatal(err)
	}
	if fs, _ := s.current("SuperSleep", "", false); len(fs) != 0 {
		t.Fatal(fs)
	}
	retained, _ := s.visibleInsights(seed.ID)
	if len(retained) != 1 || retained[0].Valid || !retained[0].Locked {
		t.Fatal(retained)
	}
}

func TestManualSearchLinksOnlyGroundedReply(t *testing.T) {
	s := testStore(t, nil)
	m := Memory{Meta: Meta{ID: "x_reply", Source: "Codex", Project: "项目", Title: "需求讨论"}, Messages: []Message{
		{Role: "assistant", Text: "备选方案 XR-518 是全量同步，我建议优先试这个。"},
		{Role: "user", Text: "不用，按 A 做。"},
	}}
	if err := s.transact(func(tx *sql.Tx) error { return saveMemory(tx, &m, &Change{}) }); err != nil {
		t.Fatal(err)
	}
	check := func(end int, reply string) {
		t.Helper()
		got := recallFor(t, s, m.Project, "XR-518", "manual")
		if len(got.Matches) != 1 {
			t.Fatal(got)
		}
		h := got.Matches[0]
		if h.Seq != 0 || h.StartSeq != 0 || h.EndSeq != end || h.Role != "assistant" || h.Status != "reference" || h.UserReplyLink != reply || h.Link != link(localBase, m.ID, 0, 0) {
			t.Fatal(h)
		}
	}
	check(0, "")
	id, err := s.addInsight(m.ID, InsightInput{Type: "decision", Topic: "增量同步", Statement: "采用方案 A", Start: 0, End: 1, Status: "candidate"}, "manual")
	if err != nil {
		t.Fatal(err)
	}
	check(0, "")
	if err = s.review(id, Review{Action: "confirm"}); err != nil {
		t.Fatal(err)
	}
	check(1, link(localBase, m.ID, 1, 0))
	if err = s.review(id, Review{Action: "reject"}); err != nil {
		t.Fatal(err)
	}
	result := recallFor(t, s, m.Project, "XR-518", "manual")
	if len(result.Matches) != 1 || result.Matches[0].UserReplyLink != "" || result.Matches[0].Status != "rejected" {
		t.Fatal(result)
	}
}
func TestPrivacyAndHookBudgets(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	for i := 0; i < 6; i++ {
		_, err := s.capture(Capture{Source: "Codex", Project: w.Project, Title: "先确认", Text: fmt.Sprintf("本机采用文本索引作为基础 %d", i), Type: "decision", Status: "confirmed", Topic: fmt.Sprintf("索引策略%d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	addExample(t, s, Capture{Project: "ivk", Text: "PRIVATE unrelated"})
	in := HookRequest{Root: w.Root, Client: "Codex", Session: "test-convo", Event: "SessionStart"}
	out, err := s.hookContext(t.Context(), localBase, in)
	if err != nil || out.Context == "" || len(out.Context) > 500 || strings.Contains(out.Context, "PRIVATE") {
		t.Fatal(out, err)
	}
	if again, _ := s.hookContext(t.Context(), localBase, in); again.Context != "" {
		t.Fatal("repeated SessionStart")
	}
	in.Event = "UserPromptSubmit"
	in.Query = "不用查询历史，直接改按钮"
	if v, _ := s.hookContext(t.Context(), localBase, in); v.Context != "" {
		t.Fatal(v)
	}
	in.Session = "other-test"
	in.Query = "之前的索引策略选了什么"
	first, err := s.hookContext(t.Context(), localBase, in)
	if err != nil || first.Context == "" || len(first.Context) > 300 {
		t.Fatal(first, err)
	}
	if len(recallFor(t, s, w.Project, in.Query, "auto").Matches) > 3 {
		t.Fatal("auto limit")
	}
	in.Query = "之前的索引策略 password=do-not-save"
	if v, _ := s.hookContext(t.Context(), localBase, in); v.Context != "" {
		t.Fatal(v)
	}
	w.Recall = false
	_ = s.updateBinding(w)
	if v, _ := s.hookContext(t.Context(), localBase, HookRequest{Root: w.Root, Client: "Codex", Session: "disabled", Event: "SessionStart"}); v.Context != "" {
		t.Fatal(v)
	}
}

func TestWorkspaceSwitchDoesNotBleedToOtherDirectories(t *testing.T) {
	s := testStore(t, nil)
	w := workspace(t, s)
	other := workspace(t, s)
	if _, e := s.capture(Capture{Project: w.Project, Title: "同步", Topic: "同步约定", Type: "decision", Status: "confirmed", Text: "本地队列"}); e != nil {
		t.Fatal(e)
	}
	w.Recall = false
	if e := s.updateBinding(w); e != nil {
		t.Fatal(e)
	}
	sub := filepath.Join(w.Root, "web")
	if e := os.MkdirAll(sub, 0700); e != nil {
		t.Fatal(e)
	}
	for _, c := range []struct {
		root, mode string
		want       bool
	}{{w.Root, "auto", false}, {sub, "auto", false}, {other.Root, "auto", true}, {sub, "manual", true}} {
		v, e := s.evidence(t.Context(), localBase, SearchInput{Workspace: c.root, Mode: c.mode, Query: "之前的同步约定"})
		if e != nil || (len(v.Matches) > 0) != c.want {
			t.Fatal(c, e, v)
		}
	}
}
