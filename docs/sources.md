# 多平台采集与更新

先在本机打开 [记忆库](http://127.0.0.1:17836/)。以下入口接收你选择的资料，不需要把平台密码、登录 Cookie 或整个用户目录交给 Ownmem。

## 把当前对话交给另一个 AI

1. 在首页点 **复制提示词**，把[通用导出提示词](../web/export-prompt.txt)粘贴到目标对话末尾。可以在前面写「项目用某某，只整理这次讨论的研究方法」来限定范围。
2. 已连接 Ownmem 的 Agent 可以按提示逐条调用 `memory_save`。如果只想拿到文件，点旁边的下拉箭头 → **导出对话**，勾选 **仅导出文件** 后再复制。
3. 普通聊天返回的 `ownmem.json` 可以直接作为文件导入（旧版 `supersleep.json` 同样兼容）。若 AI 返回代码块，复制 JSON 后在首页的非输入区域按 ⌘V 或 Ctrl+V，或点 **导入 → 粘贴 JSON**。核对项目、来源和标题，点 **开始导入** 后才会写入。

**首次连接 Agent**　点提示词旁的下拉箭头 → **接入 Agent**，选择客户端并将 **接入指令** 粘贴到目标项目中。复制本身不会改动配置或发送记忆。

- Codex 和 Antigravity 的接入指令会让 Agent 绑定当前工作区，配置 MCP、项目规则和自动记忆。只核对并信任该项目的三个 Ownmem Hook。重新加载后，在 **记忆库设置 → 自动记忆** 查看最近一轮的采集时间和新增或更新条数。
- 其他客户端的接入指令只配置 MCP 和项目规则。只需要连接服务时，可单独复制 **仅配置** 或 **仅服务地址**。**持久化规则** 不包含安装步骤。

提示词方式按主题保存文字片段，问答角色保存在 Markdown 正文中。它只能覆盖 AI 看得到的材料，无法还原被截断的原文。需要逐条消息、原始时间和稳定会话 ID 时，优先使用平台导出文件。改写后的摘要可能被识别为另一条记录。

## 一次导入多个来源

1. 点右上角 **导入**，填写共同项目名。可以先选 Codex，再选择文件或文件夹。
2. 选择下一批来源，例如 Antigravity 或 NotebookLM，继续选择资料。各批次可以单独调整来源和场景，也可以移除。
3. 检查批次后点 **开始导入**。结果会列出新增、合并、更新、待核对和跳过的数量。任一文件格式错误时，本次数据库事务会回滚。
4. 同一内容有多个出处时，展开正文标题下的 **来源 / 其他版本**。可以切换每个出处，查看原来的消息，或者将核对过的版本设为当前版本。

| 来源 | 支持的输入 | 使用方式和边界 |
| --- | --- | --- |
| ChatGPT | 官方 ZIP、`conversations.json`、带序号分片 | [申请数据导出](https://help.openai.com/en/articles/7260999-exporting-your-chatgpt-history-and-data)。从当前分支往前追溯，跳过工具、隐藏消息和非文本部分。ZIP 内的媒体不会自动关联到消息 |
| Codex | `rollout-*.jsonl`、`.jsonl.zst`、Markdown、MCP | 选取需要的会话文件。兼容 `session_meta`、`event_msg` 和 `response_item`。这两类消息事件可能重复，只选择一套可用记录 |
| Gemini | Google Takeout 中 Gemini Apps 的 `MyActivity.html` / JSON、ZIP、Gemini CLI 的常见会话 JSON 和 JSONL | [Google 导出说明](https://support.google.com/gemini/answer/16920332?hl=en)。选择 My Activity 下的 Gemini Apps。活动记录缺少会话关系时按问答单独存储。支持常见英文和部分中文提示，其他语言格式未覆盖 |
| DeepSeek | 含 `chat_sessions/*.json` 的导出包、消息 JSON、旧版映射树 | 支持 `REQUEST`、`RESPONSE` 和 `TEMPLATE_RESPONSE`。跳过思考和工具片段。树形数据按当前分支选择，缺少当前节点时对数字 ID 选最大值。[公开格式参考](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/account/deepseek-chat-import/src/format.ts) |
| Antigravity | Markdown 对话、`implementation_plan.md`、`task.md`、`walkthrough.md`、结构化 `steps` 或 `messages` JSON | 可选项目文件夹或已导出的材料。识别 `### User Input` / `### Planner Response`。不读取专有二进制会话库 |
| Google NotebookLM | 笔记、来源、导出文档及音频。支持文件夹、ZIP 和下述约定 JSON | 从 NotebookLM 或 Google Docs 导出后选择对应文件。`notes/`、`sources/` 可自动区分笔记和来源。没有直连 Google 账户，也不会访问导入的 URL |
| 手动与其他平台 | 粘贴的原文，Markdown、TXT、CSV、DOCX、PDF、图片、音频 | 原文片段可以补来源链接。Markdown 聊天用独立的 `## 用户` / `## 助手` 或 `## User` / `## Assistant` 行标识角色。普通 Markdown 作为文档处理 |

**目录选择** 只筛选常见资料、会话和附件文件。开发模式按规则跳过围栏代码、隐藏事件和工具记录，保留用户原话、首尾消息与关键讨论。导入前请排除不需要的文件。研究和日常模式保留可见问答。

**文件大小** 单次提交最多 512 MB，压缩包内识别的材料总计最多 256 MB，单个 Markdown 或文本文件最多 16 MB，单个附件最多 64 MB。单独上传的图片和音频会在阅读页显示。Mac 构建可在本机识别图片文字和提取 PDF 文本层，DOCX 读取正文。未提取到文字时仍保存原件和说明。音频支持播放，需自行附转录文字才能按内容检索。

### NotebookLM 的可选结构化格式

下面是 Ownmem 接受的交换格式，供整理后的导出资料使用。原始 Markdown、DOCX、图片或 PDF 不需要转换成 JSON。

```json
{
  "notebookId": "journal",
  "title": "设计笔记",
  "notes": [{"id": "n1", "title": "离线计划", "content": "离线修改采用本地队列。", "updated_at": "2026-12-10T05:00:00Z"}],
  "sources": [{"sourceId": "s1", "title": "需求访谈", "text": "跨端修改后要能回看冲突副本。", "url": "https://example.com/source"}],
  "documents": [{"id": "d1", "title": "实施方案", "markdown": "先验证重试，再测试恢复。"}]
}
```

### 哪些内容会合并

- **同一来源重复导入**　有平台会话 ID 时先按平台和 ID 识别。内容相同则跳过。文件夹中的普通文件使用来源、项目及相对路径跟踪，修改时间用于判断先后。路径变化后可能识别为新记录。
- **跨平台重复正文**　对整条记录按顺序比较各段正文和对话角色，统一换行并去掉段落两端空白。相同正文合并展示，仍可按平台、项目、标签筛选。过短的孤立文字独立保存。不会因标题同名或向量相近而合并。
- **更新与冲突**　同一稳定 ID 收到更新版本时保留旧版、刷新当前检索、移除过期的模型要点。旧导出不会覆盖更新内容。同一 ID 和时间出现不同正文时，标记为待核对。只有裸文件名且没有稳定 ID 时，修改内容可能产生新条目。
- **附件与索引**　相同字节的附件共用存储，模型相同且实际输入相同的向量复用。当前来源被删除时，其他独立来源仍可查阅。最后一个引用被删除时清理对应附件及索引。
- **不会反写源平台**　所有修改留在本机。重新导入旧快照时，相同的已删除记录 ID 会跳过。其他真实来源、已导出的快照或不同 ID 的副本仍可能保留相同内容。

### 平台、渠道与时间

| 字段 | 含义 |
| --- | --- |
| `source` | 资料的原始平台。显式保存时优先使用已指定平台，再匹配已知链接域名，最后按 MCP 入口或手动保存归类 |
| `writer` | 实际使用的客户端入口。例如 Codex 转存 Gemini 资料时，原始平台是 Gemini，写入客户端是 Codex |
| `channel` | `mcp`、`hook`、`manual`、`browser`、`paste`、`capture`、`file`、`inbox`。历史版本未记录渠道时用 `unknown` 筛选 |
| `occurred_at` | 导入包和 MCP 可传的原始时间。已知年月日就用 `YYYY-MM-DD`，已知完整时间请带时区。未知省略。导入包还兼容 `createdAt` |
| `updated_at` | 资料在来源平台的最后更新时间。导入包也支持 `updatedAt` |
| `first_saved` / `saved` | 首次入库和最近一次保存新内容的时间。同文补齐日期不会改变两者 |

Markdown 对话可在首个角色标题之前写 `created_at: 2025-03-06T16:20:00+08:00`，或者给角色标题标时间，如 `## 用户 · 2025-03-06T16:21:00+08:00`。优先使用会话创建时间，缺失时参考最早可用消息。文件系统时间只用于识别修订，正文提及日期、导出时间和上传时间不会替代对话时间。

在侧栏点原始来源或项目可限制范围。来源筛选作用于合并展示前的记录。同文在多个来源都存在时，同时选择这些来源会合并展示，计数可能小于各来源条数之和。展开来源可核对每一份独立记录。

## 采集入口

**电脑浏览器**　在「记忆库设置 → 采集与接入」下载 [Chrome 扩展](http://127.0.0.1:17836/extension.zip)。解压后，在扩展管理页通过开发者模式加载已解压的文件夹。选中文字后使用右键菜单，或从扩展弹窗粘贴文本。只处理主动提交的内容，右键保存会去掉网址查询参数和片段。扩展使用本机默认端口 17836。

**Mac**　复制需要记录的文字，双击 [save-clipboard.command](../scripts/save-clipboard.command)。该脚本只在启动时读取一次剪贴板。命令行也可传入文本。

```sh
printf '%s' '保留当前版和冲突副本' | python3 scripts/save_text.py --source Codex --project 笔记 --kind 开发
```

**手机和安卓平板**　把 [离线采集页](http://127.0.0.1:17836/capture.html) 传到设备，用能运行本地 HTML 的浏览器打开。粘贴文字、选择附件后导出 JSON，发送回 Mac 后导入，或者放入自己的同步收件箱。临时内容只在当前页面，关页前请确认导出成功。采集页不会联网，不要求把记忆服务暴露给其他设备。没有系统级后台读取功能。

**自动导入**　在「记忆库设置 → 采集与接入」启用收件箱。服务每 5 秒检查一次，连续两次扫描文件大小和修改时间一致才处理。原文件保留在目录里。界面显示最近导入结果。默认仅扫描数据目录下的 `inbox`，也可通过 `-inbox /absolute/path/to/inbox` 指定专门的同步目录。启用前先确认目录下的资料都可以入库。不要选择整个主目录或工作盘。

```text
inbox/
  Codex/项目甲/rollout-demo.jsonl
  Antigravity/项目甲/implementation_plan.md
  Gemini/调研/MyActivity.html
  NotebookLM/调研/notes/note.md
  DeepSeek/调研/deepseek_data.zip
```

## MCP 与模型

「记忆库设置 → 采集与接入」可以直接复制各客户端的配置片段。请合并到已有配置，不要覆盖其他服务。

| 客户端 | 入口 | 参考 |
| --- | --- | --- |
| Codex | `http://127.0.0.1:17836/mcp` | [Codex MCP](https://developers.openai.com/codex/mcp/) |
| Gemini CLI | `http://127.0.0.1:17836/mcp/gemini`，字段 `httpUrl` | [Gemini CLI MCP](https://geminicli.com/docs/tools/mcp-server/) |
| Antigravity | `http://127.0.0.1:17836/mcp/antigravity`，字段 `serverUrl` | [Antigravity MCP](https://antigravity.google/docs/ide/mcp) |

同一套工具也挂在 `/mcp/chatgpt`、`/mcp/deepseek`、`/mcp/notebooklm`、`/mcp/claude` 和 `/mcp/other`，供能够访问本机的兼容客户端使用。这些路径为显式写入提供默认来源，不会让云端聊天产品自行访问电脑。

在「记忆库设置 → 模型与用量」单独配置向量检索和内容整理。

- **本地**　默认使用 Ollama，不要求配置外部密钥。向量模型 `qwen3-embedding:0.6b-q8_0`，内容整理模型 `qwen3:4b`。模型名可改，关闭向量后仍能全文检索。
- **外部**　使用 OpenAI 兼容 Base URL、模型 ID 和 Key。系统分别调用 `/embeddings` 和 `/chat/completions`。保存前会要求确认外部向量重建。外部内容整理仅在单条记录中点击「更多操作 → 提炼要点」并确认后发送。
- **费用**　填写人民币每百万 Token 单价。按请求字节数和最大输出预留估算费用，有用量回执时按回执结算。默认月预算 10 元，按北京时间月份计算，0 元停用付费请求。估算依赖填写的价格和服务商回执，不能替代服务商的硬限额。测试外部连接也会计入。
- **密钥**　配置单独存储在数据目录下的 `settings.json`，权限 0600，明文保存。读取配置接口不会回显 Key，SQLite 快照不包含 Key。迁移到新设备需要重新配置。


### 本地要点提炼

打开一条记录，选择右上角的「更多操作 → 提炼要点」。本地模型用结构化输出区分用户需求、明确决定和助手建议。待确认事项只引用最近一条用户消息里明确说没有定下来的原话，可能漏掉更早的未决问题。生成内容可单独移除，判断时仍应核对原文。

可用 `python3 scripts/check_summary.py --ollama-port 11478` 测试体验库所用的 Ollama 实例。此命令创建独立的临时数据库，只提交合成样例。使用默认 Ollama 端口 11434 时省略端口参数。
