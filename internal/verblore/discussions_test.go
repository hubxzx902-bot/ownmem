package verblore

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
)

func TestDiscussionsScopeAndLifecycle(t *testing.T) {
	s := testStore(t, nil)
	const name = "笔记"
	record := Capture{Project: name, Title: "解决断网写入", Source: "ChatGPT", Tags: []string{"同步"}, Text: "在断网时把本地变更写入持久化队列。"}
	first := addExample(t, s, record)
	record.Source = "Codex"
	second := addExample(t, s, record)
	record.Project = "其他项目"
	record.Text = "跨项目同标签，不能出现在笔记的概览里。"
	addExample(t, s, record)
	get := func() []Discussion {
		t.Helper()
		d, err := s.discussions(t.Context(), localBase, name, 12, 8)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if got := get(); len(got) != 0 {
		t.Fatalf("duplicate or foreign evidence counted twice: %+v", got)
	}
	other := addExample(t, s, Capture{Project: name, Source: "Gemini", Title: "多设备上传", Tags: []string{"同步"}, Text: "设备重连后，按操作序号去重。"})
	got := get()
	if len(got) != 1 || got[0].Count != 2 || got[0].Reason != "tag" || got[0].Name != "同步" || len(got[0].References) != 2 {
		t.Fatal(got)
	}
	for _, ref := range got[0].References {
		if !slices.Contains([]string{first, second, other}, ref.ID) || ref.Link != link(localBase, ref.ID, 0, 0) {
			t.Fatal(ref)
		}
	}
	for _, in := range []OverviewInput{{Project: name}, {Project: "丢失", IncludeDiscussions: true}, {IncludeDiscussions: true}} {
		v, err := s.overview(localBase, in)
		if err != nil || len(v.Discussions) > 0 {
			t.Fatal(v, err)
		}
	}
	explicit, err := s.overview(localBase, OverviewInput{Project: name, IncludeDiscussions: true})
	if err != nil || len(explicit.Discussions) != 1 || len(explicit.Context) > 0 || len(explicit.Topics) > 0 {
		t.Fatal(explicit, err)
	}
	if err = s.remove(second); err != nil || len(get()) != 1 {
		t.Fatal(err)
	}
	yes, no := true, false
	if err = s.edit(other, Edit{Archived: &yes}); err != nil || len(get()) != 0 {
		t.Fatal("archive", err)
	}
	if err = s.edit(other, Edit{Archived: &no}); err != nil || len(get()) != 1 {
		t.Fatal("restore", err)
	}
	dest := "其他项目"
	if err = s.edit(other, Edit{Project: &dest}); err != nil || len(get()) != 0 {
		t.Fatal("move", err)
	}
	if _, err = s.discussions(t.Context(), localBase, "", 12, 8); err == nil {
		t.Fatal("missing project")
	}
}

func TestDiscussionsCachedVectors(t *testing.T) {
	s := testStore(t, &Engine{model: "active"})
	const name = "语义"
	insert := func(id, title, first string, vector []float32, model string) {
		t.Helper()
		m := Memory{Meta: Meta{ID: id, Title: title, Source: "Codex", Project: name, Kind: "研究"}, Messages: []Message{
			{Role: "assistant", Text: "这条助手说的话不能作为关联依据。"},
			{Role: "user", Text: first},
		}}
		err := s.transact(func(tx *sql.Tx) error {
			if err := saveMemory(tx, &m, &Change{}); err != nil {
				return err
			}
			_, err := tx.Exec("INSERT INTO vectors SELECT vector_key,?,? FROM parts WHERE memory=? AND seq=1", model, floats(vector), id)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("m_c", "购票", "坐火车应该提前多久到达车站？", []float32{0.5, 0.866}, "active")
	insert("m_b", "备份", "断网时的改动不能丢失，需要怎样保存？", []float32{0.866, 0.5}, "active")
	insert("m_a", "隧道", "进入地铁后如何保留未同步的笔记？", []float32{1, 0}, "active")
	insert("m_d", "旧版", "旧模型的相似向量应该被忽略。", []float32{1, 0}, "previous")
	before := s.libraryRevision.Load()
	got, err := s.discussions(t.Context(), localBase, name, 12, 8)
	if err != nil || len(got) != 1 || got[0].Reason != "semantic" || got[0].Count != 2 {
		t.Fatal(got, err)
	}
	for _, ref := range got[0].References {
		if ref.Seq != 1 || (ref.ID != "m_a" && ref.ID != "m_b") || ref.Link != link(localBase, ref.ID, 1, 0) {
			t.Fatal(ref)
		}
	}
	if s.libraryRevision.Load() != before || s.embedder().online.Load() {
		t.Fatal("reading changed the store or connected to the model")
	}
}

func TestDiscussionSignals(t *testing.T) {
	s := testStore(t, nil)
	const name = "研究"
	for i := 0; i < 6; i++ {
		c := Capture{Project: name, Title: fmt.Sprintf("索引优化 · 第%d轮", i), Text: fmt.Sprintf("索引的讨论原文编号%d", i), Source: "Codex", Tags: []string{"索引"}}
		if i < 2 {
			c.Topic = "索引构建"
			c.Type = "knowledge"
			c.Status = "confirmed"
		}
		if i >= 2 {
			c.Topic = "推测"
			c.Type = "knowledge"
			c.Status = "candidate"
		}
		addExample(t, s, c)
	}
	d, err := s.discussions(t.Context(), localBase, name, 12, 4)
	if err != nil || len(d) != 2 || d[0].Reason != "topic" || d[1].Reason != "tag" || d[1].Count != 6 || len(d[1].References) != 4 {
		t.Fatal(d, err)
	}
	// The same six references must not produce a second group with a different label.
	docs := []discussionDoc{{ref: DiscussionRef{Title: "离线记录的图片"}}, {ref: DiscussionRef{Title: "离线记录的音频"}}}
	v, err := groupDiscussions(t.Context(), localBase, name, docs, 5, 4)
	if err != nil || len(v) != 1 || v[0].Name != "离线记录" || v[0].Reason != "title" {
		t.Fatal(v, err)
	}
}
