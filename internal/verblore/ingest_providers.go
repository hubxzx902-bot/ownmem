package verblore

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Only documented user-visible fields become messages. Unknown metadata, thoughts,
// tool results and command records never become fallback text.
type object = map[string]any

func obj(x any) object { v, _ := x.(object); return v }
func list(x any) []any { v, _ := x.([]any); return v }
func str(x any) string {
	switch a := x.(type) {
	case string:
		return a
	case json.Number:
		return string(a)
	case float64:
		return strconv.FormatFloat(a, 'f', -1, 64)
	}
	return ""
}
func first(x object, keys ...string) string {
	for _, key := range keys {
		if t := str(x[key]); t != "" {
			return t
		}
	}
	return ""
}
func sourceByName(name string) string {
	low := strings.ToLower(name)
	if strings.Contains(low, "/") {
		items := strings.Split(low, "/")
		for i := len(items) - 1; i >= 0; i-- {
			if v := sourceByName(items[i]); v != "" {
				return v
			}
		}
		return ""
	}
	for _, v := range []string{"NotebookLM", "ChatGPT", "DeepSeek", "Antigravity", "Gemini", "Codex", "Claude"} {
		if strings.Contains(low, strings.ToLower(v)) {
			return v
		}
	}
	if strings.HasPrefix(path.Base(low), "rollout-") {
		return "Codex"
	}
	return ""
}
func messageText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	if o := obj(content); o != nil {
		if o["thought"] == true {
			return ""
		}
		if o["parts"] != nil {
			return messageText(o["parts"])
		}
		if o["fragments"] != nil {
			return messageText(o["fragments"])
		}
		switch strings.ToLower(first(o, "type", "kind")) {
		case "", "text", "input_text", "output_text", "request", "response", "template_response", "text_fragment":
			return first(o, "text", "content", "value")
		}
	}
	var bits []string
	for _, item := range list(content) {
		if s := messageText(item); s != "" {
			bits = append(bits, s)
		}
	}
	return strings.Join(bits, "\n")
}
func visibleMessage(m object, kind string) Message {
	if m["hidden"] == true || m["is_hidden"] == true || m["thought"] == true || obj(m["metadata"])["is_visually_hidden_from_conversation"] == true {
		return Message{}
	}
	if ch := str(m["channel"]); ch != "" && ch != "final" {
		return Message{}
	}
	if dest := str(m["recipient"]); dest != "" && dest != "all" {
		return Message{}
	}
	role := first(m, "role", "author", "sender", "type")
	if v := first(obj(m["author"]), "role"); v != "" {
		role = v
	}
	switch strings.ToLower(role) {
	case "user", "human", "user_input", "user_message", "request", "用户":
		role = "user"
	case "assistant", "model", "gemini", "ai", "agent_message", "planner_response", "response", "助手":
		role = "assistant"
	default:
		return Message{}
	}
	t := ""
	for _, key := range []string{"content", "parts", "fragments", "text", "message", "response", "input"} {
		if t = messageText(m[key]); t != "" {
			break
		}
	}
	if role == "user" {
		t = unwrapUserRequest(t)
		for _, prefix := range []string{"<environment_context>", "<permissions instructions>", "<user_instructions>", "# AGENTS.md instructions", "<turn_aborted>", "<skills_instructions>", "<app-context>", "<current_time_reminder>"} {
			if strings.HasPrefix(strings.TrimSpace(t), prefix) {
				return Message{}
			}
		}
	}
	at, _ := parseTime(first(m, "timestamp", "inserted_at", "create_time", "created_at", "createdAt", "createTime", "time", "at"))
	return Message{Role: role, Text: trimContent(t, kind), At: at}
}
func (b *batch) conversation(name, source, key, title, at, updated string, msgs []Message) error {
	if len(msgs) == 0 {
		b.result.Empty++
		return nil
	}
	if title == "" {
		title = strings.TrimSpace(strings.Split(msgs[0].Text, "\n")[0])
	}
	if title == "" {
		title = path.Base(name)
	}
	occurred, _ := parseTime(at)
	modified, revision := parseTime(updated)
	for _, msg := range msgs {
		_, ts := parseTime(msg.At)
		revision = max(ts, revision)
	}
	unkeyed := key == ""
	if key == "" {
		v, _ := json.Marshal(msgs)
		key = digest(string(v))
	}
	m := Memory{Meta: Meta{ID: "x_" + digest(source + "\x00" + key)[:32], Source: source, Title: excerpt(title, 230), File: excerpt(path.Base(name), 180), Project: b.project, Kind: b.kind, At: occurred, UpdatedAt: modified}, Messages: msgs, revision: revision}
	if unkeyed {
		b.documentIdentity(&m, name)
	}
	if b.originURL != "" {
		m.URL = b.originURL
	}
	m.selectTurns()
	return b.save(&m)
}

