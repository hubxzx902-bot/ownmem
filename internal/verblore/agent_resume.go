package verblore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type ResumeCLIOptions struct {
	ID        string
	Client    string
	Server    string
	Port      int
	Workspace string
	Project   string
	Query     string
	Device    string
	Turns     int
	TurnsSet  bool
	Note      string
	PrintOnly bool
	Batch     int

	HTTPClient *http.Client
	Stdout     io.Writer
	Stderr     io.Writer
	Stdin      io.Reader
	Getenv     func(string) string
	RunCodex   func(ctx context.Context, workdir, prompt string, stdin io.Reader, stdout, stderr io.Writer) error
	CopyClip   func(text string) error
}

type ResumeCLIResult struct {
	Bundle         ResumeBundle
	Client         string
	ConversationID string
	Workdir        string
	Printed        bool
	Copied         bool
}

func resolveResumeKey(ctx context.Context, workspace, client, server string, port int) (string, error) {
	primary := client
	if primary != "codex" && primary != "antigravity" {
		primary = "codex"
	}
	key, err := clientKeyForServer(ctx, workspace, primary, server, port)
	if err == nil && strings.TrimSpace(key) != "" {
		return key, nil
	}
	fallback := "antigravity"
	if primary == "antigravity" {
		fallback = "codex"
	}
	if alt, altErr := clientKeyForServer(ctx, workspace, fallback, server, port); altErr == nil && strings.TrimSpace(alt) != "" {
		return alt, nil
	}
	return "", err
}

