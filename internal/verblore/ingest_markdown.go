package verblore

import (
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
)

var chatFilename = regexp.MustCompile(`(?i)^(ChatGPT|Codex|Gemini|DeepSeek|Antigravity|NotebookLM)[-_ ].+\.md$`)

var agentAction = regexp.MustCompile(`(?i)^\*(?:viewed|edited|listed|searched|ran command|user accepted|checked command|read terminal|used tool|called tool|retrieved|read file|created file|executed command)\b.*\*$`)

var headerDate = regexp.MustCompile(`(?i)^\s*[-*> ]*(created_?at|create_time|start_?time|occurred_?at|原始(?:对话)?时间|对话时间|创建时间|开始时间|updated_?at|update_time|更新时间|最后修改时间)\**\s*[:：]\s*\**\s*(.+?)\s*\**$`)
var roleDate = regexp.MustCompile(`^(##(?:#)? (?:用户|User|助手|Assistant|ChatGPT|Codex|Gemini|DeepSeek|User Input|Planner Response))\s*(?:[·|（(【\[]| - )\s*(\d.+?)[）)】\]]?$`)

const maxMarkdown = 16 << 20

// A transcript is marked by exact role headings, not by alternating turns.
// A heading inside a fenced example must never create a new speaker.
func markdownChat(r io.Reader, name, project, kind string) (Memory, error) {
	var m Memory
	raw, err := io.ReadAll(io.LimitReader(r, maxMarkdown+1))
	if err != nil {
		return m, err
	}
	if len(raw) > maxMarkdown {
		return m, errors.New("每个 Markdown 文件不能超过 16 MB")
	}
	t := strings.TrimPrefix(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\ufeff")
	if !validateText(t) {
		return m, errors.New("请选择 UTF-8 编码的 Markdown 对话")
	}
	if kind == "" {
		kind = "研究"
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	source := "Markdown"
	if a := chatFilename.FindStringSubmatch(name); len(a) > 1 {
		for _, p := range []string{"ChatGPT", "Codex", "Gemini", "DeepSeek", "Antigravity", "NotebookLM"} {
			if strings.EqualFold(a[1], p) {
				source = p
				break
			}
		}
	}
	m.Meta = Meta{Source: source, Project: project, Kind: kind, File: excerpt(name, 180)}
	m.ID = "d_" + digest(source + "\x00" + strings.TrimSpace(t))[:32]
	hasConversation := false
	role, turnAt := "", ""
	var buf []string
	flush := func() {
		if text := trimContent(strings.Join(buf, "\n"), kind); role != "" && text != "" {
			m.Messages = append(m.Messages, Message{Role: role, Text: text, At: turnAt})
		}
		buf = nil
	}
	fence := ""
	for line := range strings.SplitSeq(t, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
		} else if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
		} else {
			if kind == "开发" && m.Source == "Antigravity" && agentAction.MatchString(trimmed) {
				continue
			}
			if !hasConversation {
				if parts := headerDate.FindStringSubmatch(trimmed); len(parts) > 0 {
					at, ts := parseTime(strings.Trim(parts[2], "` \"'"))
					key := strings.ToLower(parts[1])
					if strings.HasPrefix(key, "update") || strings.Contains(key, "更新") || strings.Contains(key, "修改") {
						if at != "" {
							m.UpdatedAt, m.revision = at, ts
						}
					} else if at != "" {
						m.At = at
					}
					continue
				}
			}
			headingAt := ""
			if parts := roleDate.FindStringSubmatch(trimmed); len(parts) > 0 {
				if at, _ := parseTime(parts[2]); at != "" {
					trimmed, headingAt = parts[1], at
				}
			}
			switch trimmed {
			case "### Tool Call", "### Tool Result", "### Tool Output", "## Tool", "### Command Output", "### Command", "### Tool Use":
				if hasConversation {
					flush()
					role = ""
				}
				continue
			case "## 用户", "## User", "## 助手", "## Assistant", "## ChatGPT", "## Codex", "## Gemini", "## DeepSeek", "### User Input", "### Planner Response", "## User Input", "## Planner Response":
				flush()
				role = "assistant"
				turnAt = headingAt
				hasConversation = true
				if strings.HasSuffix(trimmed, "User Input") || strings.HasSuffix(trimmed, "Planner Response") {
					if m.Source == "Markdown" {
						m.Source = "Antigravity"
						m.ID = "d_" + digest(m.Source + "\x00" + strings.TrimSpace(t))[:32]
					}
				}
				if trimmed == "## 用户" || trimmed == "## User" || strings.HasSuffix(trimmed, "User Input") {
					role = "user"
				}
				continue
			}
			if role == "" && m.Title == "" && strings.HasPrefix(line, "# ") {
				m.Title = excerpt(strings.TrimSpace(line[2:]), 230)
			}
		}
		if role != "" {
			buf = append(buf, line)
		}
	}
	flush()
	if m.Title == "" {
		m.Title = strings.TrimSuffix(name, path.Ext(name))
	}
	if !hasConversation {
		return m, errors.New("未找到以 ## 用户 和 ## 助手 标记的对话，请选择聊天记录")
	}
	m.timeline()
	if m.revision == 0 {
		_, m.revision = parseTime(m.UpdatedAt)
	}
	m.selectTurns()
	return m, nil
}
