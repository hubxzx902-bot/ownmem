package verblore

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type SyncSessionRequest struct {
	Device    string     `json:"device"`
	BatchKey  string     `json:"batch_key"`
	Client    string     `json:"client"`
	SessionID string     `json:"session_id"`
	Workspace string     `json:"workspace,omitempty"`
	Repo      string     `json:"repo,omitempty"`
	Project   string     `json:"project,omitempty"`
	Title     string     `json:"title,omitempty"`
	Kind      string     `json:"kind,omitempty"`
	At        string     `json:"at,omitempty"`
	Revision  float64    `json:"revision,omitempty"`
	Messages  []Message  `json:"messages"`
	Files     []SyncFile `json:"files,omitempty"`
}

type SyncReceipt struct {
	ID        string  `json:"id"`
	Project   string  `json:"project,omitempty"`
	Revision  float64 `json:"revision"`
	Turns     int     `json:"turns"`
	Added     int     `json:"added,omitempty"`
	Updated   int     `json:"updated,omitempty"`
	Files     int     `json:"files,omitempty"`
	Skipped   bool    `json:"skipped,omitempty"`
	Duplicate bool    `json:"duplicate,omitempty"`
	Removed   bool    `json:"removed,omitempty"`
}

// syncSession handles idempotent incremental session uploads from remote or
// local devices (Codex, Antigravity, Claude Code, etc.), respecting tombstones,
// opt-out bindings, and secret scrubbing.
func (s *Store) syncSession(ctx context.Context, req SyncSessionRequest) (SyncReceipt, error) {
	var receipt SyncReceipt
	req.Device = strings.TrimSpace(req.Device)
	req.BatchKey = strings.TrimSpace(req.BatchKey)
	req.Client = strings.TrimSpace(req.Client)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.Project = strings.TrimSpace(req.Project)
	if req.Device == "" || len(req.Device) > 64 || req.BatchKey == "" || len(req.BatchKey) > 128 {
		return receipt, errors.New("同步请求缺少有效的 device 或 batch_key")
	}
	if !validSource(req.Client) || !safeSession.MatchString(req.SessionID) {
		return receipt, errors.New("同步请求的 client 或 session_id 无效")
	}
	if len(req.Messages) == 0 || len(req.Messages) > 500 {
		return receipt, errors.New("同步批次消息数需在 1 到 500 条之间")
	}
	kind := req.Kind
	if kind == "" {
		kind = "开发"
	}
	if kind != "开发" && kind != "研究" && kind != "日常" {
		return receipt, errors.New("场景必须为开发、研究或日常")
	}
	cleaned := make([]Message, 0, len(req.Messages))
	for _, msg := range req.Messages {
		if msg.Role != "user" && msg.Role != "assistant" && msg.Role != "excerpt" {
			continue
		}
		if kind == "开发" {
			msg.Text = trimContent(msg.Text, kind)
		}
		msg = cleanTurn(msg)
		if msg.Text == "" || !validateText(msg.Text) {
			continue
		}
		if msg.At != "" {
			if norm, _ := parseTime(msg.At); norm != "" {
				msg.At = norm
			}
		}
		cleaned = append(cleaned, msg)
	}
	if len(cleaned) == 0 {
		receipt.Skipped = true
		return receipt, nil
	}

	// Determine target project and capture/extract policy.
	project := req.Project
	extract := true
	boundRoot := ""
	existingBound := false
	if req.Workspace != "" {
		if b, ok := s.bindingFor(req.Workspace); ok {
			existingBound = true
			if !b.Capture {
				receipt.Skipped = true
				return receipt, nil
			}
			boundRoot = b.Root
			extract = b.Extract
			if project == "" {
				project = b.Project
			}
		} else {
			w, _ := s.writeBinding(req.Workspace)
			boundRoot = w.Root
			extract = w.Extract
			if project == "" {
				if repo := strings.TrimSpace(req.Repo); repo != "" {
					if matched, err := s.resolve(OverviewInput{Project: repo}); err == nil && matched != "" {
						project = matched
					} else {
						project = s.matchWorkspaceProject(repo)
					}
				}
				if project == "" || project == defaultProject {
					project = w.Project
				}
			}
		}
	} else if project == "" && strings.TrimSpace(req.Repo) != "" {
		if matched, err := s.resolve(OverviewInput{Project: req.Repo}); err == nil && matched != "" {
			project = matched
		} else {
			project = s.matchWorkspaceProject(req.Repo)
		}
	}
	if project == "" || project == defaultProject {
		titleHint := strings.TrimSpace(req.Title)
		if titleHint == "" {
			titleHint = excerpt(strings.Split(cleaned[0].Text, "\n")[0], 100)
		}
		project = s.inferProject(ctx, titleHint, cleaned, true)
	} else {
		project = s.loadProjectMatcher().canonicalAlias(project)
	}

	id := "x_" + digest(req.Client + "\x00" + req.SessionID)[:32]
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = excerpt(strings.Split(cleaned[0].Text, "\n")[0], 100)
	}
	started := ""
	if req.At != "" {
		started, _ = parseTime(req.At)
	}
	m := Memory{
		Meta: Meta{
			ID: id, Title: title, Source: req.Client, Channel: "hook", Writer: req.Client,
			Project: project, Kind: kind, At: started, File: req.SessionID,
		},
		Messages: cleaned,
		revision: req.Revision,
	}
	if kind == "开发" {
		m.selectTurns()
	}
	for _, msg := range m.Messages {
		_, ts := parseTime(msg.At)
		m.revision = max(m.revision, ts)
	}
	if m.revision <= 0 {
		m.revision = float64(time.Now().UTC().UnixMicro()) / 1e6
	}

	err := s.transact(func(tx *sql.Tx) error {
		// 1. Idempotency check first.
		var prevMem string
		var prevRev float64
		var prevTurns int
		err := tx.QueryRowContext(ctx, "SELECT memory_id,revision,turns FROM sync_receipts WHERE device=? AND batch_key=?", req.Device, req.BatchKey).
			Scan(&prevMem, &prevRev, &prevTurns)
		if err == nil {
			receipt = SyncReceipt{ID: prevMem, Project: project, Revision: prevRev, Turns: prevTurns, Duplicate: true}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// 2. Respect delete tombstone.
		var gone bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM removed WHERE id=?)", id).Scan(&gone); err != nil {
			return err
		}
		if gone {
			receipt = SyncReceipt{ID: id, Project: project, Removed: true}
			return nil
		}

		// 3. Preserve existing turns and append only strictly newer messages.
		var oldRev float64
		var oldTitle, oldProject, oldKind string
		var oldBody []byte
		err = tx.QueryRowContext(ctx, "SELECT revision,title,project,kind,body FROM memories WHERE id=?", id).
			Scan(&oldRev, &oldTitle, &oldProject, &oldKind, &oldBody)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if oldRev >= m.revision {
				fc, ferr := saveMemoryFilesTx(tx, id, req.Files)
				if ferr != nil {
					return ferr
				}
				if fc > 0 {
					if _, ferr = tx.ExecContext(ctx, "UPDATE memories SET saved=? WHERE id=?", stamp(), id); ferr != nil {
						return ferr
					}
					receipt = SyncReceipt{ID: id, Project: oldProject, Revision: oldRev, Turns: len(m.Messages), Updated: 1, Files: fc}
				} else {
					receipt = SyncReceipt{ID: id, Project: oldProject, Revision: oldRev, Turns: len(m.Messages), Skipped: true}
				}
				_, _ = tx.ExecContext(ctx, "INSERT OR IGNORE INTO sync_receipts VALUES(?,?,?,?,?,?)", req.Device, req.BatchKey, id, oldRev, len(m.Messages), stamp())
				return nil
			}
			m.Project = oldProject
			m.Kind = oldKind
			m.Title = oldTitle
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
			if len(fresh) == 0 && len(m.Messages) > len(old) && anchorOf(m.Messages[:len(old)]) == anchorOf(old) {
				fresh = m.Messages[len(old):]
			}
			if len(fresh) == 0 {
				fc, ferr := saveMemoryFilesTx(tx, id, req.Files)
				if ferr != nil {
					return ferr
				}
				if fc > 0 {
					if _, ferr = tx.ExecContext(ctx, "UPDATE memories SET saved=? WHERE id=?", stamp(), id); ferr != nil {
						return ferr
					}
					receipt = SyncReceipt{ID: id, Project: oldProject, Revision: oldRev, Turns: len(old), Updated: 1, Files: fc}
				} else {
					receipt = SyncReceipt{ID: id, Project: oldProject, Revision: oldRev, Turns: len(old), Skipped: true}
				}
				_, _ = tx.ExecContext(ctx, "INSERT OR IGNORE INTO sync_receipts VALUES(?,?,?,?,?,?)", req.Device, req.BatchKey, id, oldRev, len(old), stamp())
				return nil
			}
			m.Messages = append(old, fresh...)
		}

		var changes Change
		if err = saveMemory(tx, &m, &changes); err != nil {
			return err
		}
		filesChanged, err := saveMemoryFilesTx(tx, m.ID, req.Files)
		if err != nil {
			return err
		}
		if filesChanged > 0 && changes.Added == 0 && changes.Updated == 0 {
			if _, err = tx.ExecContext(ctx, "UPDATE memories SET saved=? WHERE id=?", stamp(), m.ID); err != nil {
				return err
			}
			changes.Updated++
		}
		if !existingBound && boundRoot != "" && m.Project != "" && m.Project != defaultProject {
			if err = ensureAutoBindingTx(ctx, tx, boundRoot, m.Project); err != nil {
				return err
			}
		}
		if boundRoot != "" {
			if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO sync_sources VALUES(?,?,?,?,?)", m.ID, boundRoot, req.SessionID, req.Client, len(m.Messages)); err != nil {
				return err
			}
		}
		if err = deriveRules(tx, m); err != nil {
			return err
		}
		if extract && (changes.Added > 0 || changes.Updated > 0) {
			if err = queueKnowledgeDelayed(tx, m.ID, syncDebounceForMemory(m, time.Now().UTC())); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO sync_receipts VALUES(?,?,?,?,?,?)", req.Device, req.BatchKey, m.ID, m.revision, len(m.Messages), stamp()); err != nil {
			return err
		}
		receipt = SyncReceipt{
			ID: m.ID, Project: m.Project, Revision: m.revision, Turns: len(m.Messages),
			Added: changes.Added, Updated: changes.Updated, Files: filesChanged,
		}
		return nil
	})
	return receipt, err
}

