# Ding-Butler 文档

首次运行请从[项目首页](../README.md)开始。以下文档按用途组织。

| 目录 | 内容 |
| --- | --- |
| [架构](architecture/) | [系统边界、实时链路、告警和存储](architecture/overview.md) |
| [开发](development/) | [本地开发与贡献指南](development/contributing.md) · [测试与现场验收](development/testing.md) · [前端响应式改造开发任务书](development/frontend-redesign.md) |
| [运维](operations/) | [运行与排障手册](operations/runbook.md) · [备份、恢复与回滚](operations/backup-and-restore.md) |
| [参考](reference/) | [配置参考](reference/configuration.md) · [接口契约](reference/contracts.md) · [前端接口索引](reference/frontend-api-coverage.md) · [推理模型](reference/models.md) |
| [功能专题](features/) | 巡视、告警、摄像头、录像与数据保留 |
| [技术评估](assessments/) | [RK3588 与 NPU 可行性](assessments/rk3588-portability-assessment.md)，含当时已验证的结果和待做的板端验证 |
| [历史](history/) | [早期开发设计与迭代记录](history/early-development.md) |

## 功能专题

- **智能巡视** · [一期设计](features/patrol/smart-patrol-design.md) · [当前配置和操作](operations/runbook.md#智能巡视)
- **告警规则** · [自定义规则设计](features/alerts/custom-alert-rules-design.md) · [一期实施记录](features/alerts/custom-alert-rules-implementation.md) · [宠物停留与告警设计](features/alerts/pet-alerts-design.md)
- **摄像头接入** · [米家预置位能力](features/cameras/preset-probe.md) · [档位检测设计](features/cameras/xiaomi-stream-probe-design.md) · [实现与验收](features/cameras/xiaomi-stream-probe-implementation.md)
- **录像与保留** · [统一保留策略](features/storage/cleanup-retention-plan.md) · [连续录像清理任务](features/storage/cleanup-redesign.md) · [历史录像合并评估](features/storage/recording-consolidation.md)

接口字段以 [OpenAPI](../api/openapi/bff.yaml)、[Protobuf](../api/proto/) 和 [JSON Schema](../api/schema/) 为准，控制台与服务行为以当前实现和测试为准。功能设计记录包含当时的方案和后续范围。
