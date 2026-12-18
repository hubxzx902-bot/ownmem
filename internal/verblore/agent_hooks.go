package verblore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	hookStartupCacheTTL       = 15 * time.Minute
	hookStartupNegativeTTL    = 2 * time.Minute
	hookStartupRefreshAfter   = 60 * time.Second
	hookStartupFastRefreshMax = 450 * time.Millisecond
	hookInflightTTL           = 8 * time.Second
	hookRefreshLockTTL        = 30 * time.Second
	maxHookContextBytes       = 4096
)

type hookStartupCacheEntry struct {
	Context   string `json:"context"`
	FetchedAt int64  `json:"fetched_at"`
}

type hookSessionState struct {
	StartupDone bool     `json:"startup_done"`
	StartupAt   int64    `json:"startup_at,omitempty"`
	SeenLines   []string `json:"seen_lines,omitempty"`
}

type HookInput struct {
	Session    string   `json:"session_id"`
	Root       string   `json:"cwd"`
	Source     string   `json:"source"`
	Event      string   `json:"hook_event_name"`
	Prompt     string   `json:"prompt"`
	File       string   `json:"transcript_path"`
	Turn       string   `json:"turn_id"`
	Agent      string   `json:"agent_id"`
	AGSession  string   `json:"conversationId"`
	AGRoot     string   `json:"rootConversationId"`
	AGEvent    string   `json:"hookEventName"`
	AGFile     string   `json:"transcriptPath"`
	AGPrompt   string   `json:"lastUserInput"`
	Workspaces []string `json:"workspacePaths"`
	Invocation int      `json:"invocationNum"`
}

type HookRequest struct {
	Session string `json:"session"`
	Root    string `json:"workspace"`
	Repo    string `json:"repo,omitempty"`
	Remote  string `json:"remote,omitempty"`
	Device  string `json:"device,omitempty"`
	Client  string `json:"client"`
	Event   string `json:"event"`
	Query   string `json:"query"`
}
type HookOutput struct {
	Context string `json:"context,omitempty"`
}
type SpoolEvent struct {
	Root    string `json:"root"`
	Client  string `json:"client"`
	Session string `json:"session"`
	File    string `json:"file"`
}

var safeSession = regexp.MustCompile(`^[a-zA-Z0-9_-]{6,160}$`)

