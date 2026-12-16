package verblore

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// These are navigation hints, never claims. Build them from the current snapshot
// so archiving, editing and moving a memory need no second invalidation path.
const discussionWindow = 200
const discussionSimilarity = 0.82

type DiscussionRef struct {
	ID     string `json:"id"`
	Seq    int    `json:"seq"`
	Title  string `json:"title"`
	Source string `json:"source"`
	At     string `json:"at,omitempty"`
	Link   string `json:"link"`
}

type Discussion struct {
	Name       string          `json:"name"`
	Reason     string          `json:"reason"`
	Status     string          `json:"status"`
	Count      int             `json:"count"`
	References []DiscussionRef `json:"references"`
}

type discussionDoc struct {
	ref    DiscussionRef
	tags   []string
	topics []struct {
		Name string
		Seq  int
	}
	vector []byte
}

// Select one representative per original, independent of list pagination. Use
// only cached vectors, never call an embedding or generation provider on read.
func (s *Store) discussions(ctx context.Context, base, project string, limit, perGroup int) ([]Discussion, error) {
	if strings.TrimSpace(project) == "" {
		return nil, errors.New("请选择项目")
	}
	model := ""
	if e := s.embedder(); e != nil {
		model = e.model
	}
	rows, err := s.db.QueryContext(ctx, `WITH recent AS (
 SELECT id,saved FROM (
  SELECT id,saved,row_number() OVER (PARTITION BY fingerprint ORDER BY saved DESC,id) AS pos
  FROM memories WHERE archived=0 AND project=?
 ) WHERE pos=1 ORDER BY saved DESC,id LIMIT ?
)
SELECT m.id,m.title,m.source,m.at,m.tags,
 (SELECT json_group_array(json_object('Name',i.topic,'Seq',i.end_seq) ORDER BY i.saved,i.id) FROM insights i
  WHERE i.memory=m.id AND i.valid=1 AND i.status='confirmed'),
 coalesce(p.seq,0), v.vec
FROM recent r JOIN memories m ON m.id=r.id
LEFT JOIN parts p ON p.id=(
 SELECT q.id FROM parts q WHERE q.memory=m.id AND ?<>'' AND length(trim(q.passage))>=8
 AND json_extract(CAST(m.body AS TEXT),'$['||q.seq||'].role') IN ('user','excerpt')
 ORDER BY q.id LIMIT 1
)
LEFT JOIN vectors v ON v.key=p.vector_key AND v.model=?
ORDER BY r.saved DESC,r.id`, project, discussionWindow, model, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var docs []discussionDoc
	for rows.Next() {
		var d discussionDoc
		var tags, labels string
		if err = rows.Scan(&d.ref.ID, &d.ref.Title, &d.ref.Source, &d.ref.At, &tags, &labels, &d.ref.Seq, &d.vector); err != nil {
			return nil, err
		}
		if privateText(d.ref.Title) {
			continue
		}
		if err = json.Unmarshal([]byte(tags), &d.tags); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(labels), &d.topics); err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return groupDiscussions(ctx, base, project, docs, limit, perGroup)
}

type discussionMatch struct {
	label     string
	kind      int
	positions map[int]int // document position -> original message sequence
}

func groupDiscussions(ctx context.Context, base, project string, docs []discussionDoc, limit, perGroup int) ([]Discussion, error) {
	const (
		topic = iota
		tag
		title
		semantic
	)
	reasons := [...]string{"topic", "tag", "title", "semantic"}
	byLabel := map[string]*discussionMatch{}
	add := func(name string, kind, doc, seq int) {
		name = strings.TrimSpace(name)
		key := normalizedTopic(name)
		if key == "" || key == normalizedTopic(project) || privateText(name) {
			return
		}
		// Do not conflate a shared tag and a title fragment, even when the
		// text is the same. The displayed reason has to hold for every member.
		key = reasons[kind] + "\x00" + key
		if byLabel[key] == nil {
			byLabel[key] = &discussionMatch{name, kind, map[int]int{}}
		}
		byLabel[key].positions[doc] = seq
	}
	for i, d := range docs {
		for _, x := range d.topics {
			add(x.Name, topic, i, x.Seq)
		}
		for _, t := range d.tags {
			add(t, tag, i, 0)
		}
		for _, term := range zhBoundary.Split(d.ref.Title, -1) {
			if utf8.RuneCountInString(term) < 4 || !strings.ContainsFunc(term, unicode.IsLetter) || glue[strings.ToLower(term)] {
				continue
			}
			switch strings.ToLower(term) {
			case "chat", "conversation", "未命名对话", "新建对话", "聊天记录", "项目讨论":
				continue
			}
			add(term, title, i, 0)
		}
	}
	var matches []*discussionMatch
	for _, m := range byLabel {
		if len(m.positions) > 1 {
			matches = append(matches, m)
		}
	}
	// Group around a real conversation, not transitive similarity. A close
	// match to B alone does not make C a close match to A.
	used := make([]bool, len(docs))
	for i, d := range docs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if used[i] || len(d.vector) == 0 || len(d.vector)%4 != 0 {
			continue
		}
		seed := make([]float32, len(d.vector)/4)
		for k := range seed {
			seed[k] = math.Float32frombits(binary.LittleEndian.Uint32(d.vector[4*k:]))
		}
		m := &discussionMatch{d.ref.Title, semantic, map[int]int{i: d.ref.Seq}}
		for j := i + 1; j < len(docs); j++ {
			if !used[j] && cosine(seed, docs[j].vector) >= discussionSimilarity {
				m.positions[j] = docs[j].ref.Seq
				used[j] = true
			}
		}
		if len(m.positions) > 1 {
			matches = append(matches, m)
		}
	}
	slices.SortFunc(matches, func(a, b *discussionMatch) int {
		if a.kind != b.kind {
			return a.kind - b.kind
		}
		if len(a.positions) != len(b.positions) {
			return len(b.positions) - len(a.positions)
		}
		if len(a.label) != len(b.label) {
			return len(b.label) - len(a.label)
		}
		return strings.Compare(a.label, b.label)
	})
	out := []Discussion{}
	seen := map[string]bool{}
	for _, m := range matches {
		var key strings.Builder
		var refs []DiscussionRef
		for i, d := range docs {
			seq, ok := m.positions[i]
			if !ok {
				continue
			}
			key.WriteString(strconv.Itoa(i))
			key.WriteByte(',')
			if len(refs) < perGroup {
				ref := d.ref
				ref.Seq = seq
				ref.Link = link(base, ref.ID, seq, 0)
				refs = append(refs, ref)
			}
		}
		if seen[key.String()] {
			continue
		}
		seen[key.String()] = true
		out = append(out, Discussion{Name: m.label, Reason: reasons[m.kind], Status: "reference", Count: len(m.positions), References: refs})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
