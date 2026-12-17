package verblore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var evidenceBlockPattern = regexp.MustCompile(`(?s)<(?:verblore|ownmem|supersleep)-evidence>.*?</(?:verblore|ownmem|supersleep)-evidence>`)

func stripEvidenceBlocks(t string) string {
	return strings.TrimSpace(evidenceBlockPattern.ReplaceAllString(t, ""))
}

type Capture struct {
	channel, writer string
	OccurredAt      string    `json:"occurred_at,omitempty" jsonschema:"原始对话或事实发生时间，例如 2026-05-10T18:30:00+08:00。只有日期时传 YYYY-MM-DD。未知请省略，禁止用当前写入时间代替"`
	CreatedAt       string    `json:"created_at,omitempty" jsonschema:"来源创建时间，兼容部分导出格式，与 occurred_at 二选一"`
	UpdatedAt       string    `json:"updated_at,omitempty" jsonschema:"原始资料实际更新时间，未知请省略"`
	Type            string    `json:"type,omitempty" jsonschema:"仅在用户明确要求时标为 decision preference fact event knowledge goal principle pattern"`
	Topic           string    `json:"topic,omitempty"`
	Status          string    `json:"status,omitempty" jsonschema:"默认 candidate，仅明确的用户决定可传 confirmed"`
	Locked          bool      `json:"locked,omitempty"`
	Supersedes      string    `json:"supersedes,omitempty"`
	Scope           string    `json:"scope,omitempty"`
	Space           string    `json:"space,omitempty" jsonschema:"可选空间归类：work（工作）、personal（个人）、casual（闲聊）、vault（私密）"`
	Title           string    `json:"title" jsonschema:"原文的简短标题"`
	Text            string    `json:"text" jsonschema:"用户明确要求保存的原文片段"`
	Project         string    `json:"project,omitempty"`
	Tags            []string  `json:"tags,omitempty"`
	Kind            string    `json:"kind,omitempty" jsonschema:"开发、研究或日常"`
	Source          string    `json:"source,omitempty" jsonschema:"原始资料的平台。默认按连接客户端识别。可传 ChatGPT Codex Gemini Antigravity DeepSeek NotebookLM Claude 网页 文档 等"`
	URL               string    `json:"url,omitempty"`
	SessionID         string    `json:"session_id,omitempty"`
	ReplacesSessionID string    `json:"replaces_session_id,omitempty"`
	Messages          []Message `json:"messages,omitempty"`
}