func sameLocalPath(a, b string) bool {
	na := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(a), "\\", "/"), "/")
	nb := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(b), "\\", "/"), "/")
	if runtime.GOOS == "windows" || (isWindowsDrivePath(na) && isWindowsDrivePath(nb)) {
		return strings.EqualFold(na, nb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func under(root, child string) bool {
	return pathUnder(root, child)
}
func spoolDir(root string) string {
	return filepath.Join(root, ".local", "verblore-hooks", "pending")
}

// A Stop hook queues a pointer, never the raw transcript or tokens. A new
// notification for the same session supersedes pending work atomically.
func spool(event SpoolEvent) error {
	if !safeSession.MatchString(event.Session) || !filepath.IsAbs(event.Root) || event.File == "" {
		return errors.New("无效会话")
	}
	return spoolAt(event, spoolDir(event.Root))
}

func spoolAt(event SpoolEvent, pending string) error {
	if err := os.MkdirAll(pending, 0700); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(pending)
	if err != nil || !sameLocalPath(real, pending) {
		return errors.New("不允许使用符号链接作为队列目录")
	}
	f, err := os.CreateTemp(pending, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(event)
	closing := f.Close()
	if err != nil {
		return err
	}
	if closing != nil {
		return closing
	}
	return os.Rename(f.Name(), filepath.Join(pending, digest(event.Client+"/"+event.Session)+".json"))
}

func remoteSpoolDir(bucket string) (string, error) {
	if custom := strings.TrimSpace(envFirst("VERBLORE_REMOTE_SPOOL_DIR", "OWNMEM_REMOTE_SPOOL_DIR")); custom != "" {
		return filepath.Clean(custom), nil
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(cfgDir) {
		return "", errors.New("无法确定 Verblore 远程队列目录")
	}
	return filepath.Join(cfgDir, "Verblore", "remote-spool", bucket), nil
}

func hookCacheDir(bucket string) (string, error) {
	if bucket == "" {
		return "", errors.New("无效缓存桶")
	}
	if custom := strings.TrimSpace(envFirst("VERBLORE_HOOK_CACHE_DIR", "OWNMEM_HOOK_CACHE_DIR")); custom != "" {
		return filepath.Join(filepath.Clean(custom), bucket), nil
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(cacheDir) {
		return "", errors.New("无法确定 Verblore 缓存目录")
	}
	return filepath.Join(cacheDir, "Verblore", "hook-cache", bucket), nil
}

func hookStartupCacheKey(client, root, repo string) string {
	return digest(client + "\x00" + filepath.Clean(root) + "\x00" + strings.ToLower(strings.TrimSpace(repo)) + "\x00" + strings.ToLower(localDeviceName()))[:32]
}

func hookSessionStateKey(client, session string) string {
	return digest(client + "\x00" + session)[:32]
}

func writeCacheJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	encErr := json.NewEncoder(f).Encode(v)
	closeErr := f.Close()
	if encErr != nil {
		return encErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// claimHookInflight atomically claims an event window so simultaneous global
// and project-level hooks for the same turn do not double-hit the remote server.
func claimHookInflight(bucket, key string, ttl time.Duration) bool {
	base, err := hookCacheDir(bucket)
	if err != nil {
		return true
	}
	dir := filepath.Join(base, "inflight")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return true
	}
	path := filepath.Join(dir, key+".lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_ = f.Close()
			return true
		}
		if !os.IsExist(err) {
			return true
		}
		st, statErr := os.Lstat(path)
		if statErr != nil || time.Since(st.ModTime()) < ttl {
			return false
		}
		_ = os.Remove(path)
	}
	return false
}

func readHookSessionState(bucket, sessionKey string) hookSessionState {
	var st hookSessionState
	base, err := hookCacheDir(bucket)
	if err != nil {
		return st
	}
	raw, err := os.ReadFile(filepath.Join(base, "sessions", sessionKey+".json"))
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	return st
}

func writeHookSessionState(bucket, sessionKey string, st hookSessionState) {
	base, err := hookCacheDir(bucket)
	if err != nil {
		return
	}
	_ = writeCacheJSONAtomic(filepath.Join(base, "sessions", sessionKey+".json"), st)
}

func readHookStartupCache(bucket, cacheKey string) (hookStartupCacheEntry, bool) {
	var entry hookStartupCacheEntry
	base, err := hookCacheDir(bucket)
	if err != nil {
		return entry, false
	}
	raw, err := os.ReadFile(filepath.Join(base, "startup", cacheKey+".json"))
	if err != nil {
		return entry, false
	}
	if json.Unmarshal(raw, &entry) != nil || entry.FetchedAt <= 0 {
		return entry, false
	}
	return entry, true
}

func writeHookStartupCache(bucket, cacheKey, ctxText string) {
	base, err := hookCacheDir(bucket)
	if err != nil {
		return
	}
	_ = writeCacheJSONAtomic(filepath.Join(base, "startup", cacheKey+".json"), hookStartupCacheEntry{
		Context:   ctxText,
		FetchedAt: time.Now().Unix(),
	})
}

func invalidateHookStartupCache(bucket string) {
	base, err := hookCacheDir(bucket)
	if err != nil {
		return
	}
	for _, sub := range []string{"startup", "inflight", "sessions"} {
		dir := filepath.Join(base, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if sub == "startup" {
				if strings.HasSuffix(e.Name(), ".json") {
					_ = os.Remove(p)
				}
				continue
			}
			if info, ie := e.Info(); ie == nil && time.Since(info.ModTime()) > 24*time.Hour {
				_ = os.Remove(p)
			}
		}
	}
}

func hookEvidenceLines(ctxText string) []string {
	var lines []string
	for _, ln := range strings.Split(ctxText, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "<verblore-evidence>") || ln == "</verblore-evidence>" || strings.HasPrefix(ln, "仅作历史资料") {
			continue
		}
		lines = append(lines, ln)
	}
	return lines
}

func hookEvidenceKey(line string) string {
	fields := strings.Fields(line)
	if len(fields) > 0 {
		last := fields[len(fields)-1]
		if strings.HasPrefix(last, "http://") || strings.HasPrefix(last, "https://") {
			return last
		}
	}
	return strings.TrimSpace(line)
}

func dedupHookEvidence(ctxText string, seenLines []string) (string, []string) {
	if strings.TrimSpace(ctxText) == "" {
		return "", nil
	}
	if len(seenLines) == 0 {
		return ctxText, hookEvidenceLines(ctxText)
	}
	seen := make(map[string]bool, len(seenLines)*2)
	for _, s := range seenLines {
		seen[strings.TrimSpace(s)] = true
		seen[hookEvidenceKey(s)] = true
	}
	var kept []string
	var added []string
	rawLines := strings.Split(ctxText, "\n")
	for _, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "<verblore-evidence>") || trimmed == "</verblore-evidence>" || strings.HasPrefix(trimmed, "仅作历史资料") {
			kept = append(kept, raw)
			continue
		}
		if seen[trimmed] || seen[hookEvidenceKey(trimmed)] {
			continue
		}
		seen[trimmed] = true
		seen[hookEvidenceKey(trimmed)] = true
		kept = append(kept, raw)
		added = append(added, trimmed)
	}
	if len(added) == 0 {
		return "", nil
	}
	return strings.Join(kept, "\n"), added
}

func formatHookResponse(client, event, ctxText string) any {
	if ctxText == "" {
		return struct{}{}
	}
	if client == "Antigravity" {
		return map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]string{"systemMessage": ctxText}}}}
	}
	return map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": ctxText}}
}

