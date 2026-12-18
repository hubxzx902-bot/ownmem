# Verblore 系统架构说明

本文档面向 Verblore 维护者以及在本仓库协作开发的 Coding Agent（Codex、Antigravity 等），用于快速定位目录结构、模块边界、数据库模型、关键数据流、安全策略与接口清单。

---

## 1. 核心架构原则与不变量

1. **单二进制、零运行时依赖**：Go 1.25（`cmd/verblore` + `internal/verblore` + `web/embed.go`）+ 纯 Go SQLite（`modernc.org/sqlite`，无 CGO）+ 内嵌原生 HTML/CSS/ESM JavaScript（无前端打包链、无外链 CDN）。Go 核心常驻内存 < 150 MiB，既可本机运行，也可在 1–2 GB 云主机稳定部署。
2. **单连接确定性写入**：[store_core.go](../internal/verblore/store_core.go) 通过 `db.SetMaxOpenConns(1)`、WAL 模式、`PRAGMA foreign_keys = ON`、`PRAGMA secure_delete = ON` 保证 SQLite 事务与触发器顺序确定；任何模型推理或远程 HTTP 请求（Embedding、Reranker、Consolidation、Summary）都必须在释放 SQLite 连接或事务后执行。
3. **原文与衍生严格分层，自动变更全程可撤销**：
   - 原始消息存于 `memories.body`（UTF-8 JSON 数组），结构化结论存于 `insights` 并锚定到 `(memory, start_seq, end_seq, anchor)`。
   - 触发器 `recheck_evidence` 在 `memories.body` 更新时将关联 `insights.valid` 置 0；`invalidate_summary` 自动清除过期摘要。
   - 用户显式 `confirmed` 与 `locked` 项优先级最高；开启 `autoConsolidate` 时，后台上下文感知整理可写入 `inferred`（自动生效、带 `[自动整理]` 标注）、跨会话二次印证晋升 `confirmed` 或替换未锁定旧项，遇 `locked` 必挂起为 `candidate` 冲突，所有自动变更记入 `insight_events` 支持一键回滚。
4. **不做内置聊天，默认本机闭环，支持显式云端 HTTPS**：默认限定回环 Host/Origin；显式启动 `-public-url https://<域名>` 时放行该唯一可信域名与远程 OAuth 回调。Hook 路径仅查活跃结构化条目及其轻量内存向量缓存，所有异常均 fail-open 返回 `{}`。
5. **删除防回流**：删除记录写入 `removed(id)` 墓碑表，旧导出包重复导入或跨设备同步重放均不会复活已删条目；孤立附件与孤立向量由触发器及定时清理回收。

---

## 2. 仓库目录结构

```text
verblore/
├── AGENTS.md                 # 仓库开发红线、验证门禁与 Verblore MCP 使用规范
├── Dockerfile                # 多阶段构建（Go 1.25 + Alpine 3.21 + poppler-utils）
├── Makefile                  # build / start / check / test-race / docker / demo / benchmark
├── README.md                 # 项目总览与快速上手
├── compose.yaml              # 本机 Docker Compose
├── go.mod / go.sum
├── cmd/
│   └── verblore/
│       └── main.go           # 极简 CLI 入口 -> verblore.Run()
├── internal/
│   └── verblore/               # 核心后端包（按业务域前缀整齐组织）
│       ├── server_*.go       # 启动装配、安全中间件、模型配置与预算账本
│       ├── auth_*.go         # 单账户认证、OAuth2 PKCE、授权持久化、本机适配器
│       ├── store_*.go        # SQLite v6 存取、版本、附件、时间轴、片段索引
│       ├── ingest_*.go       # 多平台导入、收件箱、Markdown/移动端解析、文字提取
│       ├── recall_*.go       # FTS5/向量混合检索、Int8 缓存、重排、语义护栏召回
│       ├── knowledge_*.go    # 结构化结论、上下文整理、生命周期维护、项目与讨论
│       ├── agent_*.go        # MCP 服务、Hook、本机采集、跨设备同步、业务 API
│       └── *_test.go         # 全量 Go 单元与集成测试
├── web/
│   ├── embed.go              # `package web` 导出 `web.Files` (embed.FS)
│   ├── extension/            # 双向 Chrome 扩展（固定扩展 ID，含页面内浮出提醒与静默同步 `content.js`）
│   ├── vendor/               # 离线内嵌 markdown-it
│   └── *.html / *.tmpl / *.js / *.css / *.svg / *.txt
├── deploy/
│   ├── README.md             # 部署方案选型总览
│   ├── cloud/                # 1–2 GB 云机 + Caddy HTTPS + 预算外部 API 模板
│   └── lightsail/            # 2C4G 私网单机 + 本地 Ollama 模板
├── docs/                     # 架构、分平台方案、采集接入、重排、需求与验收文档
├── scripts/                  # 验收脚本、本地 MLX 重排边车与 Mac 快捷工具
├── benchmark/                # 中文召回与 Hook 评测套件
└── examples/                 # 合成示例对话
```

