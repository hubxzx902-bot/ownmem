# Verblore · 个人记忆库

本机单文件跨平台个人记忆库。集中保存来自 ChatGPT、Codex、Antigravity、Gemini、DeepSeek、NotebookLM 与日常收集的对话、项目方案和多媒体原件。在浏览器中阅读和核对原文，在外部 AI 中通过 MCP 与 Hook 共享同一份记忆。

**设计原则**
- **原文为据**：所有结论、偏好和摘要都必须可追溯到原始消息片段与说话人，严格区分用户确认、自动整理、AI 建议与候选记忆。
- **不做内置聊天**：不提供内置问答、联网搜索或 Agent 执行面板，分析与回答留给外部 AI。
- **单文件轻核心、算力可插拔**：单 Go 二进制内嵌原生网页 + 纯 Go SQLite + Int8 量化内存向量缓存（常驻 < 150 MiB）；本机可用 Ollama/MLX 零外发，云端 1–2 GB 低配主机可配受月预算硬控的外部 API 与自动 HTTPS。
- **可控生命周期与自动演化**：支持上下文感知自动整理（`inferred` 即时生效、二次印证自动晋升 `confirmed`、替换未锁定旧结论、一键回滚），`locked` 绝对防覆盖、冷热分层压缩与删除防回流。

**文档导航**
- [文档中心索引](docs/README.md) · [系统架构与模块说明](docs/architecture.md) · [组件选型与分平台方案](docs/platforms.md) · [多平台采集与模型接入](docs/sources.md)
- [部署方案总览](deploy/README.md) · [云端轻核心部署（1–2 GB RAM）](deploy/cloud/README.md) · [Lightsail 私网部署](deploy/lightsail/README.md)
- [可选重排（本机 MLX / 云端 API）](docs/reranker.md) · [验收与评测记录](docs/verification.md) · [召回评测](benchmark/README.md) · [脚本清单](scripts/README.md)
- [需求范围与后续计划](docs/requirements.md) · [Codex / Antigravity 开发与使用规范](AGENTS.md) · [合成样本](examples/conversations.json)

## 项目结构

```text
verblore/
├── cmd/verblore/           # CLI 入口（main.go -> verblore.Run()）
├── internal/verblore/      # Go 后端核心（按 server_/auth_/store_/ingest_/recall_/knowledge_/agent_ 分组）
├── web/                  # 内嵌原生前端（embed.go + 页面/样式 + 双向 Chrome 扩展）
├── deploy/               # 部署模板（cloud 轻核心 HTTPS 方案 / lightsail 私网方案）
├── docs/                 # 架构、分平台方案、采集接入、重排、需求与验收文档
├── scripts/              # 自动化验收脚本、本地 MLX 重排边车与 Mac 快捷工具
├── benchmark/            # 中文召回与 Hook 评测套件
└── examples/             # 合成示例对话
```

---

## 快速体验