func (s *Store) capture(in Capture) (Change, error) {
	var result Change
	if in.Source == "" {
		in.Source = platformForURL(in.URL)
		if in.Source == "" {
			in.Source = in.writer
		}
		if in.Source == "" {
			in.Source = "手动保存"
		}
	}
	if !validSource(in.Source) {
		return result, errors.New("来源无效")
	}
	if in.Kind == "" {
		in.Kind = "研究"
	}
	if in.OccurredAt != "" && in.CreatedAt != "" {
		return result, errors.New("原始时间只需填写一个字段")
	}
	if in.OccurredAt == "" {
		in.OccurredAt = in.CreatedAt
	}
	at, err := declaredTime(in.OccurredAt)
	if err != nil {
		return result, err
	}
	updated, err := declaredTime(in.UpdatedAt)
	if err != nil {
		return result, err
	}
	if err = checkTimeOrder(at, updated); err != nil {
		return result, err
	}
	if in.channel == "" {
		in.channel = "manual"
	}
	in.Project = strings.TrimSpace(in.Project)
	normSpace := ""
	spaceLocked := false
	if strings.TrimSpace(in.Space) != "" {
		sp, ok := normalizeSpace(in.Space)
		if !ok {
			return result, errors.New("空间必须为 work、personal、casual、vault 或留空")
		}
		normSpace = sp
		spaceLocked = sp != spaceUnassigned
	}

	if in.SessionID != "" || len(in.Messages) > 0 {
		in.SessionID = strings.TrimSpace(in.SessionID)
		if !safeSession.MatchString(in.SessionID) {
			return result, errors.New("会话标识无效")
		}
		in.ReplacesSessionID = strings.TrimSpace(in.ReplacesSessionID)
		if in.ReplacesSessionID != "" && !safeSession.MatchString(in.ReplacesSessionID) {
			return result, errors.New("被替换的会话标识无效")
		}
		maxMessages := 500
		maxBytes := 1024 * 1024
		if in.channel == "browser" {
			maxMessages = 1000
			maxBytes = 4 * 1024 * 1024
		}
		if len(in.Messages) == 0 || len(in.Messages) > maxMessages {
			return result, errors.New("对话消息数超出允许范围")
		}
		cleaned := make([]Message, 0, len(in.Messages))
		totalBytes := 0
		for _, msg := range in.Messages {
			if msg.Role != "user" && msg.Role != "assistant" && msg.Role != "excerpt" {
				continue
			}
			text := stripEvidenceBlocks(msg.Text)
			if in.Kind == "开发" {
				text = trimContent(text, in.Kind)
			} else {
				text = strings.TrimSpace(text)
			}
			if text == "" || privateText(text) || !validateText(text) {
				continue
			}
			totalBytes += len(text)
			if totalBytes > maxBytes {
				break
			}
			if msg.At != "" {
				if norm, _ := parseTime(msg.At); norm != "" {
					msg.At = norm
				} else {
					msg.At = ""
				}
			}
			msg.Text = text
			cleaned = append(cleaned, msg)
		}
		if len(cleaned) == 0 {
			result.Skipped = 1
			return result, nil
		}
		if in.Title == "" {
			for _, msg := range cleaned {
				if msg.Role == "user" {
					in.Title = excerpt(strings.Split(msg.Text, "\n")[0], 48)
					break
				}
			}
			if in.Title == "" {
				in.Title = excerpt(strings.Split(cleaned[0].Text, "\n")[0], 48)
			}
		}
		if in.Project == "" || in.Project == defaultProject {
			in.Project = s.inferProject(context.Background(), in.Title, cleaned, true)
		} else {
			in.Project = s.loadProjectMatcher().canonicalAlias(in.Project)
		}
		m := Memory{
			Meta:     Meta{ID: "x_" + digest(in.Source+"\x00"+in.SessionID)[:32], Source: in.Source, Title: in.Title, Project: in.Project, Kind: in.Kind, Tags: in.Tags, URL: in.URL, File: in.SessionID, At: at, UpdatedAt: updated, Channel: in.channel, Writer: in.writer, Space: normSpace, SpaceLocked: spaceLocked},
			Messages: cleaned,
			revision: float64(time.Now().UTC().UnixMicro()) / 1e6,
		}
		err = s.transact(func(tx *sql.Tx) error {
			var gone bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM removed WHERE id=?)", m.ID).Scan(&gone); err != nil {
				return err
			}
			if gone {
				result.Removed++
				return nil
			}
			var folded []Memory
			if in.channel == "browser" {
				existing, existErr := readMemory(tx, m.ID)
				hasExisting := existErr == nil
				if existErr != nil && !errors.Is(existErr, sql.ErrNoRows) {
					return existErr
				}
				changed := true
				if hasExisting {
					var merged []Message
					merged, changed = mergeBrowserMessages(existing.Messages, m.Messages)
					m.Messages = merged
					if len(m.Messages) > maxMessages {
						m.Messages = m.Messages[len(m.Messages)-maxMessages:]
					}
				}
				var foldErr error
				folded, foldErr = collectBrowserMergeCandidatesTx(tx, &m, in.ReplacesSessionID, maxMessages)
				if foldErr != nil {
					return foldErr
				}
				if hasExisting && !changed && len(folded) == 0 {
					result.Skipped++
					result.ID = m.ID
					return nil
				}
			}
			if err := saveMemory(tx, &m, &result); err != nil {
				return err
			}
			if result.Removed > 0 {
				return nil
			}
			result.ID = m.ID
			if len(folded) > 0 {
				movedInsights, inheritedFav, err := foldBrowserCandidatesTx(tx, &m, folded)
				if err != nil {
					return err
				}
				result.Merged += len(folded)
				if inheritedFav && !m.Favorite {
					if _, err := tx.Exec("UPDATE memories SET favorite=1 WHERE id=?", m.ID); err != nil {
						return err
					}
				}
				if movedInsights > 0 {
					if err := reanchor(tx, &m); err != nil {
						return err
					}
					if err := deriveEntities(tx, &m); err != nil {
						return err
					}
				}
			}
			if s.autoExtractEnabled() && (result.Added > 0 || result.Updated > 0 || result.Merged > 0) && !projectExtractDisabledTx(tx, m.Project) {
				if err := deriveRules(tx, m); err != nil {
					return err
				}
				return queueKnowledge(tx, m.ID)
			}
			return nil
		})
		return result, err
	}

	t := trimContent(in.Text, in.Kind)
	if t == "" || len(t) > 1024*1024 {
		return result, errors.New("请输入 1 MB 以内的正文，开发记录不保留代码块")
	}
	if in.Title == "" {
		in.Title = excerpt(strings.Split(t, "\n")[0], 48)
	}
	if in.Project == "" || in.Project == defaultProject {
		in.Project = s.inferProject(context.Background(), in.Title, []Message{{Role: "excerpt", Text: t}}, true)
	} else {
		in.Project = s.loadProjectMatcher().canonicalAlias(in.Project)
	}
	m := Memory{
		Meta:     Meta{Source: in.Source, Title: in.Title, Project: in.Project, Kind: in.Kind, Tags: in.Tags, URL: in.URL, At: at, UpdatedAt: updated, Channel: in.channel, Writer: in.writer, Space: normSpace, SpaceLocked: spaceLocked},
		Messages: []Message{{Role: "excerpt", Text: t}},
	}
	// Separate exact manual saves from conversation IDs. A partial clip is not a whole chat.
	m.ID = "m_" + digest(in.Source + "\x00" + in.URL + "\x00" + t)[:32]
	err = s.transact(func(tx *sql.Tx) error {
		var existing string
		e := tx.QueryRow("SELECT project FROM memories WHERE id=?", m.ID).Scan(&existing)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if e != nil || existing != m.Project {
			m.ID = "m_" + digest(m.ID + "\x00" + m.Project)[:32]
		}
		if err := saveMemory(tx, &m, &result); err != nil {
			return err
		}
		if result.Removed > 0 {
			return nil
		}
		result.ID = m.ID
		if in.Type != "" {
			stored, err := readMemory(tx, m.ID)
			if err != nil {
				return err
			}
			if in.Project != "" && stored.Project != m.Project {
				return errors.New("相同正文已属于其他项目，请关联正确来源")
			}
			if in.Topic == "" {
				in.Topic = m.Title
			}
			result.InsightID, err = putInsight(tx, stored, InsightInput{Type: in.Type, Topic: in.Topic, Statement: t, Locked: in.Locked, Status: in.Status, Supersedes: in.Supersedes, Scope: in.Scope}, "explicit")
			return err
		}
		if s.autoExtractEnabled() && (result.Added > 0 || result.Updated > 0) && !projectExtractDisabledTx(tx, m.Project) {
			if err := deriveRules(tx, m); err != nil {
				return err
			}
			return queueKnowledge(tx, m.ID)
		}
		return nil
	})
	return result, err
}

