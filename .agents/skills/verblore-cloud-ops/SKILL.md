---
name: verblore-cloud-ops
description: 连接并操作 Verblore 远程云服务器（查看状态与日志、安全部署/重建容器、重启服务、触发快照备份与线上接口验收）。当用户要求检查云端 Verblore 状态、查看线上日志、更新/部署远程服务、重启容器或操作云主机上的 Verblore 项目时使用。
---

# Verblore 云端服务器运维与部署

本技能将远程连接与运维 Verblore 云端实例封装为仓库内标准能力，所有操作统一通过 [scripts/cloud_ops.sh](../../../scripts/cloud_ops.sh) 执行。

## 1. 配置来源与安全红线

- **本机私密配置**：连接信息仅存放在仓库内被 `.gitignore` 忽略的 `.local/cloud.env`（权限 `0600`），模板见 [deploy/cloud/cloud.env.example](../../../deploy/cloud/cloud.env.example)。
- **禁止泄密**：严禁将个人服务器公网 IP、个人域名、SSH 私钥路径或远程 `settings.json` / `auth/settings.json` 内容写入任何受 Git 跟踪的文件或输出到对话中。
- **保护线上数据与覆写配置**：同步代码仅同步 `cmd/`、`internal/`、`web/`、`go.mod`、`go.sum`、`Dockerfile`，严禁覆盖远端 `deploy/cloud/.env`、额外 Compose 覆写文件（如 `compose.ollama.yaml`）或数据目录 `/srv/verblore/data`。

## 2. 标准操作命令

在仓库根目录执行：

| 场景 | 命令 |
| --- | --- |
| 检查容器健康、主机资源与线上 HTTPS 接口 | `scripts/cloud_ops.sh status` |
| 查看服务日志（默认 `verblore` 最近 50 行） | `scripts/cloud_ops.sh logs [verblore\|caddy\|ollama] [行数]` |
| 从干净 `HEAD` 安全部署并重建 `verblore`（推荐，防带入未提交脏改动） | `scripts/cloud_ops.sh deploy --from-head` |
| 从当前工作区源码部署并重建 `verblore` | `scripts/cloud_ops.sh deploy` |
| 重启单个服务 | `scripts/cloud_ops.sh restart [verblore\|caddy\|ollama]` |
| 在远端立即生成明文 SQLite 快照并列出近期备份 | `scripts/cloud_ops.sh backup` |
| 执行只读或一次性远端命令 | `scripts/cloud_ops.sh ssh '<command>'` |

## 3. 部署前后检查清单

1. **部署前**：先确认本次改动已在本地通过 `AGENTS.md` 要求的验证门禁（`make check`、`go test -race ./...` 等）；若当前工作区存在其他未提交的无关改动（尤其是未确认的数据库 Schema 升级），必须先提交本次改动或使用 `scripts/cloud_ops.sh deploy --from-head`。
2. **部署后**：确认 `verblore` 容器状态达到 `(healthy)`，并核对 `status` 输出中的 `/api/auth/status` 与 `/install.sh` 线上验收结果。
3. **汇报口径**：明确区分本地测试、GitHub 推送状态、远端容器构建重启与线上 HTTPS 验收结果。
