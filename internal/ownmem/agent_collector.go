package ownmem

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var privatePattern = regexp.MustCompile(`(?im)(?:^[ \t]*(?:password|passwd|密码|密钥|验证码|access[_-]?token)[ \t]+\S+|-----BEGIN [^-\r\n]*PRIVATE KEY-----|(?:api[_-]?key|auth(?:orization)?|password|passwd|secret|access[_-]?token|refresh[_-]?token|cookie|密码|验证码|密钥)["']?\s*[:=：]\s*\S+|\bBearer\s+\S+|\bsk-[a-z0-9_-]{15,}|\b(?:AKIA|ASIA)[0-9A-Z]{16})`)

func privateText(t string) bool { return privatePattern.MatchString(t) }

const codexReplyPrefix = "<send_user_message_question_reply>"

func isAntigravityTranscriptName(name string) bool {
	return strings.EqualFold(name, "transcript.jsonl") || strings.EqualFold(name, "transcript_full.jsonl")
}

func unwrapUserRequest(t string) string {
	trimmed := strings.TrimSpace(t)
	if rest, ok := strings.CutPrefix(trimmed, "<USER_REQUEST>"); ok {
		if inner, _, found := strings.Cut(rest, "</USER_REQUEST>"); found {
			return strings.TrimSpace(inner)
		}
	}
	return trimmed
}

func cleanTurn(m Message) Message {
	t := strings.TrimSpace(m.Text)
	if strings.Contains(t, "<ownmem-evidence>") || strings.Contains(t, "<supersleep-evidence>") || strings.HasPrefix(t, "<turn_aborted>") || strings.HasPrefix(t, "<system-") || strings.HasPrefix(t, "<user_instructions>") {
		return Message{}
	}
	if m.Role == "user" {
		t = unwrapUserRequest(t)
		if strings.HasPrefix(t, "# Files mentioned by the user:") || strings.HasPrefix(t, "# Files pasted by the user:") {
			_, t, _ = strings.Cut(t, "## My request:")
		}
		if strings.HasPrefix(t, codexReplyPrefix) {
			var answers []struct {
				Answer string `json:"answer"`
			}
			_, raw, _ := strings.Cut(t, ">")
			raw, _, _ = strings.Cut(raw, "</send_user_message_question_reply>")
			if json.Unmarshal([]byte(strings.TrimSpace(raw)), &answers) != nil {
				return Message{}
			}
			var texts []string
			for _, x := range answers {
				if x.Answer != "" {
					texts = append(texts, x.Answer)
				}
			}
			t = strings.Join(texts, "\n")
		}
	}
	if privateText(t) {
		return Message{}
	}
	m.Text = strings.TrimSpace(t)
	return m
}
func validateFile(event SpoolEvent, home string) (string, error) {
	if !safeSession.MatchString(event.Session) {
		return "", errors.New("会话标识无效")
	}
	file := event.File
	if strings.HasPrefix(file, "~/") {
		file = filepath.Join(home, file[2:])
	}
	if !filepath.IsAbs(file) {
		return "", errors.New("需使用绝对路径")
	}
	real, e := filepath.EvalSymlinks(file)
	if e != nil || real != filepath.Clean(file) {
		return "", errors.New("无法核对会话路径")
	}
	allowed := false
	switch event.Client {
	case "Codex":
		parent := filepath.Join(home, ".codex", "sessions")
		name := filepath.Base(real)
		allowed = under(parent, real) && strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, "-"+event.Session+".jsonl")
	case "Antigravity":
		for _, app := range []string{"antigravity", "antigravity-ide", "antigravity-cli"} {
			for _, name := range []string{"transcript.jsonl", "transcript_full.jsonl"} {
				allowed = allowed || real == filepath.Join(home, ".gemini", app, "brain", event.Session, ".system_generated", "logs", name)
			}
		}
	}
	if !allowed {
		return "", errors.New("会话路径与平台或 ID 不符")
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256<<20 {
		return "", errors.New("会话文件不可用或超过 256 MB")
	}
	return real, nil
}

