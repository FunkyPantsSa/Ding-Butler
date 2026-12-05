# 后端接口与前端入口核对

核对日期：2026-12-05。以当前注册的路由、前端 API 调用和可达页面为准，覆盖 BFF、media 与 Analyzer；不以 OpenAPI 是否列出或 client 中是否存在方法代替入口检查。

BFF 共注册 **92 个 `/api` 下的 HTTP 方法与路径组合**，另有 `/healthz`、`/metrics` 和可选的 SPA 静态文件兜底。下表完整列出这 92 个组合；路径均省略 `/api` 前缀，`GET/PUT` 等写法分别计数。页面均可从主导航或管理页签进入。

| 功能（组合数） | 后端方法与路径 | 前端可达入口或用途 |
| --- | --- | --- |
| API 健康检查（1） | `GET /health` | 服务探活；与 `/healthz` 同一处理函数，非独立业务功能 |
| 登录与会话（4） | `POST /auth/login`；`POST /auth/logout`；`GET /auth/me`；`PUT /auth/password` | 登录页、侧栏退出、启动时检查会话、首次改密；设置与状态 → 系统设置 → 管理员密码 |
| 登录安全（2） | `GET/PUT /settings/security` | 设置与状态 → 系统设置 → 登录安全 |
| 摄像头配置（7） | `GET/POST /streams`；`GET /streams/export`；`POST /streams/import`；`GET/PUT/DELETE /streams/{id}` | 摄像头管理 → 列表、添加、批量导入/导出、摄像头设置 → 接入配置与删除；单路 `GET` 为列表信息的重复读取能力，见下文 |
| 摄像头控制（3） | `POST /streams/{id}/reconnect`；`POST /streams/{id}/ptz`；`POST /streams/{id}/mode` | 摄像头管理 → 重连流、预置位管理中的云台控制、值守模式；实时看护 → 云台与模式 |
| 分析控制（2） | `POST /streams/{id}/analysis-settings`；`POST /streams/{id}/analysis` | 摄像头管理 → 摄像头设置 → 分析参数、启停分析；实时看护 → 启停分析 |
| 云台预置位（4） | `GET/PUT /streams/{id}/presets`；`DELETE /streams/{id}/presets/{preset_id}`；`POST /streams/{id}/presets/{preset_id}/goto` | 摄像头管理 → 摄像头设置 → 预置位管理；实时看护 → 转到预置位 |
| 实时画面（3） | `GET /streams/{id}/live-token`；`GET /streams/{id}/snapshot`；`GET /streams/{id}/live-detections` | 实时看护 → 播放、抓拍与实时检测框；区域标定 → 底图与实时预览 |
| 录像与检测记录（2） | `GET /streams/{id}/segments`；`GET /streams/{id}/detections` | 录像回放 → 时间范围录像、历史检测框；`detections` 的近期查询与历史查询共享一路由 |
| 区域标定（4） | `GET/PUT /streams/{id}/calibration`；`GET /streams/{id}/calibrations`；`GET /calibrations` | 智能配置 → 区域标定 → 编辑/保存、全部流最新区域、标定版本历史 |
| 局域网发现（1） | `GET /cameras/discover` | 摄像头管理 → 局域网扫描；实时看护 → 添加摄像头 |
| 米家账号与设备（7） | `GET/POST/DELETE /mi/creds`；`GET /mi/devices`；`POST /mi/login/start`；`POST /mi/login/send-code`；`POST /mi/login/verify` | 设置与状态 → 系统设置 → 小米账号与设备接入、二次验证、断开账号、高级凭据导入；摄像头管理 → 米家账号导入 |
| 告警事件（5） | `GET /events`；`GET /events/stream`；`GET/POST /events/{id}`；`POST /events/clear` | 事件时间线 → 筛选、详情、确认/误报、清空；SSE 驱动全局实时通知与连接状态；录像回放 → 事件定位 |
| 通知队列（2） | `GET /outbox`；`POST /outbox/{id}/retry` | 设置与状态 → 系统设置 → 通知 Outbox / 重试队列 |
| 媒体读取（1） | `GET /media/{ref}` | 事件图片、片段播放、录像、标定底图的 URL 读取；由媒体控件使用 |
| 看护日报（1） | `GET /reports/daily` | 主导航 → 看护日报 → 按日期查看统计与热力图 |
| 通知与检测设置（3） | `GET/PUT /settings/notifications`；`POST /settings/test-notify` | 设置与状态 → 系统设置 → 通知渠道与检测模型开关、发送测试通知；分析服务 → 检测置信度 |
| 内置告警（2） | `GET/PUT /settings/alerts` | 智能配置 → 内置告警；兼容同一份版本化内置配置 |
| 自定义规则（8） | `GET /alert-capabilities`；`GET/POST /alert-rules`；`GET/PUT/DELETE /alert-rules/{id}`；`POST /alert-rules/validate`；`POST /alert-rules/{id}/simulate` | 智能配置 → 自定义规则 → 能力状态、模板、列表/编辑/复制/归档、摘要校验和历史试运行 |
| 区域类型（2） | `GET/PUT /settings/zone-types` | 智能配置 → 区域标定 → 区域类型设置；旧浏览器类型迁入服务端 |
| 服务状态（2） | `GET /system/status`；`GET /analyzer/status` | 设置与状态 → 系统设置中的健康状态、分析服务、go2rtc 与米家；实时看护和摄像头分析状态 |
| 数据库管理（4） | `GET /database`；`GET /database/tables/{table}`；`POST /database/cleanup/preview`；`POST /database/cleanup` | 数据与存储 → 数据库 → 概览、表记录与详情、清理预览及确认 |
| 对象存储（4） | `GET /storage`；`GET /storage/objects`；`POST /storage/cleanup/preview`；`POST /storage/cleanup` | 数据与存储 → 对象存储 → 用量、文件夹浏览、清理预览及确认 |
| 录像管理（5） | `GET /recordings/storage`；`POST /recordings/archive`；`POST /recordings/exports`；`POST /recordings/cleanup/preview`；`POST /recordings/cleanup` | 对象存储/录像回放 → 录像管理与上传、历史录像清理；录像回放 → 选择时间段导出 |
| Redis 管理（5） | `GET /redis`；`GET /redis/keys`；`GET /redis/key`；`POST /redis/cleanup/preview`；`POST /redis/cleanup` | 数据与存储 → Redis → 概览、键列表/详情、缓存清理预览及确认 |
| 中转与档位检测（5） | `GET /streams/{id}/diagnostics`；`POST /streams/{id}/quality`；`POST /streams/{id}/quality-probes`；`GET/DELETE /streams/{id}/quality-probes/{probe_id}` | 设置与状态 → go2rtc 与米家 → 实际流参数、拉流设置、检测可用档位、进度/结果、取消检测、应用此档；摄像头设置提供跳转 |
| 模型管理（3） | `GET /analyzer/models`；`POST /analyzer/models/downloads`；`POST /analyzer/models/reload` | 智能配置 → 模型管理 → 系统预设、下载、进度、重试、重载会话；分析服务也读取模型状态 |

