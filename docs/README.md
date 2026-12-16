# Verblore 文档索引

按使用目标选择对应文档：

## 入门与接入
- [项目总览与快速启动](../README.md)：本机启动、首次注册登录、基本使用路径与备份迁移。
- [组件选型与分平台方案](platforms.md)：FTS5 / Embedding / Reranker / 自动整理 / 生命周期引擎的实效评估，以及本地 Agent、Remote MCP、网页 AI、手机端四梯队最佳实践。
- [多平台采集、MCP 与模型配置](sources.md)：ChatGPT / Codex / Antigravity / Claude Code / Gemini / DeepSeek / NotebookLM 导入边界、跨设备同步、双向 Chrome 扩展与模型预算配置。

## 架构与专题设计
- [系统架构与模块地图](architecture.md)：仓库目录结构、`internal/verblore/` 模块职责、SQLite v6 表结构、核心数据流、安全边界与全量 HTTP/CLI 接口。
- [可选重排说明（本机 MLX / 云端外部 API）](reranker.md)：Apple Silicon 本地 Qwen3 重排与云端兼容 `/rerank` API 的配置、调用边界与回退机制。
- [需求范围与产品边界](requirements.md)：首轮需求访谈结论、能力红线与演进目标。

## 部署与运维
- [部署方案总览](../deploy/README.md)：本机 Mac、云端 1–2 GB 轻核心与 Lightsail 2C4G 私网单机三套方案对比。
- [云端轻核心部署（推荐）](../deploy/cloud/README.md)：1–2 GB RAM Linux + Caddy 自动 HTTPS + 外部低价 API 模板。
- [Lightsail 2C4G 私网部署](../deploy/lightsail/README.md)：纯私网 SSH 隧道 + 本地 Ollama 模板与恢复演练。

## 验证与评测
- [验收与评测记录](verification.md)：v1 基线与 v2 演进（含口语改写语义召回、自动整理、竞态与浏览器回归）的实测数据与未测边界。
- [召回评测套件](../benchmark/README.md) · [中文召回结果](../benchmark/RESULTS.md) · [重排消融实测](../benchmark/RERANKER.md)。
- [验收与辅助脚本清单](../scripts/README.md) · [开发与使用规范（AGENTS.md）](../AGENTS.md)。
