package verblore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type requestDeviceCtxKey struct{}

const (
	deviceHeaderName    = "X-Verblore-Device"
	resumeIntentTTLSecs = 30 * 60
)

func withRequestDevice(ctx context.Context, device string) context.Context {
	d := sanitizeDeviceName(device)
	if d == "" {
		return ctx
	}
	return context.WithValue(ctx, requestDeviceCtxKey{}, d)
}

func requestDeviceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(requestDeviceCtxKey{}).(string); ok {
		return sanitizeDeviceName(v)
	}
	return ""
}

func sanitizeDeviceName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > 48 {
		s = string([]rune(s)[:48])
	}
	return s
}

func deviceConfigPath() (string, error) {
	if custom := strings.TrimSpace(envFirst("VERBLORE_DEVICE_FILE", "OWNMEM_DEVICE_FILE")); custom != "" {
		return filepath.Clean(custom), nil
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(cfgDir) {
		return "", errors.New("无法确定本机设备配置文件目录")
	}
	return filepath.Join(cfgDir, "Verblore", "device.json"), nil
}

type localDeviceConfig struct {
	Name string `json:"name"`
}

func readSavedDeviceName() string {
	p, err := deviceConfigPath()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var cfg localDeviceConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	return sanitizeDeviceName(cfg.Name)
}

func saveLocalDeviceName(name string) (string, error) {
	clean := sanitizeDeviceName(name)
	if clean == "" {
		return "", errors.New("设备名称不能为空")
	}
	p, err := deviceConfigPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return "", err
	}
	if err := writePrivate(p, localDeviceConfig{Name: clean}, true); err != nil {
		return "", err
	}
	return clean, nil
}

// localDeviceName resolves the stable human-readable identifier for this device.
// Precedence: VERBLORE_DEVICE / OWNMEM_DEVICE env -> saved device.json -> hostname.
func localDeviceName() string {
	if v := sanitizeDeviceName(envFirst("VERBLORE_DEVICE", "OWNMEM_DEVICE")); v != "" {
		return v
	}
	if v := readSavedDeviceName(); v != "" {
		return v
	}
	host, _ := os.Hostname()
	if v := sanitizeDeviceName(host); v != "" {
		return v
	}
	return "local-device"
}

// GitSnapshot captures lightweight, read-only repository state for cross-OS
// workspace alignment and cross-device handoff awareness without ever reading
// or uploading source diffs.
type GitSnapshot struct {
	Repo   string `json:"repo,omitempty"`
	Remote string `json:"remote,omitempty"`
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	Dirty  int    `json:"dirty,omitempty"`
}

func resolveGitDirs(root string) (gitDir, commonDir string) {
	dotGit := filepath.Join(root, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return "", ""
	}
	if info.IsDir() {
		return dotGit, dotGit
	}
	if !info.Mode().IsRegular() {
		return "", ""
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return "", ""
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(strings.ToLower(line), "gitdir:") {
		return "", ""
	}
	gd := strings.TrimSpace(line[len("gitdir:"):])
	if gd == "" {
		return "", ""
	}
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(root, gd)
	}
	gd = filepath.Clean(gd)
	cd := gd
	if common, err := os.ReadFile(filepath.Join(gd, "commondir")); err == nil {
		c := strings.TrimSpace(string(common))
		if c != "" {
			if !filepath.IsAbs(c) {
				c = filepath.Join(gd, c)
			}
			cd = filepath.Clean(c)
		}
	}
	return gd, cd
}

// normalizeGitRemoteURL converts SSH/HTTPS Git remote URLs into a credential-free,
// case-normalized cross-OS repository fingerprint such as "github.com/org/repo".
func normalizeGitRemoteURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 512 {
		return ""
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s, ".git")
	// SCP-like syntax: git@github.com:org/repo or github.com:org/repo
	if !strings.Contains(s, "://") {
		if colon := strings.IndexByte(s, ':'); colon > 0 {
			hostPart := s[:colon]
			pathPart := strings.TrimLeft(strings.ReplaceAll(s[colon+1:], "\\", "/"), "/")
			if at := strings.LastIndexByte(hostPart, '@'); at >= 0 {
				hostPart = hostPart[at+1:]
			}
			hostPart = strings.ToLower(strings.TrimSpace(hostPart))
			if hostPart != "" && pathPart != "" && !strings.ContainsAny(hostPart, " \t/") {
				out := hostPart + "/" + strings.ToLower(pathPart)
				if len(out) <= 200 {
					return out
				}
			}
		}
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	// Strip any embedded userinfo (username/token) completely.
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	p := strings.Trim(strings.ReplaceAll(u.Path, "\\", "/"), "/")
	p = strings.TrimSuffix(p, ".git")
	if host == "" || p == "" {
		return ""
	}
	out := host + "/" + strings.ToLower(p)
	if len(out) > 200 {
		return ""
	}
	return out
}

