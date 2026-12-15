# Ownmem · 个人记忆库

本机单文件跨平台个人记忆库。集中保存来自 ChatGPT、Codex、Antigravity、Gemini、DeepSeek、NotebookLM 与日常收集的对话、项目方案和多媒体原件。在浏览器中阅读和核对原文，在外部 AI 中通过 MCP 与 Hook 共享同一份记忆。

**设计原则**
- **原文为据**：所有结论、偏好和摘要都必须可追溯到原始消息片段与说话人，严格区分用户确认、AI 建议与模型候选。
- **不做内置聊天**：不提供内置问答、联网搜索或 Agent 执行面板，分析与回答留给外部 AI。
- **本机优先、单文件可迁移**：单 Go 二进制内嵌网页，数据存于单个 SQLite 文件，默认仅用本机 Ollama 向量模型，不依赖外部数据库、Node 运行时或公网服务。
- **可控生命周期**：支持锁定防覆盖、显式替代关系（`supersedes`）、归档退出召回、彻底删除并阻止旧导出包回流。

**文档导航**
- [系统架构与模块说明](docs/architecture.md) · [多平台采集与模型接入](docs/sources.md) · [需求范围与后续计划](docs/requirements.md)
- [可选本机重排](docs/reranker.md) · [本地验收记录](docs/verification.md) · [召回评测](benchmark/README.md) · [Lightsail 私网部署](deploy/lightsail/README.md)
- [Codex / Antigravity 开发与使用规范](AGENTS.md) · [合成样本](examples/conversations.json)

---

## 快速体验

