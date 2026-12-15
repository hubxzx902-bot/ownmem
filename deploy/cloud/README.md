# Ownmem 云端轻量部署（1–2 vCPU / 1–2 GB RAM）

本方案面向低配 Linux 云服务器（如 1C2G / 2C2G / Lightsail 2C4G），将**轻量存储索引核心**与**算力密集型模型推理**彻底解耦：

- **常驻内存 < 150 MiB**（Go 单二进制 + SQLite + Int8 量化向量缓存 + Caddy 自动 HTTPS），无本地 Ollama / MLX 进程，不会打光低配云机 CPU 突发额度，也不会 OOM。
- **全功能可用**：Embedding（向量检索 + Hook 语义召回）、Reranker（精排 API）、自动整理与乐观合并（外部低价 LLM API）全部受月度预算（默认 ¥10/月，个人日常实测约 ¥1–¥5/月）硬控。
- **跨设备直连**：通过 `-public-url https://<域名>` 原生支持手机浏览器、升级版 Chrome 扩展、ChatGPT / Claude Remote MCP 以及开发机 `ownmem -sync` 增量同步，无需长期挂 SSH 隧道。
- **Linux 容器兼容**：镜像基于 Alpine 并内置 `poppler-utils`（`pdftotext`），云端上传 PDF 可直接提取文本。

## 资源预算对比

| 方案 | 推荐云机配置 | 内存占用 | 重排与自动整理 | 月均估算成本 |
| --- | --- | --- | --- | --- |
| 本方案（轻核心 + 外部 API） | 1–2 vCPU / 1–2 GB RAM | ~120–180 MiB | 全部可用（外部 API + 预算闸门） | 主机 5–10 美元 + API ¥1–¥5 |
| [Lightsail 本地 Ollama 方案](../lightsail/README.md) | 2 vCPU / 4 GB RAM | ~2.5–3.2 GiB | 重排/自动提炼受限 | 主机 24 美元 |

## 快速启动

1. 将域名（例如 `mem.example.com`）A 记录解析到云服务器公网 IP，放行入站 `80` / `443` 端口。
2. 在服务器克隆或上传 Ownmem 源码后执行：

```sh
set -eu
export OWNMEM_DOMAIN=mem.example.com
export OWNMEM_ROOT=/srv/ownmem

sudo install -d -m 0700 -o 65532 -g 65532 "$OWNMEM_ROOT/data" "$OWNMEM_ROOT/tmp"
sudo install -m 0600 -o 65532 -g 65532 deploy/cloud/settings.cloud.json "$OWNMEM_ROOT/data/settings.json"
docker compose -f deploy/cloud/compose.yaml up -d --build
```

3. 打开 `https://mem.example.com/`，用 `$OWNMEM_ROOT/data/auth/settings.json` 中的 `access_token` 注册唯一账户并登录。
4. 进入「记忆库设置 → 模型与用量」：
   - 分别填写向量服务、重排服务、内容整理模型的 API Key，并将三者模式切换为「外部 API」；
   - 勾选「启用自动整理与乐观合并」，设置月度预算上限（如 `10` 元）后保存并点击测试。
5. 在本地开发机（Mac / Linux）连接云端 Ownmem：

```sh
# 1) 浏览器 OAuth 授权本机适配器
./bin/ownmem -mcp-login -mcp-client codex -server https://mem.example.com
./bin/ownmem -mcp-login -mcp-client antigravity -server https://mem.example.com

# 2) 运行跨设备会话同步守护进程（覆盖 Codex / Antigravity / Claude Code）
./bin/ownmem -sync -mcp-client codex -server https://mem.example.com
```

6. 网页端 AI（ChatGPT / Gemini / Claude / DeepSeek）安装扩展后，在扩展弹窗填写 `https://mem.example.com` 与会话密钥即可一键抓取整段对话或快捷召回注入。