## 本次补齐的入口

`GET /api/streams/{id}/calibrations` 原先只有前端 API 封装，没有页面调用。区域标定页新增“标定版本历史”，按版本倒序显示保存时间、预置位、分辨率、底图和区域叠加，支持刷新；切换摄像头和保存新版本后自动更新。历史内容只供查阅，不改变当前生效标定。

实现位于 `web/src/components/CalibrationHistory.vue`，由 `web/src/views/CalibrationView.vue` 挂载，通过 `web/src/api/client.ts` 的 `getStreamCalibrations` 读取。档位检测目前也已具备完整的前后端实现，入口位于 `XiaomiStreamDiagnostics.vue`，启动、轮询与取消均有对应 BFF 和 media 路由。

## 不另建页面的接口

- **重复读接口**：`GET /api/streams/{id}` 返回单路配置与标定偏移状态；摄像头列表 `GET /api/streams` 已返回这些信息，前端由共享 store 展示，未因缺少单路请求丢失功能。`detections` 的近期查询方式也与实时检测帧展示重叠，历史查询已用于回放。
- **健康与指标**：BFF `/healthz`、`/metrics`、`/api/health`，media 和 Analyzer 的 `/healthz`、`/metrics` 供探活或 Prometheus 使用。控制台通过已鉴权的系统/分析状态接口显示运维信息。
- **媒体传输**：BFF `/api/media/{ref}` 和 media `/files/*`、`/live/mjpeg`、`/live/frame`、`/live/mp4`、`/webrtc` 由图片、视频和直播控件读取，不需要再做接口按钮。
- **media 内部管理接口**：`/discover`、`/mi/*`、`/storage*`、`/recordings/*`、`/streams/diagnostics`、`POST /streams/probes`、`GET/DELETE /streams/probes/{probe_id}` 由 BFF 代理并鉴权，对应上表已有入口。
- **Analyzer 内部接口及 gRPC**：Analyzer `/models`、`/models/downloads`、`/snapshot/{session_id}`、`/live-detections/{session_id}`，以及 media/Analyzer 的 gRPC 方法供服务间调用；用户通过 BFF 的模型、画面、分析与控制功能使用这些能力。

路由依据：`bff/internal/httpapi/router.go` 及其注册的 `storage_admin.go`、`playback_cleanup.go`、`redis_admin.go`、`stream_diagnostics.go`；内部服务依据 `media/internal/httpserver/server.go`、`analyzer/analyzer/health.py`。导航依据 `web/src/App.vue`、`web/src/router/index.ts`，调用依据 `web/src/api/client.ts`、`web/src/api/streamDiagnostics.ts` 与对应页面/组件。