在 Mac 上双击 [scripts/demo.command](scripts/demo.command)，或在仓库根目录执行 `make demo`（需要 Go 1.25+），启动后打开 [http://127.0.0.1:17836/](http://127.0.0.1:17836/)。

- 从文件管理器直接打开 `web/index.html` 时，启动页会自动探测默认端口并在服务在线时跳转；该静态页不读取任何记忆数据。
- **样例库与个人体验库隔离**：若本机尚无 `.local/experience/memories.sqlite`，脚本会自动在 `.local/demo/` 导入六段合成样例；若已存在个人体验库，则优先打开个人体验库。单独体验样例可运行：
  ```sh
  DEMO_DATA=.local/demo DEMO_PORT=17837 ./scripts/demo.command
  ```
- 脚本仅按需拉起本机 Ollama，不自动下载模型；按 `Ctrl+C` 停止。

### 首次注册与登录

每个数据目录只能注册一个账户。启动后打开首页，填写邮箱、新密码和确认密码，选择该数据目录中的 **`auth/settings.json`**，或粘贴其中的 `access_token`，点击「注册并进入」。这是首次注册的归属校验，邮箱仅作登录名，无需邮件验证码。已有库升级同样需要认领一次，不改变原文。

- **密钥位置**　`make start` 默认使用 `data/auth/settings.json`，样例库通常是 `.local/demo/auth/settings.json`，个人体验库是 `.local/experience/auth/settings.json`。首次启动自动生成。已有私有密钥可在首次启动前将仅含 `access_token` 的文件放到该位置，目录权限 0700、文件权限 0600。不要使用模型设置文件。
- **后续登录**　使用注册邮箱和密码。在「记忆库设置」中退出登录。浏览器会话有效期 24 小时，服务重启后需重新登录。没有开放第二个账户的注册、找回密码或通过 API 重置账户的入口。
- **连接 AI**　打开「记忆库设置 → MCP 授权」，选择客户端，复制接入指令。首次连接时在浏览器核对并允许访问，Verblore 按授权随机签发凭证，客户端自动保管。无需把注册密钥交给 AI。浏览器扩展和旧版脚本仍使用原有访问密钥。[客户端接入说明](docs/sources.md#本机访问凭据)

**完整体验路径（使用样例库）**
1. 在搜索框（`⌘K`）输入「冲突副本」，点击结果核对当时的用户决定、前后讨论与实施计划。
2. 改搜「断网时跨端改动如何避免相互覆盖」验证混合语义检索（左下角可查看后台向量化进度，向量未就绪时全文检索仍可用）。
3. 点击单条消息右侧链接图标复制定位地址（支持长消息字符偏移），复制原文时保留原始文字。
4. 在首页点击 **复制提示词** 将[通用导出提示词](web/export-prompt.txt)发给任意聊天 AI，返回的 JSON 可直接在首页粘贴预览；点击旁侧下拉箭头可复制各客户端 MCP 接入指令。
5. 在已配置本项目的 Codex 会话中提问「使用 verblore 查找冲突副本，读取用户原话并附本地链接」。

---

## 运行方式

### 本机运行

```sh
make start
```

默认数据库为 `data/memories.sqlite`，监听 [http://127.0.0.1:17836/](http://127.0.0.1:17836/)。二进制已嵌入前端页面，无需 Node、外部数据库或 CDN。直接运行支持以下参数：

```sh
./bin/verblore -data ./data -port 17836 -ollama http://127.0.0.1:11434 -model qwen3-embedding:0.6b-q8_0
```

- **全文检索**：基于 SQLite FTS5 与中日韩切分；传 `-ollama ''` 可只使用关键词检索。
- **混合检索**：需本机已安装对应 Ollama 向量模型（可用 `ollama list` 确认，另开终端运行 `OLLAMA_NO_CLOUD=1 ollama serve`）。本地模式仅接受回环或容器宿主机地址，不会自动回退到付费 API；外部模型须在设置页明确开启。已保存设置优先于启动参数。
- **索引与去重**：入库事务同步写入原文和全文索引，向量按批次后台补齐并按 `(输入, 模型)` 复用。更换向量模型后会重建对应向量。手动保存按项目、正文、来源和链接去重。
- **可选重排**：默认关闭。Mac 可启用本机 MLX `Qwen3-Reranker-0.6B`，Linux 云服务器可在设置页选择外部 `/rerank` API（0 本地内存，纳入月度预算）。详见 [docs/reranker.md](docs/reranker.md) 与 [benchmark/RERANKER.md](benchmark/RERANKER.md)。
- **云端轻核心部署**：支持显式 `-public-url https://<域名>` 模式与跨设备客户端参数 `-server https://<域名>`，详见 [deploy/cloud/README.md](deploy/cloud/README.md)。

### Docker Compose

```sh
make docker
docker compose logs verblore
docker compose down
```

`make docker` 按当前用户 UID/GID 启动非特权只读容器，默认仅发布到宿主机回环地址。支持环境变量 `DATA_DIR`、`PORT`、`OLLAMA_URL`、`EMBED_MODEL`。宿主机模型不可达时自动保留全文检索能力。

> **安全边界**　服务启用单账户鉴权，MCP 支持本机 OAuth 授权和旧版 Bearer 密钥。只允许回环地址访问，没有公网 TLS。请勿将 17836 端口直接暴露到公网，也不要让两个运行中的实例同时读写同一份数据库文件。

---

## 核心功能

### 多平台采集、阅读与整理

完整入口与格式边界见 [docs/sources.md](docs/sources.md)，覆盖 ChatGPT、Codex、Antigravity、Gemini、DeepSeek、Google NotebookLM、Chrome 扩展、Mac 剪贴板、手机离线采集页和自动收件箱。

- **批量导入**：单次可提交多批文件或文件夹，分别指定来源与场景；项目目录自动过滤构建产物与源码扩展名。
- **原文阅读**：支持 Markdown 标题、表格、列表、引用、代码渲染，自动转换 ChatGPT 实体与图表标记；可随时切换「显示原文」，复制始终保留原始文本。
- **多来源合并与版本**：相同正文合并展示并保留全部出处；带稳定 ID 的新版自动更新并留存历史，版本冲突进入「待核对」；语义相近不会单独触发合并。
- **归档与彻底删除**：归档退出默认召回；删除同时清理关联来源、孤立附件与向量，并写入防回流散列，阻止旧导出包恢复已删条目。
- **配置与预算**：左下角「记忆库设置」管理自动收件箱、本地/外部模型与月度预算。密钥以 `0600` 权限独立存于数据目录的 `settings.json`，不会回显也不进入数据库快照。

### 项目概览与结构化记忆

- **项目概览**：按主题汇总已确认的决定、目标、偏好与知识，同表述合并并附各条原文链接；「待核对」支持查看依据后确认或否定，「历史变更」保留已替代结论。无需额外模型或独立 Wiki 服务。
- **偏好与目标修订**：在已确认条目旁点击「更新」会写入带确认时间的新记录并建立替代关系，原记录可回溯；锁定项须先在原文中解锁，过期更新会被拒绝。
- **相关讨论**：从项目最近 200 条未归档记忆中按共同主题、标签、标题片段或已有向量（余弦相似度 0.82）归组，仅用于找原文，不写入事实或触发模型调用。
- **自我档案与决策复盘**：左侧「自我档案」双栏对照「你主动锁定的原则/目标」与「AI 从历史归纳的模式」，支持直接声明、认同锁定、推翻并保留演变链；「决策复盘」记录当时假设、预期、实际结果（`validated`/`mixed`/`regretted`/`abandoned`）与教训，并可将教训一键升格为长期原则；「决策简报」按魔鬼代言人框架一键打包现行原则、过往踩坑、跨时间演变与反方线索供外部 AI 推演。
- **快捷速记、仅写令牌与加密备份**：支持页内弹窗「快捷速记 / 语音」及手机端 `/mobile` 轻量 PWA（文字、拍图、原则/决策、浏览器语音直录与断网暂存），音频自动入队由本机 Whisper 或远程 Worker 异步转写并入检索；支持签发只写不读的移动端/快捷指令仅写令牌、外部活文档增量同步（`POST /api/sync/document`）与 AES-256-GCM 加密滚动备份。
- **项目清理与经验保留**：「项目 → 管理」支持永久删除前逐条勾选、脱敏改写并保留通用经验到「保留的经验」。

---

## MCP 与自动记忆（Codex / Antigravity）

「复制提示词」用于整理对话。首次接入请点旁边的箭头 → **接入 Agent**，或在 **记忆库设置 → MCP 授权** 复制接入指令。将指令发给当前项目中的 Agent，在浏览器核对客户端、回调地址和权限，按需填写设备备注，点「允许访问」。提示词、服务地址、项目配置和 Hook 命令都不含令牌。

| 场景 | 操作 |
| --- | --- |
| 本仓库 Codex 或需要 Hook 的本机接入 | 启动新版服务后运行 `./bin/verblore -mcp-login -mcp-client codex -port 17836`，同意后重载项目。[内置配置](.codex/config.toml) 使用 stdio 转发器，自动读取和续期。Antigravity 把客户端名换成 `antigravity` |
| 只连接 MCP | 复制「仅配置」并合并到客户端。Codex 使用不带密钥的 HTTP 地址后运行 `codex mcp login verblore`。其他客户端需要支持本机 OAuth 回调，详见[接入说明](docs/sources.md#本机访问凭据) |
| 查看与撤销 | 在「MCP 授权」检查最近访问、权限和有效期。撤销后该授权的访问和续期同时失效，其他授权保持有效。退出网页只结束本次网页登录 |

旧版共享访问密钥继续兼容，不能按设备撤销。迁移后请移除客户端的旧密钥引用，保留服务端的 `auth/settings.json`。不要同时给同一客户端配置 HTTP 和 stdio 两条连接。撤销授权只停止对应的网络访问，关闭本机对话采集需另行停用 Stop Hook 或工作区的采集开关。

| MCP 工具 | 用途与边界 |
| --- | --- |
| `memory_overview` | 列出项目概况，或按 `project`/`workspace` 返回常用标签、最多 6 条已确认背景与 12 个主题名；传 `include_discussions=true` 可附带参考讨论组 |
| `memory_search` | `manual` 支持 512 字主动检索；`auto` 限 200 字且须指定项目/工作区、最多返回 3 条，无充分证据返回空。支持 `source`、`channel` 过滤，命中助手提议且存在后续确认时附带 `user_reply_link` |
| `memory_get` | 按 `id`、`seq`、`offset` 回读原文，支持 `before=1..4` 取前文与 `next` 分页 |
| `memory_sessions` | 跨设备会话云盘目录：按最新同步时间确定性列出云端会话（支持 `project` / `workspace` / `repo` / `remote` / `source` / `device` / `exclude_device` / `other_devices_only` / `active_only` / `thread_id` / `query` 筛选），同时返回设备、Git 分支与关联计划文档标记 |
| `memory_resume` | 将记忆库中任意会话（支持同 Agent 跨设备如公司 Antigravity → 家里 Antigravity，以及跨平台）打包为跨设备续聊上下文：一次返回进度摘要、Git 现场、关联 `task.md`/`implementation_plan.md`、关键结论与最近原文摘录，并自动串联续聊任务线 |
| `memory_profile` | 读取用户的自我档案：已锁定/确认的原则（`principle`）、目标（`goal`）、偏好与行为模式（`pattern`）、待核对模型归纳及决策复盘统计 |
| `memory_decision_brief` | 面向重大决策的综合证据包：一次返回现行原则底线、历史同类决策及踩坑/验证结果、跨时间立场演变、潜在冲突与反方线索及原文定位链接 |
| `memory_review_decision` | 仅在用户明确要求记录历史决策结果或教训时调用：更新 `outcome_status`、`actual_outcome`、`lesson`，可选将教训升格为已锁定原则 |
| `memory_save` | 仅在用户明确要求保存时调用；传当前工作区绝对路径 workspace，显式 project（或 proj）优先。首次保存自动创建项目，无法识别时归入「未分类」。支持 `type`、`topic`、`status`、`locked`、`supersedes`、`occurred_at` |

### 绑定工作区与 Hook

可选的全局自动写入适用于 Codex 和 Antigravity：本机库调用 `/绝对路径/verblore -hook codex -auto-capture /记忆库绝对目录`，云端库直接调用 `/绝对路径/verblore -hook codex -server https://<域名>`（Antigravity 将 `codex` 换成 `antigravity`；新设备可直接从网页「AI 接入 → 新设备一键命令」复制 macOS/Linux `curl -fsSL https://<域名>/install.sh | sh -s -- --client all` 或 Windows PowerShell `& ([scriptblock]::Create((irm https://<域名>/install.ps1))) -Client all` 一步完成二进制安装、OAuth 授权与全局 MCP/Hook 合并）。启用后所有项目在每轮结束时异步采集推送，已有绑定及关闭开关优先；新工作区优先按 Git `origin` 仓库名跨系统自动对齐同一项目（macOS/Linux/Windows 路径不同也能落入同一项目），次选 Git 根目录名或当前目录名自动创建项目并持久化绑定（默认开启召回），无法识别或临时目录写入「未分类」且不绑定主目录。

本机 stdio 和相同客户端的 Hook 召回共用本次授权。客户端未传 workspace 时，适配器使用进程当前目录。Antigravity 使用 `-mcp-stdio -mcp-client antigravity`，共享进程的客户端应显式传当前工作区。重复绑定时，`-bind-project` 加 `-keep-binding` 会保留原有项目名和别名，启用三个自动记忆开关。

在目标项目根目录构建并绑定工作区（使用个人体验库时将 `./data` 换为 `.local/experience`）：

```sh
make build
./bin/verblore -data ./data -workspace "$PWD" -bind-project Verblore -aliases "个人记忆库,个人记忆系统"
python3 scripts/configure_hooks.py --port 17836
```

`configure_hooks.py` 仅合并当前项目的 `.codex/hooks.json` 与 `.agents/hooks.json`，不修改全局配置。请在客户端核对并信任对应 Hook 后重载工作区：

- **启动与按需语义召回**：`SessionStart` 注入项目核心记忆与设备感知的跨设备/跨端热交接（72h 跨设备窗口，含来源设备、Git 分支与关联计划文档标记，支持同 Agent 跨设备接棒与续聊链自动接管）；云端模式内置本地 SWR 热缓存（60s 内命中 ~10ms 零阻塞，超 60s 如休眠唤醒时优先 450ms 快速拉取新鲜跨设备交接并在超时后自动降级缓存与后台刷新）与同轮重复 Hook 去重。`UserPromptSubmit` / `PreInvocation` 在本机模式下先做字面匹配、未命中且启用向量时走项目小表 `insights` 的 Int8 内存语义匹配与防误触护栏（口语改写独立留出集 14/16，近似与无关题 0 误注入）；在云端模式下仅在显式历史/决策/设计/续聊意图时发起远端查询，普通对话本地 ~10ms 直接放行，超时（本机 360ms / 云端 1800ms）或离线自动 fail-open 返回 `{}`。
- **异步采集、云端直推与零费本机 CLI 整理**：本机 `Stop` Hook 落盘队列由后台协程清洗入库；云端 `Stop` Hook 落盘后以短命后台任务异步直推当次会话至 `POST /api/sync/session`（不扫历史、无常驻进程，首次写入自动建项目并持久化绑定），实时会话默认静默 5 分钟防抖后整理，避免多轮对话重复消耗模型。在「记忆库设置 → 内容整理」切换为 **本机 CLI Worker** 后，云端不消耗外部整理 API，由已接入电脑上的 `codex` 或 `agy`（Antigravity CLI）自动领单、双端容错切换并回写（新设备通过 `curl -fsSL https://<域名>/install.sh | sh` 一键生效）；如需按项目补传历史会话，可按需运行 `verblore -sync -sync-once -mcp-client codex -server https://<域名> -workspace /项目绝对路径`。开启「自动整理与乐观合并」后，新记忆可直接生效并在「记忆库设置 → 自动记忆」中一键撤销。

---

## 备份与迁移

通过 SQLite `VACUUM INTO` 导出一致性快照（包含原文、版本、附件、索引、向量与删除墓碑，不含 `settings.json` 密钥）：

```sh
./bin/verblore -data ./data -backup ./memory-backup.sqlite
mkdir -m 700 ./restored
cp -n ./memory-backup.sqlite ./restored/memories.sqlite
./bin/verblore -data ./restored -port 17837
```

容器内默认内置定时明文滚动备份（每 24 小时自动写入 `/data/backups/verblore-*.sqlite` 并保留最近 7 份，可通过 `-backup-interval` / `-backup-keep` 调整或传 `-backup-interval 0` 关闭）。手动即时备份也可使用：

```sh
docker compose exec -T verblore /verblore -data /data -backup /data/memory-backup.sqlite
```

**直接阅读原文**　主库和快照没有应用层加密。SQLite 文件是数据库格式，`memories.body` 保存 UTF-8 JSON 消息数组。无需运行 Verblore，也不需要模型或解密密钥。用支持 JSON 函数的 SQLite 客户端只读打开快照，下面的示例按顺序显示最近保存的一段未归档对话。

```sh
sqlite3 -readonly ./memory-backup.sqlite <<'SQL'
WITH latest AS (
  SELECT title, source, body FROM memories
  WHERE archived = 0 ORDER BY saved DESC, id LIMIT 1
)
SELECT m.title, m.source, json_extract(msg.value, '$.at'),
       json_extract(msg.value, '$.role'), json_extract(msg.value, '$.text')
FROM latest AS m, json_each(CAST(m.body AS TEXT)) AS msg
ORDER BY CAST(msg.key AS INTEGER);
SQL
```

任何取得快照的人也能直接读取其中的原文、历史版本和附件。请把快照放在仅本人可访问的目录，避免放进公开链接、代码仓库或网页目录。[个人登录与备份设计](deploy/lightsail/next-stage.md)

迁移到新机器后按需安装同名向量模型，先在独立目录与端口核对条数和原文再切换。

快照不包含 `auth/`。仅恢复 SQLite 到新的空数据目录时，服务会生成新的访问密钥，需在新机认领唯一账户并重新授权客户端。保留原数据目录和访问地址升级、重启或在原目录恢复时，已有账户、密钥和未过期的客户端授权继续生效。

---

## 验证命令

```sh
make check                                      # go vet + go test + 前端 JS 语法检查
go test -race ./...                             # 竞态检测
python3 scripts/check_automation.py             # Codex & Antigravity Hook 集成检查
VERBLORE_ACCESS_FILE=/path/to/test/auth/settings.json python3 scripts/check_codex.py --port 17837 --expect 保留冲突副本  # 仅在隔离样例库运行
node scripts/check_ui.cjs                       # 浏览器端到端回归（需 Playwright + Chrome）
node scripts/check_mcp_auth.cjs                 # 临时账户授权、回调、续期、撤销及 Hook（需 Playwright + Chrome）
python3 scripts/check_summary.py --ollama-port 11478  # 本地 Qwen3 4B 提炼检查
```
