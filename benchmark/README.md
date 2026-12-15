# SuperSleep 召回评测

[查看中文测试报告](RESULTS.md) · [本地重排对照、消融和复现步骤](RERANKER.md)

评测直接调用临时服务的 MCP 接口。它衡量能否找到证据、原文和说话人。外部 AI 的回答质量、是否主动调用 MCP、桌面应用的 Hook 信任状态都单独验收。

## 快速回归

在项目根目录运行。需要项目使用的 Go 版本及 Python 3.11+，脚本只用标准库。

```sh
python3 -m unittest discover -s benchmark -v
make benchmark
make benchmark BENCH_ARGS="--ollama-port 11478"
python3 benchmark/validation.py --ollama-port 11478
python3 benchmark/hooks.py
```

- 默认关闭模型，测关键词和已确认记忆。传端口则测混合检索。常规 Ollama 端口为 11434，体验环境可能为 11478。混合检索要求本机已有 `qwen3-embedding:0.6b-q8_0`，脚本不下载模型、不调用付费 API。
- 评测按需编译到临时目录。需要比较指定版本时传 `--binary /path/to/supersleep`。不支持 `before` 和 `auto` 的早期版本另加 `--legacy`。
- 中文开发集含 7 道同一决定的不同问法、34 道其他查找题、22 道自动召回正例和 34 道反例。这些题可用于开发回归。7 道问法按同一组观察，不能算作 7 个独立决定。
- `validation.py` 用另一组 16 个已确认主题核对直接提问、口语改写和近似问题，另测 12 道完全无关的问题和 8 个拒绝句式。自动正例要求首条为目标已确认决定；主动检索只要求首条来自正确记忆。请勿按这套题增加特判。
- `hooks.py` 在独立测试库绑定临时文件夹，向本地二进制回放合成的 Codex 和 Antigravity 输入事件，核对注入的来源和重复抑制。不会安装、启用或授权桌面 Hook。
- 每次运行新建临时数据目录和独立 HOME，仅监听随机回环端口。程序退出后清理临时库。评测结果和公开语料在项目下的 `.local/recall-bench/`，不连接现有 SuperSleep 实例。
- 结果在 `runs/zh-*.json`，指定 `--out 文件名` 可保留多次运行。该文件包含合成问句、排名、角色与失败原因。模式意外降级、原文链接漂移、跨项目误注入和过期结论回流会报错。质量分数用于判断改动效果，无内置达标线。

## 中文公开评测

