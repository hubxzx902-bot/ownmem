package verblore

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type projectCandidate struct {
	canonical string
	terms     []string // canonical name, aliases, and bound directory basename
}

type projectMatcher struct {
	candidates []projectCandidate
	aliasMap   map[string]string // lowercased alias/project -> canonical bound project
}

func splitAliases(raw string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(c rune) bool { return c == ',' || c == '，' || c == '\n' }) {
		s := strings.TrimSpace(part)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// projectFamily returns the canonical project plus any aliases configured on
// bindings for that project, so historical web-chat records stored under an
// alias are recalled seamlessly alongside the agent workspace project.
func (s *Store) projectFamily(project string) []string {
	project = strings.TrimSpace(project)
	if project == "" {
		return nil
	}
	out := []string{project}
	ws, err := s.bindings()
	if err != nil {
		return out
	}
	for _, w := range ws {
		if !strings.EqualFold(w.Project, project) {
			continue
		}
		if !slices.Contains(out, w.Project) {
			out = append(out, w.Project)
		}
		for _, alias := range splitAliases(w.Aliases) {
			if !slices.Contains(out, alias) {
				out = append(out, alias)
			}
		}
	}
	return out
}

func (s *Store) loadProjectMatcher() projectMatcher {
	m := projectMatcher{aliasMap: map[string]string{}}
	byCanonical := map[string]*projectCandidate{}
	addTerm := func(canonical, term string) {
		canonical = strings.TrimSpace(canonical)
		term = strings.TrimSpace(term)
		if canonical == "" || canonical == defaultProject {
			return
		}
		c, ok := byCanonical[canonical]
		if !ok {
			c = &projectCandidate{canonical: canonical}
			byCanonical[canonical] = c
		}
		if term != "" && !slices.ContainsFunc(c.terms, func(existing string) bool { return strings.EqualFold(existing, term) }) {
			c.terms = append(c.terms, term)
		}
	}

	ws, _ := s.bindings()
	for _, w := range ws {
		p := strings.TrimSpace(w.Project)
		if p == "" || p == defaultProject {
			continue
		}
		addTerm(p, p)
		m.aliasMap[strings.ToLower(p)] = p
		for _, alias := range splitAliases(w.Aliases) {
			addTerm(p, alias)
			key := strings.ToLower(alias)
			if _, exists := m.aliasMap[key]; !exists {
				m.aliasMap[key] = p
			}
		}
		if base := strings.TrimSpace(filepath.Base(strings.ReplaceAll(w.Root, "\\", "/"))); base != "" && base != "/" && base != "." {
			addTerm(p, base)
		}
	}

	projects, _ := s.projectList()
	for _, p := range projects {
		name := strings.TrimSpace(p.Name)
		if name == "" || name == defaultProject {
			continue
		}
		if canonical, ok := m.aliasMap[strings.ToLower(name)]; ok {
			addTerm(canonical, name)
			continue
		}
		addTerm(name, name)
	}

	for _, c := range byCanonical {
		m.candidates = append(m.candidates, *c)
	}
	slices.SortFunc(m.candidates, func(a, b projectCandidate) int {
		return strings.Compare(a.canonical, b.canonical)
	})
	return m
}

func (m projectMatcher) canonicalAlias(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if target, ok := m.aliasMap[strings.ToLower(raw)]; ok {
		return target
	}
	return raw
}

func isASCIIWord(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

// containsProjectTerm matches a project name or alias safely: ASCII terms need
// length >= 3 and word boundaries; CJK/mixed terms need length >= 2 runes.
func containsProjectTerm(haystackLower, term string) bool {
	term = strings.TrimSpace(term)
	if term == "" {
		return false
	}
	tLower := strings.ToLower(term)
	if isASCIIWord(tLower) {
		if len(tLower) < 3 {
			return false
		}
		offset := 0
		for offset <= len(haystackLower)-len(tLower) {
			idx := strings.Index(haystackLower[offset:], tLower)
			if idx < 0 {
				return false
			}
			start := offset + idx
			end := start + len(tLower)
			leftOK := start == 0
			if !leftOK {
				r, _ := utf8.DecodeLastRuneInString(haystackLower[:start])
				leftOK = !isWordRune(r)
			}
			rightOK := end == len(haystackLower)
			if !rightOK {
				r, _ := utf8.DecodeRuneInString(haystackLower[end:])
				rightOK = !isWordRune(r)
			}
			if leftOK && rightOK {
				return true
			}
			offset = start + 1
		}
		return false
	}
	if utf8.RuneCountInString(tLower) < 2 {
		return false
	}
	return strings.Contains(haystackLower, tLower)
}

// inferByMention picks a project when title/early content uniquely mentions an
// existing project name or alias. Ambiguous ties return empty string.
func (m projectMatcher) inferByMention(title string, messages []Message) string {
	if len(m.candidates) == 0 {
		return ""
	}
	titleLower := strings.ToLower(title)
	var bodyBuf strings.Builder
	for _, msg := range messages {
		if msg.Text == "" {
			continue
		}
		if bodyBuf.Len() > 0 {
			bodyBuf.WriteByte('\n')
		}
		bodyBuf.WriteString(msg.Text)
		if bodyBuf.Len() >= 3200 {
			break
		}
	}
	bodyLower := strings.ToLower(excerpt(bodyBuf.String(), 1600))

	bestProject := ""
	bestScore := 0
	secondScore := 0
	for _, cand := range m.candidates {
		score := 0
		for _, term := range cand.terms {
			if titleLower != "" && containsProjectTerm(titleLower, term) {
				score = max(score, 3)
			} else if bodyLower != "" && containsProjectTerm(bodyLower, term) {
				score = max(score, 1)
			}
		}
		if score == 0 {
			continue
		}
		if score > bestScore {
			secondScore = bestScore
			bestScore = score
			bestProject = cand.canonical
		} else if score > secondScore {
			secondScore = score
		}
	}
	if bestScore == 0 {
		return ""
	}
	if secondScore == 0 || (bestScore >= 3 && bestScore > secondScore*2) {
		return bestProject
	}
	return ""
}

// detectMentionedProject returns the uniquely named project in a user query
// (excluding currentFamily) along with its matched terms, or empty string if none or ambiguous.
func (s *Store) detectMentionedProject(query string, excludeFamily []string) (string, []string) {
	m := s.loadProjectMatcher()
	if len(m.candidates) == 0 {
		return "", nil
	}
	qLower := strings.ToLower(strings.TrimSpace(query))
	if qLower == "" {
		return "", nil
	}
	type hit struct {
		canonical string
		terms     []string
	}
	var hits []hit
	for _, cand := range m.candidates {
		if slices.ContainsFunc(excludeFamily, func(p string) bool { return strings.EqualFold(p, cand.canonical) }) {
			continue
		}
		var matchedTerms []string
		for _, term := range cand.terms {
			if containsProjectTerm(qLower, term) {
				matchedTerms = append(matchedTerms, term)
			}
		}
		if len(matchedTerms) > 0 {
			hits = append(hits, hit{cand.canonical, matchedTerms})
		}
	}
	if len(hits) == 1 {
		return hits[0].canonical, hits[0].terms
	}
	return "", nil
}

// stripProjectTerms removes explicitly named project selector words from a
// query after routing, so literal coverage checks evaluate the actual topic.
func stripProjectTerms(query string, terms []string) string {
	out := query
	for _, term := range terms {
		term = strings.TrimSpace(term)
		if term == "" {
			continue
		}
		tLower := strings.ToLower(term)
		for {
			idx := strings.Index(strings.ToLower(out), tLower)
			if idx < 0 {
				break
			}
			out = out[:idx] + " " + out[idx+len(term):]
		}
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return query
	}
	return out
}

// inferProject classifies an uncategorized memory (empty or "未分类") into an
// existing project using mention matching first and, optionally, high-margin
// Int8 vector similarity against existing projects' active insights.
// Must be called outside any SQLite write transaction.
func (s *Store) inferProject(ctx context.Context, title string, messages []Message, allowSemantic bool) string {
	m := s.loadProjectMatcher()
	if len(m.candidates) == 0 {
		return defaultProject
	}
	if p := m.inferByMention(title, messages); p != "" {
		return p
	}
	if !allowSemantic || s.embedder() == nil {
		return defaultProject
	}
	var probe strings.Builder
	if strings.TrimSpace(title) != "" {
		probe.WriteString(strings.TrimSpace(title))
	}
	for _, msg := range messages {
		if msg.Text == "" || privateText(msg.Text) {
			continue
		}
		if probe.Len() > 0 {
			probe.WriteString("\n")
		}
		probe.WriteString(strings.TrimSpace(msg.Text))
		if utf8.RuneCountInString(probe.String()) >= 360 {
			break
		}
	}
	query := excerpt(probe.String(), 360)
	if utf8.RuneCountInString(query) < 8 {
		return defaultProject
	}
	qvec, snap := s.prepareSemanticQuery(ctx, query, 400*time.Millisecond)
	if len(qvec) == 0 || len(snap) == 0 {
		return defaultProject
	}
	fs, err := insights(s.db, `m.archived=0 AND m.project<>? AND i.valid=1 AND i.stale=0 AND i.status IN ('confirmed','inferred')
 AND i.vector_key<>'' ORDER BY i.locked DESC,(i.status='confirmed') DESC,i.saved DESC LIMIT 2000`, defaultProject)
	if err != nil || len(fs) == 0 {
		return defaultProject
	}
	bestByProject := map[string]float64{}
	for _, f := range fs {
		qv, ok := snap[f.vectorKey]
		if !ok {
			continue
		}
		proj := m.canonicalAlias(f.Project)
		if proj == "" || proj == defaultProject {
			continue
		}
		sim := dotQuantized(qvec, qv)
		if sim > bestByProject[proj] {
			bestByProject[proj] = sim
		}
	}
	var topProj string
	topSim, secondSim := 0.0, 0.0
	for proj, sim := range bestByProject {
		if sim > topSim {
			secondSim = topSim
			topSim = sim
			topProj = proj
		} else if sim > secondSim {
			secondSim = sim
		}
	}
	if topSim >= 0.72 && (len(bestByProject) == 1 || topSim-secondSim >= 0.08) {
		return topProj
	}
	return defaultProject
}

func (s *Store) projectRecallDisabled(ctx context.Context, project string) bool {
	family := s.projectFamily(project)
	if len(family) == 0 {
		return false
	}
	placeholders := strings.Repeat("?,", len(family))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(family))
	for i, p := range family {
		args[i] = p
	}
	var disabled bool
	err := s.db.QueryRowContext(ctx, "SELECT count(*)>0 AND max(recall)=0 FROM bindings WHERE project IN ("+placeholders+")", args...).Scan(&disabled)
	return err == nil && disabled
}

// crossProjectActiveInsights returns active structured insights from projects
// outside excludeFamily whose recall is not disabled in bindings.
func (s *Store) crossProjectActiveInsights(filter Filter, excludeFamily []string) ([]Insight, error) {
	cond, args := filter.where()
	cond += " AND i.valid=1 AND i.stale=0 AND i.status IN ('confirmed','inferred')"
	if len(excludeFamily) > 0 {
		placeholders := strings.Repeat("?,", len(excludeFamily))
		placeholders = placeholders[:len(placeholders)-1]
		cond += " AND m.project NOT IN (" + placeholders + ")"
		for _, p := range excludeFamily {
			args = append(args, p)
		}
	}
	cond += " AND NOT EXISTS (SELECT 1 FROM bindings b WHERE b.project=m.project AND b.recall=0)"
	return insights(s.db, cond+" ORDER BY i.locked DESC,(i.status='confirmed') DESC,i.support_count DESC,i.access_count DESC,i.saved DESC,i.id LIMIT 2000", args...)
}

// pickDominantProjectSemantic selects cross-project semantic matches only when
// one project clearly dominates (sim >= minSim and margin >= 0.06 over runner-up).
func pickDominantProjectSemantic(q string, qvec []float32, snap map[string]quantizedVec, fs []Insight, minSim float64) []Insight {
	ranked := scoreSemanticInsights(q, qvec, snap, fs, minSim)
	if len(ranked) == 0 {
		return nil
	}
	bestByProject := map[string]float64{}
	for _, item := range ranked {
		if item.sim > bestByProject[item.f.Project] {
			bestByProject[item.f.Project] = item.sim
		}
	}
	topProj := ranked[0].f.Project
	topSim := bestByProject[topProj]
	secondSim := 0.0
	for proj, sim := range bestByProject {
		if proj != topProj && sim > secondSim {
			secondSim = sim
		}
	}
	if len(bestByProject) > 1 && topSim-secondSim < 0.06 {
		return nil
	}
	out := []Insight{}
	seen := map[string]bool{}
	for _, item := range ranked {
		if item.f.Project != topProj {
			continue
		}
		if len(out) > 0 && item.sim < topSim-0.06 {
			break
		}
		key := item.f.Type + ":" + normalizedTopic(item.f.Topic)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, item.f)
		if len(out) >= 2 {
			break
		}
	}
	return out
}