// scanClaudeConversation parses Claude Code JSONL transcripts under ~/.claude/projects/*/*.jsonl.
func scanClaudeConversation(ctx context.Context, file string) (sessionID, cwd, started string, msgs []Message, err error) {
	f, err := os.Open(file)
	if err != nil {
		return "", "", "", nil, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64<<10), 16<<20)
	for scan.Scan() {
		if ctx.Err() != nil {
			return "", "", "", nil, ctx.Err()
		}
		raw := bytes.TrimSpace(scan.Bytes())
		if len(raw) == 0 {
			continue
		}
		var row struct {
			Type      string          `json:"type"`
			SessionID string          `json:"sessionId"`
			CWD       string          `json:"cwd"`
			Timestamp string          `json:"timestamp"`
			IsMeta    bool            `json:"isMeta"`
			Message   json.RawMessage `json:"message"`
		}
		if json.Unmarshal(raw, &row) != nil {
			continue
		}
		if sessionID == "" && row.SessionID != "" {
			sessionID = row.SessionID
		}
		if cwd == "" && row.CWD != "" {
			cwd = row.CWD
		}
		if row.IsMeta || (row.Type != "user" && row.Type != "assistant") || len(row.Message) == 0 {
			continue
		}
		var payload struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(row.Message, &payload) != nil || len(payload.Content) == 0 {
			continue
		}
		text := extractClaudeContent(payload.Content)
		if text == "" {
			continue
		}
		role := row.Type
		if payload.Role == "user" || payload.Role == "assistant" {
			role = payload.Role
		}
		at, _ := parseTime(row.Timestamp)
		if started == "" && at != "" {
			started = at
		}
		msg := cleanTurn(Message{Role: role, Text: trimContent(text, "开发"), At: at})
		if msg.Text != "" {
			msgs = append(msgs, msg)
		}
	}
	if err = scan.Err(); err != nil {
		return "", "", "", nil, err
	}
	if sessionID == "" {
		base := strings.TrimSuffix(filepath.Base(file), ".jsonl")
		if safeSession.MatchString(base) {
			sessionID = base
		}
	}
	if len(msgs) == 0 {
		return sessionID, cwd, started, nil, errors.New("没有可归档的自然语言消息")
	}
	return sessionID, cwd, started, msgs, nil
}

