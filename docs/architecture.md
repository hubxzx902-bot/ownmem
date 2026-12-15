# Ownmem 系统架构说明

本文档面向 Ownmem 维护者以及在本仓库协作开发的 Coding Agent（Codex、Antigravity 等），用于快速定位模块边界、数据模型、关键不变量与调用链。

---

## 1. 核心架构原则与不变量

1. **单二进制、零运行时依赖**：Go 1.25 扁平 `package main` + 纯 Go SQLite（`modernc.org/sqlite`，无 CGO）+ `go:embed web` 嵌入静态资源。前端为原生 HTML/CSS/ESM JavaScript，无打包器、无前端框架、无外链 CDN。
2. **单连接确定性写入**：[store.go](../store.go) 通过 `db.SetMaxOpenConns(1)`、WAL 模式、`PRAGMA foreign_keys = ON`、`PRAGMA secure_delete = ON` 保证 SQLite 事务与触发器顺序确定；任何长耗时模型请求（Embedding、Reranker、Summary）都必须在释放数据库连接或事务后执行。
3. **原文与衍生严格分层**：
   - 原始消息存于 `memories.body`（JSON 数组），结构化结论存于 `insights` 并锚定到 `(memory, start_seq, end_seq, anchor)`。
   - 触发器 `recheck_evidence` 在 `memories.body` 更新时自动将关联 `insights.valid` 置 0；`invalidate_summary` 自动清除过期摘要。
   - 用户显式 `confirmed` 与 `locked` 项优先级最高；开启 `autoConsolidate` 时，后台上下文感知整理可写入 `inferred`、跨会话二次印证晋升 `confirmed` 或替换未锁定旧项，遇 `locked` 转为 `candidate` 冲突，并全程记入 `insight_events` 支持一键回滚。
4. **不做内置聊天，默认本机闭环，支持显式云端 HTTPS**：默认限定回环 Host/Origin；显式启动 `-public-url https://<域名>` 时放行该唯一可信域名与远程 OAuth 回调。Hook 路径仅查活跃结构化条目及其轻量内存向量缓存，所有异常均 fail-open 返回 `{}`。
5. **删除防回流**：删除记录写入 `removed(id)` 墓碑表，旧导出包重复导入同一 ID 时自动跳过；孤立二进制附件通过 `asset_links` 的 `clear_blob` 触发器自动回收。

---

## 2. 模块与文件地图

仓库后端采用 Go 单包扁平结构，按业务域分文件组织：

### 2.1 存储、配置与生命周期
| 文件 | 职责 |
| --- | --- |
| [main.go](../main.go) | CLI 入口（服务、`-hook`、`-bind-project`、`-backup`、`-repair-times`）、HTTP 路由装配、安全响应头（CSP/Origin/Host 校验）、四大后台协程启动与优雅退出 |
| [auth.go](../auth.go)、[oauth.go](../oauth.go)、[grants.go](../grants.go) | 单账户认领与登录、会话、回环 OAuth 发现与授权码兑换、授权持久化与撤销 |
| [adapter_auth.go](../adapter_auth.go)、[client.go](../client.go) | `-mcp-login` 本机浏览器授权、令牌保管与续期、`-mcp-stdio` 转发、兼容旧版凭据 |
| [store.go](../store.go) | SQLite 初始化与 schema 迁移（`PRAGMA user_version`）、基础类型（`Message`、`Meta`、`Memory`、`Store`）、单条读写、编辑、归档、删除、`VACUUM INTO` 快照备份 |
| [settings.go](../settings.go) | 私有配置文件 `settings.json`（`0600`）读写、本地/外部 Embedding 与 Summary 提供方校验、人民币月度预算预留与结算（`spend` 表）、测试连接与手动摘要接口 |
| [versions.go](../versions.go) | 同源多版本历史（`versions` 表）、版本查看/切换接口、跨来源同文合并（`Origins`） |
| [attachments.go](../attachments.go) | 二进制附件内容寻址去重（`blobs` / `asset_links`）、附件安全响应头与流式下载 |
| [extract.go](../extract.go) | Mac 本地可选文字提取器 `bin/ownmem-extract`（由 `scripts/extract.swift` 编译）与 `pdftotext` 回退封装 |
| [timeline.go](../timeline.go) | 原始时间解析、时间来源追踪（`time_source`）、`-repair-times` 历史时间补齐（`restored_times` 表） |