// The original platform can differ from the client performing this write.
func platformForURL(link string) string {
	u, e := url.Parse(link)
	if e != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	for domain, name := range map[string]string{
		"chatgpt.com": "ChatGPT", "chat.openai.com": "ChatGPT", "gemini.google.com": "Gemini",
		"notebooklm.google.com": "NotebookLM", "deepseek.com": "DeepSeek",
		"antigravity.google": "Antigravity", "claude.ai": "Claude",
	} {
		if h == domain || strings.HasSuffix(h, "."+domain) {
			return name
		}
	}
	return ""
}

func validSource(s string) bool {
	switch s {
	case "手动保存", "Claude", "其他", "ChatGPT", "Codex", "Gemini", "DeepSeek", "Antigravity", "NotebookLM", "文档", "图片", "音频", "网页", "移动端", "Markdown":
		return true
	}
	return false
}

type exportedChat struct {
	ID             string           `json:"id"`
	ConversationID string           `json:"conversation_id"`
	Title          string           `json:"title"`
	Created        wireTime         `json:"create_time"`
	Updated        wireTime         `json:"update_time"`
	Current        string           `json:"current_node"`
	Mapping        map[string]*node `json:"mapping"`
}
type node struct {
	Parent  string `json:"parent"`
	Message *struct {
		Author struct {
			Role string `json:"role"`
		} `json:"author"`
		Channel   string   `json:"channel"`
		Recipient string   `json:"recipient"`
		Time      wireTime `json:"create_time"`
		Metadata  struct {
			Hidden bool `json:"is_visually_hidden_from_conversation"`
		} `json:"metadata"`
		Content struct {
			Type  string            `json:"content_type"`
			Parts []json.RawMessage `json:"parts"`
		} `json:"content"`
	} `json:"message"`
}

