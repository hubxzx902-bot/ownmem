package verblore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const defaultReleaseRepo = "hubxzx902-bot/verblore"

type setupOptions struct {
	Server        string
	Port          int
	Client        string
	Workspace     string
	Device        string
	NoBrowser     bool
	SkipLogin     bool
	Binary        string
	Home          string
	WorkerBackend string
	SkipSchedule  bool
	PlatformOS    string
}

type setupReport struct {
	Origin         string
	Binary         string
	Device         string
	Clients        []string
	Files          []string
	WorkerBackend  string
	WorkerSchedule string
	WorkerDetected []string
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '/' || r == '.' || r == '_' || r == '-' || r == ':' || r == '@') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func winQuote(s string) string {
	if s == "" {
		return `""`
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '\\' || r == '/' || r == '.' || r == '_' || r == '-' || r == ':' || r == '@') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func commandQuoteForOS(targetOS, s string) string {
	if targetOS == "windows" {
		return winQuote(s)
	}
	return shellQuote(s)
}

func psSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func tomlQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func mergeCodexTOML(existing, binPath string, args []string) string {
	quotedArgs := make([]string, len(args))
	for i, a := range args {
		quotedArgs[i] = tomlQuote(a)
	}
	section := fmt.Sprintf("[mcp_servers.verblore]\ncommand = %s\nargs = [%s]\n", tomlQuote(binPath), strings.Join(quotedArgs, ", "))

	if strings.TrimSpace(existing) == "" {
		return section
	}
	lines := strings.Split(strings.ReplaceAll(existing, "\r\n", "\n"), "\n")
	var out []string
	replaced := false
	inSection := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if inSection {
				inSection = false
			}
			if trimmed == "[mcp_servers.verblore]" || trimmed == "[mcp_servers.ownmem]" {
				inSection = true
				if !replaced {
					out = append(out, strings.TrimRight(section, "\n"))
					replaced = true
				}
				continue
			}
		}
		if inSection {
			continue
		}
		out = append(out, line)
	}
	res := strings.Join(out, "\n")
	if !replaced {
		res = strings.TrimRight(res, "\n") + "\n\n" + section
	} else if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