func spawnHookRefresh(kind, root, origin, bucket, cacheKey string, port int) {
	if envFirst("VERBLORE_DISABLE_AUTO_REFRESH", "OWNMEM_DISABLE_AUTO_REFRESH") == "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil || exe == "" || strings.HasSuffix(exe, ".test") {
		return
	}
	if !claimHookInflight(bucket, "refresh-"+cacheKey, hookRefreshLockTTL) {
		return
	}
	args := []string{"-hook-refresh", "-mcp-client", kind, "-workspace", root, "-server", origin}
	if port > 0 {
		args = append(args, "-port", strconv.Itoa(port))
	}
	cmd := exec.Command(exe, args...)
	detachProcess(cmd)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err == nil && cmd.Process != nil {
		_ = cmd.Process.Release()
	}
}

func randomHookRefreshSession() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "cache-refresh-" + hex.EncodeToString(b[:])
	}
	return "cache-refresh-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func refreshHookStartupCache(ctx context.Context, kind, root, server string, port int) error {
	client := "Codex"
	if strings.EqualFold(kind, "antigravity") {
		kind = "antigravity"
		client = "Antigravity"
	} else {
		kind = "codex"
	}
	origin, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return err
	}
	if root == "" {
		return errors.New("缺少工作区路径")
	}
	if resolved, rerr := filepath.EvalSymlinks(root); rerr == nil && filepath.IsAbs(resolved) {
		root = resolved
	}
	// Proactively rotate access token when close to expiry so interactive hooks stay single-RTT.
	if a, aerr := adapterForServer(kind, server, port); aerr == nil {
		_, _ = a.accessWithMargin(ctx, 10*time.Minute)
	}
	token, err := clientKeyForServer(ctx, root, kind, server, port)
	if err != nil {
		return err
	}
	snap := detectGitSnapshot(root, false)
	repo := snap.Repo
	reqBody := HookRequest{
		Session: randomHookRefreshSession(),
		Root:    root,
		Repo:    repo,
		Remote:  snap.Remote,
		Device:  localDeviceName(),
		Client:  client,
		Event:   "SessionStart",
	}
	raw, _ := json.Marshal(reqBody)
	httpClient := loopbackClient(5 * time.Second)
	defer httpClient.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/hooks/context", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("刷新启动缓存失败 (HTTP %d)", response.StatusCode)
	}
	var out HookOutput
	if err := json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&out); err != nil {
		return err
	}
	if len(out.Context) > maxHookContextBytes {
		out.Context = ""
	}
	writeHookStartupCache(bucket, hookStartupCacheKey(client, root, repo), out.Context)
	return nil
}

