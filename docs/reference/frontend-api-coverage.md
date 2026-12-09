# 后端接口与前端入口核对

按 BFF 当前路由、Web API 调用和可达页面核对。表中覆盖 129 个方法与路径组合，省略 `/api` 前缀，`GET/PUT` 等写法分别计数。进程探活、指标和 SPA 静态兜底另列。

| 功能（组合数） | 后端方法与路径 | 前端可达入口或用途 |
| --- | --- | --- |
| API 健康检查（1） | `GET /health` | 服务探活；与 `/healthz` 同一处理函数，非独立业务功能 |
| 登录与会话（4） | `POST /auth/login`；`POST /auth/logout`；`GET /auth/me`；`PUT /auth/password` | 登录页、桌面侧栏或手机更多中的退出、启动时检查会话、首次改密；设置与状态 → 系统设置 → 管理员密码 |
| 登录安全（2） | `GET/PUT /settings/security` | 设置与状态 → 系统设置 → 登录安全 |
| 媒体访问（2） | `GET/PUT /settings/media-access` | 系统设置 → 媒体访问 → 通过 BFF 代理媒体 |
| 摄像头配置（7） | `GET/POST /streams`；`GET /streams/export`；`POST /streams/import`；`GET/PUT/DELETE /streams/{id}` | 摄像头管理 → 列表、添加、批量导入/导出、摄像头设置 → 接入配置与删除；单路 `GET` 为列表信息的重复读取能力，见下文 |
| 摄像头控制（3） | `POST /streams/{id}/reconnect`；`POST /streams/{id}/ptz`；`POST /streams/{id}/mode` | 摄像头管理 → 重连流、预置位管理中的云台控制、值守模式；实时看护 → 云台与模式 |
| 分析控制（2） | `POST /streams/{id}/analysis-settings`；`POST /streams/{id}/analysis` | 摄像头管理 → 摄像头设置 → 分析参数、启停分析；实时看护 → 启停分析 |
| 云台预置位（4） | `GET/PUT /streams/{id}/presets`；`DELETE /streams/{id}/presets/{preset_id}`；`POST /streams/{id}/presets/{preset_id}/goto` | 摄像头管理 → 摄像头设置 → 预置位管理；实时看护 → 转到预置位 |
| 米家预置位（3） | `POST /streams/{id}/preset-probe`；`GET/POST /streams/{id}/xiaomi-presets` | 摄像头设置 → 米家预置位能力与常看位置 |
| 智能巡视（7） | `GET/PUT /streams/{id}/patrol-plan`；`GET/POST /streams/{id}/patrol-runs`；`GET /streams/{id}/patrol-runs/{run_id}`；`POST /streams/{id}/patrol-runs/{run_id}/stop`；`POST /streams/{id}/patrol-runs/{run_id}/points/{ordinal}/confirm` | 智能巡视 → 计划、立即巡视、历史、停止及候选视角确认 |
| 实时画面（3） | `GET /streams/{id}/live-token`；`GET /streams/{id}/snapshot`；`GET /streams/{id}/live-detections` | 实时看护 → 播放、抓拍与实时检测框；区域标定 → 底图与实时预览 |
| 录像与检测记录（2） | `GET /streams/{id}/segments`；`GET /streams/{id}/detections` | 录像回放 → 时间范围录像、历史检测框；`detections` 的近期查询与历史查询共享一路由 |
| 区域标定（7） | `GET/PUT /streams/{id}/calibration`；`GET /streams/{id}/calibrations`；`GET /calibrations`；`DELETE /streams/{id}/calibrations/{version}`；`POST /streams/{id}/calibrations/{version}/restore`；`POST /streams/{id}/calibrations/cleanup` | 智能配置 → 区域标定 → 编辑、版本预览和对比、使用旧版、删除与批量清理 |
| 局域网发现（1） | `GET /cameras/discover` | 摄像头管理 → 局域网扫描；实时看护 → 添加摄像头 |
| 米家账号与设备（7） | `GET/POST/DELETE /mi/creds`；`GET /mi/devices`；`POST /mi/login/start`；`POST /mi/login/send-code`；`POST /mi/login/verify` | 系统设置 → 米家接入，支持小米账号登录、二次验证、查看与接入云端设备、断开账号。高级 → 手动导入已有凭据（仅显示配置状态） |
| 告警事件（7） | `GET /events`；`GET /events/stats`；`GET /events/{id}/snapshot`；`GET /events/stream`；`GET/POST /events/{id}`；`POST /events/clear` | 手机底栏或桌面侧栏 → 事件时间线 → 告警筛选、停留记录与按摄像头／区域筛选、详情、确认/误报。首页最近告警、站内通知和日报也可打开 `/events/:eventId`；旧 clear 已废弃为 410，历史清理转到清理中心；SSE 驱动全局实时通知与连接状态；录像回放 → 事件定位 |
| 通知队列（2） | `GET /outbox`；`POST /outbox/{id}/retry` | 设置与状态 → 系统设置 → 通知渠道 → 测试与投递记录 |
| 媒体读取（2） | `GET /media/{ref}`；`GET /live/{format}` | 事件图片、片段、录像、标定底图和 HTTP 直播；由媒体控件使用 |
| 看护日报（1） | `GET /reports/daily` | 主导航 → 看护日报 → 按日期查看统计与热力图 |
| 通知与检测设置（6） | `GET/PUT/PATCH /settings/notifications`；`POST /settings/test-notify`；`POST /settings/notifications/qq/bind`；`POST /settings/notifications/qq/test-image` | 系统设置 → 通知渠道、QQ 绑定与图片测试；分析服务 → 检测器与默认帧率、检测置信度 |
| 内置告警（2） | `GET/PUT /settings/alerts` | 智能配置 → 内置告警；兼容同一份版本化内置配置 |
| 自定义规则（10） | `GET /alert-capabilities`；`GET/POST /alert-rules`；`GET/PUT/DELETE /alert-rules/{id}`；`POST /alert-rules/validate`；`POST /alert-rules/{id}/simulate`；`POST /alert-rules/simulate`；`POST /alert-rule-matches/{id}/retry` | 手机更多或桌面侧栏 → 智能配置 → 自定义规则。编辑区按后端公布的能力提供完整采样帧规则的出现提醒、停留记录和累计停留。旧规则沿用原定义版本。支持草稿试运行、按 ID 试运行及加载并发冲突后的最新规则。数据库管理的「告警交付故障」支持重试 |
| 区域类型（2） | `GET/PUT /settings/zone-types` | 智能配置 → 区域标定 → 区域类型设置；旧浏览器类型迁入服务端 |
| 服务状态（2） | `GET /system/status`；`GET /analyzer/status` | 实时看护 → 服务与分析状态；设置与状态 → 分析服务 |
| 数据库管理（4） | `GET /database`；`GET /database/tables/{table}`；`POST /database/cleanup/preview`；`POST /database/cleanup` | 数据与存储 → 数据库 → 概览、表记录与详情、清理预览及确认 |
| 对象存储（4） | `GET /storage`；`GET /storage/objects`；`POST /storage/cleanup/preview`；`POST /storage/cleanup` | 数据与存储 → 对象存储 → 用量、文件夹浏览、清理预览及确认 |
| 统一清理（7） | `GET/POST /storage/retention/policy`；`POST /storage/retention/preview`；`GET/POST /storage/retention/jobs`；`GET /storage/retention/jobs/{job_id}`；`POST /storage/retention/jobs/{job_id}/resume` | 清理中心 → 保留策略、预览、后台清理、继续原任务 |
| 录像管理（5） | `GET /recordings/storage`；`POST /recordings/archive`；`POST /recordings/exports`；`POST /recordings/cleanup/preview`；`POST /recordings/cleanup` | 清理中心或对象存储 → 录像管理与上传、历史录像清理预览；录像回放 → 选择时间段导出。旧同步 cleanup 仅保留兼容封装，当前页面不调用 |
| 录像后台清理（4） | `GET/POST /recordings/cleanup/jobs`；`GET /recordings/cleanup/jobs/{job_id}`；`POST /recordings/cleanup/jobs/{job_id}/cancel` | 清理中心/对象存储 → 创建任务、列表恢复与进度结果、停止；单任务详情仅有 API 封装，作为备用重复读取能力，当前页面使用列表 |
| 录像处理设置（3） | `GET/POST /recordings/processing`；`POST /recordings/storage/cache` | 媒体处理 → 编码、分段、运行指标；录像管理与上传 → 本地缓存时长 |
| Redis 管理（5） | `GET /redis`；`GET /redis/keys`；`GET /redis/key`；`POST /redis/cleanup/preview`；`POST /redis/cleanup` | 数据与存储 → Redis → 概览、键列表/详情、缓存清理预览及确认 |
| 中转与档位检测（5） | `GET /streams/{id}/diagnostics`；`POST /streams/{id}/quality`；`POST /streams/{id}/quality-probes`；`GET/DELETE /streams/{id}/quality-probes/{probe_id}` | 设置与状态 → 摄像头中转 → 实际流参数、拉流设置、检测可用档位、进度/结果、取消检测、应用此档；摄像头设置提供跳转 |
| 模型管理（3） | `GET /analyzer/models`；`POST /analyzer/models/downloads`；`POST /analyzer/models/reload` | 智能配置 → 模型管理 → 系统预设、下载、进度、重试、重载会话；分析服务也读取模型状态 |