---

## 3. 核心模块地图（`internal/verblore/`）

### 3.1 服务装配、认证与配置
| 文件 | 职责 |
| --- | --- |
| [cmd/verblore/main.go](../cmd/verblore/main.go) | 可执行文件入口，调用 `verblore.Run()` |
| [server_app.go](../internal/verblore/server_app.go) | CLI 参数解析（服务、`-public-url`、`-server`、`-hook`、`-flush-spool`、`-worker-once`/`-worker-backend`/`-worker-model`/`-worker-max`/`-worker-timeout`/`-worker-force`、`-setup`、`-device`、`-sync`、`-resume`、`-resume-batch`、`-project`、`-sync-new-only`、`-mcp-login`、`-mcp-stdio`、`-bind-project`、`-remote`、`-backup`、`-backup-interval`/`-backup-keep`/`-backup-dir`/`-backup-key-file`/`-generate-backup-key`/`-decrypt-backup`/`-out`、`-healthcheck`、`-repair-times`）、HTTP 路由装配（含 `X-Verblore-Device` 请求设备透传、`/mobile`、`GET /install.sh`、`GET /install.ps1`、`GET /api/sync/status`、`GET /api/sessions`）、响应 `gzip` 压缩与内嵌静态资源 `ETag` 缓存、安全响应头与七大后台协程（含音频转写 `mediaLoop`）生命周期管理 |
| [server_settings.go](../internal/verblore/server_settings.go) | 私有配置文件 `settings.json`（`0600`）读写、Embedding / Reranker / Summary（支持 `local`/`external`/`worker`/`cli`/`off`，其中 `cli` 支持服务端同机直接拉起 `codex`/`agy` CLI）/ Transcribe（音频转写：`off`/`local`/`worker`/`external`）与多套已保存模型配置校验、`autoConsolidate` / `autoRouteProject` 开关、人民币月度预算预留与缓存感知结算（`spend` 表） |
| [auth_access.go](../internal/verblore/auth_access.go)、[auth_oauth.go](../internal/verblore/auth_oauth.go)、[auth_grants.go](../internal/verblore/auth_grants.go)、[auth_scope.go](../internal/verblore/auth_scope.go) | 单账户认领与登录、OAuth2 PKCE 与按空间可见性授权（`work`/`personal`/`casual`/`vault`，默认老授权不含 `vault`）、移动端/快捷指令专用仅写令牌（`WriteOnly`）、请求级 Fail-Closed 空间过滤器（`scopeSQL`）与 `vault`/`no_external` 第三方 API 禁外发硬保护 |
| [auth_adapter.go](../internal/verblore/auth_adapter.go) | `-mcp-login` 浏览器授权（同时支持本机端口与 `-server https://...`）、凭据保管与目录锁串行续期 |

