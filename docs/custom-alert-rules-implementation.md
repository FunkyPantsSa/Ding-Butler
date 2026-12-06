# 可配置告警规则一期实施记录

更新日期：2026-12-06。对应 [开发设计](custom-alert-rules-design.md) 的 Phase 0–3；Phase 4 的跨信号编排、OR 条件组、跨摄像头身份关联和模板导入导出继续作为后续范围。

## 任务拆分与落地位置

| 工作包 | 实现位置 | 交付内容 |
| --- | --- | --- |
| 领域契约和校验 | `bff/internal/rules/definition.go` | RuleDefinition v1；白名单能力、属性、数值比较、模式和带时区时段；严格 JSON、范围和字段错误；后端生成摘要 |
| 能力目录 | `bff/internal/httpapi/alert_capabilities.go` | PERSON、PET 猫/狗、POSE、火烟和五类音频；结合实际分析会话的模型、检测器、画面和音轨状态显示暂停原因 |
| 规则存储与兼容 | `bff/internal/store/alert_rules.go`、`bff/internal/rules/repository.go`、`settings.go` | 单条 CRUD、revision 冲突、修订审计、软删除、200 条容量限制；18 条既有规则幂等迁移为内置模板；旧设置接口转换到同一份内置规则 |
| 区域与类型 | `bff/internal/store/zones.go`、`bff/internal/httpapi/zone_types.go` | 稳定区域 ID、旧格式确定性映射、归一化多边形校验、服务端区域类型、启用规则引用保护 |
| 状态与条件 | `bff/internal/rules/custom_evaluator.go` | 检测、窗口计数、姿态属性阈值、区域进入/离开/驻留；防抖、短遮挡宽限、session/标定/revision 隔离及范围冷却 |
| 可靠告警交付 | `bff/internal/events/rule_matches.go`、`consumer.go` | SQL 状态和 match 原子提交；后台重试物化；复用 BusinessEvent、Outbox、快照、事件剪辑和 SSE；不同规则独立去重 |
| 事件解释 | `bff/internal/store/business_rule_evidence.go`、业务事件 Schema 和 SSE | 规则 ID、名称快照、revision、确认观测、区域访问和估算时长；旧事件允许缺省字段 |
| 新规则页面 | `web/src/views/AlertRulesView.vue`、`web/src/api/alertRules.ts` | 智能配置 → 自定义规则 `/alert-rules`；模板、表单、摘要预览、复制/停用/归档、冲突提示和历史试运行；既有 `/alerts` 作为内置告警配置入口 |
| 标定和详情 | `web/src/views/CalibrationView.vue`、`EventsView.vue` | 保存时沿用区域 ID；浏览器旧类型迁入服务端；事件详情显示规则版本、访问时间和检测采样估算停留 |
| 运维与验证 | 数据库管理、`/metrics`、Go/Vue 测试 | 查看受保护规则表和待物化结果；低基数规则数量、状态数量与积压指标；验证正常流程、重试和旧行为 |

## 一期确定的语义

- 首次看到区内目标只建立基线；不会因启动、重新标定或新 session 制造进入告警。
- 进入和离开默认分别连续确认两次，每次访问各触发一次。离开事件以进入确认组第一条区内观测、离开确认组第一条区外观测估算停留时长，并另记离开确认时间。
- 新规则的遮挡宽限和连续确认最大间隔均默认 1.5 秒，与当前 Analyzer 跟踪器默认寿命一致。只有同一条轨迹在宽限内恢复，空档才计入估算停留。已保存的显式参数继续生效。
- 驻留阈值在有效区内观测到达时检查。若达到阈值时正处于冷却，目标仍在区域内的情况下，冷却结束后的首条有效观测会重新判断。按访问配置的冷却随本次访问结束，可另行配置重复提醒间隔。试运行使用相同的冷却判定，状态从查询区间内的观测建立。
- 音频没有视觉区域，表单和后端均拒绝音频的多边形条件。猫规则必须收到 `species=cat`，缺失物种或狗不会命中。
- 通知渠道继承系统设置；一期不在规则中重复保存凭据。区域规则限定单摄像头；无区域规则 API 可指定多个摄像头。
- 规则置信度不能低于全局接收门槛。范围重叠的规则各自产生告警，不自动合并。
- 修改规则产生新 revision 并建立新的状态作用域；停用不撤销已经持久提交的 match。历史告警保留创建时的名称和证据。

## SQL 持久交接与容量边界

每条相关规则通过事务锁定自己的状态，执行观测幂等、更新状态和写入 `rule_matches`。SQLite 在读取前取得写锁，PostgreSQL 对规则状态和共享冷却使用事务级 advisory lock。冷却在标记本次驻留已提醒之前检查。

