package verblore

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	privatePattern     = regexp.MustCompile(`(?im)(?:^[ \t]*(?:password|passwd|密码|密钥|验证码|access[_-]?token)[ \t]+\S+|-----BEGIN [^-\r\n]*PRIVATE KEY-----|(?:api[_-]?key|auth(?:orization)?|password|passwd|secret|access[_-]?token|refresh[_-]?token|cookie|密码|验证码|密钥)["']?\s*[:=：]\s*\S+|\bBearer\s+\S+|\bsk-[a-z0-9_-]{15,}|\b(?:AKIA|ASIA)[0-9A-Z]{16})`)
	agBgTaskPattern    = regexp.MustCompile(`Tool is running as a background task with task id:\s*(\S+)`)
	agSubagentPattern  = regexp.MustCompile(`"conversationId"\s*:\s*"([^"]+)"`)
	agMsgSentPattern   = regexp.MustCompile(`Message sent to "([^"]+)"`)
	agTaskStatePattern = regexp.MustCompile(`Task:\s*(\S+)\s*\r?\nStatus:\s*([A-Z_]+)`)
	agSysSenderPattern = regexp.MustCompile(`sender=(\S+)`)
)

func privateText(t string) bool { return privatePattern.MatchString(t) }

const codexReplyPrefix = "<send_user_message_question_reply>"

type antigravityTurnFilter struct {
	activeTasks   map[string]bool
	pendingAsync  bool
	daemonIndices map[int]bool
	genericIdx    int
}

func isUserFacingAntigravityTools(tcs []any) bool {
	if len(tcs) == 0 {
		return true
	}
	for _, item := range tcs {
		name := first(obj(item), "name", "tool_name", "toolName")
		if name != "ask_question" && name != "update_steps" {
			return false
		}
	}
	return true
}

func isAntigravityDaemonCall(item any) bool {
	tc := obj(item)
	if tc == nil {
		return false
	}
	name := first(tc, "name", "tool_name", "toolName")
	if name != "run_command" && name != "schedule" {
		return false
	}
	for _, key := range []string{"args", "arguments"} {
		raw, ok := tc[key]
		if !ok || raw == nil {
			continue
		}
		if m := obj(raw); m != nil {
			if m["IsDaemon"] == true || m["isDaemon"] == true || m["is_daemon"] == true {
				return true
			}
		}
		if s := str(raw); s != "" {
			var parsed object
			if json.Unmarshal([]byte(s), &parsed) == nil {
				if parsed["IsDaemon"] == true || parsed["isDaemon"] == true || parsed["is_daemon"] == true {
					return true
				}
			}
			compact := strings.ReplaceAll(s, " ", "")
			if strings.Contains(compact, `"IsDaemon":true`) || strings.Contains(compact, `"isDaemon":true`) {
				return true
			}
		}
	}
	return false
}

func isSubstantiveAntigravityReply(text string) bool {
	if utf8.RuneCountInString(text) > 500 {
		return true
	}
	return strings.HasPrefix(text, "## ") || strings.HasPrefix(text, "### ") ||
		strings.Contains(text, "\n## ") || strings.Contains(text, "\n### ")
}

func antigravityRowText(row object) string {
	for _, key := range []string{"content", "text"} {
		if s := strings.TrimSpace(messageText(row[key])); s != "" {
			return s
		}
	}
	return ""
}