### 3.2 存储与多源导入
| 文件 | 职责 |
| --- | --- |
| [store_core.go](../internal/verblore/store_core.go)、[store_cache.go](../internal/verblore/store_cache.go) | SQLite 初始化（WAL + `synchronous=NORMAL` + 32 MiB 页缓存 + 64 MiB mmap）与 `PRAGMA user_version`（v16 含跨设备任务线 `parent_memory`/`thread_id`、Git 现场与 `bindings.repo_remote`、交接设备与接管 `handoffs.device`/`superseded_by`、短期 `resume_intents` 以及空间隔离/决策复盘/音频转写队列）迁移入口、按作用域隔离的修订号强一致内存读缓存（`readCache`）、查询向量 LRU 缓存（`embedQueryCache`）、基础模型与快照备份 |
| [store_backup.go](../internal/verblore/store_backup.go) | 内置定时 SQLite 滚动备份协程（`backupLoop`）：临时文件 `VACUUM INTO` + 可选纯 Go AES-256-GCM 加密（`-backup-key-file` 生成 `.sqlite.enc`，配 `-decrypt-backup` 离线解密）+ 原子重命名与保留份数裁剪 |
| [store_versions.go](../internal/verblore/store_versions.go) | 同源多版本历史（`versions` 表）、版本查看/切换与跨来源同文合并（`Origins`） |
| [store_attachments.go](../internal/verblore/store_attachments.go) | Schema v8 迁移（`initV8`）、二进制附件与会话引用文件（`blobs` / `asset_links` / `memory_files`）内容寻址去重、安全预览/下载与孤立回收触发器 |
| [store_timeline.go](../internal/verblore/store_timeline.go) | 原始时间解析、`time_source` 追踪、`-repair-times` 历史时间补齐（`restored_times` 表） |
| [store_index.go](../internal/verblore/store_index.go) | 片段切分与 `vectors` 复用键计算 |
| [ingest_batch.go](../internal/verblore/ingest_batch.go)、[ingest_chatgpt.go](../internal/verblore/ingest_chatgpt.go)、[ingest_providers.go](../internal/verblore/ingest_providers.go)、[ingest_gemini.go](../internal/verblore/ingest_gemini.go)、[ingest_notebook.go](../internal/verblore/ingest_notebook.go)、[ingest_mobile.go](../internal/verblore/ingest_mobile.go)、[ingest_markdown.go](../internal/verblore/ingest_markdown.go)、[ingest_inbox.go](../internal/verblore/ingest_inbox.go)、[ingest_extract.go](../internal/verblore/ingest_extract.go)、[ingest_transcribe.go](../internal/verblore/ingest_transcribe.go) | 多平台对话与附件批量导入、自动收件箱扫描（`inboxLoop`）、`/extension.zip` 动态打包、移动端快捷采集（`POST /api/capture/quick` + `/mobile` PWA）、外部文档增量同步（`POST /api/sync/document`）以及异步音频转写管线（`mediaLoop` + 本机 Whisper / 远程 Worker 领单 / 外部 Whisper API，硬保护 `vault` 录音不外发外部 API） |

### 3.3 检索、量化向量缓存、重排与语义召回
| 文件 | 职责 |
| --- | --- |
| [recall_embedding.go](../internal/verblore/recall_embedding.go) | 本地 Ollama 与外部 OpenAI 兼容 `/embeddings` 客户端、后台批量补齐协程（`indexLoop`，优先向量化活跃 `insights`，再补齐 `parts`） |
| [recall_vector_cache.go](../internal/verblore/recall_vector_cache.go) | 按向量最大绝对值缩放的 Int8 量化内存缓存（余弦误差 < 0.005，内存降为 ~1/4），随 `libraryRevision`/`vectorRevision` 自动同步与失效 |
| [recall_query.go](../internal/verblore/recall_query.go) | 中文短语切分、FTS5 查询构建与关键词规范化 |
| [recall_search.go](../internal/verblore/recall_search.go) | FTS5 关键词检索 + Int8 内存向量余弦检索 + 按会话去重与 RRF 融合 + 生命周期评分修正（压低已替代/冷层记忆，回温高频访问）+ 原文锚点定位 |
| [recall_reranker.go](../internal/verblore/recall_reranker.go) | 可选重排客户端：支持 Apple Silicon 本机 `Qwen3-Reranker-0.6B` 与预算受控的外部 `/rerank` API（兼容 SiliconFlow / Jina / Cohere / DashScope），单并发，异常自动回退原排序 |
| [recall_evidence.go](../internal/verblore/recall_evidence.go)、[recall_decision.go](../internal/verblore/recall_decision.go) | MCP `memory_search` 证据装配（`manual` / `auto` 分级门槛）、小表 `insights` 语义召回与防误触护栏；以及决策视角召回（`buildDecisionBrief` / `POST /api/decision/brief`：零模型毫秒级装配现行原则、历史同类决策及踩坑结果、跨时间立场演变、潜在冲突与反方线索和魔鬼代言人框架提示词） |