// Ignore fenced code in development records while keeping surrounding prose.
var appNotice = regexp.MustCompile(`^::browser-complete\{[^\n]*\}$`)

func trimContent(t, kind string) string {
	if appNotice.MatchString(strings.TrimSpace(t)) {
		return ""
	}
	if kind != "开发" {
		return strings.TrimSpace(t)
	}
	var marker string
	lines := strings.Split(t, "\n")
	out := lines[:0]
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if marker != "" {
			if strings.HasPrefix(trim, marker) && strings.Trim(trim, marker[:1]) == "" {
				marker = ""
			}
			continue
		}
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			marker = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var usableID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,160}$")
var devKey = regexp.MustCompile("(?i)需求|方案|计划|目标|限制|设计|结论|决[策定]|采用|选择|放弃|改为|改成|原因|因为|最终|验证|完成|确认|验收|失败|修复|风险|实现|建议|问题|结[果论]|保留|不要|必须|[?？]|\\b(plan|design|decision|choose|requirements?|verified|final|because|result)\\b")

func (c exportedChat) memory(project, kind string) (Memory, error) {
	m := Memory{Meta: Meta{Source: "ChatGPT", Title: excerpt(strings.TrimSpace(c.Title), 230), Project: project, Kind: kind, At: string(c.Created), UpdatedAt: string(c.Updated)}, revision: c.Updated.revision()}
	if m.Title == "" {
		m.Title = "未命名对话"
	}
	id := c.ConversationID
	if id == "" {
		id = c.ID
	}
	if id == "" {
		return m, errors.New("缺少对话标识")
	}
	m.ID = "g_" + digest("chatgpt:" + id)[:32]
	if usableID.MatchString(id) {
		m.URL = "https://chatgpt.com/c/" + id
	}
	if len(c.Mapping) == 0 {
		return m, nil
	}
	// Following parents from the active leaf avoids mixing regenerated answers.
	current := c.Current
	if current == "" {
		leaves := map[string]bool{}
		for k := range c.Mapping {
			leaves[k] = true
		}
		for _, n := range c.Mapping {
			if n != nil {
				delete(leaves, n.Parent)
			}
		}
		if len(leaves) != 1 {
			return m, errors.New("多分支对话缺少当前节点，无法确认原文顺序")
		}
		for id := range leaves {
			current = id
		}
	}
	seen := map[string]bool{}
	for current != "" {
		n := c.Mapping[current]
		if n == nil || seen[current] {
			return m, errors.New("对话分支缺失或存在循环")
		}
		seen[current] = true
		current = n.Parent
		msg := n.Message
		if msg == nil || msg.Metadata.Hidden {
			continue
		}
		role := msg.Author.Role
		if role != "user" && role != "assistant" {
			continue
		}
		if msg.Channel != "" && msg.Channel != "final" {
			continue
		}
		if msg.Recipient != "" && msg.Recipient != "all" {
			continue
		}
		if msg.Content.Type != "text" && msg.Content.Type != "multimodal_text" {
			continue
		}
		var paragraphs []string
		for _, p := range msg.Content.Parts {
			var value string
			if json.Unmarshal(p, &value) == nil && value != "" {
				paragraphs = append(paragraphs, value)
			}
		}
		t := trimContent(strings.Join(paragraphs, "\n"), kind)
		if t == "" {
			continue
		}
		m.Messages = append(m.Messages, Message{Role: role, At: string(msg.Time), Text: t})
		m.revision = max(m.revision, msg.Time.revision())
	}
	for i, j := 0, len(m.Messages)-1; i < j; i, j = i+1, j-1 {
		m.Messages[i], m.Messages[j] = m.Messages[j], m.Messages[i]
	}
	m.selectTurns()
	return m, nil
}
func (m *Memory) selectTurns() {
	m.timeline()
	if m.Kind == "开发" {
		filtered := []Message{}
		for i, msg := range m.Messages {
			if i == 0 || i == len(m.Messages)-1 || msg.Role == "user" || devKey.MatchString(msg.Text) {
				filtered = append(filtered, msg)
			}
		}
		m.Messages = filtered
	}
}