// observe tracks Antigravity turn state across USER_INPUT, SYSTEM_MESSAGE,
// GENERIC tool outputs, and PLANNER_RESPONSE rows. It returns true when a row
// is non-conversational or an intermediate progress/commentary update that
// should not be captured into memory.
func (f *antigravityTurnFilter) observe(row object) bool {
	typ := first(row, "type")
	switch typ {
	case "USER_INPUT":
		f.activeTasks = nil
		f.pendingAsync = false
		f.daemonIndices = nil
		f.genericIdx = 0
		return false
	case "SYSTEM_MESSAGE":
		c := antigravityRowText(row)
		if strings.Contains(c, "Background command is still running") || strings.Contains(c, "is still running after") {
			f.pendingAsync = true
		} else {
			if m := agSysSenderPattern.FindStringSubmatch(c); len(m) == 2 && f.activeTasks != nil {
				delete(f.activeTasks, m[1])
			}
			f.pendingAsync = false
		}
		f.daemonIndices = nil
		f.genericIdx = 0
		return true
	case "GENERIC":
		c := antigravityRowText(row)
		isDaemon := f.daemonIndices[f.genericIdx]
		f.genericIdx++
		if strings.Contains(c, "Successfully killed") {
			f.activeTasks = nil
			f.pendingAsync = false
			return true
		}
		if m := agBgTaskPattern.FindStringSubmatch(c); len(m) == 2 {
			if !isDaemon {
				if f.activeTasks == nil {
					f.activeTasks = map[string]bool{}
				}
				f.activeTasks[m[1]] = true
				f.pendingAsync = true
			}
			return true
		}
		if strings.Contains(c, "Tool is running as a background task") {
			if !isDaemon {
				f.pendingAsync = true
			}
			return true
		}
		if strings.Contains(c, "Created the following subagent:") {
			if m := agSubagentPattern.FindStringSubmatch(c); len(m) == 2 {
				if f.activeTasks == nil {
					f.activeTasks = map[string]bool{}
				}
				f.activeTasks[m[1]] = true
			}
			f.pendingAsync = true
			return true
		}
		if m := agMsgSentPattern.FindStringSubmatch(c); len(m) == 2 {
			if f.activeTasks == nil {
				f.activeTasks = map[string]bool{}
			}
			f.activeTasks[m[1]] = true
			f.pendingAsync = true
			return true
		}
		if m := agTaskStatePattern.FindStringSubmatch(c); len(m) == 3 {
			switch m[2] {
			case "RUNNING":
				if f.activeTasks == nil {
					f.activeTasks = map[string]bool{}
				}
				f.activeTasks[m[1]] = true
				f.pendingAsync = true
			case "DONE", "FAILED", "KILLED", "CANCELLED", "EXITED":
				if f.activeTasks != nil {
					delete(f.activeTasks, m[1])
				}
			}
		}
		return true
	case "PLANNER_RESPONSE":
		tcs := list(row["tool_calls"])
		if len(tcs) == 0 {
			tcs = list(row["toolCalls"])
		}
		wasPending := f.pendingAsync || len(f.activeTasks) > 0
		f.pendingAsync = false
		f.daemonIndices = nil
		f.genericIdx = 0
		if len(tcs) > 0 {
			for idx, item := range tcs {
				if isAntigravityDaemonCall(item) {
					if f.daemonIndices == nil {
						f.daemonIndices = map[int]bool{}
					}
					f.daemonIndices[idx] = true
				}
			}
		}
		text := antigravityRowText(row)
		if text == "" {
			return true
		}
		if len(tcs) > 0 && !isUserFacingAntigravityTools(tcs) {
			return true
		}
		if wasPending && !isSubstantiveAntigravityReply(text) {
			return true
		}
		return false
	default:
		return true
	}
}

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
	if strings.Contains(t, "<verblore-evidence>") || strings.Contains(t, "<ownmem-evidence>") || strings.Contains(t, "<supersleep-evidence>") || strings.HasPrefix(t, "<turn_aborted>") || strings.HasPrefix(t, "<system-") || strings.HasPrefix(t, "<user_instructions>") {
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
	if e != nil || !sameLocalPath(real, file) {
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
				allowed = allowed || sameLocalPath(real, filepath.Join(home, ".gemini", app, "brain", event.Session, ".system_generated", "logs", name))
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
	var agFilter antigravityTurnFilter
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
			if agFilter.observe(row) {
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
	if isWorkerTranscript(direct) {
		return nil, errors.New("内部整理任务，没有可归档的对话")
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
	refRoot := w.Root
	if refRoot == "" {
		refRoot = sessionRoot
	}
	refFiles, _ := collectReferencedFiles(msgs, ev.Client, ev.Session, path, refRoot, home)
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
				fc, ferr := saveMemoryFilesTx(tx, id, refFiles)
				if ferr != nil {
					return ferr
				}
				if fc > 0 {
					if _, ferr = tx.ExecContext(ctx, "UPDATE memories SET saved=? WHERE id=?", stamp(), id); ferr != nil {
						return ferr
					}
					changes.Updated++
					changes.ID = id
					return nil
				}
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
				fc, ferr := saveMemoryFilesTx(tx, id, refFiles)
				if ferr != nil {
					return ferr
				}
				if fc > 0 {
					if _, ferr = tx.ExecContext(ctx, "UPDATE memories SET saved=? WHERE id=?", stamp(), id); ferr != nil {
						return ferr
					}
					changes.Updated++
					changes.ID = id
					return nil
				}
				changes.Skipped++
				return nil
			}
			m.Messages = append(old, fresh...)
		}
		if err = saveMemory(tx, &m, &changes); err != nil {
			return err
		}
		if fc, ferr := saveMemoryFilesTx(tx, m.ID, refFiles); ferr != nil {
			return ferr
		} else if fc > 0 && changes.Added+changes.Updated == planChanges {
			if _, ferr = tx.ExecContext(ctx, "UPDATE memories SET saved=? WHERE id=?", stamp(), m.ID); ferr != nil {
				return ferr
			}
			changes.Updated++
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
			return queueKnowledgeDelayed(tx, m.ID, syncDebounceForMemory(m, time.Now().UTC()))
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
				log.Printf("Verblore auto-capture dropped (%s %s file=%s): %v", ev.Client, ev.Session, filepath.Base(ev.File), err)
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
	for _, name := range []string{"task.md", "implementation_plan.md", "design.md", "walkthrough.md"} {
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
		if text == "" || !validateText(text) || privateText(text) || strings.Contains(text, "<verblore-evidence>") || strings.Contains(text, "<ownmem-evidence>") || strings.Contains(text, "<supersleep-evidence>") {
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

var (
	mdLocalLinkPattern  = regexp.MustCompile(`(!?)\[[^\]]*\]\((<?)([^)\r\n]+?)(>?)\)`)
	bareFileURIPattern  = regexp.MustCompile(`file:///[^\s<>)"'\]，。、；：！？]+`)
	blockedDirSegments  = map[string]bool{".ssh": true, ".aws": true, ".gnupg": true, ".kube": true, ".docker": true, ".git": true, "keychains": true, ".local": true, "node_modules": true, ".venv": true, "venv": true, ".system_generated": true, "browser_sandbox": true}
	blockedFileNames    = map[string]bool{".env": true, "settings.json": true, "auth.json": true, "tokens.json": true, "credentials": true, "credentials.json": true, "secrets.json": true, "secrets.yaml": true, "secrets.yml": true, ".netrc": true, ".npmrc": true, ".pypirc": true}
	blockedFileExts     = map[string]bool{".pem": true, ".key": true, ".p12": true, ".pfx": true, ".jks": true, ".kdbx": true, ".db": true, ".sqlite": true, ".sqlite3": true, ".wal": true, ".shm": true, ".env": true}
	antigravityAppNames = []string{"antigravity", "antigravity-ide", "antigravity-cli"}
)

func decodeLocalFileTarget(raw string, allowBareAbs bool) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "<>\"'")
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if idx := strings.IndexAny(s, "#?"); idx >= 0 {
			s = s[:idx]
		}
		u, err := url.Parse(s)
		if err != nil || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) || u.Path == "" {
			return ""
		}
		p := u.Path
		// file:///C:/Users/... parses as /C:/Users/...; strip leading slash for Windows drive paths.
		if len(p) >= 3 && p[0] == '/' && isWindowsDrivePath(p[1:]) {
			p = p[1:]
		}
		return filepath.Clean(filepath.FromSlash(p))
	}
	if allowBareAbs && (strings.HasPrefix(s, "/") || isWindowsDrivePath(s)) {
		if idx := strings.IndexAny(s, "#?"); idx >= 0 {
			s = s[:idx]
		}
		if decoded, err := url.PathUnescape(s); err == nil {
			s = decoded
		}
		return filepath.Clean(s)
	}
	return ""
}

func extractLocalFilePaths(msgs []Message) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, msg := range msgs {
		for _, m := range mdLocalLinkPattern.FindAllStringSubmatch(msg.Text, -1) {
			isImage := m[1] == "!"
			target := strings.TrimSpace(m[3])
			if fields := strings.Fields(target); len(fields) > 0 && m[2] == "" {
				target = fields[0]
			}
			add(decodeLocalFileTarget(target, isImage))
		}
		for _, raw := range bareFileURIPattern.FindAllString(msg.Text, -1) {
			raw = strings.TrimRight(raw, ".,;:)>]}。，、；：）】」》")
			add(decodeLocalFileTarget(raw, false))
		}
	}
	return out
}