func mergeCodexHooksJSON(existing []byte, command string, timeout int) ([]byte, error) {
	data := map[string]any{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &data); err != nil {
			return nil, fmt.Errorf("解析 Codex hooks.json 失败: %w", err)
		}
	}
	hooksMap, ok := data["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		hooksMap = map[string]any{}
	}
	for event, rawList := range hooksMap {
		items, ok := rawList.([]any)
		if !ok {
			continue
		}
		filtered := make([]any, 0, len(items))
		for _, item := range items {
			b, _ := json.Marshal(item)
			if strings.Contains(string(b), "verblore -hook") || strings.Contains(string(b), "ownmem -hook") {
				continue
			}
			filtered = append(filtered, item)
		}
		if len(filtered) == 0 {
			delete(hooksMap, event)
		} else {
			hooksMap[event] = filtered
		}
	}
	entry := map[string]any{
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": command,
				"timeout": timeout,
			},
		},
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		var group []any
		if cur, ok := hooksMap[event].([]any); ok {
			group = cur
		}
		hooksMap[event] = append(group, entry)
	}
	data["hooks"] = hooksMap
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func mergeAntigravityMCPJSON(existing []byte, binPath string, args []string) ([]byte, error) {
	data := map[string]any{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &data); err != nil {
			return nil, fmt.Errorf("解析 Antigravity mcp_config.json 失败: %w", err)
		}
	}
	servers, ok := data["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
	}
	delete(servers, "ownmem")
	servers["verblore"] = map[string]any{
		"command": binPath,
		"args":    args,
	}
	data["mcpServers"] = servers
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func mergeAntigravityHooksJSON(existing []byte, command string, timeout int) ([]byte, error) {
	data := map[string]any{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &data); err != nil {
			return nil, fmt.Errorf("解析 Antigravity hooks.json 失败: %w", err)
		}
	}
	spec := []any{
		map[string]any{
			"type":    "command",
			"command": command,
			"timeout": timeout,
		},
	}
	delete(data, "ownmem")
	data["verblore"] = map[string]any{
		"SessionStart":  spec,
		"PreInvocation": spec,
		"Stop":          spec,
	}
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func writeFileAtomicWithBackup(path string, content []byte, perm os.FileMode) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝覆盖符号链接配置: %s", path)
		}
		if prev, err := os.ReadFile(path); err == nil {
			if bytes.Equal(prev, content) {
				return nil
			}
			_ = os.WriteFile(path+".verblore.bak", prev, 0600)
		}
	}
	tmp, err := os.CreateTemp(parent, ".verblore-setup-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func runSetup(ctx context.Context, opts setupOptions) (setupReport, error) {
	origin, bucket, err := normalizeServerOrigin(opts.Server, opts.Port)
	if err != nil {
		return setupReport{}, err
	}
	isRemote := strings.TrimSpace(opts.Server) != ""
	workspace := strings.TrimSpace(opts.Workspace)
	if workspace != "" {
		resolved, e := filepath.EvalSymlinks(workspace)
		if e != nil || !filepath.IsAbs(resolved) || filepath.Dir(resolved) == resolved {
			return setupReport{}, errors.New("请指定有效的工作区绝对路径")
		}
		workspace = resolved
	} else if !isRemote {
		return setupReport{}, errors.New("本机模式请提供 -workspace，云端模式请提供 -server https://...")
	}

	home := opts.Home
	if home == "" {
		home, err = os.UserHomeDir()
		if err != nil {
			return setupReport{}, err
		}
	}
	binPath := opts.Binary
	if binPath == "" {
		exe, e := os.Executable()
		if e != nil {
			return setupReport{}, e
		}
		if real, re := filepath.EvalSymlinks(exe); re == nil {
			exe = real
		}
		binPath = exe
	}

	clientArg := strings.ToLower(strings.TrimSpace(opts.Client))
	if clientArg == "" {
		clientArg = "codex"
	}
	var targets []string
	switch clientArg {
	case "codex", "antigravity":
		targets = []string{clientArg}
	case "all":
		targets = []string{"codex", "antigravity"}
	default:
		return setupReport{}, errors.New("-mcp-client 仅支持 codex、antigravity 或 all")
	}

	targetFlags := []string{"-port", strconv.Itoa(opts.Port)}
	hookTimeout := 2
	if isRemote {
		targetFlags = []string{"-server", origin}
		hookTimeout = 3
	}

	targetOS := opts.PlatformOS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	deviceName := localDeviceName()
	if dev := sanitizeDeviceName(opts.Device); dev != "" {
		if saved, serr := saveLocalDeviceName(dev); serr == nil {
			deviceName = saved
		} else {
			return setupReport{}, fmt.Errorf("保存设备名称失败: %w", serr)
		}
	}
	report := setupReport{Origin: origin, Binary: binPath, Device: deviceName, Clients: targets}
	for _, platform := range targets {
		if !opts.SkipLogin {
			adapter, e := adapterForServer(platform, opts.Server, opts.Port)
			if e != nil {
				return report, e
			}
			checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, accessErr := adapter.access(checkCtx)
			cancel()
			if accessErr != nil {
				loginCtx, lcancel := context.WithTimeout(ctx, 5*time.Minute)
				err = adapter.login(loginCtx, func(link string) { launchAuthorization(link, opts.NoBrowser) })
				lcancel()
				if err != nil {
					return report, fmt.Errorf("%s 授权失败: %w", platform, err)
				}
			}
		}

		mcpArgs := append([]string{"-mcp-stdio", "-mcp-client", platform}, targetFlags...)
		hookParts := []string{commandQuoteForOS(targetOS, binPath), "-hook", platform}
		if workspace != "" {
			hookParts = append(hookParts, "-workspace", commandQuoteForOS(targetOS, workspace))
		}
		for _, f := range targetFlags {
			hookParts = append(hookParts, commandQuoteForOS(targetOS, f))
		}
		hookCmd := strings.Join(hookParts, " ")

		if platform == "codex" {
			baseDir := filepath.Join(home, ".codex")
			if workspace != "" {
				baseDir = filepath.Join(workspace, ".codex")
			}
			tomlPath := filepath.Join(baseDir, "config.toml")
			existingTOML, _ := os.ReadFile(tomlPath)
			updatedTOML := mergeCodexTOML(string(existingTOML), binPath, mcpArgs)
			if err = writeFileAtomicWithBackup(tomlPath, []byte(updatedTOML), 0600); err != nil {
				return report, err
			}
			hooksPath := filepath.Join(baseDir, "hooks.json")
			existingHooks, _ := os.ReadFile(hooksPath)
			updatedHooks, err := mergeCodexHooksJSON(existingHooks, hookCmd, hookTimeout)
			if err != nil {
				return report, err
			}
			if err = writeFileAtomicWithBackup(hooksPath, updatedHooks, 0600); err != nil {
				return report, err
			}
			report.Files = append(report.Files, tomlPath, hooksPath)
		} else {
			mcpPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
			existingMCP, _ := os.ReadFile(mcpPath)
			updatedMCP, err := mergeAntigravityMCPJSON(existingMCP, binPath, mcpArgs)
			if err != nil {
				return report, err
			}
			if err = writeFileAtomicWithBackup(mcpPath, updatedMCP, 0600); err != nil {
				return report, err
			}
			hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
			if workspace != "" {
				hooksPath = filepath.Join(workspace, ".agents", "hooks.json")
			}
			existingHooks, _ := os.ReadFile(hooksPath)
			updatedHooks, err := mergeAntigravityHooksJSON(existingHooks, hookCmd, hookTimeout)
			if err != nil {
				return report, err
			}
			if err = writeFileAtomicWithBackup(hooksPath, updatedHooks, 0600); err != nil {
				return report, err
			}
			report.Files = append(report.Files, mcpPath, hooksPath)
		}
	}

	workerPref := strings.TrimSpace(opts.WorkerBackend)
	if workerPref == "" {
		workerPref = defaultWorkerBackend
	}
	if !strings.EqualFold(workerPref, "off") && !strings.EqualFold(workerPref, "none") {
		if _, err := parseWorkerBackendList(workerPref); err != nil {
			return report, err
		}
		report.WorkerBackend = workerPref
		if isRemote {
			targetOS := opts.PlatformOS
			if targetOS == "" {
				targetOS = runtime.GOOS
			}
			schedPath, schedFiles, schedErr := installWorkerSchedule(ctx, targetOS, home, binPath, origin, bucket, workerPref, opts.SkipSchedule || opts.Home != "")
			if schedErr != nil {
				return report, schedErr
			}
			report.WorkerSchedule = schedPath
			report.Files = append(report.Files, schedFiles...)
		}
		if opts.Home == "" {
			if found, err := detectAvailableBackends(ctx, workerPref, nil, nil); err == nil {
				for _, b := range found {
					report.WorkerDetected = append(report.WorkerDetected, b.Name)
				}
			}
		}
	}
	return report, nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

func renderLaunchAgentPlist(label, binPath, origin, backend, home string) string {
	pathEnv := fmt.Sprintf("/opt/homebrew/bin:/usr/local/bin:%s/.local/bin:%s/.gemini/antigravity/bin:/usr/bin:/bin", home, home)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("  <key>Label</key>\n  <string>" + xmlEscape(label) + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, arg := range []string{binPath, "-worker-once", "-server", origin, "-worker-backend", backend, "-worker-max", strconv.Itoa(defaultWorkerMaxJobs)} {
		b.WriteString("    <string>" + xmlEscape(arg) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	b.WriteString("    <key>PATH</key>\n    <string>" + xmlEscape(pathEnv) + "</string>\n")
	b.WriteString("  </dict>\n")
	b.WriteString("  <key>StartInterval</key>\n  <integer>900</integer>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

func renderSystemdWorkerUnit(binPath, origin, backend, home string) (service, timer string) {
	pathEnv := fmt.Sprintf("/usr/local/bin:%s/.local/bin:%s/.gemini/antigravity/bin:/usr/bin:/bin", home, home)
	execLine := fmt.Sprintf("%s -worker-once -server %s -worker-backend %s -worker-max %d",
		shellQuote(binPath), shellQuote(origin), shellQuote(backend), defaultWorkerMaxJobs)
	service = "[Unit]\nDescription=Verblore Local CLI Memory Worker\n\n[Service]\nType=oneshot\nEnvironment=\"PATH=" + pathEnv + "\"\nExecStart=" + execLine + "\n"
	timer = "[Unit]\nDescription=Run Verblore Local CLI Memory Worker every 15 minutes\n\n[Timer]\nOnBootSec=2m\nOnUnitActiveSec=15m\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n"
	return service, timer
}

func installWorkerSchedule(ctx context.Context, targetOS, home, binPath, origin, bucket, backend string, skipActivate bool) (string, []string, error) {
	switch targetOS {
	case "darwin":
		label := "io.verblore.worker." + bucket
		plistPath := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
		content := renderLaunchAgentPlist(label, binPath, origin, backend, home)
		if err := writeFileAtomicWithBackup(plistPath, []byte(content), 0600); err != nil {
			return "", nil, err
		}
		if !skipActivate {
			uid := strconv.Itoa(os.Getuid())
			domain := "gui/" + uid
			_ = exec.CommandContext(ctx, "launchctl", "bootout", domain, plistPath).Run()
			_ = exec.CommandContext(ctx, "launchctl", "bootstrap", domain, plistPath).Run()
		}
		return plistPath, []string{plistPath}, nil
	case "linux":
		unitDir := filepath.Join(home, ".config", "systemd", "user")
		name := "verblore-worker-" + bucket
		svcPath := filepath.Join(unitDir, name+".service")
		tmrPath := filepath.Join(unitDir, name+".timer")
		svc, tmr := renderSystemdWorkerUnit(binPath, origin, backend, home)
		if err := writeFileAtomicWithBackup(svcPath, []byte(svc), 0600); err != nil {
			return "", nil, err
		}
		if err := writeFileAtomicWithBackup(tmrPath, []byte(tmr), 0600); err != nil {
			return "", nil, err
		}
		if !skipActivate {
			_ = exec.CommandContext(ctx, "systemctl", "--user", "daemon-reload").Run()
			_ = exec.CommandContext(ctx, "systemctl", "--user", "enable", "--now", name+".timer").Run()
		}
		return tmrPath, []string{svcPath, tmrPath}, nil
	case "windows":
		scriptDir := filepath.Join(home, "AppData", "Local", "Verblore")
		scriptPath := filepath.Join(scriptDir, "worker-"+bucket+".cmd")
		content := renderWindowsWorkerCmd(binPath, origin, backend)
		if err := writeFileAtomicWithBackup(scriptPath, []byte(content), 0600); err != nil {
			return "", nil, err
		}
		if !skipActivate {
			taskName := "VerbloreWorker-" + bucket
			_ = exec.CommandContext(ctx, "schtasks", "/Create", "/SC", "MINUTE", "/MO", "15", "/TN", taskName, "/TR", `"`+scriptPath+`"`, "/F").Run()
		}
		return scriptPath, []string{scriptPath}, nil
	default:
		return "", nil, nil
	}
}

func renderWindowsWorkerCmd(binPath, origin, backend string) string {
	return fmt.Sprintf("@echo off\r\n%s -worker-once -server %s -worker-backend %s -worker-max %d\r\n",
		winQuote(binPath), winQuote(origin), winQuote(backend), defaultWorkerMaxJobs)
}

func renderInstallScript(origin string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("set -eu\n\n")
	b.WriteString("SERVER=" + shellQuote(origin) + "\n")
	b.WriteString("CLIENT=\"all\"\n")
	b.WriteString("WORKSPACE=\"\"\n")
	b.WriteString("DEVICE=\"\"\n")
	b.WriteString("BIN_DIR=\"$HOME/.local/bin\"\n")
	b.WriteString("REPO=\"" + defaultReleaseRepo + "\"\n")
	b.WriteString("VERSION=\"latest\"\n")
	b.WriteString("NO_BROWSER=\"\"\n")
	b.WriteString("WORKER_BACKEND=\"auto\"\n\n")
	b.WriteString(`while [ "$#" -gt 0 ]; do
  case "$1" in
    --client) CLIENT="$2"; shift 2 ;;
    --workspace) WORKSPACE="$2"; shift 2 ;;
    --device) DEVICE="$2"; shift 2 ;;
    --bin-dir) BIN_DIR="$2"; shift 2 ;;
    --repo) REPO="$2"; shift 2 ;;
    --version) VERSION="$2"; shift 2 ;;
    --worker-backend) WORKER_BACKEND="$2"; shift 2 ;;
    --no-worker) WORKER_BACKEND="off"; shift 1 ;;
    --no-browser) NO_BROWSER="-no-browser"; shift 1 ;;
    -h|--help)
      echo "Usage: install.sh [--client codex|antigravity|all] [--device NAME] [--workspace DIR] [--bin-dir DIR] [--worker-backend auto|codex|antigravity|off] [--no-worker] [--repo OWNER/REPO] [--version TAG] [--no-browser]"
      exit 0
      ;;
    *) echo "Unknown option: $1" >&2; exit 1 ;;
  esac
done

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac
case "$OS" in
  darwin|linux) ;;
  *) echo "Unsupported OS: $OS" >&2; exit 1 ;;
esac

mkdir -p "$BIN_DIR"
TARGET="$BIN_DIR/verblore"

download_release() {
  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "$TMP_DIR"' EXIT INT TERM
  ASSET="verblore_${OS}_${ARCH}.tar.gz"
  if [ "$VERSION" = "latest" ]; then
    BASE_URL="https://github.com/${REPO}/releases/latest/download"
  else
    BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
  fi
  echo "正在下载 Verblore (${OS}/${ARCH})..."
  curl -fsSL "${BASE_URL}/${ASSET}" -o "${TMP_DIR}/${ASSET}" || return 1
  if curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"; then
    EXPECTED="$(awk -v f="$ASSET" '$2 == f {print $1; exit}' "${TMP_DIR}/checksums.txt")"
    if [ -n "$EXPECTED" ]; then
      if command -v shasum >/dev/null 2>&1; then
        ACTUAL="$(shasum -a 256 "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
      elif command -v sha256sum >/dev/null 2>&1; then
        ACTUAL="$(sha256sum "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
      else
        ACTUAL=""
      fi
      if [ -n "$ACTUAL" ] && [ "$ACTUAL" != "$EXPECTED" ]; then
        echo "校验和验证失败，已中止安装。" >&2
        return 1
      fi
    fi
  fi
  tar -xzf "${TMP_DIR}/${ASSET}" -C "$TMP_DIR" verblore
  install -m 0755 "${TMP_DIR}/verblore" "$TARGET"
  rm -rf "$TMP_DIR"
  trap - EXIT INT TERM
  return 0
}

if ! download_release; then
  if command -v go >/dev/null 2>&1; then
    echo "未找到预编译 Release，回退使用 go install..."
    GOBIN="$BIN_DIR" go install "github.com/${REPO}/cmd/verblore@latest"
  else
    echo "下载 Verblore 预编译包失败且本机未安装 Go。请先在 GitHub Releases 发布版本或手动复制 verblore 二进制至 $TARGET。" >&2
    exit 1
  fi
fi

echo "正在完成授权与客户端接入 (${CLIENT})..."
set -- -setup -server "$SERVER" -mcp-client "$CLIENT" -worker-backend "$WORKER_BACKEND"
if [ -n "$DEVICE" ]; then
  set -- "$@" -device "$DEVICE"
fi
if [ -n "$WORKSPACE" ]; then
  set -- "$@" -workspace "$WORKSPACE"
fi
if [ -n "$NO_BROWSER" ]; then
  set -- "$@" "$NO_BROWSER"
fi
"$TARGET" "$@"

case ":${PATH}:" in
  *":${BIN_DIR}:"*) ;;
  *) echo "提示：可将 ${BIN_DIR} 加入 PATH（如 export PATH=\"${BIN_DIR}:\$PATH\"）。" ;;
esac
`)
	return b.String()
}

func serveInstallScript(auth *accessControl) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := auth.requestOrigin(r)
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		w.Header().Set("Content-Disposition", "inline; filename=install.sh")
		_, _ = w.Write([]byte(renderInstallScript(origin)))
	}
}

func renderPowerShellInstallScript(origin string) string {
	var b strings.Builder
	b.WriteString("param(\r\n")
	b.WriteString("  [string]$Server = " + psSingleQuote(origin) + ",\r\n")
	b.WriteString("  [string]$Client = 'all',\r\n")
	b.WriteString("  [string]$Device = '',\r\n")
	b.WriteString("  [string]$Workspace = '',\r\n")
	b.WriteString("  [string]$BinDir = (Join-Path $env:LOCALAPPDATA 'Verblore\\bin'),\r\n")
	b.WriteString("  [string]$Repo = '" + defaultReleaseRepo + "',\r\n")
	b.WriteString("  [string]$Version = 'latest',\r\n")
	b.WriteString("  [string]$WorkerBackend = 'auto',\r\n")
	b.WriteString("  [switch]$NoWorker,\r\n")
	b.WriteString("  [switch]$NoBrowser\r\n")
	b.WriteString(")\r\n")
	b.WriteString(`$ErrorActionPreference = 'Stop'
if ($NoWorker) { $WorkerBackend = 'off' }

$archRaw = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
switch ($archRaw) {
  'x64' { $arch = 'amd64' }
  'arm64' { $arch = 'arm64' }
  default { throw "Unsupported Windows architecture: $archRaw" }
}

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
$target = Join-Path $BinDir 'verblore.exe'

function Install-Release {
  $tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("verblore-" + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Force -Path $tmp | Out-Null
  try {
    $asset = "verblore_windows_${arch}.zip"
    if ($Version -eq 'latest') {
      $baseUrl = "https://github.com/$Repo/releases/latest/download"
    } else {
      $baseUrl = "https://github.com/$Repo/releases/download/$Version"
    }
    $zipPath = Join-Path $tmp $asset
    Write-Host "正在下载 Verblore (windows/$arch)..."
    Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/$asset" -OutFile $zipPath
    try {
      $sumPath = Join-Path $tmp 'checksums.txt'
      Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/checksums.txt" -OutFile $sumPath
      $line = Select-String -Path $sumPath -Pattern ("\s" + [regex]::Escape($asset) + "$") | Select-Object -First 1
      if ($line) {
        $expected = ($line.Line.Trim() -split '\s+')[0].ToLowerInvariant()
        $actual = (Get-FileHash -Algorithm SHA256 -Path $zipPath).Hash.ToLowerInvariant()
        if ($expected -and $actual -ne $expected) {
          throw "校验和验证失败，已中止安装。"
        }
      }
    } catch {
      if ($_.Exception.Message -like '*校验和*') { throw }
    }
    Expand-Archive -Path $zipPath -DestinationPath $tmp -Force
    Copy-Item -Path (Join-Path $tmp 'verblore.exe') -Destination $target -Force
    return $true
  } catch {
    return $false
  } finally {
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $tmp
  }
}

if (-not (Install-Release)) {
  if (Get-Command go -ErrorAction SilentlyContinue) {
    Write-Host '未找到预编译 Release，回退使用 go install...'
    $prevGoBin = $env:GOBIN
    $env:GOBIN = $BinDir
    try {
      & go install "github.com/$Repo/cmd/verblore@latest"
    } finally {
      $env:GOBIN = $prevGoBin
    }
  } else {
    throw "下载 Verblore 预编译包失败且本机未安装 Go。请先在 GitHub Releases 发布版本或手动复制 verblore.exe 至 $target。"
  }
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath -notlike "*$BinDir*") {
  $newPath = if ([string]::IsNullOrWhiteSpace($userPath)) { $BinDir } else { "$userPath;$BinDir" }
  [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
  $env:Path = "$BinDir;$env:Path"
}

Write-Host "正在完成授权与客户端接入 ($Client)..."
$setupArgs = @('-setup', '-server', $Server, '-mcp-client', $Client, '-worker-backend', $WorkerBackend)
if ($Device) { $setupArgs += @('-device', $Device) }
if ($Workspace) { $setupArgs += @('-workspace', $Workspace) }
if ($NoBrowser) { $setupArgs += '-no-browser' }
& $target @setupArgs
Write-Host "提示：如需同步已有历史会话，可运行：verblore.exe -sync -sync-once -server $Server"
`)
	return b.String()
}

func servePowerShellInstallScript(auth *accessControl) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := auth.requestOrigin(r)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", "inline; filename=install.ps1")
		_, _ = w.Write([]byte(renderPowerShellInstallScript(origin)))
	}
}

func printSetupSummary(r setupReport) {
	fmt.Printf("Verblore 接入完成：%s\n", r.Origin)
	fmt.Printf("本机程序：%s\n", r.Binary)
	if r.Device != "" {
		fmt.Printf("本机设备名：%s（可用 -device <别名> 或 VERBLORE_DEVICE 修改）\n", r.Device)
	}
	fmt.Printf("已配置客户端：%s\n", strings.Join(r.Clients, ", "))
	for _, f := range r.Files {
		fmt.Printf("  - %s\n", f)
	}
	if r.WorkerBackend != "" {
		fmt.Printf("本机 CLI 整理 Worker：%s", r.WorkerBackend)
		if len(r.WorkerDetected) > 0 {
			fmt.Printf("（已检测到可用 CLI：%s）", strings.Join(r.WorkerDetected, ", "))
		} else {
			fmt.Print("（尚未检测到已登录的 codex / agy，安装并登录后自动生效）")
		}
		fmt.Println()
		if r.WorkerSchedule != "" {
			fmt.Printf("  - 定时任务（每 15 分钟静默领单）：%s\n", r.WorkerSchedule)
		}
		fmt.Printf("  - 手动触发整理：%s -worker-once -server %s -worker-backend %s\n", shellQuote(r.Binary), shellQuote(r.Origin), shellQuote(r.WorkerBackend))
	}
	if slices.Contains(r.Clients, "codex") {
		fmt.Println("下一步（Codex）：打开 Codex 的 /hooks 或「设置 → Hooks」，核对并信任 Verblore Hook（enabled=true, trustStatus=trusted）。")
	}
	if slices.Contains(r.Clients, "antigravity") {
		fmt.Println("下一步（Antigravity）：重新加载窗口以生效 MCP 与全局 Hook。")
	}
	fmt.Printf("如需按项目补传历史会话，可运行：\n  %s -sync -sync-once -server %s -workspace /你的项目绝对路径\n", shellQuote(r.Binary), shellQuote(r.Origin))
}