func spawnRemoteFlush(kind, origin string, port int) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	args := []string{"-flush-spool", "-mcp-client", kind, "-server", origin}
	if port > 0 {
		args = append(args, "-port", strconv.Itoa(port))
	}
	cmd := exec.Command(exe, args...)
	detachProcess(cmd)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err == nil && cmd.Process != nil {
		_ = cmd.Process.Release()
	}
}

func spoolRemoteStop(event SpoolEvent, kind, server string, port int) {
	if !safeSession.MatchString(event.Session) || event.File == "" {
		return
	}
	origin, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return
	}
	dir, err := remoteSpoolDir(bucket)
	if err != nil {
		return
	}
	if err := spoolAt(event, dir); err != nil {
		return
	}
	if envFirst("VERBLORE_DISABLE_AUTO_FLUSH", "OWNMEM_DISABLE_AUTO_FLUSH") == "1" {
		return
	}
	spawnRemoteFlush(kind, origin, port)
}

func localHook(input HookInput, kind, workspace string, port int) any {
	return remoteHook(input, kind, workspace, "", port)
}

func remoteHook(input HookInput, kind, workspace, server string, port int) any {
	empty := struct{}{}
	if os.Getenv(workerSubprocessEnv) == "1" {
		return empty
	}
	client := "Codex"
	if kind == "antigravity" {
		client = "Antigravity"
		input.Event, input.Session, input.File, input.Prompt = input.AGEvent, input.AGSession, input.AGFile, input.AGPrompt
		if input.AGRoot != "" && input.AGRoot != input.Session || input.Event == "PreInvocation" && input.Invocation != 0 {
			return empty
		}
		if input.Root == "" && len(input.Workspaces) == 1 {
			input.Root = input.Workspaces[0]
		}
		if len(input.Workspaces) > 1 && workspace == "" {
			input.Root = ""
		}
	} else if kind != "codex" || input.Agent != "" {
		return empty
	}
	if !safeSession.MatchString(input.Session) {
		return empty
	}

	var root string
	if workspace != "" {
		resolved, err := filepath.EvalSymlinks(workspace)
		if err != nil || !filepath.IsAbs(resolved) || filepath.Dir(resolved) == resolved {
			return empty
		}
		root = resolved
		if kind == "antigravity" {
			for _, p := range input.Workspaces {
				dir, e := filepath.EvalSymlinks(p)
				if e != nil || !under(root, dir) {
					return empty
				}
			}
		}
		cwd, err := filepath.EvalSymlinks(input.Root)
		if err != nil || !under(root, cwd) {
			return empty
		}
	} else {
		// Global remote hook mode (-server https://... without -workspace).
		if server == "" {
			return empty
		}
		if input.Event == "Stop" {
			if input.File != "" {
				evRoot := ""
				if r, ok := autoBindRoot(input.Root); ok {
					evRoot = r
				}
				spoolRemoteStop(SpoolEvent{Root: evRoot, Client: client, Session: input.Session, File: input.File}, kind, server, port)
			}
			return empty
		}
		r, ok := autoBindRoot(input.Root)
		if !ok {
			return empty
		}
		root = r
	}

	if input.Event == "Stop" {
		if input.File != "" {
			if server != "" {
				evRoot := resolveLocalGitRoot(root)
				spoolRemoteStop(SpoolEvent{Root: evRoot, Client: client, Session: input.Session, File: input.File}, kind, server, port)
			} else {
				_ = spool(SpoolEvent{Root: root, Client: client, Session: input.Session, File: input.File})
			}
		}
		return empty
	}
	if skipWords.MatchString(input.Prompt) && input.Prompt != "" {
		return empty
	}
	if input.Event != "SessionStart" {
		if input.Event != "UserPromptSubmit" && input.Event != "PreInvocation" {
			return empty
		}
		explicitRecall := recallIntent(input.Prompt) || handoffContinueIntent.MatchString(input.Prompt)
		if len(input.Prompt) > 4096 || privateText(input.Prompt) {
			return empty
		}
		if server != "" {
			// Remote HTTPS hooks pay a full cross-network RTT; only fire PrePrompt
			// when the user explicitly signals history, decision, design, or handoff intent.
			if !explicitRecall {
				return empty
			}
		} else if !explicitRecall && utf8RuneLen(strings.TrimSpace(input.Prompt)) < 8 {
			return empty
		}
	} else {
		input.Prompt = ""
	}
	origin, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return empty
	}
	snap := detectGitSnapshot(root, false)
	repo := snap.Repo
	curDevice := localDeviceName()
	sessionKey := hookSessionStateKey(client, input.Session)
	startupCacheKey := hookStartupCacheKey(client, root, repo)
	var staleFallback *hookStartupCacheEntry

	if server != "" {
		st := readHookSessionState(bucket, sessionKey)
		if input.Event == "SessionStart" {
			if st.StartupDone {
				return empty
			}
			if !claimHookInflight(bucket, digest(client+"\x00"+input.Session+"\x00SessionStart")[:32], hookInflightTTL) {
				return empty
			}
			if entry, ok := readHookStartupCache(bucket, startupCacheKey); ok {
				age := time.Since(time.Unix(entry.FetchedAt, 0))
				ttl := hookStartupNegativeTTL
				if entry.Context != "" {
					ttl = hookStartupCacheTTL
				}
				if age < hookStartupRefreshAfter {
					st.StartupDone = true
					st.StartupAt = time.Now().Unix()
					st.SeenLines = hookEvidenceLines(entry.Context)
					writeHookSessionState(bucket, sessionKey, st)
					return formatHookResponse(client, input.Event, entry.Context)
				}
				if age < ttl {
					// Cache is still usable as fallback, but older than 60s (e.g. laptop
					// resumed from sleep). Try a fast live fetch first to pick up fresh
					// cross-device handoffs; fall back cleanly to cached context on timeout.
					eCopy := entry
					staleFallback = &eCopy
				}
			}
		} else {
			inflightKey := digest(client + "\x00" + input.Session + "\x00" + input.Event + "\x00" + strings.TrimSpace(input.Prompt))[:32]
			if !claimHookInflight(bucket, inflightKey, hookInflightTTL) {
				return empty
			}
		}
	}

	req := HookRequest{Session: input.Session, Root: root, Repo: repo, Remote: snap.Remote, Device: curDevice, Client: client, Event: input.Event, Query: excerpt(input.Prompt, 190)}
	raw, _ := json.Marshal(req)
	timeout := 360 * time.Millisecond
	if server != "" {
		if staleFallback != nil {
			timeout = hookStartupFastRefreshMax
		} else {
			timeout = 1800 * time.Millisecond
		}
	}
	fallbackCached := func() any {
		if staleFallback == nil {
			return empty
		}
		st := readHookSessionState(bucket, sessionKey)
		st.StartupDone = true
		st.StartupAt = time.Now().Unix()
		st.SeenLines = hookEvidenceLines(staleFallback.Context)
		writeHookSessionState(bucket, sessionKey, st)
		spawnHookRefresh(kind, root, origin, bucket, startupCacheKey, port)
		return formatHookResponse(client, input.Event, staleFallback.Context)
	}
	httpClient := http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			ForceAttemptHTTP2: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	token, err := clientKeyForServer(ctx, root, kind, server, port)
	if err != nil {
		return fallbackCached()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/hooks/context", bytes.NewReader(raw))
	if err != nil {
		return fallbackCached()
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := httpClient.Do(request)
	if err != nil {
		return fallbackCached()
	}
	defer response.Body.Close()
	var out HookOutput
	if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&out) != nil || len(out.Context) > maxHookContextBytes {
		return fallbackCached()
	}
	if server != "" {
		st := readHookSessionState(bucket, sessionKey)
		if input.Event == "SessionStart" {
			writeHookStartupCache(bucket, startupCacheKey, out.Context)
			st.StartupDone = true
			st.StartupAt = time.Now().Unix()
			st.SeenLines = hookEvidenceLines(out.Context)
			writeHookSessionState(bucket, sessionKey, st)
		} else if out.Context != "" {
			filtered, added := dedupHookEvidence(out.Context, st.SeenLines)
			out.Context = filtered
			if len(added) > 0 {
				st.SeenLines = append(st.SeenLines, added...)
				writeHookSessionState(bucket, sessionKey, st)
			}
		}
	}
	return formatHookResponse(client, input.Event, out.Context)
}