func isSensitiveLocalPath(p string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(p))
	parts := strings.Split(cleaned, "/")
	for i, seg := range parts {
		low := strings.ToLower(seg)
		if low == "" {
			continue
		}
		if i < len(parts)-1 && blockedDirSegments[low] {
			return true
		}
		if i == len(parts)-1 {
			if blockedFileNames[low] || strings.HasPrefix(low, ".env.") || strings.HasPrefix(low, "id_rsa") || strings.HasPrefix(low, "id_ed25519") || strings.HasPrefix(low, "id_ecdsa") || strings.HasPrefix(low, "id_dsa") {
				return true
			}
			if blockedFileExts[strings.ToLower(path.Ext(low))] {
				return true
			}
		}
	}
	return false
}

func isAntigravityBrainPath(real, realHome string) bool {
	if realHome == "" {
		return false
	}
	for _, app := range antigravityAppNames {
		brainRoot := filepath.Join(realHome, ".gemini", app, "brain")
		if under(brainRoot, real) {
			rel, err := filepath.Rel(brainRoot, real)
			if err != nil {
				continue
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) >= 2 && safeSession.MatchString(parts[0]) {
				return true
			}
		}
	}
	return false
}

func isSafeLocalRefPath(candidate, real, realWorkspace, realBrainDir, realHome string) bool {
	if isSensitiveLocalPath(candidate) || isSensitiveLocalPath(real) {
		return false
	}
	if realWorkspace != "" && filepath.Dir(realWorkspace) != realWorkspace && !sameLocalPath(realWorkspace, realHome) && under(realWorkspace, real) {
		return true
	}
	if realBrainDir != "" && under(realBrainDir, real) {
		return true
	}
	if isAntigravityBrainPath(real, realHome) {
		return true
	}
	if realHome != "" && under(realHome, real) {
		rel, err := filepath.Rel(realHome, real)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return false
		}
		firstSeg := strings.Split(filepath.ToSlash(rel), "/")[0]
		if firstSeg == "" || strings.HasPrefix(firstSeg, ".") || strings.EqualFold(firstSeg, "Library") || strings.EqualFold(firstSeg, "AppData") {
			return false
		}
		return true
	}
	return false
}