func parseGitOriginRemoteFingerprint(gitConfig string) string {
	inOrigin := false
	inAnyRemote := false
	fallback := ""
	for _, rawLine := range strings.Split(strings.ReplaceAll(gitConfig, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			lower := strings.ToLower(line)
			inOrigin = lower == `[remote "origin"]`
			inAnyRemote = strings.HasPrefix(lower, `[remote "`)
			continue
		}
		if !inOrigin && !inAnyRemote {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "url") {
			continue
		}
		fp := normalizeGitRemoteURL(strings.TrimSpace(v))
		if fp == "" {
			continue
		}
		if inOrigin {
			return fp
		}
		if fallback == "" {
			fallback = fp
		}
	}
	return fallback
}

func readGitBranchFast(gitDir string) string {
	if gitDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if strings.HasPrefix(line, "ref:") {
		ref := strings.TrimSpace(line[len("ref:"):])
		ref = strings.TrimPrefix(ref, "refs/heads/")
		ref = strings.TrimPrefix(ref, "refs/remotes/")
		return excerpt(ref, 80)
	}
	if len(line) >= 7 && len(line) <= 64 {
		return "detached@" + line[:7]
	}
	return ""
}

func detectGitSnapshot(workspace string, includeStatus bool) GitSnapshot {
	root := resolveLocalGitRoot(workspace)
	if root == "" {
		return GitSnapshot{}
	}
	snap := GitSnapshot{
		Repo: detectGitRepoName(root),
	}
	gitDir, commonDir := resolveGitDirs(root)
	if commonDir != "" {
		if raw, err := os.ReadFile(filepath.Join(commonDir, "config")); err == nil {
			snap.Remote = parseGitOriginRemoteFingerprint(string(raw))
		}
	}
	if gitDir != "" {
		snap.Branch = readGitBranchFast(gitDir)
	}
	if !includeStatus {
		return snap
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return snap
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	if out, e := exec.CommandContext(ctx, gitBin, "-C", root, "log", "-1", "--format=%h %s").Output(); e == nil {
		head := strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n"))
		if nl := strings.IndexByte(head, '\n'); nl >= 0 {
			head = head[:nl]
		}
		if head != "" && !privateText(head) {
			snap.Head = excerpt(head, 96)
		}
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel2()
	if out, e := exec.CommandContext(ctx2, gitBin, "-C", root, "status", "--porcelain=v1", "--untracked-files=normal").Output(); e == nil {
		dirty := 0
		for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				dirty++
			}
		}
		snap.Dirty = dirty
	}
	return snap
}

var resumedParentIDPattern = regexp.MustCompile(`memory_id=([a-zA-Z0-9_-]{6,64})`)

// extractResumedParentID inspects raw conversation messages (before evidence
// blocks are stripped) to detect whether the session was started from a
// Verblore resume prompt carrying a parent memory_id.
func extractResumedParentID(rawTexts []string) string {
	limit := min(len(rawTexts), 4)
	for i := 0; i < limit; i++ {
		t := rawTexts[i]
		if !strings.Contains(t, "<verblore-evidence>") && !strings.Contains(t, "<ownmem-evidence>") {
			continue
		}
		if m := resumedParentIDPattern.FindStringSubmatch(t); len(m) == 2 {
			id := strings.TrimSpace(m[1])
			if safeSession.MatchString(id) {
				return id
			}
		}
	}
	return ""
}

func tableHasColumn(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func addColumnIfMissing(tx *sql.Tx, table, column, decl string) error {
	ok, err := tableHasColumn(tx, table, column)
	if err != nil || ok {
		return err
	}
	_, err = tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + decl)
	return err
}