### 3.4 结构化记忆、生命周期与跨端自动化
| 文件 | 职责 |
| --- | --- |
| [knowledge_core.go](../internal/verblore/knowledge_core.go)、[knowledge_profile.go](../internal/verblore/knowledge_profile.go) | 结构化结论（`insights` 表，含 `decision`/`preference`/`fact`/`goal`/`principle`/`pattern`）创建、核对、锚点校验；自我档案（`GET /api/profile`、`POST /api/profile/statement`）、决策复盘闭环（`decision_reviews` 与教训升格原则）以及存量记忆 CLI/模型自动空间分类（`POST /api/spaces/classify`、`mode='classify'`） |
| [knowledge_derive.go](../internal/verblore/knowledge_derive.go) | 后台上下文感知整理协程（`knowledgeLoop`），读取项目与同线索跨项目活跃结论并执行 `ADD / REINFORCE / SUPERSEDE / NOOP`（硬保护 `locked` 与人工确认记录、禁止 `未分类` 跨会话互替、跨项目线索冲突一律挂起为 `candidate`），在同次调用中顺带标注 `scope="global"`、精炼 `handoffs`、输出实体 `mentions` 及 `retention`（`keep`/`ephemeral`）留存判定；实时同步会话默认 5 分钟静默防抖入队，避免多轮对话重复消耗模型 |
| [knowledge_worker.go](../internal/verblore/knowledge_worker.go)、[agent_worker.go](../internal/verblore/agent_worker.go) | Schema v12 迁移（`initV12`：`knowledge_jobs` 租约列与 `worker_state` 表）、云端受鉴权 Worker 领单/回写/失败释放接口（`POST /api/knowledge/worker/{claim,complete,fail}`）与本机双 CLI 整理执行器（`-worker-once`，统一兼容 `codex exec` 与 `agy -p --output-format json --json-schema`，支持 `auto` 自动探测与跨端限额降级、`VERBLORE_WORKER_SUBPROCESS=1` 防递归熔断与采集哨兵过滤） |
| [knowledge_entities.go](../internal/verblore/knowledge_entities.go) | Schema v9/v11 迁移（`initV9`、`initV11`）、轻量跨端实体/线索聚合（`entities` / `entity_aliases` / `entity_links` 三表与复合外键级联清理）：支持 `object`/`thread`/`custom` 三类、泛化词屏蔽、2 次独立会话指纹激活、身份优先精确召回、跨端原文时间线、合并/解绑/恢复/屏蔽，以及按项目/全库的 0 Token 规则回填（含新建/激活/别名变更自动回扫）与按项目仅线索模型补抽入队 |
| [knowledge_handoff.go](../internal/verblore/knowledge_handoff.go)、[knowledge_resume.go](../internal/verblore/knowledge_resume.go) | Schema v7/v16 跨端与**同 Agent 跨设备**热交接层（`handoffs` 表：写入 0 ms 规则生成 + 复用 `parts` 向量键 + 后台模型精炼，支持设备感知排序、72h 跨设备窗口、Git 分支/未提交数标注、自动接管 `superseded_by` 与手动收尾 `dismiss`）、高重合项目别名建议，以及跨设备/跨软件续聊上下文打包（`buildResumeBundle`：自动附带 Antigravity `task.md`/`implementation_plan.md`/`design.md`/`walkthrough.md` 关联计划文档、Git 现场、任务线进度、交接摘要、关键结论、最近原文摘录与 `resume_intents` 自动续聊锚定） |
| [knowledge_lifecycle.go](../internal/verblore/knowledge_lifecycle.go) | Schema v6/v10 迁移（`initV6`、`initV10`）、6 小时定时维护协程（`lifecycleLoop`：`compact` 冷静期自动归档一次性低价值对话、冷热分层、重复合并、过时目标标记、项目简报刷新）、访问统计、记忆健康度指标（`memoryHealth`）与 `insight_events` 一键回滚 |
| [knowledge_projects.go](../internal/verblore/knowledge_projects.go)、[knowledge_project_match.go](../internal/verblore/knowledge_project_match.go)、[knowledge_workspace.go](../internal/verblore/knowledge_workspace.go) | 工作区绑定（支持本地符号链接核验与云端远端路径规范化）、别名项目家族联动与写入归一、未分类自动识别归类（提及/语义高置信）、跨端 `scope="global"` 通用偏好/事实/目标共享、默认启用的 `autoRouteProject` 跨项目软路由（高置信命中标注 `[项目名]`）、项目概览聚合与近期交接（`recent_handoffs`）及项目 L0 简报（`project_briefs`） |
| [knowledge_discussions.go](../internal/verblore/knowledge_discussions.go)、[knowledge_library.go](../internal/verblore/knowledge_library.go) | 项目「相关讨论」分组聚类、侧栏筛选维度与永久删除前「保留通用经验」事务 |
| [agent_mcp.go](../internal/verblore/agent_mcp.go)、[agent_sessions.go](../internal/verblore/agent_sessions.go) | Streamable HTTP MCP 服务端（`/mcp` 及各客户端路径，全部工具受 Grant 空间作用域强制裁剪），暴露 `memory_sessions`、`memory_overview`、`memory_search`、`memory_get`、`memory_resume`、`memory_profile`、`memory_decision_brief`、`memory_review_decision`、`memory_save`，以及 `GET /api/sync/status` 与 `GET /api/sessions` |
| [agent_device.go](../internal/verblore/agent_device.go)、[agent_resume.go](../internal/verblore/agent_resume.go) | 本机可读设备名管理（`VERBLORE_DEVICE` / `device.json` / hostname）、轻量只读 Git 现场与无凭据 Remote 指纹提取（`detectGitSnapshot`）、Schema v16 迁移与续聊链（`linkThreadChainTx` / `resume_intents`）；以及 `verblore -resume <id\|latest>` 与 `-resume-batch <N>` 跨设备续聊启动器（支持批量将其他设备未收尾活跃交接通过 Antigravity `ConversationService/CreateConversation` 创建为本地新会话） |
| [agent_hooks.go](../internal/verblore/agent_hooks.go)、[agent_client.go](../internal/verblore/agent_client.go) | `-hook codex|antigravity` 与 `-mcp-stdio` 转发器（自动透传 `X-Verblore-Device` 与 Git Remote 指纹，支持 `-server` 指向云端 HTTPS，含 HTTP/2 连接复用与非阻塞并发转发、项目级与全局远程召回/Stop 异步队列直推）；远程 `SessionStart` 走本地 SWR 热缓存（60s 内命中 ~10ms、超 60s 如休眠唤醒时优先 450ms 快速拉取最新跨设备交接并在超时后自动降级缓存与异步 `-hook-refresh`、Stop 同步推送后自动失效并预热），远程 `PrePrompt` 仅在显式召回/续聊意图时请求远端并对同轮重复 Hook 本地去重（远程超时 1800ms，fail-open），Stop 指针落盘与脱离父进程的短命 `-flush-spool` 推送 |
| [agent_collector.go](../internal/verblore/agent_collector.go) | 本机后台队列消费协程（`automationLoop`），读取并清洗 Codex / Antigravity 会话、计划产物（`task.md` / `implementation_plan.md` / `design.md` / `walkthrough.md`）、续聊前驱 `memory_id` 与消息中引用的本地文件（白名单校验 + 密钥过滤） |
| [agent_sync.go](../internal/verblore/agent_sync.go) | 跨设备幂等增量会话同步端点（`POST /api/sync/session`，含 Antigravity 计划产物、轻量 Git 现场、`repo_remote` 跨 OS 项目对齐与续聊链自动接管）、远程 Stop 队列短命推送器（`-flush-spool`）与按工作区/项目过滤或仅同步新对话的本机扫描器（`-sync`） |
| [agent_setup.go](../internal/verblore/agent_setup.go)、[proc_windows.go](../internal/verblore/proc_windows.go) | 跨平台（macOS / Linux / Windows）新设备一键初始化（`-setup`，支持 `-device` 自定义可读设备名，自动完成 OAuth 授权、安全增量合并 Codex / Antigravity 全局或项目级 MCP 与 Hook 配置，并自动安装 macOS `LaunchAgent` / Linux `systemd --user` / Windows `schtasks` 15 分钟本机 CLI Worker 定时任务）、Windows 无黑框进程脱离与 `GET /install.sh`（`--device`） / `GET /install.ps1`（`-Device`）安装脚本渲染 |
| [agent_automation_api.go](../internal/verblore/agent_automation_api.go) | 概览、讨论、召回、Hook、工作区绑定、结构化结论、自动变更审计与回滚、健康度与压缩维护 HTTP API |