func allowedSyncFileExt(ext string) (int64, bool) {
	if _, ok := textFileExt[ext]; ok {
		return maxSyncFileText, true
	}
	if ext == ".pdf" || ext == ".docx" || isMedia(ext) {
		return maxSyncFileBinary, true
	}
	return 0, false
}

// extractConversationParentID inspects the first few raw records of a local
// transcript (before evidence stripping) to detect whether this session was
// started from a Verblore resume bundle carrying a parent memory_id.
func extractConversationParentID(file, client string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 32<<10), 4<<20)
	var rawTexts []string
	for scan.Scan() && len(rawTexts) < 6 {
		line := strings.TrimSpace(scan.Text())
		if line == "" {
			continue
		}
		if !strings.Contains(line, "memory_id=") {
			continue
		}
		var row object
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if client == "Codex" {
			if p := obj(row["payload"]); p != nil {
				if txt := messageText(p["content"]); txt != "" {
					rawTexts = append(rawTexts, txt)
				} else if txt := str(p["message"]); txt != "" {
					rawTexts = append(rawTexts, txt)
				}
			}
			continue
		}
		if txt := antigravityRowText(row); txt != "" {
			rawTexts = append(rawTexts, txt)
		} else if msg := obj(row["message"]); msg != nil {
			if txt := messageText(msg["content"]); txt != "" {
				rawTexts = append(rawTexts, txt)
			}
		}
	}
	return extractResumedParentID(rawTexts)
}

var sessionArtifactNames = []string{"task.md", "implementation_plan.md", "design.md", "walkthrough.md"}

