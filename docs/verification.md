# 本地验收记录

2026-12-14 · 本机与 Docker · Mac / Apple M5 / 32 GB

**首轮完成路径**　ChatGPT 格式的合成导出或主动保存 → 网页检索及原文定位 → Codex 通过 MCP 读取或写入。另在独立的临时库中用经授权的真实 Markdown 历史对话验证中文检索。未发起云部署、付费推理或外部平台数据同步。

[桌面实测截图](assets/desktop.png) · [手机尺寸截图](assets/mobile.png) · [启动与操作](../README.md)

## 2026-12-15 · v2 演进与目录整理验收

在 Mac（Apple M5 / 32 GB）独立临时库与本机隔离 Ollama（端口 `11478`，`qwen3-embedding:0.6b-q8_0`）上验证 v2 架构改造与 `cmd/verblore` + `internal/verblore` 目录整理：

| 验收项 | 结果 |
| --- | --- |
| 静态检查与 Go 单测 + 竞态检测 | `make check`（`go vet`、`go test ./...`、全部前端与脚本 JS 语法检查）与 `go test -race -count=1 ./...` 全部通过，覆盖 v5→v6 迁移与备份恢复、远端工作区绑定、`-public-url` HTTPS/OAuth、外部 Rerank API 与零预算回退、上下文自动整理/二次印证晋升/未锁替换/一键撤销/锁定冲突保护、口语语义召回与防误触护栏、冷热归档与简报刷新、跨设备幂等同步与 Claude Code 扫描器 |
| 独立中文留出集自动召回（`validation.py --ollama-port 11478`） | `auto_direct` 14/16 → **16/16（100%）**；`auto_paraphrase`（口语改写）0/16 → **14/16（87.5%，P50 48.4 ms / P95 55.8 ms）**；`auto_near` **0/16 误注入**；`auto_unrelated` **0/12 误注入**；`auto_opt_out` **8/8 拦截（0.63 ms）** |
| 中文开发集混合评测（`make benchmark BENCH_ARGS="--ollama-port 11478"`） | `demo` 7/7（100%）、`challenge` 31/34（91.2%）、`auto_positive` **22/22（100%）**、`auto_opt_out` 8/8、`auto_scope` 2/2、`auto_unrelated` 6/6 |
| 自动化、Hook 与浏览器回归 | `scripts/check_automation.py`、`scripts/check_ui.cjs`、`scripts/check_mcp_auth.cjs`、`benchmark/hooks.py` 与 `unittest discover -s benchmark` 全部通过 |
| 部署模板校验 | `compose.yaml`、`deploy/lightsail/compose.yaml` 与 `VERBLORE_DOMAIN=mem.example.com docker compose -f deploy/cloud/compose.yaml` 均通过 `docker compose config --quiet` |
| 尚未实机验证项 | 真实 Linux 云服务器容器构建与公网 TLS、真实付费外部 Embedding/Rerank/Chat API 调用、真实云端 ChatGPT/Claude Remote MCP 实机握手、真实浏览器加载升级版 Chrome 扩展抓页注入 |

---

## 多来源、版本与阅读体验

| 验收项 | 结果 |
| --- | --- |
| 真实体验库 | 首轮临时回放后，按用户要求重新导入独立的本机体验库。初始 49 段，现有 48 段、440 条消息，保留 1 条删除记录。升级前后 48 份详情和 7 次查询逐一一致 |
| 富文本 | 真实对话中的实体名称、引用、链接和图表标记经过阅读层转换。检查现有 440 条消息，未遗留实体私有字符。用户截图对应的阅读页刷新后正文分隔线从 63 条变为 0 条，保留原消息定位 |
| 多来源导入 | 合成样本覆盖 ChatGPT、Codex、Gemini、DeepSeek、Antigravity、NotebookLM、手机采集、混合 ZIP 和目录，包含树分支、工具隐藏、同名文件及版本时间。没有通过原生平台登录去提取历史 |
| 合并与更新 | 四个来源的同一份材料合并展示并保留四个出处。更新 NotebookLM 后其他来源不变。同一 ID、相同时间、不同正文进入待核对。可查看并切换历史版本。相同模型输入复用向量，重复二进制原件单份保存 |
| 客户端 | Codex app-server 在临时环境分别调用六个 MCP 路径。使用模拟请求核对扩展入口和来源限制。桌面 Chrome 中以手机视口验证离线采集 JSON 的导出、重新导入和音频控件。未在真实移动设备、Gemini CLI、Antigravity IDE、用户常用浏览器扩展中登录或安装 |
| 附件 | Mac 的 Vision 从合成界面图片识别出可检索内容，PDFKit 提取到 PDF 文本层。读取 DOCX 原文和 WAV。3 个二进制样本取回后与原件一致。OCR 可能误识别汉字 |
| 本地模型 | Ollama 已安装 `qwen3:4b`，原有 `qwen3-embedding:0.6b-q8_0` 继续承担向量化。原生和 Docker 的合成对话测试通过。最终版短样本热运行 2.08 秒，三条原文不变，待确认事项仅摘录自用户原话。另一组已定案材料未产生额外待确认项。Ollama 显示的短任务加载占用分别为 3.5 GB 与 1.1 GB，大段文字可能需要更多内存 |
| 模型配置 | 向量检索和内容整理默认本地。外部模式以本机 HTTP 模拟服务验证鉴权、密钥遮蔽、显式确认、额度预留与结算、零预算降级、不跟随重定向。未调用真实外部模型 |
| 迁移 | 当前版本重新构建并启动 Docker Compose。容器备份在 Mac 原生程序恢复后，10 组合成记录、3 个附件字节、跨来源关系与 2 次混合检索均一致 |
| 测试 | `make check`、`go mod verify`、`go test -race -count=1 -cover ./...` 均通过，23 个 Go 测试、语句覆盖率 71.4%。浏览器回归脚本连续两次通过 |

