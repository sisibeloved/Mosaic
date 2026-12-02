# Mosaic 设计文档

| 日期 | 文档 | 状态 |
|---|---|---|
| 2026-08-13 | [Mosaic 架构设计说明书](2026-08-13-mosaic-architecture-design.md) | Draft |
| 2026-08-25 | [RFC-0001 Room Protocol——事件信封、命令语义与协议演进](rfc/2026-08-25-rfc-0001-room-protocol.md) | Approved |
| 2026-08-25 | [RFC-0002 Agent Protocol——外部 Harness 接入](rfc/2026-08-25-rfc-0002-agent-protocol.md) | Approved |
| 2026-08-25 | [RFC-0003 Attention 与 Floor 仲裁](rfc/2026-08-25-rfc-0003-attention-floor.md) | Draft |
| 2026-08-25 | [RFC-0004 Thread 生命周期与 Conversation Graph](rfc/2026-08-25-rfc-0004-thread-graph.md) | Draft |
| 2026-08-25 | [RFC-0005 收束协议与 Closure/Pause Capsule](rfc/2026-08-25-rfc-0005-closure-capsule.md) | Draft |
| 2026-08-25 | [RFC-0006 Epistemic / Structure Projection 契约](rfc/2026-08-25-rfc-0006-epistemic-projection.md) | Draft |
| 2026-08-25 | [RFC-0007 Context 组装与 Memory](rfc/2026-08-25-rfc-0007-context-memory.md) | Draft |
| 2026-08-25 | [RFC-0008 身份、多租户与授权](rfc/2026-08-25-rfc-0008-identity-authz.md) | Draft |
| 2026-08-25 | [RFC-0009 工具与 Artifact 治理](rfc/2026-08-25-rfc-0009-tool-artifact.md) | Draft |
| 2026-08-25 | [RFC-0010 数据生命周期](rfc/2026-08-25-rfc-0010-data-lifecycle.md) | Draft |
| 2026-08-25 | [RFC-0011 评测框架与反 Goodhart 治理](rfc/2026-08-25-rfc-0011-evaluation.md) | Draft |
| 2026-09-01 | [RFC-0012 群聊交互模型（取代 RFC-0003 轮次驱动模型）](rfc/2026-09-01-rfc-0012-chat-model.md) | Accepted |
| 2026-09-04 | [RFC-0013 聊天附件（文件上传）](rfc/2026-09-04-rfc-0013-attachments.md) | Accepted |
| 2026-09-16 | [RFC-0014 协作文档（全局资产、消息卡片与文档管理）](rfc/2026-09-16-rfc-0014-documents.md) | Accepted |
| 2026-09-24 | [RFC-0015 腾讯文档集成 M1（人工面：token、文档共享与链接卡片）](rfc/2026-09-24-rfc-0015-tencent-docs.md) | Accepted |
| 2026-09-26 | [RFC-0016 飞书云文档接入、多 provider 泛化与块模型元数据增补](rfc/2026-09-26-rfc-0016-feishu-extdocs.md) | Accepted |
| 2026-09-28 | [RFC-0017 协作表格与飞书 / 腾讯文档手动双向交换](rfc/2026-09-28-rfc-0017-spreadsheets.md) | Accepted（M1 已实现，M2/M3 后置） |
| 2026-10-28 | [RFC-0018 长期 Agent、Slot 与圆桌到 Swarm 的协作闭环](rfc/2026-10-28-rfc-0018-personal-agent-swarm.md) | Approved（原基线；实施按现行交付计划分阶段推进；2026-10-30 v0.6 增补内嵌轻量级智能体网关，候选接口与验收见 §4、§10、§11、§13，尚未实现） |
| 2026-10-28 | [RFC-0019 个人多设备全量加密备份、导入合并与进度反馈](rfc/2026-10-28-rfc-0019-encrypted-backup-merge.md) | Draft（手动全量导出、用户口令、导入合并、进度窗口与中断恢复；S1–S6 预排 0.10.0–0.10.5，自动同步另立 RFC） |
| 2026-11-23 | [RFC-0020 Agent 分阶段动态超时与群聊后台回传](rfc/2026-11-23-rfc-0020-agent-execution-timeouts.md) | 首版四项已实现，2026-11-26 通过独立审校；历史分位数自适应留待后续 |
| 2026-08-25 | [Harness 调研报告](research/2026-08-25-harness-survey.md) | Done |

RFC 系列存放于 `rfc/` 目录，状态取 Draft / Reviewing / Approved / Rejected / Superseded；每份 RFC 吸收架构说明书 11.5 中的对应开放问题，Accepted 后回填架构文档与 `api/room-protocol` 工程。

实现与工具选型决策记录（ADR）存放于 [adr/](adr/) 目录，索引见 [adr/README.md](adr/README.md)；架构级约束归架构设计说明书，协议契约归 RFC，实现选型归 ADR。

后续文档按 `YYYY-MM-DD-<topic>-<type>.md` 命名，并在本索引中登记。架构决策变化时，同步更新文档修订记录。
