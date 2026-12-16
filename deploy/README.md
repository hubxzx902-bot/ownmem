# Verblore 部署方案总览

Verblore 始终保持「单 Go 二进制 + 单文件 SQLite + 内嵌网页」架构，支持按算力和网络条件选择三种部署形态：

| 方案 | 适用场景 | 推荐配置 | 内存占用 | 远程与云端 AI 接入 | 文档与模板 |
| --- | --- | --- | --- | --- | --- |
| **1. 本机运行（默认）** | Mac 本地开发、隐私零外发 | 本机 Mac（可选 Ollama + MLX） | Go < 80 MiB；Ollama ~1.1 GiB；MLX ~1.3–1.8 GiB | 仅回环 `127.0.0.1:17836` | [README.md](../README.md#运行方式) · [compose.yaml](../compose.yaml) |
| **2. 云端轻核心 + 外部 API（云端推荐）** | 脱离本机 Mac、手机与多端直连、ChatGPT/Claude Remote MCP | 1–2 vCPU / 1–2 GB RAM Linux | **< 150 MiB**（Go + SQLite + Int8 缓存 + Caddy） | 自有域名自动 HTTPS（`-public-url`）+ OAuth2 PKCE | [deploy/cloud/README.md](cloud/README.md) |
| **3. Lightsail 私网单机 + 本地 Ollama** | 坚持无域名、无公网端口、仅走 SSH 隧道与本地向量模型 | 2 vCPU / 4 GB RAM Linux | ~2.5–3.2 GiB（含 Ollama） | 固定 IP + `ssh -L` 端口转发 | [deploy/lightsail/README.md](lightsail/README.md) |

## 选型建议

- **只要准备上云服务器，优先选 `deploy/cloud/`**：个人单用户每日增量不大，Embedding + Rerank + 自动整理全走兼容 API 月均仅约 ¥1–¥5，主机成本可压到 5–10 美元/月且零 OOM，还能同时解锁手机 PWA、Chrome 扩展直连、Remote MCP 和开发机 `verblore -sync`。
- **对极少数高敏项目坚持零外发**：可在个人 Mac 运行独立本地实例（默认全链路仅回环），与云端常规记忆库物理隔离。
