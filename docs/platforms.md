# Verblore 组件实效与分平台接入方案

本文档回答两个核心问题：
1. **每个组件到底起什么作用、什么时候该开、成本和效果如何**；
2. **不同 AI 平台（本地 Agent、云端 Remote MCP、普通网页聊天、手机端）分别该用哪一套最顺手的读写方案**。

---

## 一、核心组件选型矩阵

| 组件 | 职责 | 真实效果与资源消耗 | 推荐配置 |
| --- | --- | --- | --- |
| **SQLite FTS5 + 中文切分** | 精确关键词、专有名词、原话回溯 | 0 额外内存、毫秒级；对口语改写能力弱 | **始终开启（底座）** |
| **Embedding + Int8 内存缓存** | 混合语义检索 + `insights` 毫秒级语义 Hook | 10 万条 1024 维 Int8 向量仅占 ~100 MiB；把口语改写自动召回从 0 提升至语义可用 | **必开**；本机用 Ollama `qwen3-embedding:0.6b-q8_0`，云端用低价 `/embeddings` API |
| **Reranker（精排）** | 对主动模糊混合检索前 15 候选精排 | 留出集 Hit@1 +9.4%、前五集齐 +6.8%；本地 MLX 约 1.3–1.7 GB 内存，外部 API 占 0 本地内存 | **Mac 按需用 MLX，Linux 云端必选外部 `/rerank` API**（单次 < ¥0.0002） |
| **上下文感知自动整理（`AutoConsolidate`）** | 对照已有记忆执行 `ADD / REINFORCE / SUPERSEDE / NOOP` | 自动生成可召回的 `inferred` 记忆，2 次独立印证自动升 `confirmed`，自动替代未锁定旧结论，已锁定项绝不覆盖，所有自动变更支持一键撤销 | **推荐开启**；云端配合高性价比外部 `/chat/completions` API + ¥10 月预算 |
| **长期生命周期引擎（`compact`）** | 定时冷热分层、重复合并、过时目标标记、项目简报刷新 | 每 6 小时自动运行（也可手动触发），防止噪声对话无限稀释 Top-K | **自动运行**；在「记忆库设置 → 自动记忆」查看健康度与一键运行 |
| **Hook 注入（`SessionStart` + `PrePrompt`）** | 在 Agent 思考前自动注入生效记忆与口语语义命中 | `SessionStart` 注入项目核心记忆，`PrePrompt` 走小表 `insights` 向量 + 对比词/属性防误触护栏 | **本地 Coding Agent 必开** |

---

## 二、按平台分层的最佳接入方案

不同平台的能力边界差异很大，不要一套方式硬套所有客户端：

| 梯队 | 代表平台 | 推荐采集方案（写） | 推荐召回方案（读） |
| --- | --- | --- | --- |
| **1. 本地 Coding Agent** | Codex、Antigravity、Claude Code、Gemini CLI | **本机增量同步器 `verblore -sync`**（支持 Codex / Antigravity / Claude Code 持久化游标断点续传，同时兼容本地和云端 HTTPS Verblore）+ 项目 Stop Hook | **stdio / HTTP MCP + Hook**（`SessionStart` 项目核心记忆 + `PrePrompt` 小表语义召回 + 按需 `memory_search` / `memory_get`） |
| **2. 云端 Remote MCP 客户端** | ChatGPT、Claude Web/Desktop | 升级版 Chrome 扩展**一键抓取当前网页整段对话**（辅以对话中显式 `memory_save`） | 云端 Verblore 启用 `-public-url https://<域名>`，通过 **HTTPS + OAuth2 PKCE** 原生直连 `/mcp/chatgpt` 或 `/mcp/claude` |
| **3. 无 Remote MCP 的网页 AI** | Gemini Web、DeepSeek Web、NotebookLM | Chrome 扩展**对话结束后自动静默同步**（按会话 URL 幂等更新，自动清洗已注入证据块；NotebookLM 辅以导出包/自动收件箱） | Chrome 扩展**输入时自动浮出记忆提醒（点击一键塞入输入框）**，后端复用小表语义向量与防误触护栏，也可在弹窗「快捷召回」手动搜索 |
| **4. 手机 / 平板碎片输入** | iOS / Android | 云端启用 HTTPS 后，直接浏览器访问 PWA 页面或用快捷指令 `POST /api/clip`（无云端时用离线 `capture.html`） | 手机浏览器直接登录 Verblore 查阅项目概览与复制背景 |

---

## 三、本地开发机 + 云端主库的推荐工作流

1. **云端部署**：参考 [deploy/cloud/README.md](../deploy/cloud/README.md)，在 1C2G 或 2C2G Linux 云机启动 `verblore` + `caddy`（自动 HTTPS），配置外部 Embedding / Reranker / Consolidation API 并开启「自动整理与乐观合并」，设月预算上限 10 元。
2. **开发机配对**：
   ```sh
   ./bin/verblore -mcp-login -mcp-client codex -server https://mem.example.com
   ./bin/verblore -mcp-login -mcp-client antigravity -server https://mem.example.com
   ```
3. **跨设备会话自动同步**（后台或开机自启运行）：
   ```sh
   ./bin/verblore -sync -mcp-client codex -server https://mem.example.com
   ```
   它会自动增量发现本机 Codex、Antigravity 与 Claude Code 的新会话，客户端清洗密钥与工具日志后幂等推送到云端 Verblore，离线不丢消息、已删除条目不复活。
4. **日常治理（每周花 1 分钟即可）**：打开「记忆库设置 → 自动记忆」，扫一眼「近期自动变更」和健康度统计；对关键决策点「锁定」，对不满意的自动更新点「撤销」。
