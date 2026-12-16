package verblore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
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
	Type            string    `json:"type,omitempty" jsonschema:"仅在用户明确要求时标为 decision preference fact event knowledge goal"`
	Topic           string    `json:"topic,omitempty"`
	Status          string    `json:"status,omitempty" jsonschema:"默认 candidate，仅明确的用户决定可传 confirmed"`
	Locked          bool      `json:"locked,omitempty"`
	Supersedes      string    `json:"supersedes,omitempty"`
	Scope           string    `json:"scope,omitempty"`
	Title           string    `json:"title" jsonschema:"原文的简短标题"`
	Text            string    `json:"text" jsonschema:"用户明确要求保存的原文片段"`
	Project         string    `json:"project,omitempty"`
	Tags            []string  `json:"tags,omitempty"`
	Kind            string    `json:"kind,omitempty" jsonschema:"开发、研究或日常"`
	Source          string    `json:"source,omitempty" jsonschema:"原始资料的平台。默认按连接客户端识别。可传 ChatGPT Codex Gemini Antigravity DeepSeek NotebookLM Claude 网页 文档 等"`
	URL             string    `json:"url,omitempty"`
	SessionID       string    `json:"session_id,omitempty"`
	Messages        []Message `json:"messages,omitempty"`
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

	if in.SessionID != "" || len(in.Messages) > 0 {
		in.SessionID = strings.TrimSpace(in.SessionID)
		if !safeSession.MatchString(in.SessionID) {
			return result, errors.New("会话标识无效")
		}
		if len(in.Messages) == 0 || len(in.Messages) > 500 {
			return result, errors.New("对话消息数需在 1 到 500 条之间")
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
			if totalBytes > 1024*1024 {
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
			Meta:     Meta{ID: "x_" + digest(in.Source+"\x00"+in.SessionID)[:32], Source: in.Source, Title: in.Title, Project: in.Project, Kind: in.Kind, Tags: in.Tags, URL: in.URL, File: in.SessionID, At: at, UpdatedAt: updated, Channel: in.channel, Writer: in.writer},
			Messages: cleaned,
			revision: float64(time.Now().UTC().UnixMicro()) / 1e6,
		}
		err = s.transact(func(tx *sql.Tx) error {
			if err := saveMemory(tx, &m, &result); err != nil {
				return err
			}
			if result.Removed > 0 {
				return nil
			}
			result.ID = m.ID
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
		Meta:     Meta{Source: in.Source, Title: in.Title, Project: in.Project, Kind: in.Kind, Tags: in.Tags, URL: in.URL, At: at, UpdatedAt: updated, Channel: in.channel, Writer: in.writer},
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