func extractClaudeContent(raw json.RawMessage) string {
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return strings.TrimSpace(plain)
	}
	var blocks []struct {
		Type string `json:"type"`
		Name string `json:"name"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	for _, b := range blocks {
		if b.Type == "tool_use" && b.Name != "AskUserQuestion" {
			return ""
		}
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	return strings.Join(parts, "\n")
}

func messagesMaxRevision(msgs []Message, fallbackModNano int64) float64 {
	var rev float64
	for _, msg := range msgs {
		_, ts := parseTime(msg.At)
		rev = max(rev, ts)
	}
	if rev > 0 {
		return rev
	}
	if fallbackModNano > 0 {
		return float64(fallbackModNano) / 1e9
	}
	return 0
}

type syncCursor struct {
	Size         int64            `json:"size"`
	ModNano      int64            `json:"mod_nano"`
	Turns        int              `json:"turns"`
	FilesVersion int              `json:"files_version,omitempty"`
	RefFiles     map[string]int64 `json:"ref_files,omitempty"`
}

func refFilesUnchanged(refFiles map[string]int64) bool {
	for p, modNano := range refFiles {
		info, err := os.Stat(p)
		if err != nil || info.ModTime().UnixNano() != modNano {
			return false
		}
	}
	return true
}

type syncState struct {
	Device       string                `json:"device"`
	BaselineNano int64                 `json:"baseline_nano,omitempty"`
	Cursors      map[string]syncCursor `json:"cursors"`
}

type syncOptions struct {
	Workspace string
	Project   string
	NewOnly   bool
}

func loadSyncState(path string) (syncState, error) {
	st := syncState{Cursors: map[string]syncCursor{}}
	host, _ := os.Hostname()
	if host == "" {
		host = "local-device"
	}
	st.Device = excerpt(host, 48)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err = json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if st.Cursors == nil {
		st.Cursors = map[string]syncCursor{}
	}
	if st.Device == "" {
		st.Device = excerpt(host, 48)
	}
	return st, nil
}

func saveSyncState(path string, st syncState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return writePrivate(path, st, true)
}

type discoveredTranscript struct {
	client, session, path string
	size, modNano         int64
}

func discoverLocalTranscripts(home string) []discoveredTranscript {
	var out []discoveredTranscript
	// 1. Codex: ~/.codex/sessions/**/rollout-*-<session>.jsonl
	codexRoot := filepath.Join(home, ".codex", "sessions")
	_ = filepath.WalkDir(codexRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
			return nil
		}
		info, e := d.Info()
		if e != nil || info.Size() == 0 || info.Size() > 256<<20 {
			return nil
		}
		// Extract session ID suffix after timestamp or last dash group.
		trimmed := strings.TrimSuffix(name, ".jsonl")
		parts := strings.Split(trimmed, "-")
		sid := ""
		if len(parts) >= 5 {
			cand := strings.Join(parts[len(parts)-5:], "-")
			if safeSession.MatchString(cand) {
				sid = cand
			}
		}
		if sid == "" && safeSession.MatchString(trimmed) {
			sid = trimmed
		}
		if sid != "" {
			out = append(out, discoveredTranscript{"Codex", sid, p, info.Size(), info.ModTime().UnixNano()})
		}
		return nil
	})
	// 2. Antigravity: ~/.gemini/{antigravity,antigravity-ide,antigravity-cli}/brain/<id>/.system_generated/logs/{transcript_full,transcript}.jsonl
	for _, app := range []string{"antigravity", "antigravity-ide", "antigravity-cli"} {
		brain := filepath.Join(home, ".gemini", app, "brain")
		entries, err := os.ReadDir(brain)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || !safeSession.MatchString(entry.Name()) {
				continue
			}
			var chosen string
			var info os.FileInfo
			for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
				p := filepath.Join(brain, entry.Name(), ".system_generated", "logs", fname)
				st, e := os.Stat(p)
				if e == nil && st.Mode().IsRegular() && st.Size() > 0 && st.Size() <= 256<<20 {
					chosen, info = p, st
					break
				}
			}
			if chosen == "" {
				continue
			}
			out = append(out, discoveredTranscript{"Antigravity", entry.Name(), chosen, info.Size(), info.ModTime().UnixNano()})
		}
	}
	// 3. Claude Code: ~/.claude/projects/*/*.jsonl
	claudeRoot := filepath.Join(home, ".claude", "projects")
	_ = filepath.WalkDir(claudeRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, e := d.Info()
		if e != nil || info.Size() == 0 || info.Size() > 256<<20 {
			return nil
		}
		sid := strings.TrimSuffix(d.Name(), ".jsonl")
		if safeSession.MatchString(sid) {
			out = append(out, discoveredTranscript{"Claude", sid, p, info.Size(), info.ModTime().UnixNano()})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].modNano < out[j].modNano })
	return out
}

func syncOnce(ctx context.Context, home, server, platform, statePath string, port int) (pushed, skipped, failed int, err error) {
	return syncOnceWithOptions(ctx, home, server, platform, statePath, port, syncOptions{})
}

func matchesSyncFilter(cwd, filterRoot, filterProject string) bool {
	if filterRoot != "" {
		if cwd == "" {
			return false
		}
		normCwd := resolveLocalGitRoot(cwd)
		if normCwd == "" {
			return false
		}
		if !pathUnder(filterRoot, normCwd) {
			return false
		}
	}
	if filterProject != "" && filterRoot == "" {
		if cwd == "" {
			return false
		}
		normCwd := resolveLocalGitRoot(cwd)
		if normCwd == "" {
			return false
		}
		base := strings.TrimSpace(filepath.Base(normCwd))
		if !strings.EqualFold(base, filterProject) {
			return false
		}
	}
	return true
}

func syncOnceWithOptions(ctx context.Context, home, server, platform, statePath string, port int, opts syncOptions) (pushed, skipped, failed int, err error) {
	origin, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return 0, 0, 0, err
	}
	filterRoot := ""
	if strings.TrimSpace(opts.Workspace) != "" {
		filterRoot = resolveLocalGitRoot(opts.Workspace)
		if filterRoot == "" {
			return 0, 0, 0, errors.New("请指定有效的工作区绝对路径")
		}
	}
	filterProject := strings.TrimSpace(opts.Project)
	if statePath == "" {
		cfgDir, e := os.UserConfigDir()
		if e != nil {
			return 0, 0, 0, e
		}
		statePath = filepath.Join(cfgDir, "Verblore", "sync", bucket+".json")
	}
	st, err := loadSyncState(statePath)
	if err != nil {
		return 0, 0, 0, err
	}
	items := discoverLocalTranscripts(home)
	if opts.NewOnly && st.BaselineNano == 0 {
		st.BaselineNano = time.Now().UnixNano()
		for _, item := range items {
			st.Cursors[item.path] = syncCursor{Size: item.size, ModNano: item.modNano}
		}
		if err = saveSyncState(statePath, st); err != nil {
			return 0, len(items), 0, err
		}
		return 0, len(items), 0, nil
	}
	token, err := clientKeyForServer(ctx, filterRoot, platform, server, port)
	if err != nil {
		return 0, 0, 0, err
	}
	httpClient := loopbackClient(30 * time.Second)
	defer httpClient.CloseIdleConnections()

	changed := false
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		if opts.NewOnly && st.BaselineNano > 0 && item.modNano <= st.BaselineNano {
			skipped++
			continue
		}
		if cur, ok := st.Cursors[item.path]; ok && cur.Size == item.size && cur.ModNano == item.modNano && cur.FilesVersion >= 1 && refFilesUnchanged(cur.RefFiles) {
			skipped++
			continue
		}
		// Skip files still actively being written within the last 2 seconds.
		if time.Since(time.Unix(0, item.modNano)) < 2*time.Second {
			skipped++
			continue
		}
		var started, cwd string
		var msgs []Message
		var sid = item.session
		var parseErr error
		if item.client == "Claude" {
			sid, cwd, started, msgs, parseErr = scanClaudeConversation(ctx, item.path)
		} else {
			ev := SpoolEvent{Client: item.client, Session: item.session, File: item.path}
			msgs, parseErr = scanConversation(ctx, ev, item.path, &started, &cwd)
		}
		if parseErr != nil || len(msgs) == 0 || !safeSession.MatchString(sid) {
			skipped++
			continue
		}
		if !matchesSyncFilter(cwd, filterRoot, filterProject) {
			skipped++
			continue
		}
		syncWorkspace := cwd
		if syncWorkspace != "" {
			if resolved := resolveLocalGitRoot(syncWorkspace); resolved != "" {
				syncWorkspace = resolved
			}
		}
		refFiles, refMtimes := collectReferencedFiles(msgs, item.client, sid, item.path, syncWorkspace, home)
		filesFP := syncFilesFingerprint(refFiles)
		batchKey := digest(fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%s", item.client, sid, item.size, item.modNano, filesFP))[:32]
		payload := SyncSessionRequest{
			Device:    st.Device,
			BatchKey:  batchKey,
			Client:    item.client,
			SessionID: sid,
			Workspace: syncWorkspace,
			Repo:      detectGitRepoName(syncWorkspace),
			Project:   filterProject,
			At:        started,
			Revision:  messagesMaxRevision(msgs, item.modNano),
			Messages:  msgs,
			Files:     refFiles,
		}
		rec, e := postSyncSession(ctx, httpClient, origin, token, payload)
		if e != nil {
			failed++
			continue
		}
		st.Cursors[item.path] = syncCursor{Size: item.size, ModNano: item.modNano, Turns: rec.Turns, FilesVersion: 1, RefFiles: refMtimes}
		changed = true
		if rec.Added > 0 || rec.Updated > 0 || rec.Files > 0 {
			pushed++
		} else {
			skipped++
		}
	}
	if changed {
		if err = saveSyncState(statePath, st); err != nil {
			return pushed, skipped, failed, err
		}
	}
	return pushed, skipped, failed, nil
}

func postSyncSession(ctx context.Context, httpClient *http.Client, origin, token string, payload SyncSessionRequest) (SyncReceipt, error) {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/sync/session", bytes.NewReader(body))
	if err != nil {
		return SyncReceipt{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return SyncReceipt{}, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return SyncReceipt{}, fmt.Errorf("sync HTTP %d", resp.StatusCode)
	}
	var rec SyncReceipt
	if err = json.Unmarshal(raw, &rec); err != nil {
		return SyncReceipt{}, err
	}
	return rec, nil
}

func runSyncCLIWithOptions(ctx context.Context, server, platform, statePath string, port int, once bool, interval time.Duration, opts syncOptions) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if interval < 5*time.Second {
		interval = 30 * time.Second
	}
	run := func() error {
		pushed, skipped, failed, e := syncOnceWithOptions(ctx, home, server, platform, statePath, port, opts)
		if e != nil {
			return e
		}
		if pushed > 0 || failed > 0 || once {
			log.Printf("Verblore 同步完成：上传 %d，跳过 %d，失败 %d", pushed, skipped, failed)
		}
		return nil
	}
	if err = run(); err != nil {
		if once {
			return err
		}
		log.Printf("Verblore 同步重试中：%v", err)
	}
	if once {
		return nil
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if e := run(); e != nil {
				log.Printf("Verblore 同步错误：%v", e)
			}
		}
	}
}

func acquireSpoolLock(spoolDir string) (func(), bool) {
	lockDir := filepath.Join(spoolDir, ".flush.lock")
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := os.Mkdir(lockDir, 0700); err == nil {
			return func() { _ = os.Remove(lockDir) }, true
		}
		if info, err := os.Stat(lockDir); err == nil && time.Since(info.ModTime()) > 2*time.Minute {
			_ = os.Remove(lockDir)
			continue
		}
		if time.Now().After(deadline) {
			return func() {}, false
		}
		time.Sleep(80 * time.Millisecond)
	}
}

func flushRemoteSpool(ctx context.Context, home, server, platform, spoolDir string, port int, settleDelay time.Duration) (pushed, skipped, failed int, err error) {
	origin, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return 0, 0, 0, err
	}
	if spoolDir == "" {
		spoolDir, err = remoteSpoolDir(bucket)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	if _, err := os.Stat(spoolDir); os.IsNotExist(err) {
		return 0, 0, 0, nil
	}
	unlock, ok := acquireSpoolLock(spoolDir)
	if !ok {
		return 0, 0, 0, nil
	}
	defer unlock()

	if settleDelay > 0 {
		select {
		case <-ctx.Done():
			return 0, 0, 0, ctx.Err()
		case <-time.After(settleDelay):
		}
	}

	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, 0, nil
		}
		return 0, 0, 0, err
	}

	host, _ := os.Hostname()
	if host == "" {
		host = "local-device"
	}
	device := excerpt(host, 48)
	httpClient := loopbackClient(30 * time.Second)
	defer httpClient.CloseIdleConnections()

	var cachedToken string
	pushedRoots := map[string]bool{}
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		p := filepath.Join(spoolDir, entry.Name())
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() {
			continue
		}
		if time.Since(info.ModTime()) > 7*24*time.Hour {
			_ = os.Remove(p)
			skipped++
			continue
		}
		raw, e := os.ReadFile(p)
		if e != nil {
			continue
		}
		var ev SpoolEvent
		if json.Unmarshal(raw, &ev) != nil || entry.Name() != digest(ev.Client+"/"+ev.Session)+".json" {
			_ = os.Remove(p)
			skipped++
			continue
		}
		path, e := validateFile(ev, home)
		if e != nil {
			if time.Since(info.ModTime()) > 30*time.Second {
				_ = os.Remove(p)
			}
			skipped++
			continue
		}
		var started, sessionRoot string
		msgs, parseErr := scanConversation(ctx, ev, path, &started, &sessionRoot)
		if parseErr != nil && strings.Contains(parseErr.Error(), "未完成") && settleDelay > 0 {
			time.Sleep(400 * time.Millisecond)
			msgs, parseErr = scanConversation(ctx, ev, path, &started, &sessionRoot)
		}
		if parseErr != nil || len(msgs) == 0 {
			if time.Since(info.ModTime()) > 30*time.Second || (parseErr != nil && strings.Contains(parseErr.Error(), "没有可归档")) {
				if current, ce := os.Lstat(p); ce == nil && os.SameFile(info, current) {
					_ = os.Remove(p)
				}
			}
			skipped++
			continue
		}
		stat, e := os.Stat(path)
		if e != nil {
			skipped++
			continue
		}
		workspace := strings.TrimSpace(ev.Root)
		if workspace == "" {
			workspace = strings.TrimSpace(sessionRoot)
		}
		if workspace != "" {
			if r, ok := autoBindRoot(workspace); ok {
				workspace = r
			} else {
				workspace = ""
			}
		}
		clientPlatform := platform
		if clientPlatform == "" {
			clientPlatform = strings.ToLower(ev.Client)
		}
		if cachedToken == "" {
			tok, te := clientKeyForServer(ctx, workspace, clientPlatform, server, port)
			if te != nil {
				failed++
				continue
			}
			cachedToken = tok
		}
		refFiles, _ := collectReferencedFiles(msgs, ev.Client, ev.Session, path, workspace, home)
		filesFP := syncFilesFingerprint(refFiles)
		batchKey := digest(fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%s", ev.Client, ev.Session, stat.Size(), stat.ModTime().UnixNano(), filesFP))[:32]
		payload := SyncSessionRequest{
			Device:    device,
			BatchKey:  batchKey,
			Client:    ev.Client,
			SessionID: ev.Session,
			Workspace: workspace,
			Repo:      detectGitRepoName(workspace),
			At:        started,
			Revision:  messagesMaxRevision(msgs, stat.ModTime().UnixNano()),
			Messages:  msgs,
			Files:     refFiles,
		}
		rec, e := postSyncSession(ctx, httpClient, origin, cachedToken, payload)
		if e != nil {
			failed++
			continue
		}
		if current, ce := os.Lstat(p); ce == nil && os.SameFile(info, current) {
			_ = os.Remove(p)
		}
		if rec.Added > 0 || rec.Updated > 0 || rec.Files > 0 {
			pushed++
			if workspace != "" {
				pushedRoots[workspace] = true
			}
		} else {
			skipped++
		}
	}
	if pushed > 0 {
		invalidateHookStartupCache(bucket)
		// In real background CLI runs (settleDelay > 0), pre-warm local SessionStart
		// caches for both Codex and Antigravity so the next turn starts in ~10ms with fresh handoffs.
		if settleDelay > 0 && ctx.Err() == nil && envFirst("VERBLORE_DISABLE_AUTO_REFRESH", "OWNMEM_DISABLE_AUTO_REFRESH") != "1" {
			warmed := 0
			for root := range pushedRoots {
				if warmed >= 2 || ctx.Err() != nil {
					break
				}
				warmed++
				for _, targetClient := range []string{"codex", "antigravity"} {
					wctx, cancel := context.WithTimeout(ctx, 4*time.Second)
					_ = refreshHookStartupCache(wctx, targetClient, root, server, port)
					cancel()
				}
			}
		}
	}
	return pushed, skipped, failed, nil
}

func runFlushSpoolCLI(ctx context.Context, server, platform string, port int) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	_, _, _, err = flushRemoteSpool(ctx, home, server, platform, "", port, 800*time.Millisecond)
	if err == nil && ctx.Err() == nil {
		runOpportunisticWorker(ctx, server, port)
	}
	return err
}
