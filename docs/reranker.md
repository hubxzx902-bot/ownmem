# 可选重排（本机 MLX 与云端外部 API）

默认关闭。关闭时只需原有 Go 程序，无需 Python、重排服务或新的数据库索引。启用后，Web 搜索和 MCP 主动搜索共用同一个重排步骤，检索结果仍指向原文。

支持两种后端模式：
- **本机 Qwen3（Apple Silicon Mac）**：固定访问 `127.0.0.1:<port>` 的本地 MLX 边车。
- **外部 API（Linux 云服务器推荐）**：在「记忆库设置 → 模型与用量 → 重排服务」选择「外部 API」，填写兼容标准 `/rerank` 格式（SiliconFlow / Jina / Cohere / Fireworks / Together / Voyage 等）或阿里云百炼 DashScope（原生 `https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank` / `https://dashscope.aliyuncs.com/api/v1` 与兼容端点 `https://dashscope.aliyuncs.com/compatible-api/v1`）的 Base URL、模型 ID、API Key 和人民币单价。调用占用 0 本地内存，计入统一月度预算，超预算、超时或服务异常时自动回退原排序。

## 在 Apple 芯片 Mac 上试用

在项目根目录操作。需要 Go 1.25+、uv、Python 3.12、curl、shasum，以及本机已有的 Ollama 向量模型。首次准备会从公开包仓库安装锁定依赖，从 Hugging Face 下载约 1.2 GB 的[官方 Qwen3-Reranker-0.6B](https://huggingface.co/Qwen/Qwen3-Reranker-0.6B/tree/e61197ed45024b0ed8a2d74b80b4d909f1255473) 权重、模板、配置和词表，逐文件核验 SHA-256。

```sh
sh scripts/reranker/prepare.sh
.local/reranker/venv/bin/python scripts/reranker/serve.py --port 17838
```

看到「已就绪」后保留该终端。服务只读取本地文件，使用 MLX 运行原始 BF16 权重。可用以下命令查看模型摘要与进程内存统计。

```sh
curl --noproxy '*' -fsS http://127.0.0.1:17838/health
```

另开终端启动含重排功能的 Go 版本。下面使用全新的库路径和单独的应用端口，保留原有程序与个人库。若本机向量服务使用默认端口，把 11478 换成 11434。

```sh
go build -trimpath -o bin/verblore-rerank ./cmd/verblore
./bin/verblore-rerank -data .local/reranker/demo -port 17839 -ollama http://127.0.0.1:11478
```

1. 打开 [独立实例](http://127.0.0.1:17839/)，可用 [examples/conversations.json](../examples/conversations.json) 作为示例。等向量索引就绪。
2. 在「记忆库设置 → 模型与用量 → 重排服务」选择「本机 Qwen3」（默认端口 17838，超时 2000 毫秒），可直接点击「测试连接」核对模型与示例排序（只用固定问句和两条合成文本），确认通过后再点击「保存设置」（保存后窗口保持打开）。
3. 主动提问时查看结果栏的「混合检索 · 本地重排」。设置页显示最近一次调用的状态、耗时和候选数。MCP 使用同一实例的 `/mcp`，`memory_search` 传 `mode=manual` 或省略模式。
4. 需要停用时将开关改为「关闭」并保存，重排终端按 Ctrl+C 释放模型。只停止模型也会让搜索回到原排序。两个实例不要同时打开同一个库。要更新现有实例，先按[迁移说明](../README.md#迁移)保存快照及旧二进制，正常停止旧服务后再以同一数据目录和端口运行新程序。

已有设置优先于启动参数。应用的 `settings.json` 只新增一个独立字段，示例如下。用设置页修改即可，避免覆盖其他提供方或密钥。

```json
{"reranker":{"enabled":true,"port":17838,"timeout_ms":2000}}
```

## 调用边界

- 只有向量查询成功的主动混合问句、至少两条候选且当前页涉及前 15 条时才考虑重排。浏览、纯关键词、归档、自动召回、Hook、引号与原文查找、命中有效确认项或命中明确文字的搜索沿用原排序。超过 192 字的提问仍按原有搜索规则执行。
- 项目、来源、标签、渠道、收藏等筛选先于重排。按原始融合分数、时间和 ID 排序，按内容去重。用同一 SQLite 只读快照取候选和原文锚点，释放连接后才访问模型。仅调整前 15 条的顺序，再按请求分页，保留总数、证据状态、匹配度、时间、链接、角色与偏移。
- 请求只包含问题和有序文本。优先用原始消息日期，其次用会话日期，未知时省略。短会话最多 12 条消息，长会话只看命中点前后各 4 条以内。每段正文最多 420 字，长消息保留命中片段。不会附加项目、文件路径、标签、原文链接、内部 ID 或模型摘要。
- 已确认、被替代、被拒绝、失效的结构化来源以及已由原逻辑定位到用户决定的命中，会阻止整次重排。复用已有敏感文本检测，跳过疑似凭据。重排分数不改变任何记忆的有效性，也不作为回答置信度。
- 固定访问 `127.0.0.1` 和指定数字端口，不走环境代理或重定向。先请求不含正文的 `GET /health` 检查兼容性，再 `POST /rerank`。两步共用同一超时，每个实例同时最多一个评分请求。只使用完整且与候选一一对应的 0～1 有限数值。不给外部模型补发，不写查询日志或打分缓存。
- 仅在可信的单用户机器启动。回环接口依赖本机进程可信，模型名检查无法认证对方身份。服务拒绝来自浏览器页面的跨站访问。容器里的 127.0.0.1 指向容器自身，本方案要求 Go 与模型服务共享同一回环网络。其他已单独启用的外部向量和摘要设置保持原样。

## 判断是否调用

搜索响应保留原有的 `mode`。未调用时省略 `rerank` 字段，实际完成打分时为 `applied`，即使顺序恰好未变。出现 `offline`、`busy`、`timeout` 或 `invalid` 时完整保留原融合排序，网页标记「已回退」。`GET /api/settings` 的 `rerank_status` 是当前调用或最近一次结果，打开设置本身不会触发推理。

[查看开发集消融、留出集收益、延迟和内存](../benchmark/RERANKER.md)