业务事件、通知 Outbox 和剪辑任务继续使用既有数据库事务。后台独立处理已提交的 match；自定义告警交付失败时，检测消费和内置规则仍可继续。业务事务成功后才标记 match 完成；中途退出时保留 pending，重试使用稳定 ID 和唯一 dedup key 防止重复创建。后台也可在 Redis 输入中断时处理待交付记录。

临时状态最多 20,000 条、24 小时过期；窗口最多保留 1,000 条有效观测。后台每分钟清理过期状态，完成的 match 保留七天；pending 不参与清理。每路摄像头最多 128 个区域、每个多边形 3–128 个点。本地 Apple M1、SQLite 文件库、10 条区域规则与 100 个目标的持续观测基准约 1.89 ms/观测（`BenchmarkCustomEvaluatorTenZones`）；该结果不包含视频推理或生产网络开销。SQL 写放大仍需结合真实摄像头数、采样 FPS 和规则数压测后确定部署容量。

## 验证与现场验收

自动验证覆盖：严格定义解析与引用错误、规则 revision 与兼容迁移、猫狗筛选、区域基线/抖动/进入/驻留/离开、失联重置、重复和乱序观测、独立与共享冷却、事务失败和重启后的 match 恢复，以及 BusinessEvent/Outbox/快照/剪辑/SSE 的证据传递。前端验证创建/编辑、校验失败、revision 冲突、音频区域限制、类型迁移和历史模拟。

历史模拟只读现存的正向观测，最多 24 小时、5,000 条（前端默认 1,000 条）。采用当前模式与标定，对旧标定观测显式跳过并说明原因。结果始终标明数据不完整，不能据此声称完整回放或真实误报率。

2026-12-06 使用临时 PostgreSQL 16 实例运行了 BFF 全量测试，包括持久交付事务和多个规则执行器并发访问共享冷却。Web 测试和生产构建通过。待现场完成的验收包括真实猫狗录像中的遮挡、边界慢走、低光、多目标交错和断流，以及生产规模的多摄像头压测。

## 现场验证补充（2026-12-05）

- **检测资格闸门已接入实时链路：** `detectionEligible`（启用检测器、分析开关、活动会话）此前只有单元测试，未在消费路径调用。已在 `HandleRawDetection` 中于持久化与规则评估之前接入：被管理策略拒绝的观测等同低置信度观测直接丢弃，不会推进旧/新规则状态或建立空间基线；已确认并进入持久交接的 match 仍由后台物化器独立完成。
- **测试稳定性：** 检测资格闸门上线后，httpapi 的置信度与端到端测试曾因「路由器异步 BootstrapStreams 写入 `stream:session` 键」与测试内固定 session 竞争而偶发失败。测试夹具现等待活动会话键出现并使用真实会话 ID；`TestEndToEndRulesCalibrationAndReport`、`TestFalsePositiveLearningAndIllnessFusion` 使用 `simulatedDetection` 辅助函数。`TestDisabledDetectorAndOldSessionDoNotSeedRuleState` 按设计验证停用检测器与旧会话不播种规则状态。
- **本机 PostgreSQL 实测：** 运行中 BFF（bin/bff）已含本特性，`alert_rules`、`alert_rule_revisions`、`rule_runtime_state`、`rule_matches` 四表与 `business_events` 证据列（`rule_id`/`rule_name`/`rule_version`/`trigger_evidence_json`）在实例数据库就绪；18 条内置规则已幂等迁移。近一小时约 5,153 条检测中，业务事件均携带 `builtin_*` 规则 ID 与版本。`/api/alert-capabilities`、`/api/alert-rules`、`/api/alert-rules/validate`、`/api/alert-rules/{id}/simulate`、`/api/settings/zone-types` 均已由运行服务暴露。
- **前端可访问：** `npm run dev` 于 127.0.0.1:5173 提供 SPA，`/alert-rules` 已挂载在「智能配置 → 自定义规则」；Vite `/api` 代理已确认可达本机 BFF。登录后即可创建/编辑/试运行规则。
- **构建与测试结果：** `bff go test ./...` 全绿（11 个包）；`web npm test` 242 通过、0 失败；`web npm run build` 成功。本地无 PostgreSQL 集成测试环境时相关测试按既有约定跳过。

## 发布与回滚

升级前备份业务数据库，同时部署 BFF 与 Web。首次打开规则页或接收检测时幂等建立内置模板；已有模板不会被重启覆盖。区域在读取时补充确定性 ID，首次编辑保存后随多边形持久保留。

新增表和可选证据列为兼容性扩展，保留 `settings.alert_rules` 的迁移前/兼容写入值。回滚二进制前停止写入并备份；旧版本不能执行自定义规则，也不能完整展示新证据。新 API 对内置规则的后续变更以新表为准，回滚前需按旧设置接口读取并保存需要带回的配置。不要通过删除规则表或 pending match 试图回滚。