### 2.2 多源导入与采集
| 文件 | 职责 |
| --- | --- |
| [ingest.go](../ingest.go) | 导入事务批处理（`batch`）、multipart 与目录上传、ZIP 解压限额、去重合并、冲突检测与删除墓碑拦截 |
| [import.go](../import.go) | ChatGPT 导出树分支追溯、分片归并、消息清洗与过滤 |
| [providers.go](../providers.go) | Codex（JSONL/zst）、Gemini（Takeout/CLI）、DeepSeek、Antigravity、纯文本/DOCX/附件等格式识别与解析 |
| [notebook.go](../notebook.go) | Google NotebookLM 目录与结构化 JSON 解析 |
| [mobile.go](../mobile.go) | 采集包（兼容 `ownmemCapture: 1` 与历史 `supersleepCapture: 1`）解析、动态打包 `/extension.zip` |
| [markdown.go](../markdown.go) | Markdown 角色分段对话解析、开发模式代码围栏与隐藏片段裁剪 |
| [inbox.go](../inbox.go) | 后台自动收件箱扫描（`inboxLoop`），连续两次扫描大小与修改时间稳定后入库 |

### 2.3 检索、向量、重排与召回
| 文件 | 职责 |
| --- | --- |
| [index.go](../index.go) | 片段切分与缓存向量复用（`vectors` 表） |
| [query.go](../query.go) | 中文短语切分、FTS5 查询构建与关键词规范化 |
| [embedding.go](../embedding.go) | 本地 Ollama 与外部 OpenAI 兼容 `/embeddings` 客户端、后台批量补齐协程（`indexLoop`） |
| [search.go](../search.go)、[vector_cache.go](../vector_cache.go) | FTS5 关键词检索 + Int8 量化内存向量缓存余弦检索 + RRF 融合 + 生命周期衰减/替代惩罚排序 + 原文锚点定位 |
| [reranker.go](../reranker.go) | 可选重排客户端：支持本机 `Qwen3-Reranker-0.6B`（`127.0.0.1:<port>`）与预算受控的外部 `/rerank` API，单并发、失败静默回退原排序 |
| [recall.go](../recall.go) | MCP `memory_search` 证据装配（`manual` / `auto` 分级门槛、`insights` 小表语义召回 + 对比词/属性防误触护栏、`user_reply_link` 关联、`<ownmem-evidence>` 块生成） |

### 2.4 结构化记忆、生命周期与自动化接入
| 文件 | 职责 |
| --- | --- |
| [knowledge.go](../knowledge.go) | 结构化结论（`insights` 表）创建、核对（confirm/reject/lock/unlock）、带替代关系的显式修订、证据锚点校验与 `knowledge_jobs` 队列 |
| [derive.go](../derive.go) | 后台上下文感知整理协程（`knowledgeLoop`），支持本地 Ollama 或授权的外部 `/chat/completions` API，对照已有记忆执行 `ADD/REINFORCE/SUPERSEDE/NOOP`，严格保护 `locked` |
| [lifecycle.go](../lifecycle.go) | Schema v6 迁移、长期维护协程（`lifecycleLoop`：冷热分层、重复合并、过时目标标记、项目简报刷新）、访问统计、健康度指标与 `insight_events` 一键回滚 |
| [sync.go](../sync.go) | 跨设备幂等增量会话同步端点（`POST /api/sync/session`）与本机多端扫描器（`-sync`，覆盖 Codex、Antigravity、Claude Code） |
| [library.go](../library.go) | 侧栏筛选维度（`facets` / `filters`）、项目列表、永久删除预览与保留通用经验的事务执行 |
| [projects.go](../projects.go) | 工作区绑定（支持本地符号链接核验与云端远端路径规范化）、别名解析、项目概览聚合与项目简报（`project_briefs`） |
| [discussions.go](../discussions.go) | 项目内「相关讨论」分组（按共同主题/标签/标题片段及已有向量余弦相似度 0.82 聚类，不触发推理） |
| [mcp.go](../mcp.go) | Streamable HTTP MCP 服务端（`/mcp` 及各客户端路径），暴露 `memory_overview`、`memory_search`、`memory_get`、`memory_save` |
| [hooks.go](../hooks.go) | `-hook codex|antigravity` 子进程入口、`SessionStart`/`UserPromptSubmit`/`PreInvocation` 零推理快速召回与 `Stop` 事件本地队列落盘 |
| [collector.go](../collector.go) | 后台队列消费协程（`automationLoop`），读取 Codex/Antigravity 会话与实施计划文档，清洗工具日志/凭据/证据标签后入库 |
| [automation_api.go](../automation_api.go) | 概览、讨论、召回、Hook 上下文、工作区绑定与结构化结论管理 HTTP API |