---

## 4. 数据库模型（`PRAGMA user_version = 16`）

所有升级均为幂等向前迁移，打开更高版本数据库时拒绝降级运行。

| 表名 | 作用 |
| --- | --- |
| `memories` | 原始消息体 `body`（未加密 UTF-8 JSON）、元数据、空间归属 `space`（`''`/`work`/`personal`/`casual`/`vault`）与 `space_locked`、跨设备任务线（`parent_memory`/`thread_id`）与轻量 Git 现场（`git_branch`/`git_head`/`git_dirty`）、反范式首段预览 `preview`、摘要 `digest`、修订戳 `revision`、冷热分层 `tier`、留存判定、线索模型扫描水位与访问统计 |
| `project_spaces` | 按项目配置的默认可见空间与 `no_external` 第三方 API 禁外发覆盖开关 |
| `decision_reviews` | 与 `insights(id)` 1:1 级联关联的决策复盘表：记录当时假设 `assumptions`、预期结果、复盘日期、结果状态（`pending`/`validated`/`mixed`/`regretted`/`abandoned`）、实际结果、教训与升格原则关联 |
| `media_jobs` | 音频异步转写租约队列（关联 `memories` 与 `blobs`）：支持本机 Whisper、远程 Worker 领单（含 `vault` 录音）与受控外部转写 API |
| `parts` + `terms` (FTS5) | 消息切分片段、向量键与 `unicode61` 全文索引；删除 `parts` 时由 `drop_terms` 触发器同步清理 FTS |
| `vectors` | 按 `(key, model)` 缓存的片段与结构化结论向量复用表，查询时加载进 Int8 量化内存缓存 |
| `versions` | 同一稳定 ID 历史版本与冲突副本 |
| `blobs` + `asset_links` + `memory_files` | 二进制附件与会话本地引用文件内容寻址存储及引用计数回收（`clear_blob` / `clear_memory_file_blob` / `clear_memory_file_blob_update` 触发器） |
| `insights` + `knowledge_jobs` + `insight_events` + `worker_state` | 结构化结论（`confirmed`/`inferred`/`candidate`/`superseded`/`rejected`）、`locked`、`supersedes` 链、置信度/印证次数/过时标志/向量键、异步整理队列（`mode` 区分 `full` 全量整理与 `entities` 仅线索补抽，`claimed_by`/`claimed_until` 租约防多端重复整理）、本机 CLI Worker 状态记录与可一键回滚的自动变更审计日志 |
| `handoffs` + `resume_intents` | 跨设备与跨端热交接层（外键级联删除）：记录来源 `device`、Git 分支/HEAD/未提交数、目标、已敲定要点、下一步、主题关键词与接管指针 `superseded_by`；配合 `resume_intents`（30 分钟 TTL）自动串联 `A -> B -> C` 任务线并接管旧交接；规则基线复用 `parts` 向量键（零额外向量成本），模型精炼后独立向量化供 Int8 语义接续 |
| `entities` + `entity_aliases` + `entity_links` | 轻量跨端实体/线索聚合（`object`/`thread`/`custom`）：别名表支持歧义止步与屏蔽词；关联表通过复合外键 `(memory, insight)` 严格区分「原文提及」与「结论归属」，删原文自动级联清理，人工解绑持久化为 `rejected` 防回流 |
| `project_briefs` | 按项目缓存的 L0 工作记忆简报 |
| `sync_receipts` | 跨设备增量会话同步幂等回执表 |
| `summaries` | 单条记忆摘要缓存（正文变更由 `invalidate_summary` 失效） |
| `removed` | 永久删除稳定 ID 墓碑，防止旧导出包或跨设备重试复活 |
| `bindings` / `hook_seen` / `sync_sources` | 工作区绑定（含跨 OS 对齐用的规范化 `repo_remote`，兼容本地与远端路径）、单会话 Hook 注入去重、自动采集游标 |
| `imports` / `spend` / `restored_times` | 收件箱状态、按月外部 API 费用账本（微元级预留与结算）、补齐的原始时间映射 |