更多支持范围见[接入与更新说明](sources.md)。

## 首轮验证结果

| 范围 | 实测 |
| --- | --- |
| 导入 | 6 段合成对话共 14 条消息。重复导入跳过 6 段，手工修改的项目、标签、收藏保留。测试覆盖 ZIP 数字分片、当前分支、工具与隐藏消息过滤、缺失节点、错误文件回滚 |
| 来源 | 同一提问重新生成的历史分支不会混入当前分支。Markdown 独立解析角色，保留连续两条助手发言。没有原始时间的文件显示未知 |
| 检索 | 本机 SQLite FTS5 + Ollama `qwen3-embedding:0.6b-q8_0`。关键词「冲突副本」返回原用户决定，改问「断网时跨端改动如何避免相互覆盖」仍返回同一对话。停用向量服务时仍能检索原文 |
| 网页 | Playwright 驱动本机 Chrome，覆盖导入、主动保存、标题标签、收藏、按来源筛选、长消息定位、复制、归档、删除和 HTML 转义。检查 320、390、768、834、1110、1440 像素宽度。手机与平板按视口模拟 |
| Codex | Codex CLI 0.172.0 的 app-server 在临时主目录中发现并调用 `memory_search`、`memory_get`、`memory_save`。检查命中原文和定位链接，重复写入仅产生 1 条记录。项目目录中 `codex mcp get verblore` 能识别配置 |
| 迁移 | 实际构建并运行本地 Docker Compose，重启后仍可检索。从容器导出 SQLite 快照，在新目录用 Mac 原生程序恢复。同版本下列表、6 条详情和两次检索的 9 个响应逐项相同 |
| 自动化 | `make check`、`go test -race -count=1 -cover ./...`、`docker compose config -q`、浏览器与 Codex 测试通过。9 个 Go 测试，语句覆盖率 69.3% |

## 真实历史对话回放

原始资料为用户指定项目的 23 份 ChatGPT 与 26 份 Codex 对话导出。468 条角色消息中剔除 10 条纯浏览器操作提示，保留 458 条，划分为 944 个检索片段。临时库与演示库、正式库分开，测试后已清理。原始历史记录没有写进仓库样本。

| 观察项 | 结果 |
| --- | --- |
| 指定目标对话的 17 个问题 | 15 个目标排第一，另 2 个分别在第 2、第 4 名 |
| 另 4 个无关问题 | 全部返回空结果 |
| 本机暖机后 21 次查询中位数 | 56 ms，包含本地查询向量生成和搜索，不含浏览器渲染 |

这些结果只衡量手工指定的目标对话排名。问题由开发时选取，部分参与调优，标题和正文有时也会偏离。它们无法代表独立测试准确率或记忆中陈述的真实性。检索会分别标注标题、原文、分类与相关片段，最终以说话人和原文为准。

排序参考 [QMD 的多路检索与排名融合](https://github.com/tobi/qmd/blob/main/src/store.ts)，在本项目中按对话去重，并将片段映射到消息序号和字符偏移量。没有引入独立检索服务。

## 当前边界

- **普通聊天采集**　已验证合成的 ChatGPT 导出格式和授权的真实 Markdown 记录。个人账户的其他原始导出包仍需按实际格式核验。不做所有原生客户端的后台监听。
- **多端同步**　已提供收件箱、文件导入、Mac 快捷脚本、网页选区扩展和手机离线采集页。没有部署移动端联网服务。
- **模型能力**　提供按需提炼要点，保留原文。未实现持续个人画像更新、自动音频转录或批量遗忘。
- **规模与部署**　当前向量检索在 SQLite 中扫描符合范围的片段。尚未测十万级以上片段、真实 2 核 4 GB 云服务器或公网访问。