### 2.5 前端 `web/` 与运维/评测脚本
| 目录 / 文件 | 职责 |
| --- | --- |
| `web/shell.tmpl`、`web/index.html` | 主应用 HTML 壳与离线文件打开启动页 |
| `web/app.js`、`web/view.js` | 应用主状态机、路由与 URL Hash 定位（`#<id>/<seq>/<offset>`）、通用 DOM 与通知辅助 |
| `web/library.js`、`web/overview.js`、`web/knowledge.js` | 列表/筛选、项目概览/偏好修订/相关讨论、结构化记忆核对界面 |
| `web/dialogs.js`、`web/settings.js`、`web/connect.js` | 批量导入与粘贴预览对话框、设置与预算管理、提示词与各 Agent 接入指令生成器 |
| `web/login.tmpl`、`web/login.js`、`web/authorize.tmpl`、`web/authorize.js` | 登录与本机授权确认页。授权列表和撤销操作位于 `web/settings.js` |
| `web/markdown.js`、`web/vendor/markdown-it.js` | 富文本与 ChatGPT 实体/图表阅读渲染（无外部 CDN） |
| `web/capture.html`、`web/extension/*` | 移动端离线采集单页 HTML、Chrome 右键与弹窗收藏扩展 |
| `scripts/` | 端到端验收脚本（`check_ui.cjs`、`check_codex.py`、`check_automation.py`、`check_summary.py`、`check_reranker.cjs`）、Hook 合并脚本（`configure_hooks.py`）、本地重排服务（`scripts/reranker/`）与 Mac 辅助脚本 |
| `benchmark/` | 中文合成与 TimlMemBench 公开集离线评测、重排消融与回放工具 |
| `deploy/cloud/`、`deploy/lightsail/` | 1–2C / 1–2 GB 云端轻核心 + Caddy HTTPS + 外部 API 模板，以及 2C4G 私网单机 Compose 模板 |

---

## 3. 数据库模型与迁移

当前数据库版本为 `PRAGMA user_version = 6`（见 [store.go](../store.go) `openStore` 与 [lifecycle.go](../lifecycle.go) `initV6`）。所有升级均为幂等向前迁移，打开更高版本数据库时拒绝降级运行。

| 表名 | 作用 |
| --- | --- |
| `memories` | 元数据、消息体 `body`、内容摘要 `digest`、修订戳 `revision`、冷热分层 `tier` 与访问统计（`access_count`/`last_accessed_at`）。[`saveMemory`](../store.go) 将消息数组编码成 UTF-8 JSON 后存入 BLOB，未压缩、未做应用层加密。 |
| `parts` + `terms` (FTS5) | 消息切分片段、对应向量键与 `unicode61` 全文索引；删除 `parts` 时通过 `drop_terms` 触发器同步清理 FTS |
| `vectors` | 按 `(key, model)` 缓存的片段与结构化结论向量复用表，查询时加载入 Int8 量化内存缓存（[vector_cache.go](../vector_cache.go)） |
| `versions` | 同一稳定 ID 历史版本与冲突副本 |
| `blobs` + `asset_links` | 附件字节内容寻址存储与记忆引用关联；最后引用删除时由 `clear_blob` 自动回收 |
| `insights` + `knowledge_jobs` + `insight_events` | 结构化结论（`confirmed`/`inferred`/`candidate`/`superseded`/`rejected`）、`locked`、`supersedes` 替代链、置信度/印证次数/过时状态/向量键、异步整理队列与可一键回滚的自动变更审计日志 |
| `project_briefs` | 按项目缓存的 L0 工作记忆简报 |
| `sync_receipts` | 跨设备增量会话同步幂等回执表 |
| `summaries` | 记忆摘要缓存；正文修改时由 `invalidate_summary` 触发器自动失效 |
| `removed` | 已彻底删除的稳定 ID 墓碑，防止旧导出包回流 |
| `bindings` / `hook_seen` / `sync_sources` | 工作区到项目的绑定与开关、单会话 Hook 注入去重记录、自动采集源游标与状态 |
| `imports` / `spend` / `restored_times` | 收件箱文件状态追踪、按月外部 API 费用账本、补齐的原始消息时间映射 |

---

## 4. 关键数据流