---

## 5. 关键数据流

### 5.1 写入、自动整理与一键回滚流
```text
Codex / Antigravity / Claude Code (-sync 或 Stop Hook) / Chrome 扩展 / 批量导入
  └─ 端侧清洗密钥与工具日志 → POST /api/sync/session 或 saveMemory
       ├─ 写入 memories + parts/FTS5 + deriveRules
       ├─ indexLoop 异步生成向量（优先 insights，再补齐 parts）并更新 Int8 内存缓存
       └─ knowledgeLoop 读取项目已有活跃 insights + 本次新对话
            ├─ 未开启 autoConsolidate → 写入 candidate 待人工核对
            └─ 开启 autoConsolidate → 输出 ADD / REINFORCE / SUPERSEDE / NOOP
                 ├─ ADD → inferred（立即生效，带 [自动整理] 标注）
                 ├─ REINFORCE → support_count+1，独立会话达 2 次自动升 confirmed
                 ├─ SUPERSEDE → 替换未锁定旧项（遇 locked 挂起为 candidate 冲突）
                 └─ 全程写入 insight_events → Web 设置页支持一键撤销回滚
```

### 5.2 分层语义召回与防误触流
```text
SessionStart Hook / memory_overview
  └─ 返回项目核心确认/自动整理结论 + 缓存 project_briefs 简报

PrePrompt Hook / memory_search(mode=auto)
  ├─ 1. skipWords 拒绝词与敏感文本前置拦截（0 ms）
  ├─ 2. 查项目活跃 insights（confirmed + inferred，不含 stale）
  ├─ 3. 字面覆盖 matchesFor 优先；未命中且启用向量时走 Int8 小表语义匹配
  │      └─ semanticInsightGuard 校验对比词与属性维度（防跨实体/缺属性误注入）
  └─ 4. 输出带定位链接的 <verblore-evidence>（fail-open 超时返回 {}）

Web /api/memories 或 MCP memory_search(mode=manual)
  └─ FTS5 + Int8 内存向量 + RRF 融合 + 生命周期权重修正（降权已替代与冷层）
       └─ [模糊混合问句且启用本地 MLX 或外部 API 重排] 释放 DB 连接后对 Top 15 精排
```