// pickDominantProjectLiteral selects cross-project literal matches only when
// a single project matches (or clearly dominates by score), preventing
// multi-project topic collisions even when two projects share the same topic name.
func pickDominantProjectLiteral(q string, fs []Insight) []Insight {
	bestByProject := map[string]float64{}
	var passing []Insight
	for _, f := range fs {
		if asksOwner.MatchString(q) && !ownerEvidence.MatchString(f.Statement) {
			continue
		}
		score := topicScore(q, f)
		if score <= 0 || !covered(q, f) || score < 0.65 {
			continue
		}
		if decisionWords.MatchString(q) && (f.Type == "preference" || f.Type == "decision") {
			score += 0.6
		}
		if f.Status == "inferred" {
			score -= 0.12
		}
		passing = append(passing, f)
		if score > bestByProject[f.Project] {
			bestByProject[f.Project] = score
		}
	}
	if len(passing) == 0 {
		return nil
	}
	var topProj string
	topScore, secondScore := 0.0, 0.0
	for proj, sc := range bestByProject {
		if sc > topScore {
			secondScore = topScore
			topScore = sc
			topProj = proj
		} else if sc > secondScore {
			secondScore = sc
		}
	}
	if len(bestByProject) > 1 && secondScore >= topScore*0.75 {
		return nil
	}
	var onlyTop []Insight
	for _, f := range passing {
		if f.Project == topProj {
			onlyTop = append(onlyTop, f)
		}
	}
	return matchesFor(q, onlyTop, true)
}
