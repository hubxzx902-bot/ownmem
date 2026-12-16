package verblore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const defaultReleaseRepo = "hubxzx902-bot/verblore"

type setupOptions struct {
	Server    string
	Port      int
	Client    string
	Workspace string
	NoBrowser bool
	SkipLogin bool
	Binary    string
	Home      string
}

type setupReport struct {
	Origin  string
	Binary  string
	Clients []string
	Files   []string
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
	origin, _, err := normalizeServerOrigin(opts.Server, opts.Port)
	if err != nil {
		return setupReport{}, err
	}
	isRemote := strings.TrimSpace(opts.Server) != ""
	workspace := strings.TrimSpace(opts.Workspace)
	if workspace != "" {
		resolved, e := filepath.EvalSymlinks(workspace)
		if e != nil || !filepath.IsAbs(resolved) || resolved == "/" {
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

	report := setupReport{Origin: origin, Binary: binPath, Clients: targets}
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
		hookParts := []string{shellQuote(binPath), "-hook", platform}
		if workspace != "" {
			hookParts = append(hookParts, "-workspace", shellQuote(workspace))
		}
		for _, f := range targetFlags {
			hookParts = append(hookParts, shellQuote(f))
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
	return report, nil
}

func renderInstallScript(origin string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("set -eu\n\n")
	b.WriteString("SERVER=" + shellQuote(origin) + "\n")
	b.WriteString("CLIENT=\"all\"\n")
	b.WriteString("WORKSPACE=\"\"\n")
	b.WriteString("BIN_DIR=\"$HOME/.local/bin\"\n")
	b.WriteString("REPO=\"" + defaultReleaseRepo + "\"\n")
	b.WriteString("VERSION=\"latest\"\n")
	b.WriteString("NO_BROWSER=\"\"\n\n")
	b.WriteString(`while [ "$#" -gt 0 ]; do
  case "$1" in
    --client) CLIENT="$2"; shift 2 ;;
    --workspace) WORKSPACE="$2"; shift 2 ;;
    --bin-dir) BIN_DIR="$2"; shift 2 ;;
    --repo) REPO="$2"; shift 2 ;;
    --version) VERSION="$2"; shift 2 ;;
    --no-browser) NO_BROWSER="-no-browser"; shift 1 ;;
    -h|--help)
      echo "Usage: install.sh [--client codex|antigravity|all] [--workspace DIR] [--bin-dir DIR] [--repo OWNER/REPO] [--version TAG] [--no-browser]"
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
set -- -setup -server "$SERVER" -mcp-client "$CLIENT"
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

func printSetupSummary(r setupReport) {
	fmt.Printf("Verblore 接入完成：%s\n", r.Origin)
	fmt.Printf("本机程序：%s\n", r.Binary)
	fmt.Printf("已配置客户端：%s\n", strings.Join(r.Clients, ", "))
	for _, f := range r.Files {
		fmt.Printf("  - %s\n", f)
	}
	if slices.Contains(r.Clients, "codex") {
		fmt.Println("下一步（Codex）：打开 Codex 的 /hooks 或「设置 → Hooks」，核对并信任 Verblore Hook（enabled=true, trustStatus=trusted）。")
	}
	if slices.Contains(r.Clients, "antigravity") {
		fmt.Println("下一步（Antigravity）：重新加载窗口以生效 MCP 与全局 Hook。")
	}
	fmt.Printf("如需按项目补传历史会话，可运行：\n  %s -sync -sync-once -server %s -workspace /你的项目绝对路径\n", shellQuote(r.Binary), shellQuote(r.Origin))
}