---

## 6. HTTP API 与安全边界

### 认证与访问控制
- 认证文件独立存于 `<数据目录>/auth/`（`0700` / `0600`），不进入 SQLite 快照与设置接口。
- 默认仅接受回环 Host（`127.0.0.1` / `localhost` / `::1`）与同源 Origin；显式传入 `-public-url https://<域名>` 时放行该唯一可信 HTTPS 域名、启用 `Secure` Cookie 并允许远程 HTTPS OAuth 回调（供 ChatGPT / Claude Remote MCP 接入）。
- Chrome 扩展固定 ID（`afjolnojhgibafgadcmdmiikfepcdcdf`）仅放行 `/api/clip`、`/api/clip/search` 与 `/api/clip/handoffs` 的 CORS 预检与 POST，且仍须携带有效 Bearer 凭据。

### 接口分组
- **认证与授权**：`GET /api/auth/status`、`POST /api/auth/{register,login,logout}`、`GET /.well-known/oauth-{protected-resource,authorization-server}`、`POST /oauth/{register,token}`、`GET/POST /api/auth/authorize`、`GET /api/auth/grants`、`POST /api/auth/grants/write-only`、`PATCH/DELETE /api/auth/grants/{id}`；另有仅限本机直连回环的容器健康检查端点 `GET /healthz`
- **记忆、快捷采集与检索**：`GET/POST /api/memories`、`GET/PATCH/DELETE /api/memories/{id}`、`POST /api/memories/batch`、`POST /api/memories/purge-auto-archived`、`GET /api/memories/{id}/versions/{hash}`、`POST /api/memories/{id}/versions/{hash}/use`、`POST /api/import`、`POST /api/transcripts`、`POST /api/capture/quick`、`POST /api/sync/document`、`POST /api/clip`、`POST /api/clip/search`、`POST /api/clip/handoffs`、`GET /api/attachments/{id}`、`GET /api/files/{id}`、`GET /api/status`
- **知识、自我档案、决策复盘与生命周期**：`GET /api/profile`、`POST /api/profile/statement`、`GET /api/decisions`、`POST /api/decisions/{id}/review`、`POST /api/decision/brief`、`GET /api/spaces`、`PUT /api/projects/space`、`POST /api/spaces/classify`、`GET /api/filters`、`GET /api/projects`、`GET /api/projects/overview`、`GET /api/projects/discussions`、`POST /api/projects/alias-suggestions/accept`、`POST /api/projects/{preview,delete}`、`GET/POST /api/entities`、`POST /api/entities/backfill`、`GET /api/entities/{id}`、`POST /api/entities/{id}/{confirm,aliases,merge,block,unlink,restore}`、`GET /api/handoffs/recent`、`POST /api/handoffs/{id}/dismiss`、`GET/POST /api/memories/{id}/resume`、`POST /api/resume`、`GET /api/insights`、`GET /api/insights/events`、`POST /api/insights/events/{id}/revert`、`POST /api/memories/{id}/insights`、`POST /api/insights/{id}/{review,revision}`、`POST /api/memories/{id}/extract`、`POST /api/knowledge/worker/{claim,complete,fail}`、`POST /api/media/worker/{claim,complete,fail}`、`GET /api/media/worker/blob/{hash}`、`GET /api/health/memory`、`POST /api/maintenance/compact`、`POST /api/maintenance/extract`
- **自动化、同步与设置**：`GET /api/overview`、`POST /api/recall`、`POST /api/hooks/context`、`POST /api/sync/session`、`GET/PUT /api/automation`、`POST /api/bindings`、`GET/PUT /api/settings`、`POST /api/settings/test`、`POST/DELETE /api/memories/{id}/summary`
- **MCP 端点**：`POST /mcp` 及 `/mcp/{codex,claude,gemini,antigravity,deepseek,chatgpt,notebooklm,other}`