在 Mac 上双击 [scripts/demo.command](scripts/demo.command)，或在仓库根目录执行 `make demo`（需要 Go 1.25+），启动后打开 [http://127.0.0.1:17836/](http://127.0.0.1:17836/)。

- 从文件管理器直接打开 `web/index.html` 时，启动页会自动探测默认端口并在服务在线时跳转；该静态页不读取任何记忆数据。
- **样例库与个人体验库隔离**：若本机尚无 `.local/experience/memories.sqlite`，脚本会自动在 `.local/demo/` 导入六段合成样例；若已存在个人体验库，则优先打开个人体验库。单独体验样例可运行：
  ```sh
  DEMO_DATA=.local/demo DEMO_PORT=17837 ./scripts/demo.command
  ```
- 脚本仅按需拉起本机 Ollama，不自动下载模型；按 `Ctrl+C` 停止。

**完整体验路径（使用样例库）**
1. 在搜索框（`⌘K`）输入「冲突副本」，点击结果核对当时的用户决定、前后讨论与实施计划。
2. 改搜「断网时跨端改动如何避免相互覆盖」验证混合语义检索（左下角可查看后台向量化进度，向量未就绪时全文检索仍可用）。
3. 点击单条消息右侧链接图标复制定位地址（支持长消息字符偏移），复制原文时保留原始文字。
4. 在首页点击 **复制提示词** 将[通用导出提示词](web/export-prompt.txt)发给任意聊天 AI，返回的 JSON 可直接在首页粘贴预览；点击旁侧下拉箭头可复制各客户端 MCP 接入指令。
5. 在已配置本项目的 Codex 会话中提问「使用 ownmem 查找冲突副本，读取用户原话并附本地链接」。

---

## 运行方式

### 本机运行

```sh
make start
```

默认数据库为 `data/memories.sqlite`，监听 [http://127.0.0.1:17836/](http://127.0.0.1:17836/)。二进制已嵌入前端页面，无需 Node、外部数据库或 CDN。直接运行支持以下参数：

```sh
./bin/ownmem -data ./data -port 17836 -ollama http://127.0.0.1:11434 -model qwen3-embedding:0.6b-q8_0
```

- **全文检索**：基于 SQLite FTS5 与中日韩切分；传 `-ollama ''` 可只使用关键词检索。
- **混合检索**：需本机已安装对应 Ollama 向量模型（可用 `ollama list` 确认，另开终端运行 `OLLAMA_NO_CLOUD=1 ollama serve`）。本地模式仅接受回环或容器宿主机地址，不会自动回退到付费 API；外部模型须在设置页明确开启。已保存设置优先于启动参数。
- **索引与去重**：入库事务同步写入原文和全文索引，向量按批次后台补齐并按 `(输入, 模型)` 复用。更换向量模型后会重建对应向量。手动保存按项目、正文、来源和链接去重。
- **可选本机重排**：默认关闭。Apple Silicon Mac 可按需启用 `Qwen3-Reranker-0.6B`，仅对主动模糊混合检索的前 15 条去重候选重排，自动召回、Hook 与纯关键词搜索不调用。详见 [docs/reranker.md](docs/reranker.md) 与 [benchmark/RERANKER.md](benchmark/RERANKER.md)。

### Docker Compose

```sh
make docker
docker compose logs ownmem
docker compose down
```

`make docker` 按当前用户 UID/GID 启动非特权只读容器，默认仅发布到宿主机回环地址。支持环境变量 `DATA_DIR`、`PORT`、`OLLAMA_URL`、`EMBED_MODEL`。宿主机模型不可达时自动保留全文检索能力。

> **安全边界**：当前服务面向受信任的单用户本机环境，**没有公网账号认证与 TLS**。请勿将 17836 端口直接暴露到公网，也不要让两个运行中的实例同时读写同一份数据库文件。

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
- **项目清理与经验保留**：「项目 → 管理」支持永久删除前逐条勾选、脱敏改写并保留通用经验到「保留的经验」。

---

## MCP 与自动记忆（Codex / Antigravity）

项目内置 [.codex/config.toml](.codex/config.toml)，声明本地 Streamable HTTP 地址 `http://127.0.0.1:17836/mcp`（可用 `codex mcp get ownmem` 检查）。不同客户端可挂载 `/mcp/antigravity`、`/mcp/gemini`、`/mcp/claude`、`/mcp/chatgpt`、`/mcp/deepseek`、`/mcp/notebooklm`、`/mcp/other` 以记录默认写入来源。

| MCP 工具 | 用途与边界 |
| --- | --- |
| `memory_overview` | 列出项目概况，或按 `project`/`workspace` 返回常用标签、最多 6 条已确认背景与 12 个主题名；传 `include_discussions=true` 可附带参考讨论组 |
| `memory_search` | `manual` 支持 512 字主动检索；`auto` 限 200 字且须指定项目/工作区、最多返回 3 条，无充分证据返回空。支持 `source`、`channel` 过滤，命中助手提议且存在后续确认时附带 `user_reply_link` |
| `memory_get` | 按 `id`、`seq`、`offset` 回读原文，支持 `before=1..4` 取前文与 `next` 分页 |
| `memory_save` | 仅在用户明确要求保存时调用；支持 `type`、`topic`、`status`、`locked`、`supersedes`、`occurred_at` |

### 绑定工作区与 Hook

在目标项目根目录构建并绑定工作区（使用个人体验库时将 `./data` 换为 `.local/experience`）：

```sh
make build
./bin/ownmem -data ./data -workspace "$PWD" -bind-project Ownmem -aliases "个人记忆库,个人记忆系统"
python3 scripts/configure_hooks.py --port 17836
```

`configure_hooks.py` 仅合并当前项目的 `.codex/hooks.json` 与 `.agents/hooks.json`，不修改全局配置。请在客户端核对并信任对应 Hook 后重载工作区：

- **启动与按需召回**：`SessionStart` 注入少量已核实背景，`UserPromptSubmit` / `PreInvocation` 仅在命中回顾/决策意图时注入未展示过的已确认条目，全过程不调用模型、不访问网络。
- **异步采集**：`Stop` 事件仅将受校验的会话路径写入本地队列，后台协程跳过工具调用、凭据与围栏代码后入库（Antigravity 同时识别实施计划与设计文档）；自动提炼仅使用已配置的本地模型，结果进入「待核对」。

---

## 备份与迁移

通过 SQLite `VACUUM INTO` 导出一致性快照（包含原文、版本、附件、索引、向量与删除墓碑，不含 `settings.json` 密钥）：

```sh
./bin/ownmem -data ./data -backup ./memory-backup.sqlite
mkdir -m 700 ./restored
cp -n ./memory-backup.sqlite ./restored/memories.sqlite
./bin/ownmem -data ./restored -port 17837
```

容器内可使用：

```sh
docker compose exec -T ownmem /ownmem -data /data -backup /data/memory-backup.sqlite
```

迁移到新机器后按需安装同名向量模型，先在独立目录与端口核对条数和原文再切换。

---

## 验证命令

```sh
make check                                      # go vet + go test + 前端 JS 语法检查
go test -race ./...                             # 竞态检测
python3 scripts/check_automation.py             # Codex & Antigravity Hook 集成检查
python3 scripts/check_codex.py --expect 保留冲突副本  # 需已安装 Codex 且样例库运行中
node scripts/check_ui.cjs                       # 浏览器端到端回归（需 Playwright + Chrome）
python3 scripts/check_summary.py --ollama-port 11478  # 本地 Qwen3 4B 提炼检查
```