### 4.1 混合检索与可选重排流
```text
Web /api/memories 或 MCP memory_search
  ├─ 1. 过滤（项目/来源/标签/渠道/归档）+ 解析有效结构化结论 (insights)
  ├─ 2. SQLite FTS5 关键词候选 + 本地/外部 Embedding 向量余弦候选
  ├─ 3. 按会话去重 + RRF 融合排序 + 定位命中消息序号与字符偏移
  ├─ 4. [仅主动模糊混合问句且启用本地重排] 释放 DB 连接后调用 127.0.0.1:17838/rerank（Top 15）
  │      └─ 忙/超时/异常/精确原文命中/已确认结论命中 → 自动回退原融合排序
  └─ 5. 返回带定位链接 (#id/seq/offset) 的证据列表
```

### 4.2 Hook 召回与异步采集流

全局 Stop 使用 `-auto-capture` 指定数据目录，将会话指针写入其私有 `pending-stops/` 队列。后台验证会话后在写入事务中补建绑定，尊重现有采集开关。全局采集和 MCP 保存共用 [writeBinding](../workspace.go)，按已有绑定、最近 Git 根、工作区目录名、未分类依次归属。显式项目优先，读取范围保持不变。以下为独立项目 Hook 流程。
```text
Codex / Antigravity
  ├─ SessionStart / UserPromptSubmit / PreInvocation
  │    └─ bin/ownmem -hook ... → POST 127.0.0.1:<port>/api/hooks/context (360ms 超时)
  │         └─ 仅查已确认且非模型来源的 insights + hook_seen 去重 → 返回 <ownmem-evidence> 块
  └─ Stop
       └─ bin/ownmem -hook ... → 原子写入 <workspace>/.local/ownmem-hooks/pending/<hash>.json
            └─ 后台 automationLoop 校验路径/敏感文本/证据标签 → 写入 memories → 入队 knowledge_jobs
                 └─ 后台 knowledgeLoop (仅本地模型) → 生成 candidate 留待人工核对
```

---

## 5. HTTP API 与安全边界

### 单账户注册和请求认证

- 程序进入服务模式后由 [openAccess](../auth.go) 加载独立的 `<数据目录>/auth`（0700），首次启动在 `auth/settings.json`（0600）生成 256 位随机访问密钥。账户记录 `auth/account.json`（0600）只有规范化邮箱、独立随机盐、迭代次数和 PBKDF2-HMAC-SHA256 校验值。数据库版本不变，SQLite 快照、模型设置接口和日志不包含这些认证文件。损坏的记录、权限过宽或已有账户缺失密钥会中止启动。
- [serverHandler](../main.go) 先检查 Host、Origin、Fetch Metadata 和扩展白名单，再由 `accessControl.serve` 认证，最后分发业务路由。公开入口限于登录或注册、`GET /api/auth/status` 的两个布尔值、OAuth 元数据、公共客户端注册与凭据兑换。新增业务路由默认受保护。扩展预检只允许既有 ID 访问 `/api/clip`，实际写入仍须密钥。
- `POST /api/auth/register` 使用 Bearer 密钥校验首次认领，提交 JSON 邮箱与密码。将完整账户记录写入同目录私有临时文件，再原子链接到固定名称。并发注册只允许一份成功，已存在时返回 409，不覆盖账户。注册成功后直接建立会话。`POST /api/auth/login` 校验邮箱和密码，失败限流。原文始终与认证记录独立。
- 浏览器 Cookie 为 HttpOnly、SameSite=Strict、仅当前主机，限 32 个会话，24 小时到期。Cookie 不按端口隔离，`ownmem_session` 只发往 `/api`，根路径的 `ownmem_static` 摘要只可加载内嵌静态资源和扩展包，不能读写业务数据或批准授权。非只读会话操作还需同源 Origin。`POST /api/auth/logout` 注销当前会话，重启清空所有网页会话，均不撤销客户端授权。
- `/mcp` 及其全部子路径、`/api/hooks/context` 和 `/api/clip` 仅接受 Bearer。旧版访问密钥可访问业务 API，客户端令牌只可调用其授权范围内的接口。密钥使用固定长度摘要作常量时间比较，不接受 URL 参数。

### 本机 MCP 授权

