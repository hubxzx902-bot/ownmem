package verblore

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FTS5's default tokenizer treats contiguous CJK text as one token. Index
// characters and overlapping pairs, but use pairs for multi-character queries.
func tokens(s string, forQuery bool) string {
	var out []string
	var latin, cjk []rune
	flushLatin := func() {
		if len(latin) > 0 {
			out = append(out, string(latin))
			latin = latin[:0]
		}
	}
	flushCJK := func() {
		for i, r := range cjk {
			if !forQuery || len(cjk) == 1 {
				out = append(out, string(r))
			}
			if i > 0 {
				out = append(out, string(cjk[i-1:i+1]))
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range strings.ToLower(s) {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hiragana, r) {
			flushLatin()
			cjk = append(cjk, r)
		} else if unicode.IsLetter(r) || unicode.IsNumber(r) {
			flushCJK()
			latin = append(latin, r)
		} else {
			flushCJK()
			flushLatin()
		}
	}
	flushCJK()
	flushLatin()
	return strings.Join(out, " ")
}

const maxQueryRunes = 512
const maxQueryTerms = 128

type Filter struct {
	Strict                              bool
	NoRerank                            bool
	Channel                             string
	WithInsights                        bool
	Q, Project, Tag, Source, View, Sort string
	Limit, Offset                       int
	Lexical                             bool
}
type Hit struct {
	MessageAt  string `json:"message_at,omitempty"`
	similarity float64
	Meta
	Field   string `json:"field,omitempty"`
	Preview string `json:"preview"`
	Seq     int    `json:"seq"`
	Match   string `json:"match,omitempty"`
	Role    string `json:"role,omitempty"`
	Offset  int    `json:"offset"`
	score   float64
	part    int64
}
type Results struct {
	Rerank string `json:"rerank,omitempty"`
	Hits   []Hit  `json:"hits"`
	Total  int    `json:"total"`
	Mode   string `json:"mode"`
}

func withSources(cond string, args []any, source string) (string, []any) {
	if source == "" {
		return cond, args
	}
	values := strings.Split(source, ",")
	if len(values) > 32 {
		return cond + " AND 0", args
	}
	for _, v := range values {
		args = append(args, strings.TrimSpace(v))
	}
	return cond + " AND m.source IN (?" + strings.Repeat(",?", len(values)-1) + ")", args
}
func (f Filter) where() (string, []any) {
	cond := "m.archived=?"
	args := []any{f.View == "archive"}
	if f.View == "favorites" {
		cond += " AND m.favorite=1"
	}
	if f.Project != "" {
		cond += " AND m.project=?"
		args = append(args, f.Project)
	}
	cond, args = withSources(cond, args, f.Source)
	if f.Channel != "" {
		cond += " AND coalesce(nullif(m.channel,''),'unknown')=?"
		args = append(args, f.Channel)
	}
	if f.Tag != "" {
		cond += " AND EXISTS(SELECT 1 FROM json_each(m.tags) WHERE value=?)"
		args = append(args, f.Tag)
	}
	return cond, args
}

func preview(t, q string) string {
	text := strings.Join(strings.Fields(t), " ")
	if q != "" {
		idx := strings.Index(strings.ToLower(text), strings.ToLower(q))
		if idx > 0 && idx < len(text) {
			start := utf8.RuneCountInString(text[:idx]) - 42
			if start > 0 {
				return "…" + excerpt(string([]rune(text)[start:]), 175)
			}
		}
	}
	return excerpt(text, 175)
}

func (s *Store) search(ctx context.Context, f Filter) (Results, error) {
	result := Results{Hits: []Hit{}, Mode: "browse"}
	f.Q = strings.TrimSpace(f.Q)
	if f.Project != "" {
		project, err := s.resolve(OverviewInput{Project: f.Project})
		if err != nil || project == "" {
			return result, err
		}
		f.Project = project
	}
	if utf8.RuneCountInString(f.Q) > maxQueryRunes || !validateText(f.Q) {
		return result, fmt.Errorf("搜索内容请控制在 %d 字内", maxQueryRunes)
	}
	if f.Limit <= 0 {
		f.Limit = 60
	}
	f.Limit = min(f.Limit, 100)
	f.Offset = max(0, f.Offset)
	cond, args := f.where()
	order := "(at='') ASC,julianday(at) DESC,saved DESC,id"
	if f.Sort == "oldest" {
		order = "(at='') ASC,julianday(at) ASC,saved DESC,id"
	}
	if f.Sort == "saved" {
		order = "julianday(saved) DESC,saved DESC,id"
	}
	if f.Q == "" {
		if err := s.db.QueryRowContext(ctx, "SELECT count(DISTINCT fingerprint) FROM memories m WHERE "+cond, args...).Scan(&result.Total); err != nil {
			return result, err
		}
		rows, err := s.db.QueryContext(ctx, `SELECT `+fields+`,(SELECT passage FROM parts p WHERE p.memory=m.id ORDER BY p.id LIMIT 1) FROM memories m WHERE id IN (SELECT id FROM (SELECT id,row_number() OVER(PARTITION BY fingerprint ORDER BY favorite DESC,`+order+`) AS pos FROM memories m WHERE `+cond+`) WHERE pos=1)`+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, f.Limit, f.Offset)...)
		if err != nil {
			return result, err
		}
		defer rows.Close()
		for rows.Next() {
			var h Hit
			if err = h.scan(rows, &h.Preview); err != nil {
				return result, err
			}
			h.Preview = preview(h.Preview, "")
			result.Hits = append(result.Hits, h)
		}
		return result, rows.Err()
	}
	result.Mode = "keyword"
	var qvec []float32
	cfg := s.cfg.active.Load()
	e := cfg.vector
	if e != nil && !f.Lexical && f.View != "archive" {
		var ready bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM vectors WHERE model=?)", e.model).Scan(&ready); err != nil {
			return result, err
		}
		if ready {
			timed, cancel := context.WithTimeout(ctx, 4*time.Second)
			vectors, err := e.encode(timed, []string{f.Q})
			cancel()
			e.online.Store(err == nil)
			if err == nil {
				qvec = vectors[0]
				result.Mode = "hybrid"
			}
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	lexical, semantic := map[string]*Hit{}, map[string]*Hit{}
	similarities := map[int64]float64{}
	offer := func(candidates map[string]*Hit, id string, seq int, part int64, text string, score float64, method, field string) {
		if old := candidates[id]; old != nil && old.score >= score {
			return
		}
		candidates[id] = &Hit{Meta: Meta{ID: id}, Seq: seq, Preview: preview(text, f.Q), score: score, part: part, Match: method, Field: field}
	}
	// Lexical relevance uses BM25 order plus query coverage. Exact evidence
	// outranks semantic matches even when the same title appears in every passage.
	query := strings.ToLower(f.Q)
	words, question := lexicalTokens(query)
	var phrases []string
	if !f.Strict {
		phrases = zhPhrases(query)
		if len(phrases) > 0 {
			words = strings.Fields(tokens(strings.Join(phrases, " "), true))
			question = true
		}
	}
	unique := []string{}
	var clauses []string
	for _, w := range words {
		if slices.Contains(unique, w) {
			continue
		}
		unique = append(unique, w)
		term := `"` + w + `"`
		if len(w) >= 3 && len(w) == utf8.RuneCountInString(w) {
			term += "*"
		}
		clauses = append(clauses, term)
	}
	if len(clauses) > maxQueryTerms {
		// Sample across the entire query so identifiers at the end survive.
		picked, selected := make([]string, maxQueryTerms), make([]string, maxQueryTerms)
		for i := range picked {
			j := i * (len(clauses) - 1) / (maxQueryTerms - 1)
			picked[i] = clauses[j]
			selected[i] = unique[j]
		}
		clauses, unique = picked, selected
	}
	if len(clauses) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT p.memory,p.seq,p.id,p.passage,m.title,m.project,m.tags FROM terms
    JOIN parts p ON p.id=terms.rowid JOIN memories m ON m.id=p.memory
    WHERE terms MATCH ? AND `+cond+` ORDER BY bm25(terms,2,1),p.id LIMIT 1200`, append([]any{strings.Join(clauses, " OR ")}, args...)...)
		if err != nil {
			return result, err
		}
		rank := 0
		for rows.Next() {
			var id, text, title, project, tags string
			var seq int
			var part int64
			if err := rows.Scan(&id, &seq, &part, &text, &title, &project, &tags); err != nil {
				rows.Close()
				return result, err
			}
			rank++
			target := strings.ToLower(text)
			heading := strings.ToLower(title)
			all := heading + " " + target + " " + strings.ToLower(project+" "+tags)
			exact := strings.Contains(target, query)
			matched := 0
			for _, w := range unique {
				if strings.Contains(all, w) {
					matched++
				}
			}
			coverage := float64(matched) / float64(len(unique))
			boost, phrase := phraseScore(phrases, target)
			if coverage < 0.5 && !exact && !(question && rank <= 8 && (matched >= 2 || phrase >= 3)) {
				continue
			}
			score := 0.22 + coverage*0.43 + 0.06/math.Sqrt(float64(rank))
			if question && !exact {
				score = 0.18 + coverage*0.35 + 0.24/(1+float64(rank-1)/5) + boost
			}
			if strings.Contains(heading, query) {
				score += 0.25
			}
			if exact {
				score += 0.35
			}
			if !exact && seq == 0 {
				score += 0.045
			}
			if !exact && seq > 0 && utf8.RuneCountInString(text) < 10 {
				score -= 0.12
			}
			field := "related"
			switch {
			case exact:
				field = "text"
			case strings.Contains(heading, query):
				field = "title"
			case strings.Contains(strings.ToLower(project+" "+tags), query):
				field = "metadata"
			}
			// Fusion can pick a different passage of the same conversation.
			// Keep even a displaced literal match on the original ranking path.
			if field != "related" {
				f.NoRerank = true
			}
			offer(lexical, id, seq, part, text, score, "keyword", field)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, err
		}
	}
	if len(qvec) > 0 {
		snap, err := s.vcache.snapshot(ctx, tx, e.model, s.cacheRev())
		if err != nil {
			return result, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.memory,p.seq,p.id,p.passage,p.vector_key,m.title FROM parts p JOIN memories m ON m.id=p.memory
   WHERE `+cond, args...)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var id, text, vkey, title string
			var seq int
			var part int64
			if err := rows.Scan(&id, &seq, &part, &text, &vkey, &title); err != nil {
				rows.Close()
				return result, err
			}
			qv, ok := snap[vkey]
			if !ok {
				continue
			}
			sim := dotQuantized(qvec, qv)
			if sim > 0.52 {
				similarities[part] = sim
			}
			// Repeated titles can make a generic acknowledgement look like
			// the most relevant passage in a long conversation.
			if utf8.RuneCountInString(text) < 12 && seq > 0 {
				sim -= 0.18
			}
			if seq == 0 {
				sim += 0.015
			}
			if sim >= 0.54 {
				// Corroborate topics with both the title and the local passage.
				// A long, unrelated title cannot promote an arbitrary answer.
				heading, body := strings.ToLower(title), strings.ToLower(text)
				shared := 0
				for _, w := range unique {
					if utf8.RuneCountInString(w) > 1 && strings.Contains(heading, w) && strings.Contains(body, w) {
						shared++
					}
				}
				if shared > 0 {
					sim += min(0.1, float64(shared)*0.06) * min(1, 20/float64(max(1, utf8.RuneCountInString(title))))
				}
				offer(semantic, id, seq, part, text, sim, "semantic", "related")
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, err
		}
	}
	// For a strong semantic top hit suppress the long tail of weak matches.
	// Exact term matches have an independent path and are never filtered here.
	var strongest float64
	for _, h := range semantic {
		strongest = max(strongest, h.score)
	}
	for id, h := range semantic {
		if h.score < strongest-0.09 {
			delete(semantic, id)
		}
	}
	nowDay := time.Now().UTC().Truncate(24 * time.Hour)
	for _, h := range fuse(lexical, semantic) {
		h.similarity = similarities[h.part]
		if err := h.scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM memories WHERE id=?", h.ID)); err != nil {
			return result, err
		}
		var superseded bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM insights WHERE memory=? AND status='superseded')
 AND NOT EXISTS(SELECT 1 FROM insights WHERE memory=? AND valid=1 AND status IN ('confirmed','inferred'))`, h.ID, h.ID).Scan(&superseded)
		h.score += lifecycleScoreModifier(*h, superseded, nowDay)
		result.Hits = append(result.Hits, *h)
	}
	if f.WithInsights && !f.Lexical && f.View != "archive" {
		fs, e := insights(tx, "i.valid AND i.stale=0 AND i.status IN ('confirmed','inferred') AND "+cond+" ORDER BY (i.status='confirmed') DESC,i.locked DESC,i.support_count DESC,i.saved DESC LIMIT 2000", args...)
		if e != nil {
			return result, e
		}
		for _, fact := range matchesFor(f.Q, fs, false) {
			baseScore := 1.7
			if fact.Status == "inferred" {
				baseScore = 1.55
			}
			h := Hit{Seq: fact.End, MessageAt: fact.MessageAt, Role: fact.Role, Match: "structured", Field: "insight", Preview: excerpt(fact.Statement, 175), score: baseScore + 0.05*topicScore(f.Q, fact)}
			if err = h.scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM memories WHERE id=?", fact.Memory)); err != nil {
				return result, err
			}
			result.Hits = append(result.Hits, h)
		}
	}
	slices.SortFunc(result.Hits, func(a, b Hit) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		if a.At != b.At {
			return strings.Compare(b.At, a.At)
		}
		return strings.Compare(a.ID, b.ID)
	})
	seen := make(map[string]bool)
	uniqueHits := result.Hits[:0]
	for _, h := range result.Hits {
		if !seen[h.key] {
			seen[h.key] = true
			uniqueHits = append(uniqueHits, h)
		}
	}
	result.Hits = uniqueHits
	result.Total = len(result.Hits)
	offset := min(len(result.Hits), f.Offset)
	end := min(len(result.Hits), offset+f.Limit)
	first, window := offset, 0
	if cfg.ranker != nil {
		window = rerankWindow(f, result, question)
		if window > 0 {
			first = 0
		}
	}
	// Resolve every hit that could enter the page in this same read snapshot.
	for i := first; i < max(end, window); i++ {
		h := &result.Hits[i]
		if h.Field == "insight" {
			continue
		}
		err := tx.QueryRowContext(ctx, `SELECT json_extract(CAST(body AS TEXT), ?),
  (SELECT count(*) FROM parts p WHERE p.memory=m.id AND p.seq=? AND p.id<?)
  FROM memories m WHERE m.id=?`, fmt.Sprintf("$[%d].role", h.Seq), h.Seq, h.part, h.ID).Scan(&h.Role, &h.Offset)
		if err != nil {
			return result, err
		}
		h.Offset *= passageSize - overlapSize
		if err := positionDecision(tx, h, f.Q); err != nil {
			return result, err
		}
		if err = tx.QueryRowContext(ctx, `SELECT coalesce(json_extract(CAST(body AS TEXT),?),
        (SELECT r.at FROM restored_times r WHERE r.memory=m.id AND r.digest=m.digest AND r.seq=?),'')
        FROM memories m WHERE m.id=?`, fmt.Sprintf("$[%d].at", h.Seq), h.Seq, h.ID).Scan(&h.MessageAt); err != nil {
			return result, err
		}
	}
	if window > 0 {
		candidates := result.Hits[:window]
		docs := rerankDocuments(ctx, tx, candidates)
		// Release SQLite's only connection before either loopback request.
		if err := tx.Commit(); err != nil {
			return result, err
		}
		if docs != nil {
			scores, state := s.rankScores(ctx, cfg.ranker, f.Q, docs, false)
			result.Rerank = state
			if state == "applied" {
				orderByRelevance(candidates, scores)
			}
		}
	}
	result.Hits = result.Hits[offset:end]
	return result, nil
}

// Each document contributes at most one result per retrieval method, so
// repeating a word in a long thread does not drown out shorter conversations.
// Use a bounded reciprocal rank bonus while keeping exact quotes dominant.
func fuse(lists ...map[string]*Hit) map[string]*Hit {
	out := make(map[string]*Hit)
	bonus := make(map[string]float64)
	for _, list := range lists {
		order := make([]*Hit, 0, len(list))
		for _, hit := range list {
			order = append(order, hit)
		}
		slices.SortFunc(order, func(a, b *Hit) int {
			if a.score > b.score {
				return -1
			}
			if a.score < b.score {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		for rank, hit := range order {
			bonus[hit.ID] += 0.65 / (8 + float64(rank))
			prior := out[hit.ID]
			if prior == nil || hit.score > prior.score {
				out[hit.ID] = hit
			}
			if prior != nil {
				out[hit.ID].Match = "hybrid"
			}
		}
	}
	for k, h := range out {
		h.score += bonus[k]
	}
	return out
}

type Facets struct {
	LibraryRevision uint64         `json:"library_revision"`
	Insights        int            `json:"insights"`
	LastChange      string         `json:"last_change,omitempty"`
	Projects        map[string]int `json:"projects"`
	Sources         map[string]int `json:"sources"`
	Tags            map[string]int `json:"tags"`
	All             int            `json:"all"`
	Favorites       int            `json:"favorites"`
	Archived        int            `json:"archived"`
	AutoArchived    int            `json:"auto_archived"`
	Entities        int            `json:"entities"`
	Model           string         `json:"model"`
	Parts           int            `json:"parts"`
	Ready           int            `json:"ready"`
	Online          bool           `json:"online"`
}

func (s *Store) facets() (Facets, error) {
	f := Facets{Projects: map[string]int{}, Tags: map[string]int{}, Sources: map[string]int{}}
	f.LibraryRevision = s.libraryRevision.Load()
	if e := s.embedder(); e != nil {
		f.Model = e.model
		f.Online = e.online.Load()
	}
	if err := s.db.QueryRow(`SELECT count(DISTINCT fingerprint) FILTER(WHERE archived=0), count(DISTINCT fingerprint) FILTER(WHERE archived=0 AND favorite=1),
 count(DISTINCT fingerprint) FILTER(WHERE archived=1), count(DISTINCT fingerprint) FILTER(WHERE archived=1 AND auto_archived=1) FROM memories`).Scan(&f.All, &f.Favorites, &f.Archived, &f.AutoArchived); err != nil {
		return f, err
	}
	if err := s.db.QueryRow(`SELECT count(*),count(v.key) FROM parts p JOIN memories m ON p.memory=m.id LEFT JOIN vectors v ON v.key=p.vector_key AND v.model=? WHERE m.archived=0`, f.Model).Scan(&f.Parts, &f.Ready); err != nil {
		return f, err
	}
	if err := s.db.QueryRow("SELECT count(*),coalesce((SELECT max(saved) FROM memories),'') FROM insights i JOIN memories m ON i.memory=m.id WHERE m.archived=0 AND i.status<>'rejected'").Scan(&f.Insights, &f.LastChange); err != nil {
		return f, err
	}
	_ = s.db.QueryRow(`SELECT count(DISTINCT e.id) FROM entities e
 LEFT JOIN entity_links l ON l.entity=e.id AND l.state='linked'
 LEFT JOIN memories m ON m.id=l.memory AND m.archived=0
 WHERE e.state='active' AND (m.id IS NOT NULL OR e.kind='custom')`).Scan(&f.Entities)
	for col, dst := range map[string]map[string]int{"project": f.Projects, "source": f.Sources, "j.value": f.Tags} {
		table := "memories"
		if col == "j.value" {
			table += ",json_each(tags) j"
		}
		rows, err := s.db.Query("SELECT " + col + ",count(DISTINCT fingerprint) FROM " + table + " WHERE archived=0 GROUP BY " + col + " ORDER BY count(*) DESC LIMIT 300")
		if err != nil {
			return f, err
		}
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return f, err
			}
			dst[k] = n
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return f, err
		}
	}
	return f, nil
}