func isSessionArtifactPath(name, sourcePath string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(sourcePath)), "artifact/") {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, a := range sessionArtifactNames {
		if lower == a {
			return true
		}
	}
	return false
}

// collectReferencedFiles inspects Antigravity session planning artifacts
// (task.md, implementation_plan.md, design.md, walkthrough.md), local file
// references mentioned in conversation messages, and user-uploaded files in
// the session brain directory, reading safe, bounded files for attachment.
func collectReferencedFiles(msgs []Message, client, session, transcriptPath, workspace, home string) ([]SyncFile, map[string]int64) {
	var candidates []string
	artifactRealToLogical := map[string]string{}
	brainDir := ""
	if client == "Antigravity" && transcriptPath != "" {
		dir := filepath.Dir(filepath.Dir(filepath.Dir(transcriptPath)))
		if filepath.Base(dir) == session {
			brainDir = dir
			// Prioritize core Antigravity planning artifacts so cross-device
			// resume always has the latest task checklist and design plan.
			for _, name := range sessionArtifactNames {
				ap := filepath.Join(dir, name)
				if info, err := os.Lstat(ap); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 1<<20 {
					candidates = append(candidates, ap)
					if r, rerr := filepath.EvalSymlinks(ap); rerr == nil {
						artifactRealToLogical[r] = "artifact/" + name
					}
				}
			}
			uploadDir := filepath.Join(dir, ".user_uploaded")
			if entries, err := os.ReadDir(uploadDir); err == nil {
				sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
				for _, entry := range entries {
					if entry.Type().IsRegular() {
						candidates = append(candidates, filepath.Join(uploadDir, entry.Name()))
					}
				}
			}
		}
	}
	candidates = append(candidates, extractLocalFilePaths(msgs)...)
	if len(candidates) == 0 {
		return nil, nil
	}
	realHome := ""
	if home != "" {
		if r, err := filepath.EvalSymlinks(home); err == nil {
			realHome = r
		} else {
			realHome = filepath.Clean(home)
		}
	}
	realWorkspace := ""
	if workspace != "" {
		if r, err := filepath.EvalSymlinks(workspace); err == nil {
			realWorkspace = r
		}
	}
	realBrainDir := ""
	if brainDir != "" {
		if r, err := filepath.EvalSymlinks(brainDir); err == nil {
			realBrainDir = r
		}
	}
	var out []SyncFile
	mtimes := map[string]int64{}
	seenReal := map[string]bool{}
	var total int64
	for _, cand := range candidates {
		if len(out) >= maxSyncFilesCount {
			break
		}
		ext := strings.ToLower(filepath.Ext(cand))
		maxSize, ok := allowedSyncFileExt(ext)
		if !ok {
			continue
		}
		real, err := filepath.EvalSymlinks(cand)
		if err != nil || seenReal[real] {
			continue
		}
		if !isSafeLocalRefPath(cand, real, realWorkspace, realBrainDir, realHome) {
			continue
		}
		info, err := os.Stat(real)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxSize {
			continue
		}
		if total+info.Size() > maxSyncFilesTotal {
			continue
		}
		f, err := os.Open(real)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
		f.Close()
		if err != nil || int64(len(data)) != info.Size() {
			continue
		}
		logicalPath := filepath.ToSlash(filepath.Clean(cand))
		if mapped, ok := artifactRealToLogical[real]; ok {
			logicalPath = mapped
		}
		sf := SyncFile{
			Path: logicalPath,
			Name: filepath.Base(cand),
			Data: data,
		}
		name, sourcePath, typ, cleanData, valid := validateSyncFile(sf)
		if !valid {
			continue
		}
		seenReal[real] = true
		total += int64(len(cleanData))
		sf.Name, sf.Path, sf.Mime, sf.Data = name, sourcePath, typ, cleanData
		out = append(out, sf)
		mtimes[real] = info.ModTime().UnixNano()
	}
	return out, mtimes
}

func syncFilesFingerprint(files []SyncFile) string {
	if len(files) == 0 {
		return ""
	}
	var b strings.Builder
	for _, f := range files {
		b.WriteString(f.Path)
		b.WriteByte(0)
		b.WriteString(digest(string(f.Data)))
		b.WriteByte('\n')
	}
	return digest(b.String())[:16]
}
