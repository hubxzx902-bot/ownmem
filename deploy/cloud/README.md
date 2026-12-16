# Verblore 云端轻量部署（1–2 vCPU / 1–2 GB RAM）

本方案面向低配 Linux 云服务器（如 1C2G / 2C2G / Lightsail 2C4G），将**轻量存储索引核心**与**算力密集型模型推理**彻底解耦：

- **常驻内存 < 150 MiB**（Go 单二进制 + SQLite + Int8 量化向量缓存 + Caddy 自动 HTTPS），无本地 Ollama / MLX 进程，不会打光低配云机 CPU 突发额度，也不会 OOM。
- **全功能可用**：Embedding（向量检索 + Hook 语义召回）、Reranker（精排 API）、自动整理与乐观合并（外部低价 LLM API）全部受月度预算（默认 ¥10/月，个人日常实测约 ¥1–¥5/月）硬控。
- **跨设备直连**：通过 `-public-url https://<域名>` 原生支持手机浏览器、升级版 Chrome 扩展、ChatGPT / Claude Remote MCP 以及开发机 `verblore -sync` 增量同步，无需长期挂 SSH 隧道。
- **开箱即用公网运维基线**：镜像内置容器健康检查（`/verblore -healthcheck` → 仅本机回环可读的 `/healthz`）、Caddy 透传真实 IP 后的按 IP 登录限流与 HSTS 响应头，以及**内置自动明文滚动备份**（无需宿主机配置 cron，容器默认每 24 小时执行一次 `VACUUM INTO` 原子明文 SQLite 快照写入 `/data/backups/verblore-*.sqlite`，自动保留最近 7 份，不包含 `auth/` 与 `settings.json`）。
- **Linux 容器兼容**：镜像基于 Alpine 并内置 `poppler-utils`（`pdftotext`），云端上传 PDF 可直接提取文本。

## 资源预算对比

| 方案 | 推荐云机配置 | 内存占用 | 重排与自动整理 | 月均估算成本 |
| --- | --- | --- | --- | --- |
| 本方案（轻核心 + 外部 API） | 1–2 vCPU / 1–2 GB RAM | ~120–180 MiB | 全部可用（外部 API + 预算闸门） | 主机 5–10 美元 + API ¥1–¥5 |
| [Lightsail 本地 Ollama 方案](../lightsail/README.md) | 2 vCPU / 4 GB RAM | ~2.5–3.2 GiB | 重排/自动提炼受限 | 主机 24 美元 |

## 快速启动

1. 将域名（例如 `mem.example.com`）A 记录解析到云服务器公网 IP，放行入站 `80` / `443` 端口。
2. 在服务器克隆或上传 Verblore 源码后执行：

```sh
set -eu
export VERBLORE_DOMAIN=mem.example.com
export VERBLORE_ROOT=/srv/verblore

sudo install -d -m 0700 -o 65532 -g 65532 "$VERBLORE_ROOT/data" "$VERBLORE_ROOT/tmp"
sudo install -m 0600 -o 65532 -g 65532 deploy/cloud/settings.cloud.json "$VERBLORE_ROOT/data/settings.json"
docker compose -f deploy/cloud/compose.yaml up -d --build
```

3. 打开 `https://mem.example.com/`，用 `$VERBLORE_ROOT/data/auth/settings.json` 中的 `access_token` 注册唯一账户并登录。
4. 进入「记忆库设置 → 模型与用量」：
   - 分别填写向量服务、重排服务、内容整理模型的 API Key，并将三者模式切换为「外部 API」；
   - 勾选「启用自动整理与乐观合并」，设置月度预算上限（如 `10` 元）后保存并点击测试。
5. 在本地开发机（Mac / Linux）连接云端 Verblore：

```sh
# 1) 浏览器 OAuth 授权本机适配器
./bin/verblore -mcp-login -mcp-client codex -server https://mem.example.com
./bin/verblore -mcp-login -mcp-client antigravity -server https://mem.example.com

# 2) 运行跨设备会话同步守护进程（覆盖 Codex / Antigravity / Claude Code）
./bin/verblore -sync -mcp-client codex -server https://mem.example.com
```

6. 网页端 AI（ChatGPT / Gemini / Claude / DeepSeek）安装扩展后，在扩展弹窗填写 `https://mem.example.com` 与会话密钥即可一键抓取整段对话或快捷召回注入。

## 内置定时明文备份（免宿主机配置）

- 容器启动后默认每 `24h` 在 `$VERBLORE_ROOT/data/backups/` 生成一份一致性明文 SQLite 快照（`verblore-YYYYMMDD-HHMMSS.sqlite`，权限 `0600`），仅在新快照原子落盘成功后清理超出保留份数（默认 `7` 份）的旧快照；容器重启会检查最新快照时间，不会因重启漏备或重复刷盘。
- 备份状态可在网页「记忆库设置 → 自动记忆 → 记忆健康度与长期维护」直接查看。如需调整周期或份数，可在启动前设置 `VERBLORE_BACKUP_INTERVAL`（传 `0` 关闭）与 `VERBLORE_BACKUP_KEEP`。
- 快照与主库一致保持明文可读（可用 `sqlite3 -readonly` 直接打开），不包含 `auth/` 凭据与 `settings.json` 密钥。

## 本机一键远程运维与更新部署

将 [cloud.env.example](cloud.env.example) 复制为仓库内被 `.gitignore` 忽略的 `.local/cloud.env`（权限 `0600`）并填写云主机信息后，即可在本机仓库根目录直接执行：

```sh
./scripts/cloud_ops.sh status            # 检查容器健康、资源与线上 HTTPS 接口
./scripts/cloud_ops.sh logs verblore 80    # 查看云端服务日志
./scripts/cloud_ops.sh deploy --from-head # 从干净 HEAD 同步源码并重建重启 verblore（保留远端 .env 与 /srv/verblore/data）
./scripts/cloud_ops.sh backup            # 远端立即生成明文 SQLite 快照
```

项目内置技能 [.agents/skills/verblore-cloud-ops/SKILL.md](../../.agents/skills/verblore-cloud-ops/SKILL.md) 也会自动引导 Codex / Antigravity 通过该脚本执行远程查看与部署。