## 标定历史和档位检测

区域标定页在编辑器下方显示当前摄像头的版本历史。选择版本可查看保存时间、预置位、分辨率、底图和区域叠加，也可与当前配置并排对比。使用旧版会复制它的底图、预置位和区域 ID，保存为新版本后交由分析端应用。删除和批量清理只处理所选摄像头的旧版记录，保留当前配置及底图文件。批量清理先展示拟删除数量和版本范围。

实现位于 `web/src/components/CalibrationHistory.vue`，由 `web/src/views/CalibrationView.vue` 挂载，通过 `web/src/api/client.ts` 的 `getStreamCalibrations` 读取。档位检测目前也已具备完整的前后端实现，入口位于 `XiaomiStreamDiagnostics.vue`，启动、轮询与取消均有对应 BFF 和 media 路由。

## 运维和兼容接口

- **重复读接口**：`GET /api/streams/{id}` 返回单路配置与标定偏移状态；摄像头列表 `GET /api/streams` 已返回这些信息，前端由共享 store 展示，未因缺少单路请求丢失功能。`detections` 的近期查询方式也与实时检测帧展示重叠，历史查询已用于回放。
- **健康与指标**：BFF `/healthz`、`/metrics`、`/api/health`，media 和 Analyzer 的 `/healthz`、`/metrics` 供探活或 Prometheus 使用。控制台通过已鉴权的系统/分析状态接口显示运维信息。
- **媒体传输**：BFF `/api/media/{ref}` 和 media `/files/*`、`/live/mjpeg`、`/live/frame`、`/live/mp4`、`/webrtc` 由图片、视频和直播控件读取，不需要再做接口按钮。
- **media 内部管理接口**：`/discover`、`/mi/*`、`/storage*`、`/recordings/*`、`/streams/diagnostics`、`POST /streams/probes`、`GET/DELETE /streams/probes/{probe_id}` 由 BFF 代理并鉴权，对应上表已有入口。
- **Analyzer 内部接口及 gRPC**：Analyzer `/models`、`/models/downloads`、`/snapshot/{session_id}`、`/live-detections/{stream_id}`，以及 media/Analyzer 的 gRPC 方法供服务间调用；用户通过 BFF 的模型、画面、分析与控制功能使用这些能力。

路由依据为 [BFF HTTP 路由](../../bff/internal/httpapi/)、[media HTTP 路由](../../media/internal/httpserver/server.go)和 [Analyzer HTTP 路由](../../analyzer/analyzer/health.py)。前端入口见[导航路由](../../web/src/router/index.ts)和 [API 客户端](../../web/src/api/)。