const maxArchive = 512 << 20
const maxJSON = 256 << 20

var partFile = regexp.MustCompile(`(?i)^conversations?([_-][0-9]+)?\.json$`)

func validateText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func normClipSpaces(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")), " ")
}

func legacyUserTextCore(norm string) (string, bool) {
	cur := norm
	changed := false
	for _, prefix := range []string{"你说 ", "You said ", "you said "} {
		if strings.HasPrefix(cur, prefix) {
			cur = strings.TrimSpace(cur[len(prefix):])
			changed = true
			break
		}
	}
	if len(cur) >= 3 && len(cur)%2 == 1 && cur[len(cur)/2] == ' ' {
		half := cur[:len(cur)/2]
		if half == cur[len(cur)/2+1:] {
			cur = half
			changed = true
		}
	}
	return cur, changed
}

func clipMsgEqual(a, b Message) bool {
	if a.Role != b.Role {
		return false
	}
	na, nb := normClipSpaces(a.Text), normClipSpaces(b.Text)
	if na == nb {
		return true
	}
	if a.Role == "user" {
		ca, caLegacy := legacyUserTextCore(na)
		cb, cbLegacy := legacyUserTextCore(nb)
		if (caLegacy || cbLegacy) && ca != "" && ca == cb {
			return true
		}
	}
	return false
}

func pickCleanerMessage(existing, incoming Message) Message {
	chosen := incoming
	na, nb := normClipSpaces(existing.Text), normClipSpaces(incoming.Text)
	if existing.Role == "user" && incoming.Role == "user" {
		_, aLegacy := legacyUserTextCore(na)
		_, bLegacy := legacyUserTextCore(nb)
		if bLegacy && !aLegacy {
			chosen = existing
		}
	}
	if chosen.At == "" && existing.At != "" {
		chosen.At = existing.At
	}
	return chosen
}

func rawMsgsEqual(a, b []Message) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Role != b[i].Role || a[i].Text != b[i].Text {
			return false
		}
	}
	return true
}

func findClipSubslice(haystack, needle []Message) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		ok := true
		for j := range needle {
			if !clipMsgEqual(haystack[i+j], needle[j]) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func strongClipOverlap(overlap []Message) bool {
	if len(overlap) >= 2 {
		return true
	}
	if len(overlap) == 1 {
		if overlap[0].Role == "assistant" {
			return true
		}
		return utf8.RuneCountInString(normClipSpaces(overlap[0].Text)) >= 12
	}
	return false
}

// clipTailHeadOverlap finds the longest suffix of left matching a prefix of right.
func clipTailHeadOverlap(left, right []Message) int {
	maxK := min(len(left), len(right))
	for k := maxK; k >= 1; k-- {
		ok := true
		for i := 0; i < k; i++ {
			if !clipMsgEqual(left[len(left)-k+i], right[i]) {
				ok = false
				break
			}
		}
		if ok && strongClipOverlap(right[:k]) {
			return k
		}
	}
	return 0
}

func clipCommonPrefix(a, b []Message) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && clipMsgEqual(a[i], b[i]) {
		i++
	}
	return i
}

func totalMsgRunes(msgs []Message) int {
	n := 0
	for _, msg := range msgs {
		n += utf8.RuneCountInString(msg.Text)
	}
	return n
}