func branch(messages []any, leaf string) ([]any, error) {
	ids := map[string]object{}
	var last int64 = -1
	for _, item := range messages {
		m := obj(item)
		id := first(m, "id")
		if id == "" || ids[id] != nil {
			return nil, errors.New("分支消息 ID 缺失或重复")
		}
		ids[id] = m
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > last {
			last = n
		}
	}
	if leaf == "" && last >= 0 {
		leaf = strconv.FormatInt(last, 10)
	}
	if leaf == "" {
		return nil, errors.New("无法确定当前分支")
	}
	var chain []any
	for leaf != "" {
		m := ids[leaf]
		if m == nil {
			return nil, errors.New("分支父节点缺失或循环")
		}
		delete(ids, leaf)
		chain = append(chain, m)
		leaf = first(m, "parent_id", "parent")
	}
	slices.Reverse(chain)
	return chain, nil
}

func (b *batch) jsonItem(data json.RawMessage, name, hint string) error {
	var o object
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&o); err != nil || o == nil {
		return errors.New("对话 JSON 结构不可识别")
	}
	if o["notes"] != nil || o["sources"] != nil || o["documents"] != nil {
		if hint == "NotebookLM" || o["notebookId"] != nil || o["notebook_id"] != nil {
			return b.notebook(name, o)
		}
	}
	if hint == "NotebookLM" && o["messages"] == nil && o["mapping"] == nil && o["verbloreCapture"] == nil && o["ownmemCapture"] == nil && o["supersleepCapture"] == nil {
		section := "notes"
		if strings.Contains(strings.ToLower(name), "source") || o["sourceId"] != nil || o["source_id"] != nil {
			section = "sources"
		}
		return b.notebook(name, object{"notebookId": first(o, "notebook_id", "notebookId"), section: []any{o}})
	}
	if o["verbloreCapture"] != nil || o["ownmemCapture"] != nil || o["supersleepCapture"] != nil {
		return b.mobile(o, name)
	}
	if mapping := obj(o["mapping"]); mapping != nil {
		ds := hint == "DeepSeek"
		for _, node := range mapping {
			m := obj(obj(node)["message"])
			if m["fragments"] != nil || obj(m["content"])["fragments"] != nil {
				ds = true
				break
			}
		}
		if !ds {
			var c exportedChat
			if err := json.Unmarshal(data, &c); err != nil {
				return errors.New("ChatGPT 会话结构不完整")
			}
			m, err := c.memory(b.project, b.kind)
			if err != nil {
				return err
			}
			if len(m.Messages) == 0 {
				b.result.Empty++
				return nil
			}
			return b.save(&m)
		}
		leaf := first(o, "current_node", "current_message_id")
		if leaf == "" {
			parents := map[string]bool{}
			for _, item := range mapping {
				parents[first(obj(item), "parent")] = true
			}
			for id := range mapping {
				if !parents[id] {
					if leaf != "" {
						return errors.New("DeepSeek 多分支缺少当前节点")
					}
					leaf = id
				}
			}
		}
		var chain []any
		seen := map[string]bool{}
		for leaf != "" {
			n := obj(mapping[leaf])
			if n == nil || seen[leaf] {
				return errors.New("DeepSeek 分支结构异常")
			}
			seen[leaf] = true
			if m := obj(n["message"]); m != nil {
				chain = append(chain, m)
			}
			leaf = first(n, "parent")
		}
		slices.Reverse(chain)
		o["messages"] = chain
		hint = "DeepSeek"
	}
	if o["header"] != nil || o["products"] != nil {
		if !geminiActivity(o) {
			b.result.Empty++
			return nil
		}
		return b.activityJSON(o, name)
	}
	if chats := list(o["conversations"]); chats != nil {
		for _, chat := range chats {
			raw, err := json.Marshal(chat)
			if err != nil {
				return err
			}
			if err = b.jsonItem(raw, name, hint); err != nil {
				return err
			}
		}
		return nil
	}
	records := list(o["messages"])
	if records == nil {
		records = list(o["turns"])
	}
	if records == nil && o["steps"] != nil {
		records = list(o["steps"])
		if hint == "" {
			hint = "Antigravity"
		}
	}
	if records == nil {
		return errors.New("未识别到对话，请检查文件类型或选择正确的来源")
	}
	if len(records) > 0 {
		h := obj(records[0])
		if h["fragments"] != nil || o["current_message_id"] != nil {
			hint = "DeepSeek"
		}
		if hint == "DeepSeek" && o["mapping"] == nil {
			if _, ok := h["parent_id"]; ok {
				chain, err := branch(records, first(o, "current_message_id"))
				if err != nil {
					return err
				}
				records = chain
			}
		}
	}
	if hint == "" {
		hint = sourceByName(first(o, "source", "provider", "model"))
		if hint == "" && o["sessionId"] != nil && o["projectHash"] != nil {
			hint = "Gemini"
		}
		if hint == "" {
			for _, v := range records {
				if first(obj(v), "type", "role") == "gemini" {
					hint = "Gemini"
					break
				}
			}
		}
	}
	if hint == "" {
		return errors.New("无法确定来源，请手动选择来源后重试")
	}
	var msgs []Message
	for _, record := range records {
		m := obj(record)
		if m == nil {
			continue
		}
		if hint == "Antigravity" {
			ts := first(m, "timestamp", "created_at", "createdAt", "createTime", "time", "at")
			if ts == "" {
				ts = first(obj(m["metadata"]), "createdAt", "createTime", "timestamp")
			}
			if step := obj(m["userInput"]); step != nil {
				m = object{"role": "user", "content": step["items"], "text": step["text"], "timestamp": ts, "createdAt": first(step, "createdAt", "createTime", "timestamp")}
			}
			if step := obj(m["plannerResponse"]); step != nil {
				m = object{"role": "assistant", "text": step["response"], "timestamp": ts, "createdAt": first(step, "createdAt", "createTime", "timestamp")}
			}
		}
		msg := visibleMessage(m, b.kind)
		if msg.Text != "" {
			msgs = append(msgs, msg)
		}
	}
	return b.conversation(name, hint, first(o, "id", "conversation_id", "sessionId", "session_id", "trajectoryId"), first(o, "title", "name", "summary"), first(o, "inserted_at", "created_at", "createdAt", "create_time", "createTime", "startTime", "start_time", "occurred_at"), first(o, "updated_at", "updatedAt", "update_time", "updateTime", "lastUpdated"), msgs)
}

