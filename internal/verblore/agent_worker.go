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
	"runtime"
	"strings"
	"time"
)

const (
	defaultWorkerMaxJobs  = 3
	maxWorkerMaxJobs      = 20
	defaultWorkerTimeout  = 90 * time.Second
	workerFlushCooldown   = 3 * time.Minute
	defaultWorkerBackend  = "auto"
)

type WorkerOptions struct {
	Server      string
	Port        int
	Backend     string // auto, codex, antigravity, or comma-separated priority
	Model       string // optional model override
	MaxJobs     int
	Timeout     time.Duration
	Force       bool
	WorkerName  string
	StateDir    string
	Token       string // optional explicit bearer token (mainly for tests)
	HTTPClient  *http.Client
	ExecCommand func(ctx context.Context, bin string, args []string, dir string, stdin string, env []string) (stdout, stderr string, err error)
	LookBinary  func(name string) (string, bool)
	ProbeAGY    func(ctx context.Context, bin string) bool
}

type WorkerRunReport struct {
	Enabled   bool     `json:"enabled"`
	Backends  []string `json:"backends,omitempty"`
	Claimed   int      `json:"claimed"`
	Completed int      `json:"completed"`
	Failed    int      `json:"failed"`
	Used      []string `json:"used,omitempty"`
}

func normalizeWorkerBackendName(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "codex":
		return "codex"
	case "gemini", "gemini-cli":
		return "gemini"
	case "antigravity", "agy":
		return "antigravity"
	case "auto", "":
		return "auto"
	case "off", "none", "disabled":
		return "off"
	default:
		return ""
	}
}

func parseWorkerBackendList(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "auto") {
		return []string{"codex", "gemini", "antigravity"}, nil
	}
	if strings.EqualFold(raw, "off") || strings.EqualFold(raw, "none") {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	seen := map[string]bool{}
	for _, p := range parts {
		n := normalizeWorkerBackendName(p)
		if n == "" || n == "auto" || n == "off" {
			return nil, fmt.Errorf("不支持的 Worker 后端: %q（可选 auto、codex、gemini、antigravity 或 off）", strings.TrimSpace(p))
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

func defaultLookCLIBinary(name string) (string, bool) {
	if runtime.GOOS == "windows" {
		for _, cand := range []string{name, name + ".exe", name + ".cmd", name + ".bat"} {
			if p, err := exec.LookPath(cand); err == nil && p != "" {
				return p, true
			}
		}
	} else if p, err := exec.LookPath(name); err == nil && p != "" {
		return p, true
	}
	home, _ := os.UserHomeDir()
	var candidates []string
	if runtime.GOOS == "windows" {
		localApp := os.Getenv("LOCALAPPDATA")
		appData := os.Getenv("APPDATA")
		for _, ext := range []string{".exe", ".cmd", ".bat", ""} {
			if appData != "" {
				candidates = append(candidates, filepath.Join(appData, "npm", name+ext))
			}
			if localApp != "" {
				candidates = append(candidates, filepath.Join(localApp, "Programs", name, name+ext))
				candidates = append(candidates, filepath.Join(localApp, "Verblore", "bin", name+ext))
			}
			if home != "" {
				candidates = append(candidates, filepath.Join(home, ".local", "bin", name+ext))
				if name == "agy" {
					candidates = append(candidates,
						filepath.Join(home, ".gemini", "antigravity", "bin", "agy"+ext),
						filepath.Join(home, ".antigravity", "bin", "agy"+ext),
					)
				}
			}
		}
	} else {
		candidates = []string{
			"/opt/homebrew/bin/" + name,
			"/usr/local/bin/" + name,
		}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, ".local", "bin", name))
			if name == "agy" {
				candidates = append(candidates,
					filepath.Join(home, ".gemini", "antigravity", "bin", "agy"),
					filepath.Join(home, ".antigravity", "bin", "agy"),
				)
			}
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0) {
			return c, true
		}
	}
	return "", false
}

