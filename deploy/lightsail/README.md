# Ownmem · 悉尼 2 核 4 GB 部署设计

**目标是归还公司 Mac 后，个人记忆仍能独立读写和恢复。** 悉尼单机承载唯一可写主库。设备只采集或查询，个人持有域名、登录方式、备份和解密密钥。换服务器时用同一份容器镜像和数据库快照恢复。

**交付范围**　[Compose 模板](compose.yaml) 和 [首次启动配置](settings.initial.json) 只覆盖私有核心。公网鉴权、跨设备采集、自动加密备份、Linux 重排和 HNSW 均是待实施项。当前模板没有公网入口。不能将现有 17836 端口直接转发给互联网。初始配置的 `monthly: 0` 仅针对 Ownmem 外部模型预算，不控制 AWS 账单。

## 资源与预算

按 2026-12-15 在 `ap-southeast-2` 查询到的 Lightsail Linux IPv4 套餐 `medium_3_2` 设计。采用 Ubuntu 24.04 LTS（`ubuntu_24_04`）、2 vCPU、4 GB 内存、80 GB SSD。主机标价 **24 美元/月**，按六个完整月计算为 **144 美元**。备份、域名、流量超额、税和可选服务另计。[套餐](https://docs.aws.amazon.com/lightsail/latest/userguide/amazon-lightsail-bundles.html) · [价格](https://aws.amazon.com/lightsail/pricing/)

本次悉尼 API 返回月流量 2,048 GB，容量规划以区域返回值为准。上线前在 AWS Settings → View all projects → Overview → Additional Info → Region 复核区域，在 Billing 核对赠金、到期日和用量。免费计划在六个月到期或赠金耗尽时结束，取较早者。提前 30 天完成一次脱离 AWS 的恢复演练并决定续用或迁出。[免费计划说明](https://docs.aws.amazon.com/accounts/latest/reference/bcm-lite-free-tier.html)

| 用途 | 内存预算 | 初始策略 |
|---|---:|---|
| Linux、Docker、宿主机任务 | 768 MiB | 预算，包含备份工具的运行空间 |
| HTTPS 入口 | 128 MiB | 预留，完成鉴权后加入 |
| Ownmem、SQLite、FTS5 | 512 MiB | 容器硬上限，1 vCPU 上限，Go 运行时软目标 300 MiB |
| Ollama 向量服务 | 1,536 MiB | 容器硬上限，0.75 vCPU 上限，一个模型、单并发 |
| 后续检索优化 | 512 MiB | 初期留空，优先给实测有效的向量索引 |
| 安全余量 | 至少 384 MiB | 按主机实际可用内存复核，优先保住写入与查询 |

上述预算合计 3,840 MiB。只有 Ownmem 和 Ollama 的上限已写进模板。使用宿主机实际 `MemTotal` 校准，不把交换空间计作模型内存。CPU 上限用于隔离突发负载，[该档每核持续基线为 20%](https://docs.aws.amazon.com/lightsail/latest/userguide/baseline-cpu-performance.html)，平均约 0.4 核。观察 CPU 与剩余突发容量，批量导入、索引重建、备份错峰执行。初期分批导入，按积压和突发余量调节后台速度的自动控制仍需开发。

**磁盘**　80 GB 暂按系统与镜像 24 GB、模型缓存 6 GB、主库及附件 20 GB、快照和临时文件 20 GB、余量 10 GB 规划。以文件系统实际容量为准，不做固定分区。临时文件写到独立目录，避免大文件占用内存盘。快照前检查可用空间大于主库尺寸加 10 GB，不足时先清理可再生缓存和已完成异地验证的临时包。保留最近可回退镜像。

## 请求和数据流（目标架构）

```text
Web / Mobile ─── Login ─┐
ChatGPT ──── OAuth MCP ─┼── HTTPS 443 ── Caddy + Auth
Device ──── Sync token ─┘                     │
                                     Ownmem 127.0.0.1:17836
                                          │         │
                       /data/memories.sqlite        └─ Ollama 127.0.0.1:11434
                                 │                     Qwen3-Embedding 0.6B
                        VACUUM INTO → Encryption → Off-site backup
```

- **本机容器**　Ownmem 只映射宿主机回环地址。Ollama 通过 `network_mode: service:ownmem` 共享网络命名空间，以满足 [本地模型地址校验](../../embedding.go)。不发布 11434 或 17838。两者使用不同文件卷，模型容器不挂载主库。重建 Ownmem 时一起重建 Ollama 并复测连接。[Compose 网络](https://docs.docker.com/compose/how-tos/networking/) · [Ollama 配置](https://docs.ollama.com/faq)
- **记忆写入**　客户端提交后由 Go 在 SQLite 事务中保存原文、更新全文索引，提交成功后返回记录 ID 和版本。向量缺失由后台任务补齐。客户端超时按幂等键重试，服务器提交前只能显示「待同步」。
- **公司设备**　[现有 Stop Hook](../../hooks.go) 只排队本机文件路径，[采集器](../../collector.go) 读取本机对话。云端无法读取这些路径。需在设备侧校验来源、过滤凭据和代码、遵守公司数据政策，只上传明确允许的个人内容。设备持有可撤销的专用凭据，默认不复制全库，不保管 AWS 管理凭据或备份私钥。
- **增量协议**　每个设备绑定稳定的项目与会话 ID。请求携带来源、会话 ID、上一版版本号、消息范围和内容摘要。服务端按会话与版本去重，版本冲突时拒绝覆盖，删除标记优先于迟到重试。服务端确认后清除本机待发项。回收设备前核对积压为零并撤销授权。

## 检索与模型调度

1. **首版开启全文和向量检索**。使用 `qwen3-embedding:0.6b-q8_0`，沿用 [现有融合逻辑](../../search.go)。当前查询向量调用有 4 秒上限，失败时走关键词检索。已保存的决定、偏好、全文与附件不依赖推理进程。关闭 Qwen3 4B、外部推理和自动提炼开关。已有绑定迁移时另核对 `extract`，防止积压模型任务。
2. **重排只按需试验**。当前 [重排服务](../../scripts/reranker/serve.py) 使用 Apple 芯片的 MLX 环境，不能照搬到这台 Linux 主机。Linux CPU 版本需先验证模型、输入模板和分数一致性。只对主动模糊混合检索的前 15 个候选试验，已确认决定、精确原文和自动召回保持原逻辑。单并发，初始超时 2 秒，忙或失败立即沿用原排序。
3. **先证明能放下再启用**。在隔离库评估 Linux 量化重排器。关闭可选索引时，向量与重排合用最多 2,048 MiB 的预算，调整两个容器的上限后再试，保留安全余量。若峰值超限、召回退步或频繁超时，则保持重排关闭。不能给未验证的重排器直接追加 1.77 GiB 常驻预算，也不能停掉查询向量后假定重排仍会触发。
4. **按查询延迟决定 HNSW 上线时间**。主动检索先按项目等条件过滤。以 1 万、5 万、10 万片段做容量回归。若向量扫描 P95 连续超过 200 毫秒，优先评估可重建的 HNSW 索引。用相同过滤范围的精确搜索校验 Recall@15，目标至少 95%。删除、归档、项目边界、重建过程必须一致，索引过期时回退精确扫描。大规模建索引时暂停重排和批量向量化，无法在预算内重建就暂缓启用。

**估算依据**　Mac M5 的合成测试中，10 万个 1,024 维片段的 SQLite 主文件约 1.14 GiB，Ownmem 查询进程峰值约 42 MiB，未含模型、系统缓存与附件。独立 Faiss HNSWFlat（M=16）加载新增约 405 MiB，构建进程峰值约 1.08 GiB。Ollama 报告向量模型加载约 1.05 GiB，MLX 重排开发集峰值约 1.77 GiB。指标口径不同，不能直接相加当作 Linux 实测。

**重排验收基线**　2026-12-15 本机同一构建（`fbdb8b1ae36157`）回放 [TimlMemBench 中文混合库留出集](../../benchmark/README.md)，117 道有答案题里，首条命中从 76 题增至 87 题，前五条集齐从 75 题增至 83 题。查询 P95 从 151 毫秒增至 597 毫秒。第二次开启重排所得两项命中数相同。Linux 版需复测同一套题并满足单机资源约束。

## 公网接入条件

当前 [HTTP 服务](../../main.go) 只接受本地 Host 和来源，且 [MCP](../../mcp.go) 按本地地址生成引用链接。上线前需完成下列改造，不能通过删除来源校验来开放公网。

| 入口 | 授权与限制 |
|---|---|
| 个人网页 | 独立域名、个人登录、MFA 和安全会话。仅本人可使用管理功能。使用配置的 HTTPS 外部地址生成原文链接，打开后仍须登录。 |
| 远程 MCP | 专用域名只开放 MCP 路由及 OAuth 发现端点。先开放 `memory_overview`、`memory_search`、`memory_get`，再为明确授权的保存动作单独开放写权限。服务端同时限制工具列表和实际调用。 |
| 设备同步 | 每台设备有单独的授权和限流，写入凭据不能读取全库、删除记录或管理设置。禁用设备后拒绝旧请求。 |

- 计划使用同区 Cognito 用户池，关闭公开注册，使用授权码、PKCE S256 和预注册客户端。核对实际回调 URI、资源元数据与令牌签名、签发方、目标资源、客户端、用户、有效期和 scope。每次读原文都执行同等授权。先用合成库验证 ChatGPT 网页端自定义 MCP 权限与协议兼容性。[OpenAI 接入条件](https://help.openai.com/en/articles/12584461-connecting-custom-mcp-servers-in-chatgpt) · [OAuth 规范](https://developers.openai.com/plugins/build/auth/) · [Cognito 资源绑定](https://docs.aws.amazon.com/cognito/latest/developerguide/cognito-user-pools-define-resource-servers.html)
- 为实例绑定固定 IPv4。初始只允许可信管理来源的 SSH。通过认证验收后才开放 443，证书使用 TLS-ALPN-01，分别检查 IPv4 和 IPv6。只信任受控反向代理，严格比对配置的公开来源。禁止直接访问模型、数据库、内部配置接口。记录状态码、耗时和数量，过滤查询参数、令牌、原文和附件内容。[Lightsail 防火墙](https://docs.aws.amazon.com/lightsail/latest/userguide/understanding-firewall-and-port-mappings-in-amazon-lightsail.html) · [Caddy HTTPS](https://caddyserver.com/docs/automatic-https)

## 备份、迁移与回退

**目标**　最多丢失 24 小时内的新写入，目标 2 小时内在空白机器上恢复。单节点故障期间会暂时不可用。这两个指标需要恢复演练验证。

1. 主库持久化到服务器本地磁盘的 `/srv/ownmem/data`。只运行一个可写 Ownmem 实例。日常备份用 [Store.backup](../../store.go) 的 [VACUUM INTO](https://www.sqlite.org/lang_vacuum.html) 生成独立快照，不复制运行中的裸数据库，不在网络文件系统上共享 [WAL](https://www.sqlite.org/wal.html)。
2. 每日低峰检查可用空间，生成唯一文件名的快照，执行 `PRAGMA integrity_check` 并记录 SHA-256。用个人公钥加密后，通过加密通道上传至本人独立控制的 AWS 之外的备份存储。备份进程只持有追加上传凭据和加密公钥。核验远端密文后删除本地暂存明文，保留 7 个日备份、4 个周备份。已删除数据仍可能留在到期前的历史备份中，恢复旧快照时要重放此后的删除记录。
3. 备份包包含数据库、镜像版本、模型及校验信息、脱敏配置模板和恢复步骤。个人另存镜像或同版本源码、域名与登录恢复材料、私钥。数据库包含附件、人工修正、版本和删除标记，也可能有旧设备路径。模型密钥、登录令牌及个人 `settings.json` 不进通用包。授权范围不覆盖全库时只迁移允许的内容，不能直接上传整库快照。
4. 切换前冻结旧写入口并等队列清空。新机先用独立目录恢复，禁用旧设备绑定，核对原文、确认记录、附件哈希、删除标记、搜索定位与新增写入。验证通过后切换唯一写入口，再逐台接入设备。旧库保持只读直至验收，按照公司规定处理公司设备上的副本。
5. 切换后如有新写入，先停写并保全最新库和增量，验证旧版本能读新库再回退；不兼容时离线迁移并核对增量，不用旧快照覆盖新数据。每月用个人设备演练一次恢复。Lightsail 的[自动快照](https://docs.aws.amazon.com/lightsail/latest/userguide/amazon-lightsail-configuring-automatic-snapshots.html)可辅助恢复，删除实例会一并删除其自动快照。

## 仅限私有试验的启动流程

以下命令供已安装 Docker Engine 与 Compose v2 以上版本的全新 Linux 测试机使用。在经确认的源码版本根目录操作，只使用示例库。正式迁移前先确认允许迁移的范围。模板固定 [Ollama 0.23.3 镜像](https://hub.docker.com/r/ollama/ollama/tags?name=0.23.3) 的清单摘要。构建节点与服务器架构要一致，首次安装时在没有在线流量的情况下构建。

```sh
set -eu
export OWNMEM_ROOT=/srv/ownmem
export OWNMEM_IMAGE=ownmem:lightsail-4g
file=deploy/lightsail/compose.yaml
docker compose -f "$file" config --quiet
if sudo test -e "$OWNMEM_ROOT" || sudo test -L "$OWNMEM_ROOT"; then
  echo '已有服务目录，停止首次初始化。'
  exit 1
fi
docker build -t "$OWNMEM_IMAGE" .
sudo mkdir -m 0755 "$OWNMEM_ROOT"
sudo install -d -m 0700 -o 65532 -g 65532 "$OWNMEM_ROOT/data" "$OWNMEM_ROOT/tmp"
sudo install -m 0600 -o 65532 -g 65532 deploy/lightsail/settings.initial.json "$OWNMEM_ROOT/data/settings.json"
docker compose -f "$file" up -d --wait --wait-timeout 180
docker compose -f "$file" exec -T ollama ollama pull qwen3-embedding:0.6b-q8_0
curl -fsS http://127.0.0.1:17836/api/status
curl -fsS -H 'Content-Type: application/json' -d '{"feature":"embedding"}' http://127.0.0.1:17836/api/settings/test
```

首次初始化只执行一次。后续启动沿用原目录与 `settings.json`。使用 `docker compose -f deploy/lightsail/compose.yaml exec -T ownmem /ownmem -data /data -backup "/tmp/ownmem-$(date -u +%Y%m%dT%H%M%SZ).sqlite"` 可以手动生成快照。宿主机文件位于 `$OWNMEM_ROOT/tmp`，仍需校验、加密并转移到独立存储。恢复时在新目录中将已解密且校验通过的快照命名为 `data/memories.sqlite`，按 UID 65532、权限 0600 设置，再恢复脱敏配置和模型。不要把原机器的 WAL 或 SHM 文件混入新目录。

## 验收顺序

1. 检查容器上限和端口。先导入 [6 条示例](../../examples/conversations.json) 并确认向量就绪。验证正常、模型停机、容器重启、备份恢复四种情况下能检索「冲突副本」并定位原文。模型停机时允许降级为关键词检索。
2. 以两路并发连续查询，叠加小批量导入和一次快照。初始目标为热查询 P95 小于 1 秒，主机可用内存至少 384 MiB，零 OOM，突发容量不持续下降。超出预算先停重排、暂停重建，再限制批量任务。磁盘不足 10 GB 或备份超过 24 小时未成功时告警。
3. 认证接入测试使用合成数据。无令牌、过期令牌、错误受众、已撤销设备和只读令牌写入均应被拒绝。验证 ChatGPT 可发现并调用授权工具，返回可登录查看的引用链接。公司 Mac 关机后，个人设备仍能读写。
4. 在空白主机上只靠个人保存的恢复材料完成还原并记录耗时。通过后再确定个人资料迁移范围和切换时间。
