# SuperSleep、北邮 MemoryOS 与 OpenWiki 的本机验证

这些脚本只用于复现实验。产品构建和应用启动均不依赖此目录。建议先读[实验结论](RESULTS.md)和[公开题评分方法](../README.md)。

## 实验边界

- 使用 [BAI-LAB/MemoryOS](https://github.com/BAI-LAB/MemoryOS/tree/587ed7755c7aed179965792830ff1b5ad9a6fa92/memoryos-mcp) 的 MCP 实现和 [LangChain OpenWiki](https://github.com/langchain-ai/openwiki) 的 npm 发行包 0.9.0。试验机为 macOS Apple M5，32 GB，Python 3.12.13、Node 26.0.0 和 Go 1.25.8。
- 在仓库根目录运行，结果、模型运行日志和第三方工具保存在已忽略的 `.local/memory-lab`。使用新的运行目录，不要把它指向正式库。所有 SuperSleep 写入、删除只在临时库里进行。脚本不注册 Hook、定时任务或全局 MCP。
- 本机 Ollama 使用 `qwen3:4b` 和 `qwen3-embedding:0.6b-q8_0`。默认端口 11478，可设置 `LAB_OLLAMA_PORT`。先准备好模型，运行不下载模型。模型调用与数据源均限本机，OpenWiki 使用独立 HOME、关闭遥测和远程跟踪。
- 大批量回放会长期占用推理资源。建议逐条执行命令。测延迟时避开其他推理和编译任务。不同机器的时延和模型输出可能不同。
- `*.jsonl` 中的公开题号只用于核对与计分。原始测试语料依照 [TimlMemBench CC BY 4.0](https://github.com/lyirs/TimlMemBench/tree/447b195344a2feaf995176446379e60632831f94) 获取。私人访谈、导出和浏览页均不打包进复现实验。

## 准备

先按[主评测说明](../README.md#中文公开评测)准备固定版本的三份中文文件。脚本会校验合并后的 SHA-256。下列命令用于一个新的实验目录。

```sh
lab=.local/memory-lab
code=benchmark/memory_lab
mkdir -p "$lab"
git clone https://github.com/BAI-LAB/MemoryOS.git "$lab/MemoryOS"
git -C "$lab/MemoryOS" checkout --detach 587ed7755c7aed179965792830ff1b5ad9a6fa92
uv venv --python 3.12 "$lab/venv"
py="$lab/venv/bin/python"
uv pip install --python "$py" --only-binary :all: -r "$code/requirements.txt"
npm install --prefix "$lab/openwiki" --ignore-scripts --save-exact --no-audit --no-fund openwiki@0.9.0
prefix=$(brew --prefix)
(
  cd "$lab/openwiki/node_modules/better-sqlite3"
  node "$prefix/lib/node_modules/npm/node_modules/node-gyp/bin/node-gyp.js" rebuild --nodedir="$prefix" --jobs=2
)
export LAB_OLLAMA_PORT=11478
python3 -m unittest discover -s "$code" -v
```

Node 原生扩展构建示例适用于 Homebrew 安装的 Node。其他环境请使用自己 Node 版本匹配的本地头文件。实验的 OpenWiki 压缩包完整性值为 `sha512-ARArQcKjvBWD56cAl0L5SGNmPfrE957zTPVvY+Hi1wVqBg7FqWWeqquPA4+fkA+iHAWclCScD9Snu7jUB9DCHw==`。Apple 芯片使用 `faiss-cpu`，向量模型由同一台 Ollama 提供，未安装上游列出的 CUDA 和可选 BGE 依赖。

## 复现召回对比

以下命令使用已有的 `bin/supersleep`。缺少二进制时可先执行 `make build`。基线和对照需使用同一版模型和输入数据，比较脚本会核对版本摘要及题号。

```sh
python3 benchmark/public.py --binary bin/supersleep --pooled --context --no-cache \
  --ollama-port "$LAB_OLLAMA_PORT" --out "$lab/ss-pooled"
python3 benchmark/validation.py --binary bin/supersleep --ollama-port "$LAB_OLLAMA_PORT"
sha=$(shasum -a 256 bin/supersleep | cut -c1-10)
cp ".local/recall-bench/runs/independent-$sha-hybrid.json" "$lab/ss-topics.json"
python3 "$code/meter.py"

"$py" -Bu "$code/recall.py" topics --name topics > "$lab/topics.log" 2>&1
"$py" -Bu "$code/recall.py" topics --structured --name typed > "$lab/typed.log" 2>&1
"$py" -Bu "$code/recall.py" pooled --cold --name segmented > "$lab/segmented.log" 2>&1
python3 "$code/compare.py" "$lab/segmented"
python3 "$code/fusion.py" "$lab/segmented"
"$py" "$code/dense.py"
python3 "$code/ablation.py"

"$py" -Bu "$code/recall.py" pooled --structured --bulk --name native > "$lab/native.log" 2>&1
python3 "$code/compare.py" "$lab/native"
python3 "$code/fusion.py" "$lab/native"
"$py" "$code/latency.py" segmented
"$py" "$code/latency.py" native
```

### 对照口径

- **SuperSleep** 直接调用临时服务的 `memory_search`。用户和联系人分别映射为 user、assistant，保留说话人代号和消息时间。主表按原数据标注的会话 ID 计分。另用 `meter.py` 重建临时库，计数本机向量请求并逐题比对结果。
- **MemoryOS 的完整写入** 调用官方 `server_new.add_memory`、`retrieve_memory` 的处理函数。每场原始对话映射为一个非空问答对，按角色分两列，保留每条消息的顺序号、说话人代号和正文，时间用会话起点。该适配会改变文本排列，无法逐条保有原始时间。短期容量 2，画像热度阈值 7，主题合并阈值 0.6，检索队列 7，`max_results=5`。标准答案和评分 ID 仅用于离线计分。
- **模型适配** `local.py` 在进程中向上游编码器缓存提供本机 Ollama，输入向量窗口为 2,048。生成走 Ollama 原生接口，温度 0，关闭思考，窗口 8,192。普通模式沿用上游任务提示和输出上限，直接读取消息文本。`--structured` 另加格式约束、`/no_think`，连续性用布尔值，多主题摘要用最多两个主题的数组，元信息、画像和知识提取用文本字段。文本字段解析失败记为 invalid，回传 None。脚本保留原始的分层、热度、聚类和排名算法。另有 `upstream.py` 直接使用北邮版 OpenAIClient 指向临时本地兼容端口的对照。
- **预分段诊断** `--cold` 让官方 `mid_term_memory.add_session` 把每场对话作为一个独立段。摘要字段与唯一一页的向量输入都用完整问答文本，跳过生成、主题合并与画像。用于分离整段语义检索贡献。`dense.py` 取这些实测向量单独做归一化内积检索，按输入顺序保留来源 ID，不调用 MemoryOS。计入向量化时延的项目与只计矩阵计算的项目分开报告。
- **磁盘与时延** 公开集的两个批量试验合并中期 JSON 落盘，保留内存热度变化，前 12 题额外开启原生持久化并核对排名。`latency.py` 用临时副本和真实 MCP 传输交叉测量。先各预热 3 题，再按固定步长测 40 题。SuperSleep 走回环 HTTP，MemoryOS 走 stdio，保留原生热度及全文件写盘。脚本只将北邮服务的诊断输出移到 stderr。
- **来源与歧义** MemoryOS 的页缺少回传的业务来源 ID。评分侧用两列正文和开始时间映射，重复时选最早导入的 ID。保留相同 ID 重复占位的真实返回。稳定 ID、等价来源和仅正文相同分开报告。公开集 130 道无答案题可能标有解释性证据，按官方无答案标识剔出正题分母。
- **组合** `fusion.py` 比较等权 RRF（常数 60）和保留 SuperSleep 前四条、追加另一条不同会话；原结果不足四条时按既定顺序补齐到五条。两种方法均没有看答案选结果。`ablation.py` 以独立场景为抽样单位做 5,000 次配对重采样，固定种子 20261214。结果是探索性对比，不能当作新的盲测。
- **计数** 模型调用数、输入输出 token 分别来自 Ollama 的计数字段，表示实测模型处理量。没有换算为云端费用。召回指标只说明输入证据是否找齐，不能代替生成式问答正确率。

## 演化、校正和自动触发

```sh
"$py" "$code/automatic.py"
"$py" "$code/verify_candidates.py"
"$py" "$code/lifecycle.py" ss
"$py" "$code/lifecycle.py" bai
"$py" "$code/profile_probe.py"
"$py" "$code/upstream.py" > "$lab/sdk.log" 2>&1
go test -count=1 -run 'Test(StructuredUpdatesLocksAndArchive|ProjectDeletionIsAtomicAndExact|ChoiceEvidenceAndReanchor|BoundPlanAndProjectRemovalRace|CandidateJobIsLocalAndGrounded|DoNotMoveToUnrelatedDecision)$' -v .
```

- 16 个独立主题与问句见 [validation.py](../validation.py)。拒绝句在检索前拦截，不送模型。SuperSleep 具有独立的自动触发和确认逻辑，MemoryOS 的 `retrieve_memory` 只产出候选。使用 `automatic.py` 和 `verify_candidates.py` 离线考察放宽语义检索、额外模型复核的误注入风险，没有修改现有 Hook。
- `lifecycle.py ss` 新建临时项目和无关项目，验证锁定、偏好替代、驳回、历史、删除、重导，再检查真实 OpenWiki 连接器原始文件。`lifecycle.py bai` 通过 OpenWiki 实际读取临时 MemoryOS MCP 六次，核对热度与下一轮写入的模型调用。
- `profile_probe.py` 使用两轮合成偏好与经历更正，指定分段并主动触发画像分析，单独检查是否更新和丢失依据。`upstream.py` 使用原始 SDK 再测一份合成数据，运行过程中仅临时启动本机 Ollama，结束后关闭。

## Wiki 与增量同步

```sh
"$py" "$code/isolated_wiki.py" owLocal "$code/example.json"
LAB_WIKI_DIRECT=1 LAB_WIKI_TOKENS=4096 "$py" "$code/isolated_wiki.py" owLong "$code/example.json"
LAB_WIKI_STREAM=1 LAB_WIKI_DIRECT=1 LAB_WIKI_TOKENS=4096 "$py" "$code/isolated_wiki.py" owStream "$code/example.json"
"$py" "$code/wiki.py" "$code/example.json" --name projectWiki
"$py" "$code/wiki.py" "$code/example.json" --name namedWiki --named
"$py" "$code/okf.py" reviewed "$code/example.json"
```

- `example.json` 是替代私有访谈的 12 条合成资料。可用自己的有权导出的同格式快照替换，传入完整当前集合。实验字段包括唯一来源定位、主题、已确认表述和可选用户引文。演示中的 #example 链接用于核对格式，不对应个人库。勿把私人内容提交进仓库。
- `isolated_wiki.py` 使用临时 Ollama、独立 HOME、只读 MCP 快照和 OpenWiki 的 `custom-mcp` 连接器，先读取前 6 条，再扩到 12 条。在同一目录运行两次 `openwiki ingest custom-mcp`，检查 Markdown 文件、引用和实际工具调用。额外的长输出试验也调整了工具提示，结果不能只归因于 token 数。
- `wiki.py` 是独立对照。通过 OpenWiki 连接器核实收到的记录，临时接收目录用完即清。Qwen3 仅分类，程序从已确认资料渲染表述、链接与引文。第二次只为新增或变化项分类，第三次检查无变化时零调用。再用合成标记验证替代、驳回、删除后当前页面及分类状态均无旧内容。它不运行 OpenWiki 的自由生成 Agent。
- `okf.py` 与 `okf.mjs` 读取已校对的 `category`，调用 0.9.0 包内的 `OpenWikiLocalShellBackend`、`prepareWikiForAuthoring`、`finalizeWikiArtifacts` 和 `validateWikiInternalLinks`。按来源重新渲染受影响的主题，核对索引、未变文件、已撤销条目和原始链接。实验只在新建目录工作。这些包内接口可能随版本变化。
- OpenWiki 原版的工作目录、独立快照和 HTML 都是单独副本，不会随主库删除。验证记录仅保存在本机，不能把离线演示当成已经接入产品的删除机制。
