package ownmem

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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

func under(root, child string) bool {
	return child == root || strings.HasPrefix(child, root+string(os.PathSeparator))
}
func spoolDir(root string) string {
	return filepath.Join(root, ".local", "ownmem-hooks", "pending")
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
	if err != nil || real != pending {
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

func localHook(input HookInput, kind, workspace string, port int) any {
	return remoteHook(input, kind, workspace, "", port)
}

func remoteHook(input HookInput, kind, workspace, server string, port int) any {
	empty := struct{}{}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil || !filepath.IsAbs(root) || root == "/" {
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
		for _, p := range input.Workspaces {
			dir, e := filepath.EvalSymlinks(p)
			if e != nil || !under(root, dir) {
				return empty
			}
		}
	} else if kind != "codex" || input.Agent != "" {
		return empty
	}
	cwd, err := filepath.EvalSymlinks(input.Root)
	if err != nil || !under(root, cwd) || !safeSession.MatchString(input.Session) {
		return empty
	}
	if input.Event == "Stop" {
		if input.File != "" {
			_ = spool(SpoolEvent{Root: root, Client: client, Session: input.Session, File: input.File})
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
		if len(input.Prompt) > 4096 || privateText(input.Prompt) || (!recallIntent(input.Prompt) && utf8RuneLen(strings.TrimSpace(input.Prompt)) < 8) {
			return empty
		}
	} else {
		input.Prompt = ""
	}
	origin, _, err := normalizeServerOrigin(server, port)
	if err != nil {
		return empty
	}
	req := HookRequest{Session: input.Session, Root: root, Client: client, Event: input.Event, Query: excerpt(input.Prompt, 190)}
	raw, _ := json.Marshal(req)
	timeout := 360 * time.Millisecond
	if server != "" {
		timeout = 900 * time.Millisecond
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
	if !ok || !w.Recall || !pathUnder(w.Root, normRoot) || !safeSession.MatchString(in.Session) || in.Client != "Codex" && in.Client != "Antigravity" {
		return empty, nil
	}
	startup := in.Event == "SessionStart"
	hasIntent := recallIntent(in.Query)
	if !startup {
		if in.Event != "UserPromptSubmit" && in.Event != "PreInvocation" || skipWords.MatchString(in.Query) || privateText(in.Query) {
			return empty, nil
		}
		if !hasIntent && (s.embedder() == nil || utf8RuneLen(strings.TrimSpace(in.Query)) < 8) {
			return empty, nil
		}
	}
	// Read active structured insights (confirmed + autonomous inferred).
	// Full-text raw scans are never run during a hook; optional fast semantic
	// matching only scans the tiny per-project insight vector cache.
	fs, err := s.activeInsights(w.Project, Filter{}, true)
	if err != nil {
		return empty, err
	}
	semanticHit := false
	if !startup {
		literal := matchesFor(in.Query, fs, true)
		if len(literal) > 0 {
			fs = literal
		} else if s.embedder() != nil {
			minSim := 0.62
			if !hasIntent {
				minSim = 0.72
			}
			fs = s.semanticInsightMatches(ctx, in.Query, fs, true, 220*time.Millisecond, minSim)
			semanticHit = len(fs) > 0
		} else {
			fs = nil
		}
	}
	scope := digest(w.Root + "\x00" + in.Client + "\x00" + in.Session)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	var items []Evidence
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
		if len(items) == 3 {
			break
		}
	}
	budget := 300
	if startup {
		budget = 500
	}
	text, ids := contextBlock(items, budget)
	if text == "" {
		return empty, nil
	}
	injectedIDs := append([]string(nil), ids...)
	if startup {
		ids = append(ids, "startup")
	}
	for _, id := range ids {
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
	s.recordInsightAccess(injectedIDs)
	if s.metrics != nil {
		s.metrics.hookHits.Add(1)
		if semanticHit {
			s.metrics.hookSemanticHits.Add(1)
		}
	}
	return HookOutput{Context: text}, nil
}