func scanConversation(ctx context.Context, event SpoolEvent, file string, started, sessionRoot *string) ([]Message, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64<<10), 32<<20)
	var direct, events []Message
	matched := false
	for scan.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		raw := scan.Bytes()
		if len(raw) == 0 {
			continue
		}
		if event.Client == "Codex" {
			var head struct {
				Type      string          `json:"type"`
				Payload   json.RawMessage `json:"payload"`
				Timestamp string          `json:"timestamp"`
			}
			if json.Unmarshal(raw, &head) != nil {
				return nil, errors.New("会话写入未完成")
			}
			if head.Type != "session_meta" && head.Type != "response_item" && head.Type != "event_msg" {
				continue
			}
			var payload object
			if json.Unmarshal(head.Payload, &payload) != nil {
				continue
			}
			typ := first(payload, "type")
			if head.Type == "session_meta" {
				cwd, e := filepath.EvalSymlinks(first(payload, "cwd"))
				if first(payload, "id") != event.Session || (event.Root != "" && (e != nil || !under(event.Root, cwd))) {
					return nil, errors.New("会话与绑定工作区不符")
				}
				*started, _ = parseTime(first(payload, "timestamp", "created_at"))
				if *started == "" {
					*started, _ = parseTime(head.Timestamp)
				}
				*sessionRoot = cwd
				matched = true
				continue
			}
			if typ != "message" && typ != "user_message" && typ != "agent_message" {
				continue
			}
			if first(payload, "phase") == "commentary" {
				continue
			}
			payload["timestamp"] = head.Timestamp
			msg := cleanTurn(visibleMessage(payload, "开发"))
			if msg.Text == "" {
				continue
			}
			if head.Type == "event_msg" {
				events = append(events, msg)
			} else {
				direct = append(direct, msg)
			}
		} else {
			var row object
			if json.Unmarshal(raw, &row) != nil {
				return nil, errors.New("会话写入未完成")
			}
			if id := first(row, "conversationId", "conversation_id"); id != "" && id != event.Session {
				return nil, errors.New("会话标识冲突")
			}
			if typ := first(row, "type"); typ != "USER_INPUT" && typ != "PLANNER_RESPONSE" {
				continue
			}
			if row["content"] == nil && row["text"] == nil {
				continue
			}
			msg := cleanTurn(visibleMessage(row, "开发"))
			if msg.Text != "" {
				direct = append(direct, msg)
			}
		}
	}
	if err = scan.Err(); err != nil {
		return nil, err
	}
	if event.Client == "Codex" && !matched {
		return nil, errors.New("无法核对 Codex 工作区")
	}
	if len(events) > 0 && (len(direct) == 0 || hasBothRoles(events) && len(events) >= len(direct)) {
		direct = events
	}
	if len(direct) == 0 {
		return nil, errors.New("没有可归档的自然语言消息")
	}
	return direct, nil
}

func (s *Store) collect(ctx context.Context, w Binding, ev SpoolEvent, home string) (Change, error) {
	return s.collectEvent(ctx, w, ev, home, false)
}