// mergeBrowserMessages reconciles an incoming browser DOM snapshot against the
// stored messages for the same conversation. It prevents partial lazy-loaded
// views from overwriting fuller stored history and stitches overlapping scroll
// windows without losing either end.
func mergeBrowserMessages(existing, incoming []Message) ([]Message, bool) {
	if len(existing) == 0 {
		return incoming, true
	}
	if len(incoming) == 0 {
		return existing, false
	}
	if rawMsgsEqual(existing, incoming) {
		return existing, false
	}
	if len(existing) == len(incoming) && clipCommonPrefix(existing, incoming) == len(existing) {
		out := make([]Message, len(incoming))
		changed := false
		for i := range incoming {
			out[i] = pickCleanerMessage(existing[i], incoming[i])
			if out[i].Text != existing[i].Text || out[i].Role != existing[i].Role {
				changed = true
			}
		}
		return out, changed
	}
	// Incoming is a contiguous subslice of existing: never downgrade a fuller stored history.
	if pos := findClipSubslice(existing, incoming); pos >= 0 {
		out := slices.Clone(existing)
		changed := false
		for i := range incoming {
			picked := pickCleanerMessage(existing[pos+i], incoming[i])
			if picked.Text != existing[pos+i].Text {
				out[pos+i] = picked
				changed = true
			}
		}
		return out, changed
	}
	// Existing is a contiguous subslice of incoming: upgrade to the fuller superset.
	if pos := findClipSubslice(incoming, existing); pos >= 0 {
		out := slices.Clone(incoming)
		for i := range existing {
			out[pos+i] = pickCleanerMessage(existing[i], incoming[pos+i])
		}
		return out, true
	}
	// Suffix of incoming overlaps prefix of existing (user scrolled UP in a virtualized DOM).
	if k := clipTailHeadOverlap(incoming, existing); k > 0 {
		out := make([]Message, 0, len(incoming)+len(existing)-k)
		out = append(out, incoming[:len(incoming)-k]...)
		for i := 0; i < k; i++ {
			out = append(out, pickCleanerMessage(existing[i], incoming[len(incoming)-k+i]))
		}
		out = append(out, existing[k:]...)
		return out, true
	}
	// Suffix of existing overlaps prefix of incoming (user scrolled DOWN or continued chatting).
	if k := clipTailHeadOverlap(existing, incoming); k > 0 {
		out := make([]Message, 0, len(existing)+len(incoming)-k)
		out = append(out, existing[:len(existing)-k]...)
		for i := 0; i < k; i++ {
			out = append(out, pickCleanerMessage(existing[len(existing)-k+i], incoming[i]))
		}
		out = append(out, incoming[k:]...)
		return out, true
	}
	// Shared prefix with regenerated/edited tail: accept updated branch (old stays in versions).
	if prefix := clipCommonPrefix(existing, incoming); prefix >= 2 || (prefix == 1 && len(incoming) >= len(existing)) {
		out := slices.Clone(incoming)
		for i := 0; i < prefix; i++ {
			out[i] = pickCleanerMessage(existing[i], incoming[i])
		}
		return out, true
	}
	// Disjoint windows: refuse destructive downgrade to a strictly shorter partial slice.
	if len(incoming) < len(existing) && totalMsgRunes(incoming) < totalMsgRunes(existing) {
		return existing, false
	}
	return incoming, true
}

func canMergeBrowserCandidate(cand, target []Message) bool {
	if len(cand) == 0 || len(target) == 0 {
		return false
	}
	if findClipSubslice(target, cand) >= 0 || findClipSubslice(cand, target) >= 0 {
		return true
	}
	if clipTailHeadOverlap(cand, target) > 0 || clipTailHeadOverlap(target, cand) > 0 {
		return true
	}
	return clipCommonPrefix(cand, target) >= 2
}

func hasConcreteSessionURL(source, rawURL string) bool {
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	findAfter := func(seg string, offset int) string {
		for i, p := range parts {
			if p == seg && i+offset < len(parts) {
				return parts[i+offset]
			}
		}
		return ""
	}
	switch source {
	case "Gemini":
		for _, cand := range []string{findAfter("app", 1), findAfter("gem", 2), findAfter("chat", 1), findAfter("c", 1)} {
			if len(cand) >= 6 {
				return true
			}
		}
	case "ChatGPT":
		return len(findAfter("c", 1)) >= 6
	case "Claude":
		return len(findAfter("chat", 1)) >= 6
	case "DeepSeek":
		return len(findAfter("s", 1)) >= 6
	}
	return false
}