1. **发现与注册**　`mcpResources` 同时定义 MCP 路由和授权资源。未认证请求的 401 挑战指向 `GET /.well-known/oauth-protected-resource[/mcp/...]`，授权服务元数据位于 `GET /.well-known/oauth-authorization-server`。HTTP 客户端通过 `POST /oauth/register` 注册，回调限本机 HTTP 回环地址和非特权端口，禁止 `/api`、查询和片段。新注册信息在内存中保留 24 小时。内置转发器使用固定公开客户端 ID 和临时监听的 `127.0.0.1:<端口>/ownmem/callback`。
2. **本人同意**　`GET /api/auth/authorize` 未登录先显示登录页。校验客户端、完整回调地址、`resource`、`state`、权限和 S256 挑战后显示授权页。请求与当前网页会话绑定，5 分钟失效。`POST /api/auth/authorize` 仅接受同源网页登录，拒绝时只回传错误，批准后只向已校验的回调地址发送一次性授权码、原始 state 和 issuer。浏览器不接收客户端令牌。
3. **兑换与更新**　`POST /oauth/token` 仅接受表单。授权码 60 秒有效，须匹配客户端、资源、回调地址及 PKCE 校验值。访问令牌使用 256 位随机数，有效期 1 小时。`offline_access` 允许 90 天内续期，刷新时同时替换两种令牌。上一枚刷新令牌被重复使用会撤销该授权。临时注册、待确认请求和授权码只存内存，服务重启后已签发的有效授权仍可使用及续期。
4. **持久化与撤销**　`auth/grants.json`（0600）在同目录原子替换。每份授权记录账户随机盐的摘要、客户端、资源、时间、权限及令牌 SHA-256 摘要，最多保留 128 份有效授权。每次调用均检查授权。仅登录会话可调用 `GET /api/auth/grants` 查看非敏感信息和 `DELETE /api/auth/grants/{id}` 撤销对应授权。撤销持久化成功后，旧访问令牌和刷新令牌均不能再使用。数据库版本及快照范围不变。
5. **本机适配器**　`-mcp-login` 主动发起用户授权。stdio 与相应 Hook 共享系统用户配置目录下 `Ownmem/mcp/<端口>/<客户端>/settings.json`（0600），在刷新前通过目录锁串行化并重读，避免并发轮换。HTTP 客户端只向固定回环地址发送凭据，禁用代理与跳转。原生 HTTP 令牌只能调用指定 MCP 地址，内置转发器额外申请 `hooks` 权限调用 `POST /api/hooks/context`。Hook 读取凭据、续期和召回共用 360 毫秒超时，失败返回空对象。Stop 队列不依赖凭据。接入指令通过 `-bind-project ... -keep-binding` 在已有库启用自动记忆并保留原项目和别名，不读取管理员密钥。

### 业务接口

- **记忆与检索**：`GET/POST /api/memories`、`GET/PATCH/DELETE /api/memories/{id}`、`GET /api/memories/{id}/versions/{hash}`、`POST /api/memories/{id}/versions/{hash}/use`、`POST /api/import`、`POST /api/transcripts`、`POST /api/clip`、`POST /api/clip/search`、`GET /api/attachments/{id}`、`GET /api/status`
- **项目、知识与生命周期**：`GET /api/filters`、`GET /api/projects`、`GET /api/projects/overview`、`GET /api/projects/discussions`、`POST /api/projects/preview`、`POST /api/projects/delete`、`GET /api/insights`、`GET /api/insights/events`、`POST /api/insights/events/{id}/revert`、`POST /api/memories/{id}/insights`、`POST /api/insights/{id}/review`、`POST /api/insights/{id}/revision`、`POST /api/memories/{id}/extract`、`GET /api/health/memory`、`POST /api/maintenance/compact`
- **自动化、同步与设置**：`GET /api/overview`、`POST /api/recall`、`POST /api/hooks/context`、`POST /api/sync/session`、`GET/PUT /api/automation`、`POST /api/bindings`、`GET/PUT /api/settings`、`POST /api/settings/test`、`POST/DELETE /api/memories/{id}/summary`
- **MCP 端点**：`POST /mcp`（默认归类 Codex）及 `/mcp/{codex,claude,gemini,antigravity,deepseek,chatgpt,notebooklm,other}`

**安全约束**（修改 [main.go](../main.go) 或 [settings.go](../settings.go) 时不可削弱）：
- 所有 HTTP 请求检查回环 Host（`127.0.0.1`/`localhost`/`::1`）与同源 Origin/`Sec-Fetch-Site`，返回严格 CSP、禁止缓存与 sniff。
- `settings.json` 权限强制 `0600`，API 返回用 `hasKey` 代替明文密钥；外部模型调用前须预留月度预算且禁止跟随 HTTP 重定向。
- Hook 与采集器拒绝符号链接队列目录、校验工作区边界、过滤常见密钥/令牌模式及 `<ownmem-evidence>` / `<supersleep-evidence>` 标签防止循环入库。
