# 验收与辅助脚本说明

本目录包含自动化端到端验收脚本、Apple Silicon 本地重排边车服务以及本机辅助工具。所有验收脚本均创建独立临时目录与随机回环端口，**不会读写或污染 `.local/experience/` 或默认 `./data/`**。

## 端到端验收脚本

| 脚本 | 验收范围 | 运行方式 |
| --- | --- | --- |
| `check_ui.cjs` | Playwright 浏览器全链路：首次注册/登录/退出、项目概览、历史修订、导入、检索、归档删除、设置与移动端视口 | `make build && node scripts/check_ui.cjs` |
| `check_mcp_auth.cjs` | 本机 OAuth2 PKCE 浏览器授权、拒绝、回调 Cookie 隔离、双客户端复用、令牌续期与撤销 | `make build && node scripts/check_mcp_auth.cjs` |
| `check_automation.py` | Codex / Antigravity Hook JSON、去重、全局 Stop 队列、工作区绑定开关、MCP 工具与离线 fail-open | `make build && python3 scripts/check_automation.py` |
| `check_codex.py` | 在隔离样例库上调用真实 Codex CLI 验证 MCP 工具契约与结果定位 | `python3 scripts/check_codex.py --port <隔离端口> --expect 保留冲突副本` |
| `check_reranker.cjs` | 真实 Ollama + 本地 Qwen3 重排边车联调、设置测试、Web/MCP 一致性与故障回退 | `node scripts/check_reranker.cjs 11478 17838` |
| `check_summary.py` | 独立临时库测试本地 Ollama（如 `qwen3:4b`）要点提炼与待确认事项提取 | `python3 scripts/check_summary.py --ollama-port 11478` |

## 本机辅助工具与边车

| 文件 / 目录 | 用途 |
| --- | --- |
| `configure_hooks.py` | 安全合并当前项目的 `.codex/hooks.json` 与 `.agents/hooks.json`（不触碰全局客户端配置） |
| `demo.command` | Mac 一键启动体验脚本（优先打开已有体验库，否则在 `.local/demo/` 导入合成样例） |
| `extract.swift` | macOS 可选 Vision OCR 与 PDFKit 文字提取源码（`make build` 自动编译至 `bin/verblore-extract`） |
| `save_text.py` / `save-clipboard.command` | Mac 命令行与双击剪贴板快速保存脚本 |
| `make_sample.py` | 生成合成测试会话样例 |
| `reranker/` | Apple Silicon MLX `Qwen3-Reranker-0.6B` 准备脚本与 HTTP 边车（详见 [docs/reranker.md](../docs/reranker.md)） |