使用 [TimlMemBench 中文版](https://github.com/lyirs/TimlMemBench/tree/447b195344a2feaf995176446379e60632831f94)，由 TimlMemBench 作者以 [CC BY 4.0](https://github.com/lyirs/TimlMemBench/blob/main/LICENSE) 发布。下面的命令只下载固定版本的中文文件，已备齐时可跳过。首次运行校验文件内容，缺失或不符会停止。

```sh
base=.local/recall-bench/data/timl-zh
mkdir -p "$base"
for f in sessions.jsonl questions.jsonl splits.json; do
  curl -fSL --retry 2 -o "$base/$f" \
    "https://raw.githubusercontent.com/lyirs/TimlMemBench/447b195344a2feaf995176446379e60632831f94/data/timlmembench/zh/canonical/$f"
done
```

```sh
python3 benchmark/public.py --split dev --context
python3 benchmark/public.py --split dev --context --ollama-port 11478
python3 benchmark/public.py --context --ollama-port 11478
python3 benchmark/public.py --pooled --split holdout --context --ollama-port 11478
python3 benchmark/public.py --pooled --context --ollama-port 11478 --replay benchmark/results/replay.json
python3 benchmark/compare.py 基线结果目录 候选结果目录 --equivalent --out .local/recall-bench/runs/diff.json
```

- 运行 `--split dev` 做调试，选好候选再验 `--split holdout`。不指定时对全部 117 组独立场景评测，另报三个官方划分的结果。可用 `--limit` 截取前几组做冒烟测试。每组包含 5～9 场对话，优先看首条命中及实际取证。
- 加 `--pooled` 可在同一项目内混入相近主题做压力测试。开发集混入训练集共 719 场对话，留出集混入训练和开发集共 860 场。每题仍只认原场景的标注证据。其他场景出现了相似表达时，返回相似结果也会扣分。
- `--replay` 只限制查询的题号。复现退步时保留 `--pooled` 和全部对话的索引范围，避免减少干扰项。示例列表只含非留出题。
- 按场景独立导入全部 860 场原始对话。保留参与者代号，用户映射为 user，联系人映射为 assistant，使用统一的中性标题。时间区间取起点，无时区按东八区处理。只向系统提交原始对话、问题和检索条数。标准答案、证据 ID、预生成记忆、场景 ID 和问题类型只留在评分端。
- 979 个问题中 849 个有答案，130 个无答案单列。评测按官方会话和轮次标签自定义检索诊断。没有运行生成式回答或官方模型裁判，不能与问答或记忆治理总分直接比较。
- 混合模式仅复用同一模型摘要和输入散列的公开语料向量，在临时服务停机时复制。每题重新查询模型，向量未就绪或检索降级会报错。更改向量输入规则、归一化或推理参数后用 `--no-cache` 和新目录重测。
- 结果目录为 `.local/recall-bench/runs/timl-zh-*`。相同目录会复用已完成的场景，换批次或测延迟可传新的 `--out 目录`。不要让两个进程同时写同一目录。对比脚本会核对题号和标签，并列出每个指标的进退题数。
- `run.json` 记录二进制、数据集和模型摘要，`summary.json` 提供统计，其余 JSON 保留每题 ID、排名和对应证据位置。耗时从本地 HTTP 发出到 `memory_search` 返回，含查询向量化，不含建库、后续取证、渲染或 AI 回答。对比延迟时应控制后台负载。

## 指标

| 字段 | 计分规则 |
| --- | --- |
| hit1 / hit5 | 首条或前五条含任意一段正确会话的题目比例 |
| recall5 | 每道题找回的去重证据会话比例，再按题取平均 |
| all5 | 前五条集齐全部标注证据会话的题目比例。超过五段的题也计入分母 |
| all3 / all_common | 配对脚本把已有排名截到前三条，或每题两版实际返回数的较小值，再计算集齐率 |
| same_hit1 / same_all5 | 对比时加 `--equivalent`，按说话人、正文和标准化时间相同另算一组，不替代主表的严格来源判定 |
| mrr5 | 前五条内首个正确会话排名的倒数，未命中计 0 |
| turn_hit5 / turn_recall5 / turn_all5 | 将判定单位换成会话 ID 与消息序号。命中一条长消息不保证预览里能看到完整答案 |
| forward_all5 / before_all5 | 公开集加 `--context` 后，逐条调用 `memory_get`。分别检查默认向后读取、额外带两条前文时，能否看到全部标注消息的至少部分文字。两条前文从 before=4 返回的最后两条截取 |
| before4_all5 / start_all5 | 分别比较命中点前四条、整场会话从头读一页。每种策略每个命中最多使用一页，按互斥策略模拟，单题最多取前五条会话 |
| adaptive_all5 / adaptive_chars | 模拟按会话长度取证。count 在 1～12 且片段偏移为 0 时从开头读，其余按原位置带四条前文。这里只算首次读取，若正文很长仍须核对命中位置 |
| chars / chars4 / start_chars | 每题带两条前文、带四条前文、从头读一页的原文总字符数均值。仅计消息文本 |
| direct1 / direct_all5 | 中文开发集要求在预览中看到标注片段，同时说话人、会话和消息序号一致 |
| read_all5 / before_all5 | 中文开发集还要求在原位置读取时找到标注原文和说话人。before_all5 允许额外两条前文 |
| correct1 / extra | 自动正例首条是否为目标确认条目，及是否夹带无关条目 |
| blocked / timeout | 用户拒绝时在检索前终止的比例，以及因时间预算用尽退出的比例。超时不算成功拦截 |
| nonempty | 无答案题有结果的比例。confirmed 另计结果中含已确认条目的比例。主动检索可以返回相关背景，这个数不能直接当成回答错误率 |
