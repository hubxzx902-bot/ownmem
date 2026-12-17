package verblore

import (
	"bytes"
	"context"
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
		if len(input.Prompt) > 4096 || privateText(input.Prompt) || (!recallIntent(input.Prompt) && !handoffContinueIntent.MatchString(input.Prompt) && utf8RuneLen(strings.TrimSpace(input.Prompt)) < 8) {
			return empty
		}
	} else {
		input.Prompt = ""
	}
	origin, _, err := normalizeServerOrigin(server, port)
	if err != nil {
		return empty
	}
	req := HookRequest{Session: input.Session, Root: root, Repo: detectGitRepoName(root), Client: client, Event: input.Event, Query: excerpt(input.Prompt, 190)}
	raw, _ := json.Marshal(req)
	timeout := 360 * time.Millisecond
	if server != "" {
		timeout = 1800 * time.Millisecond
	}
	httpClient := http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	token, err := clientKeyForServer(ctx, root, kind, server, port)
	if err != nil {
		return empty
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/hooks/context", bytes.NewReader(raw))
	if err != nil {
		return empty
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := httpClient.Do(request)
	if err != nil {
		return empty
	}
	defer response.Body.Close()
	var out HookOutput
	if response.StatusCode != 200 || json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&out) != nil || out.Context == "" || len(out.Context) > 1600 {
		return empty
	}
	if client == "Antigravity" {
		return map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]string{"systemMessage": out.Context}}}}
	}
	return map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": input.Event, "additionalContext": out.Context}}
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
	if !ok && strings.TrimSpace(in.Repo) != "" && normRoot != "" && !isRootOrHomePath(normRoot) {
		if proj, rerr := s.resolve(OverviewInput{Project: in.Repo}); rerr == nil && proj != "" {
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
		hs, _, err = s.matchHookHandoffs(ctx, base, w.Project, in.Client, "", true)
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
			hs, hSem, err = s.matchHookHandoffsWithVec(ctx, base, w.Project, in.Client, in.Query, false, vecCache)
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
			budget = 840
		}
	} else if len(handoffItems) > 0 {
		budget = 520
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
