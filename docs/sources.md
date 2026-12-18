# 多平台采集与更新

先在本机打开 [记忆库](http://127.0.0.1:17836/)。以下入口接收你选择的资料，不需要把平台密码、登录 Cookie 或整个用户目录交给 Verblore。

## 本机访问凭据

首次启动时在数据目录下生成 `auth/settings.json`（0600）。打开注册页，输入自己的邮箱和新密码，选择该文件或粘贴其中的 `access_token`。邮箱只作为登录名，无邮件发送。注册成功后入口关闭，之后使用邮箱密码登录。在「记忆库设置」中退出。已登录会话摘要持久化在 `auth/sessions.json`（0600），重启或重新部署服务后免重新登录，也不会开放第二次注册。

### 首次连接与撤销

1. 登录后打开 **记忆库设置 → MCP 授权**，选择客户端，复制接入指令并粘贴到目标项目。也可以从首页「复制提示词」旁的箭头进入「接入 Agent」。复制不会创建授权或发送记忆。
2. 客户端发起连接后，在浏览器核对登录账户、客户端和本机返回地址。客户端名称由对方提供，只批准本人刚发起的请求。可以把授权备注改为「Codex · 笔记本」来区分设备。点「拒绝」不会签发凭据。
3. 点「允许访问」后，客户端自动完成兑换。回到 **MCP 授权**，点「刷新」可看见已授权客户端、权限、授权时间、最近访问及有效期。退出网页不影响已授权客户端。
4. 设备停用时点「撤销 → 确认撤销」。该授权的访问与续期从下一次请求起失效。重新连接需要再授权。多个项目共用同一台机器上同一端口和客户端的 stdio 授权。独立的 HTTP 授权和另一台设备各自管理。

| 接入方式 | 操作和权限 |
| --- | --- |
| 本机 Codex、Antigravity | 完整接入指令使用下方本机转发器。一次授权支持四个 MCP 工具及本机项目 Hook 召回。首次在浏览器确认，已有有效授权时复用 |
| 原生 HTTP MCP | 仅配置服务地址，由客户端完成 OAuth。Codex 在配置生效后执行 `codex mcp login verblore`。该授权只对指定的 MCP 地址生效 |
| 网页 | 登录会话单独管理，写入需同源 Origin。网页登录凭证不能直接调用 MCP |
| 旧版脚本、浏览器扩展 | 仍需本机访问密钥。扩展默认在 `chrome.storage.session` 保存（浏览器重开后需重设），也可在弹窗中勾选「记住密钥」以在重启后保持网页自动同步 |

两个本机转发器按需分别授权。启动新版服务后在 Verblore 目录运行对应的一行，端口应与运行中的服务一致。

```sh
./bin/verblore -mcp-login -mcp-client codex -port 17836
./bin/verblore -mcp-login -mcp-client antigravity -port 17836
```

- **授权流程**　命令会打开本机浏览器，等待 5 分钟。没有自动打开时可加 `-no-browser`，仅在本机浏览器打开命令给出的授权页。请勿转发链接或把浏览器回调地址贴进聊天。转发器和 Hook 运行时不会自行弹窗。
- **保管与续期**　服务端只保存客户端令牌摘要和授权记录。访问令牌有效 1 小时。允许离线续期时，每次换新同时替换刷新令牌，连续 90 天没有续期需重新授权。原生客户端负责自己的凭证存储。Verblore 转发器保存在当前系统用户的配置目录 `Verblore/mcp/<端口>/<客户端>/settings.json`，目录 0700、文件 0600。macOS 的配置目录是 `~/Library/Application Support`，Linux 通常是 `~/.config`。该私有文件含明文凭据，请勿共享。
- **权限与仅写令牌**　已授权的 MCP 客户端共享记忆库内容，不允许访问账户、设置、批量管理、附件 HTTP API 或扩展；另可在「MCP 授权」签发移动端/快捷指令专用的**仅写令牌**（`WriteOnly`，仅允许 `POST /api/capture/quick` 与 `POST /api/sync/document`，禁止一切读取与检索）。撤销不会停止本机独立的 Stop 采集，若要停止采集，在「自动记忆」关闭对应开关或停用 Stop Hook。
- **兼容范围**　原生 HTTP 需要支持 OAuth 授权码、PKCE S256、动态客户端注册、带目标地址的 `resource` 和本机回调。授权只接受本机回环地址，不会让远程聊天产品直接访问本机。只需要导出对话时无需授权。
- **旧版迁移**　HTTP 配置移除旧 `bearer_token_env_var` 或 Authorization 头后重新授权。stdio 和项目 Hook 优先读取已配对凭据，授权撤销或过期时不会切回旧密钥。没有配对文件时才兼容 `VERBLORE_ACCESS_FILE` 或原有的 `.local/verblore-client/<端口>/settings.json`。旧版 Mac 脚本仍按原方式读取。请移除不再需要的客户端旧密钥引用，勿删除服务端认证文件。旧访问密钥拥有广泛权限，无法按设备撤销，不应交给 AI。
- **恢复**　`auth/` 与客户端私有凭据均不进入 SQLite 快照。只把 SQLite 恢复到空目录时，使用新密钥注册并重新授权。原有客户端如报告授权失效，请重新运行登录命令。


## 把当前对话交给另一个 AI

1. 在首页点 **复制提示词**，把[通用导出提示词](../web/export-prompt.txt)粘贴到目标对话末尾。可以在前面写「项目用某某，只整理这次讨论的研究方法」来限定范围。
2. 已连接 Verblore 的 Agent 可以按提示逐条调用 `memory_save`。传当前工作区绝对路径 workspace，显式 project（或 proj）优先。首次保存自动创建项目，无法识别时归入「未分类」。如果只想拿到文件，点旁边的下拉箭头 → **导出对话**，勾选 **仅导出文件** 后再复制。
3. 普通聊天返回的 `verblore.json` 可以直接作为文件导入（旧版 `supersleep.json` 同样兼容）。若 AI 返回代码块，复制 JSON 后在首页的非输入区域按 ⌘V 或 Ctrl+V，或点 **导入 → 粘贴 JSON**。核对项目、来源和标题，点 **开始导入** 后才会写入。

**首次连接 Agent**　点提示词旁的下拉箭头 → **接入 Agent**，选择客户端并将 **接入指令** 粘贴到目标项目中。复制本身不会改动配置或发送记忆。

- Codex 和 Antigravity 的接入指令会让 Agent 绑定当前工作区，配置 MCP、项目规则和自动记忆。只核对并信任该项目的三个 Verblore Hook。重新加载后，在 **记忆库设置 → 自动记忆** 查看最近一轮的采集时间和新增或更新条数。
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
| Antigravity | `transcript.jsonl` / `transcript_full.jsonl`、Markdown 对话、`implementation_plan.md`、`task.md`、`walkthrough.md`、结构化 `steps` 或 `messages` JSON | 可选项目文件夹或已导出的材料。自动识别 `USER_INPUT` / `PLANNER_RESPONSE`（剥离 `<USER_REQUEST>` 与附带元数据标签，自动跳过工具调用伴随播报与等待后台任务/子代理期间的临时进度提示）及 `### User Input` / `### Planner Response`。不读取专有二进制会话库 |
| Google NotebookLM | 笔记、来源、导出文档及音频。支持文件夹、ZIP 和下述约定 JSON | 从 NotebookLM 或 Google Docs 导出后选择对应文件。`notes/`、`sources/` 可自动区分笔记和来源。没有直连 Google 账户，也不会访问导入的 URL |
| 手动与其他平台 | 粘贴的原文，Markdown、TXT、CSV、DOCX、PDF、图片、音频 | 原文片段可以补来源链接。Markdown 聊天用独立的 `## 用户` / `## 助手` 或 `## User` / `## Assistant` 行标识角色。普通 Markdown 作为文档处理 |

**目录选择** 只筛选常见资料、会话和附件文件。开发模式按规则跳过围栏代码、隐藏事件和工具记录，保留用户原话、首尾消息与关键讨论。导入前请排除不需要的文件。研究和日常模式保留可见问答。

**文件大小** 单次提交最多 512 MB，压缩包内识别的材料总计最多 256 MB，单个 Markdown 或文本文件最多 16 MB，单个附件最多 64 MB。单独上传的图片和音频会在阅读页显示。Mac 构建可在本机识别图片文字和提取 PDF 文本层，DOCX 读取正文。未提取到文字时仍保存原件和说明。音频支持播放，需自行附转录文字才能按内容检索。

### NotebookLM 的可选结构化格式

下面是 Verblore 接受的交换格式，供整理后的导出资料使用。原始 Markdown、DOCX、图片或 PDF 不需要转换成 JSON。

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

**电脑浏览器**　在「记忆库设置 → 采集与接入」下载 [Chrome 扩展](http://127.0.0.1:17836/extension.zip)。解压后，在扩展管理页通过开发者模式加载已解压的文件夹。扩展支持配置本地（`http://127.0.0.1:17836`）或云端 HTTPS 服务地址，在 Gemini / ChatGPT / Claude / DeepSeek 网页中默认开启三项自动能力：① **空白新对话「接着上次继续」热交接**：打开空白新对话并聚焦输入框时，若近期在 Codex / Antigravity 或其他 AI 刚结束过讨论，会在输入框上方浮出轻量交接条，一键带入目标、已敲定要点与下一步；② **输入浮出记忆提醒与临时暂停召回**：打字停顿时自动调用语义护栏检索（同时覆盖结构化结论与近期热交接），命中后在输入框上方浮出卡片，点击一键塞入 `<verblore-evidence>`；浮出卡片与扩展弹窗均支持**临时暂停召回**（可选「仅本对话」「30分钟」「2小时」「今天」或「手动恢复前」，全局暂停时扩展图标显示「停」徽标，到期自动恢复或随时一键恢复，且不影响自动静默同步与弹窗手动搜索）；③ **对话后自动静默同步与滑窗归并**：回复输出稳定后自动按稳定会话 ID 幂等同步到 Verblore（自动剥离已注入证据块、过滤屏幕阅读器辅助节点并尊重删除墓碑）；针对 Gemini 等长对话的懒加载/虚拟滚动，前后端协同执行滑动窗口重叠拼接与防子集降级保护（重开旧对话时不会用局部末尾覆盖已存完整历史，临时路由升级为正式会话 URL 时自动归并迁移），弹窗另提供「拉全历史并同步」按钮自动向上翻页汇总整场对话。同时也保留右键选中保存、手动抓取当前对话与弹窗「快捷召回」。

**新设备一键接入与云端实时同步（Codex / Antigravity）**　云端部署后，新电脑可直接从网页「AI 接入 → 新设备一键命令」复制执行：

```sh
# macOS / Linux（可用 --device 指定可读设备名，如 company-mac）
curl -fsSL https://<域名>/install.sh | sh -s -- --client all --device company-mac

# Windows PowerShell（可用 -Device 指定可读设备名，如 home-win）
& ([scriptblock]::Create((irm https://<域名>/install.ps1))) -Client all -Device home-win
```

脚本自动下载并校验对应架构的 `verblore` 单文件二进制，随后执行 `verblore -setup -server https://<域名> -mcp-client all -device <设备名> -worker-backend auto` 完成浏览器 OAuth 授权、安全合并全局 MCP 与 Hook（保留原有配置并写 `.verblore.bak` 备份），并自动为本机安装轻量 15 分钟定时整理任务（macOS `LaunchAgent` / Linux `systemd --user` timer / Windows `schtasks`；可用 `--no-worker` 关闭或 `--worker-backend antigravity,codex` 指定优先后端）。启用云端 `Stop` Hook 后，每轮对话结束仅将**当前这一轮会话**落盘并异步短命推送到 `POST /api/sync/session`（不扫描历史会话、无常驻进程），同时顺带上报轻量只读 Git 现场（无凭据 `remote` 指纹、`branch`、`HEAD` 与未提交文件数，不上传代码 diff）与 Antigravity 会话的计划产物（`task.md`、`implementation_plan.md`、`design.md`、`walkthrough.md`）及 `.user_uploaded/`、`file://` 引用文件（安全路径与密钥校验通过后去重上传）。首次遇到新工作区时优先按规范化 Git Remote 指纹跨 macOS/Linux/Windows 自动对齐已有项目，次选 Git 根目录名或目录名建项并持久化绑定（默认开启召回）。

**跨设备 / 跨软件续聊（含同 Agent 跨电脑接棒：公司 Antigravity ↔ 家里 Antigravity）**　任意已入库会话均支持自动设备感知交接与受控上下文续聊，不改写任何客户端私有历史库：

1. **自动热交接与任务线收敛**：`SessionStart` 与 `PrePrompt` Hook 及 MCP 转发器自动携带本机 `device`（支持 `VERBLORE_DEVICE` 或 `-setup -device` 配置），跨设备热交接默认保留 72 小时（覆盖跨夜与周末），不再屏蔽同平台另一台电脑的活跃会话，直接注入来源设备、Git 分支与关联计划文档摘要。续聊产生新会话同步上云后，自动串联 `thread_id` 并将旧设备交接标为已接管（`superseded`），避免往返切换重复弹出过时进度。
2. **网页端「跨设备交接板」与一键续聊**：首页顶部交接板支持按来源设备筛选、查看 Git 分支/未提交提醒/计划文档/任务线徽章，一键「续聊」「复制交接」「原文」或「标为已收尾」。
3. **MCP 直接调用 `memory_sessions` / `memory_resume`**：`memory_sessions` 支持 `other_devices_only=true`、`active_only=true` 与 `thread_id` 筛选；`memory_resume`（留空或传 `latest`）自动优先匹配其他设备的活跃会话，并把最新 `task.md` / `implementation_plan.md`、Git 分支现场、已确认结论与近期原文一次打包返回。
4. **本机 CLI 一键单条或批量拉起（`-resume` / `-resume-batch`）**：
   ```sh
   verblore -resume <memory-id或latest> -mcp-client codex -server https://<域名>
   verblore -resume <memory-id或latest> -mcp-client antigravity -server https://<域名>
   # 回家后一键把另一台电脑最近未收尾的 3 条活跃交接批量建为本机 Antigravity 新会话：
   verblore -resume-batch 3 -mcp-client antigravity -server https://<域名>
   ```
   Codex 会在绑定的项目目录直接拉起带上下文的交互式新会话；Antigravity 在语言服务环境下会调用 `ConversationService/CreateConversation` 自动创建新对话（在外部系统终端运行则自动复制到剪贴板或输出批量交接摘要）；加 `-resume-print` 可只输出提示词。

**按需补传历史会话（`-sync`）**　仅当需要把某个旧项目的历史对话补传到云端时，可手动按目录或项目过滤执行：

```sh
verblore -sync -sync-once -mcp-client codex -server https://<域名> -workspace /你的项目绝对路径
```

也可附加 `-project <项目名>` 指定目标项目，或使用 `-sync-new-only` 仅记录历史基线并同步后续新对话。所有同步请求均经敏感清洗并通过 `POST /api/sync/session` 幂等推送，断网重连不丢消息且尊重删除墓碑。详见 [组件选型与分平台方案](platforms.md)。

**Mac**　复制需要记录的文字，双击 [save-clipboard.command](../scripts/save-clipboard.command)。该脚本只在启动时读取一次剪贴板。命令行也可传入文本。

```sh
printf '%s' '保留当前版和冲突副本' | python3 scripts/save_text.py --source Codex --project 笔记 --kind 开发
```

**手机和安卓平板**　云端部署后，直接用手机浏览器访问 `https://<域名>/mobile`（可添加到主屏幕作为轻量 PWA），配合「MCP 授权」生成的仅写令牌（或已登录会话）实现 2 秒文字/原则/决策速记、拍图上传与**浏览器语音直录**（自动排队由本机 Whisper 或远程 Worker 转写，支持 iOS 快捷指令直连 `POST /api/capture/quick`）。若需完全离线使用，仍可下载 [离线采集页](http://127.0.0.1:17836/capture.html) 导出 JSON 回传导入。外部活文档/笔记（如 Google Docs、飞书文档、本地笔记）可通过 `POST /api/sync/document` 传入 `external_id` 与 `markdown` 做幂等增量同步（自动保留历史版本并尊重删除墓碑）。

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

可选的全局自动写入适用于 Codex 和 Antigravity：本机库在全局 Stop Hook 中调用 `/绝对路径/verblore -hook codex -auto-capture /记忆库绝对目录`；云端库直接调用 `/绝对路径/verblore -hook codex -server https://<域名>`（Antigravity 将 `codex` 换成 `antigravity`，或直接通过 `verblore -setup -server https://<域名> -mcp-client all` 一键合并配置）。启用后所有项目在每轮结束时异步采集并推送，已有绑定及关闭开关优先。新工作区使用最近的 Git 根目录名或当前目录名自动创建项目并持久化绑定（默认开启采集、提炼与召回）。无法识别或临时目录写入「未分类」，不绑定主目录。关闭全局 Stop Hook 可停止全局采集，项目单独安装的 Hook 仍独立运行。

stdio 通过 `-mcp-login` 完成本机授权。客户端未传 workspace 时，适配器使用进程当前目录。Antigravity 使用 `-mcp-stdio -mcp-client antigravity`，共享进程的客户端应显式传当前工作区。

「记忆库设置 → 采集与接入」可直接复制 HTTP 配置。首次连接需要在浏览器确认。请合并到已有配置，不要覆盖其他服务。

| 客户端 | 入口 | 参考 |
| --- | --- | --- |
| Codex | `http://127.0.0.1:17836/mcp` | [Codex MCP](https://developers.openai.com/codex/mcp/) |
| Gemini CLI | `http://127.0.0.1:17836/mcp/gemini`，字段 `httpUrl` | [Gemini CLI MCP](https://geminicli.com/docs/tools/mcp-server/) |
| Antigravity | `http://127.0.0.1:17836/mcp/antigravity`，字段 `serverUrl` | [Antigravity MCP](https://antigravity.google/docs/ide/mcp) |

同一套工具也挂在 `/mcp/chatgpt`、`/mcp/deepseek`、`/mcp/notebooklm`、`/mcp/claude` 和 `/mcp/other`，供能够访问本机的兼容客户端使用。这些路径为显式写入提供默认来源，不会让云端聊天产品自行访问电脑。

在「记忆库设置 → 模型与用量」单独配置向量检索和内容整理。

- **本地**　默认使用 Ollama，不要求配置外部密钥。向量模型 `qwen3-embedding:0.6b-q8_0`，内容整理模型 `qwen3:4b`。模型名可改，关闭向量后仍能全文检索。
- **外部**　使用 OpenAI 兼容 Base URL、模型 ID 和 Key。系统分别调用 `/embeddings` 和 `/chat/completions`，并按服务商返回的缓存命中 Token 自动折算月度账本与退回 4xx/5xx 失败预扣；实时同步会话默认 5 分钟静默防抖后入队整理。
- **本机 CLI Worker / 服务器本机 CLI（仅内容整理）**　支持两种零整理 API 费用的 CLI 模式：① `worker`（远程领单）：由已接入的电脑自动认领云端整理单并复用 `codex` / `agy` 执行；② `cli`（服务器本机 CLI）：直接在 Verblore 所在服务器/主机上拉起已登录的 `codex` 或 `agy` CLI 处理结构化整理与实体抽取，不依赖远程电脑开机。
- **语音转写（音频速记）**　在「记忆库设置 → 模型与用量」可配置 `local`（本机 `whisper-cli`/`mlx_whisper`/`whisper`）、`worker`（本机 Worker 顺带领单转写，推荐云端）或 `external`（OpenAI 兼容 `/audio/transcriptions`），原音频始终保留可回听。
- **加密滚动备份**　启动服务时传入 `-backup-key-file <0600密钥文件>`（可用 `verblore -generate-backup-key <path>` 生成）即可自动输出 AES-256-GCM 加密快照（`.sqlite.enc`），离线用 `verblore -decrypt-backup <in.sqlite.enc> -backup-key-file <key> -out <plain.sqlite>` 还原。
- **费用**　填写人民币每百万 Token 单价。按请求字节数和最大输出预留估算费用，有用量回执时按回执结算。默认月预算 10 元，按北京时间月份计算，0 元停用付费请求。估算依赖填写的价格和服务商回执，不能替代服务商的硬限额。测试外部连接也会计入。
- **密钥**　配置单独存储在数据目录下的 `settings.json`，权限 0600，明文保存。读取配置接口不会回显 Key，SQLite 快照不包含 Key。迁移到新设备需要重新配置。


### 本地要点提炼

打开一条记录，选择右上角的「更多操作 → 提炼要点」。本地模型用结构化输出区分用户需求、明确决定和助手建议。待确认事项只引用最近一条用户消息里明确说没有定下来的原话，可能漏掉更早的未决问题。生成内容可单独移除，判断时仍应核对原文。

可用 `python3 scripts/check_summary.py --ollama-port 11478` 测试体验库所用的 Ollama 实例。此命令创建独立的临时数据库，只提交合成样例。使用默认 Ollama 端口 11434 时省略端口参数。