func (s *Store) collectEvent(ctx context.Context, w Binding, ev SpoolEvent, home string, create bool) (Change, error) {
	var changes Change
	if ev.Root != w.Root || !w.Capture {
		return changes, errors.New("未授权的工作区")
	}
	path, err := validateFile(ev, home)
	if err != nil {
		return changes, err
	}
	var started, sessionRoot string
	msgs, err := scanConversation(ctx, ev, path, &started, &sessionRoot)
	if err != nil {
		return changes, err
	}
	if create && w.Root == "" && sessionRoot != "" {
		resolved, exists := s.writeBinding(sessionRoot)
		if !resolved.Capture {
			changes.Skipped++
			return changes, nil
		}
		w, create = resolved, !exists
	}
	title := excerpt(strings.Split(msgs[0].Text, "\n")[0], 100)
	if w.Root == "" && w.Project == defaultProject {
		if inferred := s.inferProject(ctx, title, msgs, true); inferred != "" {
			w.Project = inferred
		}
	}
	plans := sessionPlans(ev, path, w.Project)
	id := "x_" + digest(ev.Client + "\x00" + ev.Session)[:32]
	m := Memory{Meta: Meta{ID: id, Title: title, Source: ev.Client, Channel: "hook", Writer: ev.Client, Project: w.Project, Kind: "开发", At: started, File: filepath.Base(path)}, Messages: msgs}
	m.selectTurns()
	if ev.Client == "Antigravity" {
		m.File = ev.Session + "/" + filepath.Base(path)
	}
	for _, msg := range msgs {
		_, ts := parseTime(msg.At)
		m.revision = max(m.revision, ts)
	}
	if m.revision == 0 {
		if stat, e := os.Stat(path); e == nil {
			m.revision = float64(stat.ModTime().UnixMicro()) / 1e6
		}
	}
	err = s.transact(func(tx *sql.Tx) error {
		// A pending Stop can finish parsing after the user has disabled or deleted a project.
		var blocked bool
		if e := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM removed WHERE id=?)", id).Scan(&blocked); e != nil {
			return e
		}
		if blocked {
			changes.Removed++
			return nil
		}
		if create && w.Root != "" {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO bindings(root,project,recall,capture,extract) VALUES(?,?,1,1,1)", w.Root, w.Project); err != nil {
				return err
			}
		}
		if w.Root != "" || !create {
			var active bool
			err := tx.QueryRowContext(ctx, "SELECT capture,extract FROM bindings WHERE root=? AND project=?", w.Root, w.Project).Scan(&active, &w.Extract)
			if errors.Is(err, sql.ErrNoRows) || err == nil && !active {
				changes.Skipped++
				return nil
			}
			if err != nil {
				return err
			}
		}
		for i := range plans {
			if err := saveMemory(tx, &plans[i], &changes); err != nil {
				return err
			}
		}
		planChanges := changes.Added + changes.Updated
		var oldRev float64
		var oldTitle, oldProject, oldKind string
		var oldBody []byte
		err := tx.QueryRowContext(ctx, "SELECT revision,title,project,kind,body FROM memories WHERE id=?", id).Scan(&oldRev, &oldTitle, &oldProject, &oldKind, &oldBody)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if w.Root == "" && oldKind == "开发" {
				m.Project = oldProject
			} else if oldProject != w.Project || oldKind != "开发" {
				return errors.New("已有会话的项目或场景不同，跳过覆盖")
			}
			if oldRev >= m.revision {
				changes.Skipped++
				return nil
			}
			m.Title = oldTitle
			// Keep earlier curated turns and their deep links stable. Append only new
			// messages on a matching timeline; never import past the wrong session.
			var old []Message
			if err = json.Unmarshal(oldBody, &old); err != nil {
				return err
			}
			var fresh []Message
			for _, msg := range m.Messages {
				_, ts := parseTime(msg.At)
				if ts > oldRev {
					fresh = append(fresh, msg)
				}
			}
			if len(fresh) == 0 && len(m.Messages) > 0 && m.Messages[0].At == "" {
				if len(m.Messages) < len(old) || anchorOf(m.Messages[:len(old)]) != anchorOf(old) {
					return errors.New("会话前缀不同，未覆盖已有记录")
				}
				fresh = m.Messages[len(old):]
			}
			if len(fresh) == 0 {
				changes.Skipped++
				return nil
			}
			m.Messages = append(old, fresh...)
		}
		if err = saveMemory(tx, &m, &changes); err != nil {
			return err
		}
		if changes.Added+changes.Updated == planChanges {
			return nil
		}
		changes.ID = m.ID
		if _, err = tx.Exec(`INSERT OR REPLACE INTO sync_sources VALUES(?,?,?,?,?)`, m.ID, w.Root, ev.Session, ev.Client, len(m.Messages)); err != nil {
			return err
		}
		if err = deriveRules(tx, m); err != nil {
			return err
		}
		if w.Extract {
			return queueKnowledge(tx, m.ID)
		}
		return nil
	})
	return changes, err
}