func fetchResumeBundle(ctx context.Context, client *http.Client, opts ResumeCLIOptions) (ResumeBundle, error) {
	origin, _, err := normalizeServerOrigin(opts.Server, opts.Port)
	if err != nil {
		return ResumeBundle{}, err
	}
	platform := normalizeResumeClient(opts.Client)
	if platform == "" || platform == "generic" {
		platform = "codex"
	}
	key, err := resolveResumeKey(ctx, opts.Workspace, platform, opts.Server, opts.Port)
	if err != nil {
		return ResumeBundle{}, fmt.Errorf("无法读取 Verblore 凭据，请先运行 verblore -mcp-login -mcp-client %s: %w", platform, err)
	}
	curDevice := sanitizeDeviceName(opts.Device)
	if curDevice == "" {
		curDevice = localDeviceName()
	}
	in := ResumeInput{
		ID:            strings.TrimSpace(opts.ID),
		Project:       strings.TrimSpace(opts.Project),
		Workspace:     strings.TrimSpace(opts.Workspace),
		Remote:        detectGitSnapshot(opts.Workspace, false).Remote,
		Query:         strings.TrimSpace(opts.Query),
		Client:        platform,
		CurrentDevice: curDevice,
		RecentTurns:   opts.Turns,
		SummaryOnly:   opts.TurnsSet && opts.Turns == 0,
		Note:          strings.TrimSpace(opts.Note),
	}
	if curDevice == "" {
		if in.Client == "codex" {
			in.ExcludeSource = "Codex"
		} else if in.Client == "antigravity" {
			in.ExcludeSource = "Antigravity"
		}
	}
	body, err := json.Marshal(in)
	if err != nil {
		return ResumeBundle{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/resume", bytes.NewReader(body))
	if err != nil {
		return ResumeBundle{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	if curDevice != "" {
		req.Header.Set(deviceHeaderName, curDevice)
	}
	resp, err := client.Do(req)
	if err != nil {
		return ResumeBundle{}, fmt.Errorf("无法连接 Verblore 服务（%s）: %w", origin, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return ResumeBundle{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ResumeBundle{}, errReauthorize
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil && errBody.Error != "" {
			return ResumeBundle{}, errors.New(errBody.Error)
		}
		return ResumeBundle{}, fmt.Errorf("拉取续聊上下文失败 (HTTP %d)", resp.StatusCode)
	}
	var bundle ResumeBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return ResumeBundle{}, fmt.Errorf("解析续聊上下文失败: %w", err)
	}
	return bundle, nil
}

func defaultCopyClipboard(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("pbcopy"); err == nil {
			cmd = exec.Command("pbcopy")
		}
	case "windows":
		if _, err := exec.LookPath("powershell"); err == nil {
			cmd = exec.Command("powershell", "-NoProfile", "-Command", "[Console]::InputEncoding = [System.Text.Encoding]::UTF8; Set-Clipboard -Value ([Console]::In.ReadToEnd())")
		} else if _, err := exec.LookPath("clip"); err == nil {
			cmd = exec.Command("clip")
		}
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else if _, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		} else if _, err := exec.LookPath("xsel"); err == nil {
			cmd = exec.Command("xsel", "--clipboard", "--input")
		}
	}
	if cmd == nil {
		return errors.New("未找到剪贴板命令")
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func defaultRunCodex(ctx context.Context, workdir, prompt string, stdin io.Reader, stdout, stderr io.Writer) error {
	bin, ok := defaultLookCLIBinary("codex")
	if !ok {
		return errors.New("未在 PATH 中找到 codex 命令")
	}
	args := []string{}
	if workdir != "" {
		args = append(args, "-C", workdir)
	}
	args = append(args, prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	if workdir != "" {
		cmd.Dir = workdir
	}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func isExistingDir(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func createAntigravityConversation(ctx context.Context, client *http.Client, addr, csrf, projectID, title, prompt string, extraTags ...string) (string, error) {
	endpoint := "http://" + strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(addr), "http://"), "https://") + "/product.v1.ConversationService/CreateConversation"
	tags := []string{"verblore-resume"}
	for _, t := range extraTags {
		t = strings.TrimSpace(t)
		if t != "" {
			tags = append(tags, t)
		}
	}
	payload := map[string]any{
		"title":  excerpt(strings.TrimSpace(title), 72),
		"tags":   tags,
		"prompt": []map[string]string{{"text": prompt}},
	}
	if strings.TrimSpace(projectID) != "" {
		payload["projectId"] = strings.TrimSpace(projectID)
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", csrf)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("无法连接 Antigravity 本地语言服务: %w", err)
	}
	defer resp.Body.Close()
	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Antigravity CreateConversation 返回 HTTP %d: %s", resp.StatusCode, excerpt(string(respRaw), 180))
	}
	var out struct {
		Conversation struct {
			ID string `json:"id"`
		} `json:"conversation"`
	}
	if err := json.Unmarshal(respRaw, &out); err != nil {
		return "", err
	}
	return out.Conversation.ID, nil
}

func fetchOtherDeviceHandoffs(ctx context.Context, client *http.Client, opts ResumeCLIOptions, limit int) ([]Handoff, error) {
	origin, _, err := normalizeServerOrigin(opts.Server, opts.Port)
	if err != nil {
		return nil, err
	}
	platform := normalizeResumeClient(opts.Client)
	if platform == "" || platform == "generic" {
		platform = "antigravity"
	}
	key, err := resolveResumeKey(ctx, opts.Workspace, platform, opts.Server, opts.Port)
	if err != nil {
		return nil, fmt.Errorf("无法读取 Verblore 凭据，请先运行 verblore -mcp-login -mcp-client %s: %w", platform, err)
	}
	curDevice := sanitizeDeviceName(opts.Device)
	if curDevice == "" {
		curDevice = localDeviceName()
	}
	q := url.Values{}
	q.Set("window", "72")
	q.Set("limit", strconv.Itoa(limit))
	if curDevice != "" {
		q.Set("exclude_device", curDevice)
		q.Set("current_device", curDevice)
	}
	if p := strings.TrimSpace(opts.Project); p != "" {
		q.Set("project", p)
	}
	if ws := strings.TrimSpace(opts.Workspace); ws != "" {
		q.Set("workspace", ws)
		if rem := detectGitSnapshot(ws, false).Remote; rem != "" {
			q.Set("remote", rem)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/handoffs/recent?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if curDevice != "" {
		req.Header.Set(deviceHeaderName, curDevice)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接 Verblore 服务（%s）: %w", origin, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errReauthorize
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("查询跨设备交接失败 (HTTP %d)", resp.StatusCode)
	}
	var out struct {
		Handoffs []Handoff `json:"handoffs"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Handoffs, nil
}

func runResumeBatchCLI(ctx context.Context, opts ResumeCLIOptions) ([]ResumeCLIResult, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = loopbackClient(20 * time.Second)
		defer httpClient.CloseIdleConnections()
	}
	limit := opts.Batch
	if limit <= 0 {
		limit = 3
	}
	if limit > 5 {
		limit = 5
	}
	handoffs, err := fetchOtherDeviceHandoffs(ctx, httpClient, opts, limit)
	if err != nil {
		return nil, err
	}
	if len(handoffs) == 0 {
		fmt.Fprintln(stdout, "近期 72 小时内没有来自其他设备的未收尾交接会话。")
		return nil, nil
	}
	addr := strings.TrimSpace(getenv("ANTIGRAVITY_LS_ADDRESS"))
	csrf := strings.TrimSpace(getenv("ANTIGRAVITY_CSRF_TOKEN"))
	projID := strings.TrimSpace(getenv("ANTIGRAVITY_PROJECT_ID"))
	var results []ResumeCLIResult
	for _, h := range handoffs {
		single := opts
		single.ID = h.Memory
		single.Batch = 0
		single.HTTPClient = httpClient
		bundle, berr := fetchResumeBundle(ctx, httpClient, single)
		if berr != nil {
			fmt.Fprintf(stderr, "跳过 %s（%s）：%v\n", h.Title, h.Memory, berr)
			continue
		}
		res := ResumeCLIResult{Bundle: bundle, Client: "antigravity"}
		if addr != "" && csrf != "" && !opts.PrintOnly {
			prefix := "Cont."
			if bundle.Device != "" {
				prefix += " · " + bundle.Device
			}
			title := "[" + prefix + "] " + excerpt(cleanHandoffLine(bundle.Title), 44)
			var extra []string
			if bundle.Device != "" {
				extra = append(extra, "from:"+bundle.Device)
			}
			convID, cerr := createAntigravityConversation(ctx, httpClient, addr, csrf, projID, title, bundle.Prompt, extra...)
			if cerr != nil {
				return results, cerr
			}
			res.ConversationID = convID
			fmt.Fprintf(stdout, "已创建续聊会话：%s | %s（来自 %s · %s）\n", convID, title, bundle.Device, bundle.ID)
		} else {
			res.Printed = true
			fmt.Fprintf(stdout, "- [%s · %s] %s (%s)\n  续聊命令：%s\n", bundle.Device, bundle.Project, bundle.Title, bundle.ID, bundle.Commands.Antigravity)
		}
		results = append(results, res)
	}
	return results, nil
}

func runResumeCLI(ctx context.Context, opts ResumeCLIOptions) (ResumeCLIResult, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = loopbackClient(20 * time.Second)
		defer httpClient.CloseIdleConnections()
	}
	runCodex := opts.RunCodex
	if runCodex == nil {
		runCodex = defaultRunCodex
	}
	copyClip := opts.CopyClip
	if copyClip == nil {
		copyClip = defaultCopyClipboard
	}

	target := normalizeResumeClient(opts.Client)
	if target == "" || target == "generic" {
		target = "codex"
	}
	bundle, err := fetchResumeBundle(ctx, httpClient, opts)
	if err != nil {
		return ResumeCLIResult{}, err
	}
	res := ResumeCLIResult{Bundle: bundle, Client: target}

	if opts.PrintOnly {
		_, err = io.WriteString(stdout, bundle.Prompt)
		res.Printed = true
		return res, err
	}

	switch target {
	case "antigravity":
		addr := strings.TrimSpace(getenv("ANTIGRAVITY_LS_ADDRESS"))
		csrf := strings.TrimSpace(getenv("ANTIGRAVITY_CSRF_TOKEN"))
		if addr != "" && csrf != "" {
			prefix := "Resume"
			if bundle.Device != "" {
				prefix = "Cont. · " + bundle.Device
			}
			title := "[" + prefix + "] " + excerpt(cleanHandoffLine(bundle.Title), 44)
			var extraTags []string
			if bundle.Device != "" {
				extraTags = append(extraTags, "from:"+bundle.Device)
			}
			convID, err := createAntigravityConversation(ctx, httpClient, addr, csrf, getenv("ANTIGRAVITY_PROJECT_ID"), title, bundle.Prompt, extraTags...)
			if err != nil {
				return res, err
			}
			res.ConversationID = convID
			fmt.Fprintf(stdout, "已在 Antigravity 创建续聊会话：%s\n标题：%s\n来源记忆：%s（%s）\n", convID, title, bundle.Title, bundle.ID)
			return res, nil
		}
		if err := copyClip(bundle.Prompt); err == nil {
			res.Copied = true
			fmt.Fprintf(stderr, "当前终端未暴露 Antigravity 本地语言服务环境；已将「%s」的续聊上下文复制到剪贴板。\n请直接在 Antigravity 新对话粘贴发送，或在已接入 Verblore MCP 的 Antigravity 对话中发送：\n  %s\n", bundle.Title, bundle.Commands.MCP)
			return res, nil
		}
		res.Printed = true
		fmt.Fprintf(stderr, "当前终端未连接 Antigravity 本地语言服务且剪贴板不可用，已将续聊上下文输出到标准输出：\n")
		_, err = io.WriteString(stdout, bundle.Prompt)
		return res, err

	default: // codex
		workdir := ""
		if isExistingDir(opts.Workspace) {
			workdir = opts.Workspace
		} else if isExistingDir(bundle.Workspace) {
			workdir = bundle.Workspace
		} else if cwd, cwdErr := os.Getwd(); cwdErr == nil && isExistingDir(cwd) {
			workdir = cwd
		}
		res.Workdir = workdir
		if err := runCodex(ctx, workdir, bundle.Prompt, stdin, stdout, stderr); err != nil {
			if clipErr := copyClip(bundle.Prompt); clipErr == nil {
				res.Copied = true
				return res, fmt.Errorf("拉起 Codex 失败（%v）；已将续聊上下文复制到剪贴板，可直接粘贴到 Codex 新会话", err)
			}
			return res, err
		}
		return res, nil
	}
}