func (b *batch) parseJSON(r io.Reader, name, hint string) error {
	br := bufio.NewReader(r)
	if h, _ := br.Peek(3); bytes.Equal(h, []byte{0xef, 0xbb, 0xbf}) {
		br.Discard(3)
	}
	for {
		ch, err := br.ReadByte()
		if err != nil {
			return errors.New("空 JSON 文件")
		}
		if !strings.ContainsRune(" \r\n\t", rune(ch)) {
			br.UnreadByte()
			break
		}
	}
	d := json.NewDecoder(br)
	head, _ := br.Peek(1)
	if len(head) == 1 && head[0] == '[' {
		if _, err := d.Token(); err != nil {
			return err
		}
		count := 0
		for d.More() {
			if err := b.ctx.Err(); err != nil {
				return err
			}
			count++
			var data json.RawMessage
			if err := d.Decode(&data); err != nil {
				return errors.New("文件不是完整的对话数组")
			}
			if err := b.jsonItem(data, name, hint); err != nil {
				return fmt.Errorf("第 %d 条 · %w", count, err)
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') || count == 0 {
			return errors.New("对话数组为空或不完整")
		}
	} else {
		var data json.RawMessage
		if err := d.Decode(&data); err != nil {
			return errors.New("无效的对话 JSON")
		}
		if err := b.jsonItem(data, name, hint); err != nil {
			return err
		}
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return errors.New("文件含多条独立记录时，请使用 JSONL 扩展名")
	}
	return nil
}

func (b *batch) parseLog(r io.Reader, name, hint string) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	var direct, events []Message
	var key, title, at, updated string
	var agFilter antigravityTurnFilter
	for scanner.Scan() {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var row object
		if json.Unmarshal(scanner.Bytes(), &row) != nil {
			return errors.New("JSONL 中存在未完整写入的记录")
		}
		typ := first(row, "type")
		payload := obj(row["payload"])
		if typ == "session_meta" {
			if key != "" && key != first(payload, "id") {
				return errors.New("一个 JSONL 文件只能包含一个会话")
			}
			hint = "Codex"
			key = first(payload, "id")
			at = first(payload, "timestamp", "created_at")
			if at == "" {
				at = first(row, "timestamp")
			}
			title = first(payload, "title")
			continue
		}
		if typ == "response_item" || typ == "event_msg" {
			hint = "Codex"
			inner := first(payload, "type")
			if inner != "message" && inner != "user_message" && inner != "agent_message" {
				continue
			}
			payload["timestamp"] = row["timestamp"]
			if first(payload, "phase") == "commentary" {
				continue
			}
			msg := visibleMessage(payload, b.kind)
			// Match the Stop hook for Codex's structured user replies, without
			// applying automatic-capture filters to ordinary manual imports.
			if msg.Role == "user" && strings.HasPrefix(msg.Text, codexReplyPrefix) {
				msg = cleanTurn(msg)
			}
			if msg.Text != "" {
				if typ == "event_msg" {
					events = append(events, msg)
				} else {
					direct = append(direct, msg)
				}
			}
			continue
		}
		if hint == "Codex" {
			continue
		}
		if sid := first(row, "sessionId", "session_id"); sid != "" {
			if key != "" && sid != key {
				return errors.New("一个 JSONL 文件只能包含一个会话")
			}
			key = sid
		}
		if typ == "session" || typ == "session_metadata" {
			at = first(row, "timestamp", "startTime")
			continue
		}
		if m := obj(row["message"]); m != nil {
			if first(m, "timestamp", "created_at", "createdAt", "time", "at") == "" {
				m["timestamp"] = first(row, "timestamp", "created_at", "createdAt", "time", "at")
			}
			row = m
		}
		if hint == "" && (typ == "USER_INPUT" || typ == "PLANNER_RESPONSE") {
			hint = "Antigravity"
		}
		if (hint == "" || hint == "Antigravity") && (typ == "USER_INPUT" || typ == "PLANNER_RESPONSE" || typ == "GENERIC" || typ == "SYSTEM_MESSAGE") {
			if agFilter.observe(row) {
				continue
			}
		}
		if hint == "" && typ == "gemini" {
			hint = "Gemini"
		}
		msg := visibleMessage(row, b.kind)
		if msg.Text != "" {
			direct = append(direct, msg)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if hint == "" {
		return errors.New("请选择 JSONL 记录所属的平台")
	}
	if len(events) > 0 {
		// Codex emits both event_msg and response_item for the same turn.
		if len(direct) == 0 || hasBothRoles(events) || !hasBothRoles(direct) && len(events) >= len(direct) {
			direct = events
		}
	}
	if len(direct) == 0 {
		return errors.New("没有可导入的用户或助手消息")
	}
	return b.conversation(name, hint, key, title, at, updated, direct)
}
func hasBothRoles(msgs []Message) bool {
	u, a := false, false
	for _, m := range msgs {
		u = u || m.Role == "user"
		a = a || m.Role == "assistant"
	}
	return u && a
}