func (s *Store) drainWorkspace(ctx context.Context, w Binding, home string) {
	s.drainQueue(ctx, spoolDir(w.Root), w, home)
}

func (s *Store) drainQueue(ctx context.Context, dir string, bound Binding, home string) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, f := range entries {
		if ctx.Err() != nil {
			return
		}
		if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, f.Name())
		info, e := f.Info()
		if e != nil || info.Size() > 8192 {
			continue
		}
		if time.Since(info.ModTime()) < time.Second {
			continue
		}
		raw, e := os.ReadFile(p)
		if e != nil {
			continue
		}
		var ev SpoolEvent
		if json.Unmarshal(raw, &ev) != nil || f.Name() != digest(ev.Client+"/"+ev.Session)+".json" || bound.Root != "" && ev.Root != bound.Root {
			continue
		}
		w, create := bound, false
		if bound.Root == "" {
			var exists bool
			w, exists = s.writeBinding(ev.Root)
			create = !exists
			ev.Root = w.Root
		}
		if w.Capture {
			result, err := s.collectEvent(ctx, w, ev, home, create)
			if err != nil {
				reason := excerpt(strings.TrimSpace(err.Error()), 120)
				if reason == "" {
					reason = "会话仍在写入或路径未通过核验"
				}
				s.reportSync(w.Root, ev.Client+" · "+reason)
				if time.Since(info.ModTime()) < time.Minute {
					continue
				}
				log.Printf("Ownmem auto-capture dropped (%s %s file=%s): %v", ev.Client, ev.Session, filepath.Base(ev.File), err)
			} else {
				s.reportSync(w.Root, fmt.Sprintf("%s · 新增 %d · 更新 %d · 跳过 %d", ev.Client, result.Added, result.Updated, result.Removed+result.Skipped))
			}
		}
		if current, e := os.Lstat(p); e == nil && os.SameFile(info, current) {
			os.Remove(p)
		}
	}
}
func (s *Store) automationLoop(ctx context.Context) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		s.drainQueue(ctx, filepath.Join(s.cfg.dir, "pending-stops"), Binding{}, home)
		ws, _ := s.bindings()
		for _, w := range ws {
			s.drainWorkspace(ctx, w, home)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Only inspect named planning artifacts beside a verified transcript. Never
// walk the project tree. File mtime orders versions and is not a creation date.
func sessionPlans(event SpoolEvent, transcript, project string) []Memory {
	if event.Client != "Antigravity" {
		return nil
	}
	dir := filepath.Dir(filepath.Dir(filepath.Dir(transcript)))
	if filepath.Base(dir) != event.Session {
		return nil
	}
	var plans []Memory
	for _, name := range []string{"implementation_plan.md", "design.md", "walkthrough.md"} {
		filename := filepath.Join(dir, name)
		info, err := os.Lstat(filename)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			continue
		}
		f, err := os.Open(filename)
		if err != nil {
			continue
		}
		opened, e := f.Stat()
		if e != nil || !os.SameFile(info, opened) {
			f.Close()
			continue
		}
		b, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
		f.Close()
		if e != nil || int64(len(b)) != info.Size() {
			continue
		}
		text := trimContent(string(b), "开发")
		if text == "" || !validateText(text) || privateText(text) || strings.Contains(text, "<ownmem-evidence>") || strings.Contains(text, "<supersleep-evidence>") {
			continue
		}
		title := strings.TrimSpace(strings.TrimLeft(strings.SplitN(text, "\n", 2)[0], "#"))
		if title == "" {
			title = name
		}
		ref := event.Session + "/" + name
		plans = append(plans, Memory{
			Meta: Meta{ID: "x_" + digest(event.Client + "\x00" + project + "\x00file:" + ref)[:32], Title: excerpt(title, 160), File: ref,
				Source: event.Client, Project: project, Kind: "开发", Channel: "hook", Writer: event.Client},
			Messages: []Message{{Role: "excerpt", Text: text}}, revision: float64(info.ModTime().UnixMicro()) / 1e6})
	}
	return plans
}