func defaultExecWorkerCmd(ctx context.Context, bin string, args []string, dir, stdin string, env []string) (string, string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func defaultProbeAGY(ctx context.Context, bin string) bool {
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env := append(os.Environ(), workerSubprocessEnv+"=1")
	_, _, err := defaultExecWorkerCmd(pctx, bin, []string{"login", "--status"}, os.TempDir(), "", env)
	return err == nil
}

type resolvedBackend struct {
	Name string
	Bin  string
}

func detectAvailableBackends(ctx context.Context, pref string, look func(string) (string, bool), probeAGY func(context.Context, string) bool) ([]resolvedBackend, error) {
	order, err := parseWorkerBackendList(pref)
	if err != nil {
		return nil, err
	}
	if len(order) == 0 {
		return nil, nil
	}
	if look == nil {
		look = defaultLookCLIBinary
	}
	if probeAGY == nil {
		probeAGY = defaultProbeAGY
	}
	var out []resolvedBackend
	for _, name := range order {
		switch name {
		case "codex":
			if bin, ok := look("codex"); ok {
				out = append(out, resolvedBackend{Name: "codex", Bin: bin})
			}
		case "gemini":
			if bin, ok := look("gemini"); ok {
				out = append(out, resolvedBackend{Name: "gemini", Bin: bin})
			}
		case "antigravity":
			if bin, ok := look("agy"); ok && probeAGY(ctx, bin) {
				out = append(out, resolvedBackend{Name: "antigravity", Bin: bin})
			}
		}
	}
	return out, nil
}

func buildWorkerPrompt(job WorkerJob) string {
	var b strings.Builder
	b.WriteString(workerPromptSentinel)
	b.WriteString("\n")
	b.WriteString(job.SystemPrompt)
	b.WriteString("\n\n")
	if job.Project != "" || job.Title != "" {
		b.WriteString("【元信息】项目：")
		b.WriteString(job.Project)
		if job.Title != "" {
			b.WriteString("；标题：")
			b.WriteString(job.Title)
		}
		b.WriteString("\n\n")
	}
	b.WriteString(job.UserPrompt)
	b.WriteString("\n\n要求：严格按 JSON Schema 返回单个合法 JSON 对象，字段无内容时填空字符串或空数组，不要输出任何额外说明或 Markdown 代码块。")
	return b.String()
}

func isTransientWorkerError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, kw := range []string{
		"429", "rate limit", "too many requests", "quota", "credit",
		"authentication required", "unauthorized", "not logged in", "login",
		"context deadline exceeded", "timed out", "timeout",
		"connection refused", "network", "unavailable", "502", "503", "504",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func executeJobWithBackend(ctx context.Context, b resolvedBackend, job WorkerJob, model string, timeout time.Duration, execFn func(context.Context, string, []string, string, string, []string) (string, string, error)) (string, error) {
	if execFn == nil {
		execFn = defaultExecWorkerCmd
	}
	if timeout <= 0 {
		timeout = defaultWorkerTimeout
	}
	tmpDir, err := os.MkdirTemp("", "verblore-worker-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	schemaBytes, err := json.Marshal(job.Schema)
	if err != nil {
		return "", err
	}
	schemaPath := filepath.Join(tmpDir, "schema.json")
	if err := os.WriteFile(schemaPath, schemaBytes, 0600); err != nil {
		return "", err
	}
	prompt := buildWorkerPrompt(job)
	env := append(os.Environ(), workerSubprocessEnv+"=1")
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch b.Name {
	case "codex":
		outPath := filepath.Join(tmpDir, "out.json")
		args := []string{
			"exec",
			"--ephemeral",
			"--ignore-user-config",
			"--sandbox", "read-only",
			"--skip-git-repo-check",
			"-C", tmpDir,
			"--output-schema", schemaPath,
			"-o", outPath,
		}
		if strings.TrimSpace(model) != "" {
			args = append(args, "-m", strings.TrimSpace(model))
		}
		args = append(args, "-")
		stdout, stderr, runErr := execFn(runCtx, b.Bin, args, tmpDir, prompt, env)
		if runErr != nil {
			detail := strings.TrimSpace(stderr)
			if detail == "" {
				detail = strings.TrimSpace(stdout)
			}
			if detail != "" {
				return "", fmt.Errorf("codex exec 失败: %s (%w)", excerpt(detail, 180), runErr)
			}
			return "", fmt.Errorf("codex exec 失败: %w", runErr)
		}
		raw, readErr := os.ReadFile(outPath)
		if readErr == nil && len(bytes.TrimSpace(raw)) > 0 {
			return strings.TrimSpace(string(raw)), nil
		}
		if strings.TrimSpace(stdout) != "" {
			return strings.TrimSpace(stdout), nil
		}
		return "", errors.New("codex exec 未返回输出内容")

	case "gemini":
		args := []string{
			"-p", "",
			"-o", "json",
			"--approval-mode", "plan",
		}
		if strings.TrimSpace(model) != "" {
			args = append(args, "-m", strings.TrimSpace(model))
		}
		fullPrompt := prompt + "\n\n【必须严格满足以下 JSON Schema】\n" + string(schemaBytes)
		stdout, stderr, runErr := execFn(runCtx, b.Bin, args, tmpDir, fullPrompt, env)
		if runErr != nil {
			detail := strings.TrimSpace(stderr)
			if detail == "" {
				detail = strings.TrimSpace(stdout)
			}
			if detail != "" {
				return "", fmt.Errorf("gemini 执行失败: %s (%w)", excerpt(detail, 180), runErr)
			}
			return "", fmt.Errorf("gemini 执行失败: %w", runErr)
		}
		out := strings.TrimSpace(stdout)
		if out == "" {
			return "", errors.New("gemini 未返回输出内容")
		}
		// Extract JSON payload from gemini CLI's JSON envelope ({response, error}).
		var gemResp struct {
			Response string `json:"response"`
			Error    any    `json:"error"`
		}
		if idx := strings.Index(out, "{"); idx >= 0 {
			candidate := out[idx:]
			if json.Unmarshal([]byte(candidate), &gemResp) == nil && (gemResp.Response != "" || gemResp.Error != nil) {
				if gemResp.Error != nil {
					return "", fmt.Errorf("gemini 返回错误: %v", gemResp.Error)
				}
				return strings.TrimSpace(gemResp.Response), nil
			}
		}
		return out, nil

	case "antigravity":
		secs := int(timeout.Seconds())
		if secs < 15 {
			secs = 15
		}
		args := []string{
			"-p", prompt,
			"--output-format", "json",
			"--json-schema", schemaPath,
			"--disable-slash-commands",
			"--print-timeout", fmt.Sprintf("%ds", secs),
			"--effort", "low",
		}
		if strings.TrimSpace(model) != "" {
			args = append(args, "--model", strings.TrimSpace(model))
		}
		stdout, stderr, runErr := execFn(runCtx, b.Bin, args, tmpDir, "", env)
		if runErr != nil {
			detail := strings.TrimSpace(stderr)
			if detail == "" {
				detail = strings.TrimSpace(stdout)
			}
			if detail != "" {
				return "", fmt.Errorf("agy 执行失败: %s (%w)", excerpt(detail, 180), runErr)
			}
			return "", fmt.Errorf("agy 执行失败: %w", runErr)
		}
		out := strings.TrimSpace(stdout)
		if out == "" {
			return "", errors.New("agy 未返回输出内容")
		}
		var envResp struct {
			Status           string          `json:"status"`
			Response         string          `json:"response"`
			Error            string          `json:"error"`
			StructuredOutput json.RawMessage `json:"structured_output"`
		}
		if json.Unmarshal([]byte(out), &envResp) == nil && (envResp.Status != "" || len(envResp.StructuredOutput) > 0 || envResp.Response != "") {
			if envResp.Status != "" && !strings.EqualFold(envResp.Status, "SUCCESS") {
				msg := strings.TrimSpace(envResp.Error)
				if msg == "" {
					msg = envResp.Status
				}
				return "", fmt.Errorf("agy 状态异常: %s", excerpt(msg, 180))
			}
			if len(envResp.StructuredOutput) > 0 && string(bytes.TrimSpace(envResp.StructuredOutput)) != "null" {
				return string(bytes.TrimSpace(envResp.StructuredOutput)), nil
			}
			if strings.TrimSpace(envResp.Response) != "" {
				return strings.TrimSpace(envResp.Response), nil
			}
		}
		return out, nil

	default:
		return "", fmt.Errorf("未知后端: %s", b.Name)
	}
}

func workerTokenForServer(ctx context.Context, server string, port int) (string, error) {
	if tok, err := clientKeyForServer(ctx, "", "codex", server, port); err == nil && tok != "" {
		return tok, nil
	}
	return clientKeyForServer(ctx, "", "antigravity", server, port)
}

func postWorkerJSON(ctx context.Context, client *http.Client, url, token string, reqBody, out any) error {
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, apiErr.Error)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

func workerStateDir(bucket string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "verblore", "worker-"+bucket)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func runWorkerOnce(ctx context.Context, opts WorkerOptions) (WorkerRunReport, error) {
	var rep WorkerRunReport
	origin, bucket, err := normalizeServerOrigin(opts.Server, opts.Port)
	if err != nil {
		return rep, err
	}
	backends, err := detectAvailableBackends(ctx, opts.Backend, opts.LookBinary, opts.ProbeAGY)
	if err != nil {
		return rep, err
	}
	for _, b := range backends {
		rep.Backends = append(rep.Backends, b.Name)
	}
	if len(backends) == 0 {
		return rep, nil
	}

	stateDir := opts.StateDir
	if stateDir == "" {
		if d, e := workerStateDir(bucket); e == nil {
			stateDir = d
		}
	}
	if stateDir != "" {
		if err := os.MkdirAll(stateDir, 0700); err != nil {
			return rep, err
		}
		unlock, ok := acquireSpoolLock(stateDir)
		if !ok {
			return rep, nil
		}
		defer unlock()
	}

	token := strings.TrimSpace(opts.Token)
	if token == "" {
		token, err = workerTokenForServer(ctx, opts.Server, opts.Port)
		if err != nil {
			return rep, err
		}
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = loopbackClient(30 * time.Second)
		defer httpClient.CloseIdleConnections()
	}

	maxJobs := opts.MaxJobs
	if maxJobs <= 0 {
		maxJobs = defaultWorkerMaxJobs
	}
	if maxJobs > maxWorkerMaxJobs {
		maxJobs = maxWorkerMaxJobs
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultWorkerTimeout
	}
	workerName := strings.TrimSpace(opts.WorkerName)
	if workerName == "" {
		if h, _ := os.Hostname(); h != "" {
			workerName = excerpt(h, 48)
		} else {
			workerName = "local-worker"
		}
	}

	leaseSec := int(timeout.Seconds()) + 90
	if leaseSec < 120 {
		leaseSec = 120
	}
	if leaseSec > int(maxWorkerLease.Seconds()) {
		leaseSec = int(maxWorkerLease.Seconds())
	}

	for i := 0; i < maxJobs; i++ {
		if ctx.Err() != nil {
			break
		}
		var claimResp WorkerClaimResponse
		err := postWorkerJSON(ctx, httpClient, origin+"/api/knowledge/worker/claim", token, WorkerClaimRequest{
			Worker:       workerName,
			Backend:      backends[0].Name,
			LeaseSeconds: leaseSec,
			Force:        opts.Force,
		}, &claimResp)
		if err != nil {
			return rep, err
		}
		rep.Enabled = claimResp.Enabled || opts.Force
		if !rep.Enabled || claimResp.Job == nil {
			break
		}
		rep.Claimed++
		job := *claimResp.Job

		var rawOut, usedBackend string
		var lastErr error
		allTransient := true
		for _, b := range backends {
			out, runErr := executeJobWithBackend(ctx, b, job, opts.Model, timeout, opts.ExecCommand)
			if runErr == nil {
				rawOut = out
				usedBackend = b.Name
				break
			}
			lastErr = runErr
			if !isTransientWorkerError(runErr) {
				allTransient = false
			}
		}

		if usedBackend == "" {
			rep.Failed++
			failBackend := backends[len(backends)-1].Name
			msg := "本机 CLI 执行失败"
			if lastErr != nil {
				msg = lastErr.Error()
			}
			_ = postWorkerJSON(ctx, httpClient, origin+"/api/knowledge/worker/fail", token, WorkerFailRequest{
				Worker:      workerName,
				Backend:     failBackend,
				MemoryID:    job.MemoryID,
				Digest:      job.Digest,
				Error:       msg,
				ReleaseOnly: allTransient,
			}, nil)
			if allTransient {
				break
			}
			continue
		}

		var compResp WorkerCompleteResponse
		if err := postWorkerJSON(ctx, httpClient, origin+"/api/knowledge/worker/complete", token, WorkerCompleteRequest{
			Worker:    workerName,
			Backend:   usedBackend,
			MemoryID:  job.MemoryID,
			Digest:    job.Digest,
			JobMode:   job.JobMode,
			RawOutput: rawOut,
		}, &compResp); err != nil {
			rep.Failed++
			continue
		}
		rep.Completed++
		rep.Used = append(rep.Used, usedBackend)
	}
	drainMediaWorkerJobs(ctx, httpClient, origin, token, workerName, opts.LookBinary)
	return rep, nil
}

func hasLocalWhisper(look func(string) (string, bool)) bool {
	if look == nil {
		look = defaultLookCLIBinary
	}
	for _, name := range []string{"whisper-cli", "mlx_whisper", "whisper"} {
		if _, ok := look(name); ok {
			return true
		}
	}
	return false
}

func drainMediaWorkerJobs(ctx context.Context, client *http.Client, origin, token, workerName string, look func(string) (string, bool)) {
	if !hasLocalWhisper(look) {
		return
	}
	for i := 0; i < 2; i++ {
		var claimed struct {
			Job *MediaWorkerJob `json:"job"`
		}
		if err := postWorkerJSON(ctx, client, origin+"/api/media/worker/claim", token, map[string]any{
			"worker":        workerName,
			"lease_seconds": int(defaultWorkerLease.Seconds()),
		}, &claimed); err != nil || claimed.Job == nil || claimed.Job.JobID == "" {
			return
		}
		job := claimed.Job
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/media/worker/blob/"+job.BlobHash, nil)
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			_ = postWorkerJSON(ctx, client, origin+"/api/media/worker/fail", token, map[string]any{"job_id": job.JobID, "error": err.Error()}, nil)
			return
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, 34<<20))
		resp.Body.Close()
		if rerr != nil || resp.StatusCode != http.StatusOK || len(data) == 0 {
			_ = postWorkerJSON(ctx, client, origin+"/api/media/worker/fail", token, map[string]any{"job_id": job.JobID, "error": "下载音频原件失败"}, nil)
			return
		}
		text, terr := transcribeAudioLocal(ctx, data, job.Mime, "")
		if terr != nil {
			_ = postWorkerJSON(ctx, client, origin+"/api/media/worker/fail", token, map[string]any{"job_id": job.JobID, "error": terr.Error()}, nil)
			return
		}
		_ = postWorkerJSON(ctx, client, origin+"/api/media/worker/complete", token, map[string]any{
			"job_id":     job.JobID,
			"memory_id":  job.MemoryID,
			"transcript": text,
		}, nil)
	}
}

// runOpportunisticWorker runs at most once per cooldown window after a Stop-hook
// spool flush so active machines automatically drain due cloud jobs with zero
// permanent daemon overhead.
func runOpportunisticWorker(ctx context.Context, server string, port int) {
	if envFirst("VERBLORE_DISABLE_AUTO_WORKER", "OWNMEM_DISABLE_AUTO_WORKER") == "1" {
		return
	}
	if os.Getenv(workerSubprocessEnv) == "1" {
		return
	}
	_, bucket, err := normalizeServerOrigin(server, port)
	if err != nil {
		return
	}
	dir, err := workerStateDir(bucket)
	if err != nil {
		return
	}
	stampFile := filepath.Join(dir, "last-opportunistic")
	if info, err := os.Stat(stampFile); err == nil && time.Since(info.ModTime()) < workerFlushCooldown {
		return
	}
	_ = os.WriteFile(stampFile, []byte(stamp()+"\n"), 0600)
	wctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	_, _ = runWorkerOnce(wctx, WorkerOptions{
		Server:   server,
		Port:     port,
		Backend:  defaultWorkerBackend,
		MaxJobs:  2,
		Timeout:  75 * time.Second,
		StateDir: dir,
	})
}
