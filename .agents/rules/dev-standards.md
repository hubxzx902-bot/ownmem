---
trigger: always_on
---

## Antigravity 开发协作补充规范

- 本仓库的工程规范以根目录 `AGENTS.md` 为唯一事实源；修改代码前先阅读 `AGENTS.md` 与 `docs/architecture.md`，不得与之冲突。
- 修改 `web/` 前端页面或交互后，优先使用 `make build && node scripts/check_ui.cjs` 做自动化回归；需要人工视觉或网络排查时，启动隔离临时目录与端口的 `bin/verblore` 实例，通过外部 Chrome DevTools MCP 核验，不要连接或写入 `.local/experience/`。
- 不要在仓库根目录遗留临时脚本、日志文件或导出样例；一次性实验文件放入 `.local/`（已忽略）或系统临时目录。
- 更新 Hook 配置只通过 `python3 scripts/configure_hooks.py` 修改当前项目的 `.agents/hooks.json` 与 `.codex/hooks.json`，不自动修改全局客户端配置。
- 远程连接、查看状态/日志、备份或更新部署云端 Verblore 服务器，统一使用本项目内置的 `scripts/cloud_ops.sh`（配置读取自被忽略的 `.local/cloud.env`，模板见 `deploy/cloud/cloud.env.example`）并遵循 `.agents/skills/verblore-cloud-ops/SKILL.md`，严禁将服务器 IP、域名或 SSH 密钥路径写入受 Git 跟踪的文件。
- 交付前必须说明实际执行过的验证命令与范围，未执行的项（如真实模型推理、真实客户端 Hook 触发、容器构建）须如实标明未测。
- 每次完成代码、文档或配置改动并通过验证后，必须按 `AGENTS.md` 的 GitHub 同步规范，将本次相关改动 `git commit` 并 `git push` 至远端 `origin`（不夹带无关改动与本地敏感产物），并在交付回复中附上提交哈希与推送状态。