// initV16 upgrades schema from v15 to v16 idempotently with cross-device
// continuity metadata: thread chains (parent_memory/thread_id), Git workspace
// anchors (git_branch/git_head/git_dirty, bindings.repo_remote), handoff device
// and supersession tracking, and short-lived MCP resume_intents.
func initV16(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	cols := [][3]string{
		{"memories", "parent_memory", "TEXT NOT NULL DEFAULT ''"},
		{"memories", "thread_id", "TEXT NOT NULL DEFAULT ''"},
		{"memories", "git_branch", "TEXT NOT NULL DEFAULT ''"},
		{"memories", "git_head", "TEXT NOT NULL DEFAULT ''"},
		{"memories", "git_dirty", "INTEGER NOT NULL DEFAULT 0"},
		{"handoffs", "device", "TEXT NOT NULL DEFAULT ''"},
		{"handoffs", "superseded_by", "TEXT NOT NULL DEFAULT ''"},
		{"handoffs", "git_branch", "TEXT NOT NULL DEFAULT ''"},
		{"handoffs", "git_head", "TEXT NOT NULL DEFAULT ''"},
		{"handoffs", "git_dirty", "INTEGER NOT NULL DEFAULT 0"},
		{"bindings", "repo_remote", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, c := range cols {
		if err := addColumnIfMissing(tx, c[0], c[1], c[2]); err != nil {
			return err
		}
	}

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS resume_intents (
			scope_key TEXT PRIMARY KEY,
			memory_id TEXT NOT NULL,
			project TEXT NOT NULL DEFAULT '',
			device TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS memories_thread ON memories(thread_id) WHERE thread_id<>''`,
		`CREATE INDEX IF NOT EXISTS handoffs_active ON handoffs(dismissed, superseded_by, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS bindings_remote ON bindings(repo_remote) WHERE repo_remote<>''`,
		// Backfill existing handoff devices from latest sync_receipts so legacy
		// synced records immediately participate in device-aware handoff ranking.
		`UPDATE handoffs SET device=coalesce((SELECT sr.device FROM sync_receipts sr WHERE sr.memory_id=handoffs.memory ORDER BY sr.created_at DESC LIMIT 1), '') WHERE device=''`,
		`PRAGMA user_version = 16`,
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) recordResumeIntent(ctx context.Context, memoryID, project, device string) {
	memoryID = strings.TrimSpace(memoryID)
	project = strings.TrimSpace(project)
	device = sanitizeDeviceName(device)
	if memoryID == "" || (project == "" && device == "") {
		return
	}
	scopeKey := strings.ToLower(project) + "\x00" + strings.ToLower(device)
	now := time.Now().UTC().Unix()
	_, _ = s.db.ExecContext(ctx,
		`INSERT INTO resume_intents(scope_key,memory_id,project,device,created_at) VALUES(?,?,?,?,?)
		 ON CONFLICT(scope_key) DO UPDATE SET memory_id=excluded.memory_id, created_at=excluded.created_at`,
		scopeKey, memoryID, project, device, now)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM resume_intents WHERE created_at < ?`, now-resumeIntentTTLSecs)
}

func lookupResumeIntentTx(tx *sql.Tx, project, device, selfID string) string {
	project = strings.TrimSpace(project)
	device = sanitizeDeviceName(device)
	cutoff := time.Now().UTC().Unix() - resumeIntentTTLSecs
	tryKeys := []string{}
	if project != "" && device != "" {
		tryKeys = append(tryKeys, strings.ToLower(project)+"\x00"+strings.ToLower(device))
	}
	if device != "" {
		tryKeys = append(tryKeys, "\x00"+strings.ToLower(device))
	}
	if project != "" {
		tryKeys = append(tryKeys, strings.ToLower(project)+"\x00")
	}
	for _, key := range tryKeys {
		var memID string
		err := tx.QueryRow(`SELECT memory_id FROM resume_intents WHERE scope_key=? AND created_at>=?`, key, cutoff).Scan(&memID)
		if err == nil && memID != "" && memID != selfID {
			return memID
		}
	}
	return ""
}

// linkThreadChainTx connects childMemory to parentID within the same SQLite
// transaction, inheriting or creating a shared thread_id and superseding older
// un-superseded handoffs along that chain so returning to the previous device
// picks up the newest state instead of repeating stale handoffs.
func linkThreadChainTx(tx *sql.Tx, childID, parentID string) (threadID string, err error) {
	childID = strings.TrimSpace(childID)
	parentID = strings.TrimSpace(parentID)
	if childID == "" || parentID == "" || childID == parentID {
		return "", nil
	}
	var existingParentThread string
	if e := tx.QueryRow(`SELECT thread_id FROM memories WHERE id=? AND archived=0`, parentID).Scan(&existingParentThread); e != nil {
		if errors.Is(e, sql.ErrNoRows) {
			return "", nil
		}
		return "", e
	}
	threadID = strings.TrimSpace(existingParentThread)
	if threadID == "" {
		threadID = parentID
		if _, err = tx.Exec(`UPDATE memories SET thread_id=? WHERE id=? AND thread_id=''`, threadID, parentID); err != nil {
			return "", err
		}
	}
	if _, err = tx.Exec(`UPDATE memories SET parent_memory=CASE WHEN parent_memory='' THEN ? ELSE parent_memory END, thread_id=? WHERE id=?`, parentID, threadID, childID); err != nil {
		return "", err
	}
	// Mark parent and any earlier active handoffs in the same thread as superseded by childID.
	if _, err = tx.Exec(`UPDATE handoffs SET superseded_by=? WHERE memory=? AND superseded_by=''`, childID, parentID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(`UPDATE handoffs SET superseded_by=? WHERE memory IN (SELECT id FROM memories WHERE thread_id=? AND id<>?) AND superseded_by=''`, childID, threadID, childID); err != nil {
		return "", err
	}
	return threadID, nil
}