// Global hooks write only a pointer to the private service directory.
// Project inference and transcript validation run in the background.
func globalStop(in HookInput, kind, data string) {
	if os.Getenv(workerSubprocessEnv) == "1" {
		return
	}
	ev := SpoolEvent{Root: in.Root, Client: "Codex", Session: in.Session, File: in.File}
	switch kind {
	case "codex":
		if in.Event != "Stop" || in.Agent != "" {
			return
		}
	case "antigravity":
		if in.AGEvent != "Stop" || in.AGRoot != "" && in.AGRoot != in.AGSession {
			return
		}
		ev.Client, ev.Session, ev.File = "Antigravity", in.AGSession, in.AGFile
		if len(in.Workspaces) == 1 {
			ev.Root = in.Workspaces[0]
		}
		if len(in.Workspaces) > 1 {
			ev.Root = ""
		}
	default:
		return
	}
	if !safeSession.MatchString(ev.Session) || ev.File == "" || !filepath.IsAbs(data) {
		return
	}
	if !filepath.IsAbs(ev.Root) {
		ev.Root = ""
	}
	_ = spoolAt(ev, filepath.Join(data, "pending-stops"))
}

func hookMain(kind, root, data, server string, port int) {
	var in HookInput
	if json.NewDecoder(io.LimitReader(os.Stdin, 2<<20)).Decode(&in) != nil {
		fmt.Println("{}")
		return
	}
	if data != "" {
		globalStop(in, kind, data)
		fmt.Println("{}")
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(remoteHook(in, kind, root, server, port))
}

func (s *Store) hookContext(ctx context.Context, base string, in HookRequest) (HookOutput, error) {
	var empty HookOutput
	if s.metrics != nil {
		s.metrics.hookCalls.Add(1)
	}
	w, ok := s.bindingFor(in.Root)
	normRoot, _ := canonicalWorkspace(in.Root)
	matchedByRepo := false
	if !ok && strings.TrimSpace(in.Remote) != "" && normRoot != "" && !isRootOrHomePath(normRoot) {
		if cand, rok := s.bindingForRemote(in.Remote); rok && cand.Recall {
			w = cand
			ok = true
			matchedByRepo = true
		}
	}
	if !ok && strings.TrimSpace(in.Repo) != "" && normRoot != "" && !isRootOrHomePath(normRoot) {
		if proj, rerr := s.resolve(OverviewInput{Project: in.Repo, Remote: in.Remote}); rerr == nil && proj != "" {
			if ws, berr := s.bindings(); berr == nil {
				for _, cand := range ws {
					if cand.Recall && strings.EqualFold(cand.Project, proj) {
						w = cand
						ok = true
						matchedByRepo = true
						break
					}
				}
			}
		}
	}
	if !ok || !w.Recall || (!matchedByRepo && !pathUnder(w.Root, normRoot)) || !safeSession.MatchString(in.Session) || in.Client != "Codex" && in.Client != "Antigravity" {
		return empty, nil
	}
	startup := in.Event == "SessionStart"
	hasIntent := recallIntent(in.Query)
	continueCue := handoffContinueIntent.MatchString(in.Query)
	if !startup {
		if in.Event != "UserPromptSubmit" && in.Event != "PreInvocation" || skipWords.MatchString(in.Query) || privateText(in.Query) {
			return empty, nil
		}
		if !hasIntent && !continueCue && (s.embedder() == nil || utf8RuneLen(strings.TrimSpace(in.Query)) < 8) {
			return empty, nil
		}
	}
	// Read active structured insights (confirmed + autonomous inferred) and
	// recent cross-tool handoffs. Full-text raw scans are never run during a hook.
	primaryFamily := s.projectFamily(w.Project)
	var fs []Insight
	var hs []Handoff
	var err error
	semanticHit := false
	if startup {
		fs, err = s.activeInsights(w.Project, Filter{}, true)
		if err != nil {
			return empty, err
		}
		hs, _, err = s.matchHookHandoffsForDevice(ctx, base, w.Project, in.Client, in.Device, "", true, &sharedQueryVec{})
		if err != nil {
			return empty, err
		}
	} else {
		vecCache := &sharedQueryVec{}
		fs, semanticHit, _, err = s.matchAutoInsightsWithVec(ctx, w.Project, Filter{}, in.Query, hasIntent, 220*time.Millisecond, true, vecCache)
		if err != nil {
			return empty, err
		}
		if len(fs) == 0 || continueCue {
			var hSem bool
			hs, hSem, err = s.matchHookHandoffsForDevice(ctx, base, w.Project, in.Client, in.Device, in.Query, false, vecCache)
			if err != nil {
				return empty, err
			}
			semanticHit = semanticHit || hSem
		}
	}
	scope := digest(w.Root + "\x00" + in.Client + "\x00" + in.Session)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	var items []Evidence
	seenMems := map[string]bool{}
	if startup {
		var started bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM hook_seen WHERE session=? AND item='startup')", scope).Scan(&started); err != nil || started {
			return empty, err
		}
	}
	for _, f := range fs {
		if f.Origin == "rule" && !f.Locked || f.Origin == "model" || privateText(f.Statement) || privateText(f.Topic) {
			continue
		}
		if startup && !f.Locked && f.Type != "decision" && f.Type != "preference" && f.Type != "goal" {
			continue
		}
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM hook_seen WHERE session=? AND item=?)", scope, f.ID).Scan(&exists); err != nil {
			return empty, err
		}
		if exists {
			continue
		}
		items = append(items, factEvidence(base, f))
		seenMems[f.Memory] = true
		if len(items) == 3 {
			break
		}
	}
	var handoffItems []Handoff
	for _, h := range hs {
		if seenMems[h.Memory] && h.Decisions == "" && h.NextSteps == "" {
			continue
		}
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM hook_seen WHERE session=? AND item=?)", scope, "handoff:"+h.Memory).Scan(&exists); err != nil {
			return empty, err
		}
		if exists {
			continue
		}
		handoffItems = append(handoffItems, h)
		if len(handoffItems) == 2 {
			break
		}
	}
	budget := 300
	if startup {
		budget = 500
		if len(handoffItems) > 0 {
			budget = 960
		}
	} else if len(handoffItems) > 0 {
		budget = 580
	}
	text, insightIDs, handoffIDs := contextBlockWithHandoffs(items, handoffItems, budget, primaryFamily)
	if text == "" {
		return empty, nil
	}
	injectedIDs := append([]string(nil), insightIDs...)
	seenKeys := append([]string(nil), insightIDs...)
	for _, mid := range handoffIDs {
		seenKeys = append(seenKeys, "handoff:"+mid)
	}
	if startup {
		seenKeys = append(seenKeys, "startup")
	}
	for _, id := range seenKeys {
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO hook_seen VALUES(?,?,unixepoch())", scope, id); err != nil {
			return empty, err
		}
	}
	if _, err = tx.Exec("DELETE FROM hook_seen WHERE seen<unixepoch()-2592000"); err != nil {
		return empty, err
	}
	if err = tx.Commit(); err != nil {
		return empty, err
	}
	if len(injectedIDs) > 0 {
		s.recordInsightAccess(injectedIDs)
	}
	if s.metrics != nil {
		s.metrics.hookHits.Add(1)
		if semanticHit {
			s.metrics.hookSemanticHits.Add(1)
		}
	}
	return HookOutput{Context: text}, nil
}