func collectBrowserMergeCandidatesTx(tx *sql.Tx, m *Memory, replacesSessionID string, maxMessages int) ([]Memory, error) {
	seen := map[string]bool{m.ID: true}
	var ids []string
	var explicitID string
	if replacesSessionID != "" {
		explicitID = "x_" + digest(m.Source+"\x00"+replacesSessionID)[:32]
		if !seen[explicitID] {
			seen[explicitID] = true
			ids = append(ids, explicitID)
		}
	}
	if hasConcreteSessionURL(m.Source, m.URL) {
		rows, err := tx.Query(`SELECT id FROM memories WHERE source=? AND channel='browser' AND url=? AND archived=0 AND id<>? AND id LIKE 'x_%' ORDER BY saved ASC`, m.Source, m.URL, m.ID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	// Also discover orphaned provisional (*_tmp_*) browser sessions whose URL was
	// still at the root path (e.g. /app) before upgrading to a concrete chat ID.
	// These still require strict message-content overlap/subslice before folding.
	if !strings.Contains(m.File, "_tmp_") && m.Title != "" {
		rows, err := tx.Query(`SELECT id FROM memories WHERE source=? AND channel='browser' AND archived=0 AND id<>? AND id LIKE 'x_%' AND file LIKE '%\_tmp\_%' ESCAPE '\' AND title=? ORDER BY saved ASC`, m.Source, m.ID, m.Title)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var folded []Memory
	for _, id := range ids {
		cand, err := readMemory(tx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(cand.ID, "x_") || cand.Source != m.Source || cand.Channel != "browser" || cand.Archived {
			continue
		}
		isExplicit := id == explicitID
		sameConcreteURL := hasConcreteSessionURL(m.Source, m.URL) && cand.URL == m.URL
		isTempFile := strings.Contains(cand.File, "_tmp_")
		if !isExplicit && !(sameConcreteURL && isTempFile) && !canMergeBrowserCandidate(cand.Messages, m.Messages) {
			continue
		}
		merged, _ := mergeBrowserMessages(cand.Messages, m.Messages)
		if len(merged) > maxMessages {
			merged = merged[len(merged)-maxMessages:]
		}
		m.Messages = merged
		if (m.Project == "" || m.Project == defaultProject) && cand.Project != "" && cand.Project != defaultProject {
			m.Project = cand.Project
		}
		for _, tag := range cand.Tags {
			if tag != "" && !slices.Contains(m.Tags, tag) && len(m.Tags) < 12 {
				m.Tags = append(m.Tags, tag)
			}
		}
		if m.At == "" && cand.At != "" {
			m.At = cand.At
			m.TimeSource = cand.TimeSource
		}
		folded = append(folded, cand)
	}
	return folded, nil
}

func foldBrowserCandidatesTx(tx *sql.Tx, canonical *Memory, folded []Memory) (int, bool, error) {
	movedInsights := 0
	inheritedFav := false
	for _, cand := range folded {
		if cand.Favorite {
			inheritedFav = true
		}
		type savedEntityLink struct {
			entity, insight, anchor, origin, state string
			seq                                    int
			rankAt                                 int64
		}
		var links []savedEntityLink
		rows, err := tx.Query(`SELECT entity,insight,seq,anchor,origin,state,rank_at FROM entity_links WHERE memory=? AND insight IS NOT NULL`, cand.ID)
		if err != nil {
			return movedInsights, inheritedFav, err
		}
		for rows.Next() {
			var l savedEntityLink
			if err := rows.Scan(&l.entity, &l.insight, &l.seq, &l.anchor, &l.origin, &l.state, &l.rankAt); err != nil {
				rows.Close()
				return movedInsights, inheritedFav, err
			}
			links = append(links, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return movedInsights, inheritedFav, err
		}
		if len(links) > 0 {
			if _, err := tx.Exec(`DELETE FROM entity_links WHERE memory=? AND insight IS NOT NULL`, cand.ID); err != nil {
				return movedInsights, inheritedFav, err
			}
		}
		res, err := tx.Exec(`UPDATE insights SET memory=?, valid=0 WHERE memory=?`, canonical.ID, cand.ID)
		if err != nil {
			return movedInsights, inheritedFav, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			movedInsights += int(n)
		}
		for _, l := range links {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO entity_links(entity,memory,insight,seq,anchor,origin,state,rank_at) VALUES(?,?,?,?,?,?,?,?)`,
				l.entity, canonical.ID, l.insight, l.seq, l.anchor, l.origin, l.state, l.rankAt); err != nil {
				return movedInsights, inheritedFav, err
			}
		}
		if _, err := tx.Exec(`UPDATE OR IGNORE memory_files SET memory=? WHERE memory=?`, canonical.ID, cand.ID); err != nil {
			return movedInsights, inheritedFav, err
		}
		if _, err := tx.Exec(`DELETE FROM memories WHERE id=?`, cand.ID); err != nil {
			return movedInsights, inheritedFav, err
		}
	}
	return movedInsights, inheritedFav, nil
}
