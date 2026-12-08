# Ding-Butler 契约说明（Contracts）

本文档解释内部服务通信和对外 HTTP / SSE 的运行语义。字段定义及方法清单见 [OpenAPI](../../api/openapi/bff.yaml)、[gRPC 源文件](../../api/proto/)和[事件 JSON Schema](../../api/schema/)。

## 1. 内部 gRPC 契约（`api/proto/`）

### 1.1 `common/v1/types.proto`
- `BBox`：归一化坐标 `(x, y, w, h) ∈ [0, 1]`，与视频分辨率解耦。
- `Pts`：统一媒体时间戳 `value` + `timebase`（如 `1/90000` 或 `1/1000`）。
- `DetectionType`：`PERSON`, `PET`, `POSE`, `FIRE`, `SMOKE`, `AUDIO_ALARM`, `GLASS_BREAK`, `CRY`, `SCREAM`, `PET_VOCAL`。
- `DetectionEvent`：分析服务产出的原始检测事件，携带 `session_id`, `stream_id`, `track_id`, `calibration_version`, `model_version`, `payload_json`。

### 1.2 `analyzer/v1/analyzer.proto` (`AnalyzerService`)
- `OpenSession(OpenSessionRequest) -> SessionAck`：为某路流开启分析会话（解码、降帧、检测器加载、心跳续租）。
- `CloseSession(CloseSessionRequest) -> Empty`：停止分析会话并释放解码器。
- `ResetSession(ResetSessionRequest) -> Empty`：云台转动或标定更新后清空跟踪器与缓冲，更新 `calibration_version`。
- `Heartbeat(HeartbeatRequest) -> HeartbeatAck`：返回当前会话 `decode_fps`、`frames_processed` 及是否处于降级状态（`degraded`）。
- `StreamDetections(StreamDetectionsRequest) -> stream DetectionEvent`：可选低延迟流式订阅；主通道统一走 Redis Stream `detection.events`。
- `Health(Empty) -> HealthAck`：服务健康及模型加载详情。

### 1.3 `media/v1/media.proto` (`MediaService`)
- `EnsureStream(EnsureStreamRequest) -> StreamInfo`：确保流已在 go2rtc 注册（或处于 mock fallback），返回内部 RTSP、WebRTC、HLS 地址。
- `RemoveStream(RemoveStreamRequest) -> Empty`：注销流并停止录制。
- `PTZ(PTZRequest) -> PTZAck`：向 ONVIF 桥发送云台指令（`up/down/left/right/home/stop/preset`）。
- `GetSnapshot(GetSnapshotRequest) -> SnapshotAck`：截取当前最新帧为 JPEG。
- `ExportClip(ExportClipRequest) -> ClipAck`：按区间导出前后片段（默认前后各 25s）。当前录像索引以 Unix 毫秒保存时间，调用方须先将检测媒体 PTS 映射为墙上时间；BFF 使用事件的 `occurred_at`。请求可能等待目标区间录像闭片，应使用独立的较长超时，不能复用快照请求的 5 秒超时。不可用的录像不会用新的直播片段替代。
- `QuerySegments(QuerySegmentsRequest) -> SegmentList`：查询与起止 Unix 毫秒时间相交的全部已闭片录像，不隐式截断为最近 200 段。
- `SignMediaURL(SignMediaURLRequest) -> SignedURL`：使用 HMAC-SHA256 对相对路径生成带过期时间的签名 URL。
- `Health(Empty) -> HealthAck`：返回 go2rtc、ffmpeg、ONVIF 状态。

---

## 2. Redis 消息与键值契约

### 2.1 Redis Streams
- `detection.events`（`analyzer` → `bff`，消费者组 `bff`）：
  - 字段：`data` 为符合 `api/schema/detection_event.json` 的 JSON 字符串；可选 `trace_id`。
  - 最大长度：`MAXLEN ~ 100000`。
- `segment.ready`（`media` → `bff`，可选）：分段录制完成通知。

### 2.2 Redis Key 约定
- `stream:lease:{stream_id}` -> `analyzer_instance`（TTL 30s，每 10s 续租）
- `stream:session:{stream_id}` -> `session_id`
- `stream:calibration:stale:{stream_id}` -> `"1"`（云台转动后置位，重新标定后清除）
- `rules:window:{rule}:{stream_id}` -> ZSET（按毫秒时间戳排序窗口事件）
- `rules:cooldown:{rule}:{stream_id}` -> `"1"`（TTL 为冷却秒数）
- `lock:report:{date}` -> `"1"`（日报生成分布式锁）
- `cache:stream_status:{stream_id}` -> JSON 状态缓存

### 2.3 自定义规则的持久状态

一期自定义规则采用 SQL 事务交接，未增加 Redis `rule.matches` Stream 或 `rule_state:*` 键。`rule_runtime_state` 保存有界确认/访问/窗口/冷却状态；`rule_matches` 与状态迁移原子提交，物化为 BusinessEvent 和通知 Outbox 后标记完成。pending 结果不得通过缓存清理删除。Redis 继续负责原始检测 Stream、既有内置规则窗口与 PTZ 标定失效标记。

---

## 3. 对外 HTTP / SSE 契约（`api/openapi/bff.yaml`）

可配置告警规则新增以下私有接口，沿用登录和写请求同源校验：

| 接口 | 契约 |
| --- | --- |
| `GET /api/alert-capabilities?stream_id=` | 返回类型化能力、属性、空间/跟踪支持及实际会话状态；可用状态区分缺模型、关闭、无画面或音轨不可用；附全局置信度最低门槛 |
| `GET/POST /api/alert-rules` | `{rules:[...]}` 列表；创建接收 `{definition:RuleDefinitionV1}`，返回带 `id`、`revision`、`summary`、`runtime_status` 的规则 |
| `GET/PUT/DELETE /api/alert-rules/{id}` | 更新接收 `{definition,revision}`；删除要求 `?revision=N`。过期修订返回 409；自定义规则软删除，内置规则转停用 |
| `POST /api/alert-rules/validate` | 接收 `{definition}`，只校验不保存，返回 `valid`、字段级 `errors:[{field,message}]`、后端摘要、运行状态和重复风险提示 |
| `POST /api/alert-rules/{id}/simulate` | 接收 `{from,to,limit?}`，对已保存规则按启用时的条件只读评估，包含已停用规则 |
| `POST /api/alert-rules/simulate` | 接收 `{definition,from,to,limit?}`，校验摄像头、标定区域和置信度后按草稿只读评估。两种试运行共用最多 24 小时和 5000 条观测的上限，以及每实例每秒一次的限流。结果含预估命中、逐条解释和数据截断提示 |
| `POST /api/alert-rule-matches/{id}/retry` | 重新安排失败或正在退避的告警交付。已排队返回 202，无可重试记录返回 404 |
| `GET/PUT /api/settings/zone-types` | 服务端区域类型 `{types:[{key,label,builtin}]}`；保护内置类型和仍有区域引用的类型 |

定义格式以 OpenAPI 和 `bff/internal/rules/definition.go` 为准，只支持版本 1 的有限 AND 条件，不执行脚本。区域状态规则必须引用单个摄像头的稳定 `zone_id`。音频不接受区域条件；规则置信度不能低于当前全局门槛。窗口命中、连续确认、连续驻留和冷却分别配置。旧 `/api/settings/alerts` 通过内置模板适配层读写同一份配置。

新窗口规则默认使用 `window.trigger_mode=threshold_crossing`。窗口从低于门槛变为达标时触发一次，后续观测要等旧命中滑出窗口、计数低于门槛后才能再次触发。`window.count_scope` 独立控制按摄像头还是按同一分析会话内的目标计数。既有缺少这两个字段的规则沿用原触发与计数方式。首次达标遇到冷却时，本轮窗口不会在冷却结束后补发。

业务事件详情和 SSE 可选新增 `rule_id`、`rule_name`、`rule_version`、`trigger_evidence`；名称和证据为告警创建时快照。证据包括能力/物种、会话内 track、区域、确认组 detection IDs、访问起止时间与 `observed_duration_ms`。新离开告警的估算时长以 `exit_first_wall_ms` 为终点，`exit_confirmed_wall_ms` 保留最终确认时间。宽限内恢复同一 track 的空档计入估算时长。历史事件保留原证据口径。

- 鉴权：登录后使用 Cookie `mb_session`。管理员口令哈希保存在数据库；首次口令为 `123456`，首次登录必须修改。运行 `python3 scripts/init_env.py` 生成随机签名密钥；`BFF_AUTH_OPTIONAL=false` 启用登录，可信环境内的本地演示可显式开启免登录。
- 登录时限：`GET /api/settings/security` 返回 `{session_timeout_minutes:30}`；`PUT` 接收相同字段，要求整数 1～1440，持久化后返回该字段和当前新会话 `expires_at`（Unix 毫秒）。保存时当前会话重新计时，其他已有会话只收紧、不延长。`/auth/me`、登录及改密响应同样提供这两个字段，未认证或免登录的 `/auth/me` 返回 `expires_at:0`。普通请求不续期。
- 会话撤销：Cookie 为有服务端记录的随机令牌，数据库仅保存其哈希；退出撤销该记录，改密使旧凭据版本失效。已建立 SSE 每秒及发送事件前复核身份。业务 401 后前端销毁私有页面，后台标签恢复也核对期限。旧版无会话记录 Cookie 不再接受。
- 请求防护：写操作校验同源 `Origin`，无 Origin 时使用 Referer / Fetch Metadata；不提供任意来源的凭据 CORS。登录限速为每个 socket 来源五分钟十次失败，超限返回 429 和 Retry-After；当前密码错误返回 400，会话失效返回 401。
- 内部调用：gRPC 与快照/管理 HTTP 要求用途独立的服务令牌，缺失或错误拒绝；服务令牌从现有密钥派生或显式配置，不转发浏览器 Cookie。内部网络仍需隔离，当前内部 gRPC 未配置 TLS。
- 实时推送：`GET /api/events/stream`（`text/event-stream`），支持 `Last-Event-ID` 断线续传；消息格式见 `api/schema/business_event.json`。
- 事件时间线：`GET /api/events?page=1&page_size=20` 接收 `stream_id`、`type`、`severity`、`from`、`to` 筛选，`severity` 接受 `low`、`medium` 或 `high`，时间单位为 Unix 毫秒，按 `occurred_at DESC, id DESC` 返回 `{events,page,page_size,has_more}`；每页最多 100 条，只补充当前页的媒体与检测框信息。省略分页参数时保留旧版有界 `limit` 查询。`GET /api/events/stats` 使用相同筛选，通过数据库聚合返回 `{total,pending,acked,false_positive,high}`；`acked` 包含 `acked/confirmed`，`pending` 包含其他未处理状态，`high` 统计高风险事件。使用 `severity` 时两个接口都会回显该筛选值。事件页默认每页 10 条，翻页只读取当前页，筛选、刷新和处理事件时更新统计；新事件提示刷新，不自动插入历史页。登录初始化不预加载事件历史，实时通知继续通过 SSE 接收。
- 媒体访问：`GET /api/media/{ref}` 先检查会话，再根据 `GET/PUT /api/settings/media-access` 保存的 `proxy_enabled` 决定流式返回媒体或以 302 跳转到签名地址。过期签名由 media 或对象存储拒绝。HTTP 直播入口为 `GET /api/live/{format}`，格式为 `mjpeg`、`frame` 或 `mp4`，还需要直播令牌。
- 回放：`GET /api/streams/{id}/segments?from=&to=` 的时间单位为 Unix 毫秒；非法时间或起点晚于终点返回 400。每段包含 `segment_id`、`stream_id`、`start_wall_ms`、`end_wall_ms`、`codec`、`mime_type` 与 `media_url`，前端按时间排序播放并在段内定位。`mime_type=image/jpeg` 表示图片预览，不应当作视频。
- 连续录像清理预览（沿用登录鉴权）：`POST /api/recordings/cleanup/preview` 接收 `{retain_hours:1..87600,stream_id:string,all_batches?:boolean}`，空摄像头表示全部。`all_batches:true` 冻结完整候选及文件/归档身份和 `before_ms`，`candidates_count`、`size_bytes` 表示完整清单；后续新产生或解除保护的录像不会扩入。响应含保护数量和五分钟有效的 `preview_token`。
- 录像后台任务：`POST /api/recordings/cleanup/jobs` 接收 `{preview_token,confirm:true}`，返回 202 和任务；同 token 重发返回原任务，不重复执行。同库仅一个活动任务，冲突 409 且不消费新 token。`GET /api/recordings/cleanup/jobs` 返回 `{items:[job]}`（最近最多二十条）；`GET /api/recordings/cleanup/jobs/{id}` 返回任务；`POST /api/recordings/cleanup/jobs/{id}/cancel` 在当前对象完成后停止。非法 id 400，未知任务 404。任务字段为 `id,state,stream_id,retain_hours,before_ms,created_at,updated_at,finished_at,total_count,processed_count,remaining_count,deleted_count,deleted_refs,skipped_count,failed_count,freed_bytes,error`，时间为 Unix 毫秒。状态为 `queued/running/cancelling/completed/completed_with_errors/cancelled/interrupted/failed`。前端只读轮询，离页不取消。摘要持久化到 SQLite/PostgreSQL；租约按数据库时钟计时，有效期 60 秒、每 10 秒心跳续租。owner/lease 防并发，正常关闭或维护器发现过期租约后标中断，绝不自动恢复删除。终态摘要按最近 100 条和 30 天两个上限裁剪，活动任务不裁剪；详情和同 token 返回原任务仅在摘要留存期间可用。取消与最后对象完成并发时可返回已完成的原终态，应以返回状态核对。失败项不自动重试，变化/新增保护项跳过。
- 同步接口兼容：`POST /api/recordings/cleanup` 仍接收 `{preview_token,confirm:true}`，返回 `deleted_count,deleted_refs,skipped_count,failed_count,freed_bytes,partial,remaining_count`，未完成时返回单次 `next_preview_token`。旧客户端自行续批，离页后不再推进。每块最多本地 1000 段、S3 500 段，约二十秒让出，单对象远程操作最多十秒，HTTP 最多四十五秒。此接口不创建持久任务，新 UI 使用 jobs 接口。
- 录像清理兼容：省略 `all_batches` 或传 `false` 保留旧版单批预览行为，候选数与大小仅代表本批，`partial` 提示范围内可能还有其他批次；S3 仍可返回归档账本估算的全范围 `total_candidates_count`、`total_size_bytes`，估算不构成扩展删除授权。按录像结束时间严格早于边界筛选，最少保留 1 小时；兼容旧 `retain_days:1..3650` 请求并额外返回 `retain_days`，两个单位字段必须且只能提供一个，null、零、小数和越界值拒绝。
- 拼接下载：`POST /api/recordings/exports` 接收 `{stream_id,start_wall_ms,end_wall_ms}`（Unix 毫秒，最长24小时），要求 RustFS/S3 与 ffmpeg 均可用，且已保留录像完整覆盖区间、无超过1秒的中断；服务端将 MP4 独立上传至 `videos/exports/`，返回对象元数据及7天有效的 `download_url`。该对象不依赖环形录像的本地缓存保留期。
- 回放识别框：`GET /api/streams/{id}/detections?from=&to=&limit=10000` 按流和包含端点的 Unix 毫秒范围查询历史检测；`from`、`to` 必须同时提供且 `from <= to`，可用 `type` 过滤。结果按 `wall_time_ms`、`event_id` 升序，每条包含 `session_id`、`track_id`、归一化 `bbox` 与 `confidence`，并应用当前全局置信度门槛。每页默认及最多 10000 条；`has_more=true` 时以返回的 `next_cursor` 请求下一页，其他查询条件保持一致。未提供 `from/to` 时保留原有实时窗口查询。
- 实时预览检测框：`GET /api/streams/{id}/live-detections` 代理 Analyzer 最新完成推理的当前帧，返回 `stream_id`、`session_id`、`analysis_active`、`wall_time_ms`、服务端计算的 `frame_age_ms`、分析尺寸、`confidence_threshold` 和归一化 `detections`。预览在跟踪确认前提供 PERSON/PET/FIRE/SMOKE 框，告警事件仍保留原有确认条件。每帧替换结果；空帧、会话重建、停止或超过 3 秒时清框，禁止缓存。无首帧时两个时间字段为 null；请求须登录，BFF 仅携带服务令牌调用内部接口。
- 同帧分析预览在该请求加上 `image=1`，返回绑定到同一推理帧的 `frame_id`、JPEG Base64 和检测框。已显示的帧 ID 可通过 `after` 回传，当前帧相同时省略图像和框。页面等对应 JPEG 解码后才更新画面和检测框。
- 告警页通过 `GET /api/events/{id}/snapshot` 读取与 QQ 投递相同的图片。新事件只在实际触发的检测帧可用且启用标注时画框。普通抓拍仍可作无框的备用图。
- 旧事件独立剪辑的 `clip_status` 为 `pending`（等待或正在生成）、`ready`（已就绪）、`failed`（重试后失败）；有媒体时提供 `clip_mime_type`。事件视频异步就绪时，以相同事件 ID 推送更新；前端合并已有事件，不重复弹出告警。独立视频可在环形录像已回收后继续读取。新告警以 `occurred_at` 定位连续录像。
- 已验证时间范围的事件视频，在事件列表、详情和 SSE 更新中提供可选 `clip_start_wall_ms`、`clip_end_wall_ms`（Unix 毫秒），分别表示导出视频首帧和区间终点的实际时间。回放识别框以首帧时间加视频播放进度定位。旧事件视频或无法验证时间范围的片段省略这两个字段，不能用 `occurred_at - 25000` 推断首帧时间。
- 旧全量事件清空：`POST /api/events/clear` 认证后返回 410 和 `/api/database/cleanup/preview` 指引，不删除数据。事件页链接到 `/cleanup`。
- 数据库管理（沿用登录鉴权）：`GET /api/database` 返回后端类型、大小、表用途及行数/时间范围；`GET /api/database/tables/{table}?page=1&page_size=25` 返回白名单表的脱敏分页数据。`POST /api/database/cleanup/preview` 接收 `{scope:"detections"|"history",retain_hours:1..87600}`，支持最少保留 1 小时，返回 `before_ms` 与逐表计数；`POST /api/database/cleanup` 必须携带相同范围、小时数、预览的 `before_ms` 及 `confirm:true`。边界为严格小于，预览在当前 BFF 进程 15 分钟内有效且单次使用；执行返回实际 `deleted` 数量。history 只清已处理且无待处理通知/剪辑的旧告警和关联历史，配置表和录像索引受保护，实体媒体不删除。
- 对象存储管理（沿用登录鉴权）：`GET /api/storage` 返回当前 local/S3 配置范围的对象统计。`GET /api/storage/objects?directory=&cursor=&limit=50` 浏览根目录，`directory=images/events/` 浏览指定目录；响应 `directory`、直属 `directories` 和 `objects`、`next_cursor`（空字符串结束）及 `partial`。目录项包含 `key`（以 `/` 结尾）、`name`、递归 `size_bytes`、`objects_count`、`last_modified`、`size_partial` 和 `size_error`；`size_partial=true` 时大小与数量仅为已统计下限，刷新当前目录会从上次进度继续；`size_error=true` 表示存储读取或权限错误。`partial` 也可能表示目录还有下一页，或对象引用核验失败，应结合 `next_cursor`、目录大小状态及对象 `protection_reason` 判断。目录分页游标绑定当前目录，应原样回传，进入其他目录时重置。省略 `directory` 保留原有平铺对象接口。只暴露对象元数据，不暴露密钥或签名链接。`POST /api/storage/cleanup/preview` 接收 `{retain_days:1..3650,cursor?:string}`，每批扫描最多 1000 个对象，返回五分钟单次 `preview_token`、候选数量、大小、部分候选列表与 `next_cursor`；`POST /api/storage/cleanup` 接收 `{preview_token,confirm:true}`，返回 `deleted_count`、`skipped_count`、`failed_count`、`freed_bytes`。执行重查引用和元数据；底图、环形录像、连续录像归档、未知对象及仍引用对象受保护，连续录像由独立录像清理接口管理。`partial=true` 表示有界扫描或本批处理未覆盖全部数据，下一批以返回游标重新预览。BFF 固定代理 media 的 `/storage*` 路径并附服务端凭据，管理请求不跟随重定向。
- Redis 管理（沿用登录鉴权）：`GET /api/redis` 返回当前 DB 与项目键分布；`GET /api/redis/keys?cursor=0&limit=50&prefix=` 返回 `items` 和 `next_cursor`（`"0"` 结束）；`GET /api/redis/key?key=` 返回受限元数据和隐藏原值的预览。`POST /api/redis/cleanup/preview` 接收 `{scope:"cache",prefix?:string,cursor?:string}`，返回五分钟单次 `preview_token`、RFC3339 `expires_at`、最多 200 个缓存候选及 `next_cursor`（`"0"` 结束）。浏览游标可含页内偏移；清理续扫游标是绑定用户和前缀、五分钟有效的服务端令牌，保存未处理的 SCAN 页尾，避免删除前批后偏移漂移。两者都应原样回传，不应解析为数字或互相替代。`POST /api/redis/cleanup` 接收 `{preview_token,confirm:true}`，返回删除/跳过计数与键名。只清项目规则和近期检测缓存，执行原子比对内容/到期时间，`stream:*`、`lock:*`、事件流及其他应用键受保护。接口不提供任意 Redis 命令和整库清空。

## 4. 巡视、统一清理和日报

- 巡视计划使用 `GET/PUT /api/streams/{id}/patrol-plan`。手动启动通过 `POST /api/streams/{id}/patrol-runs`，应提供 `Idempotency-Key` 请求头。轮次详情用于查询点位、参考与当前照片、差异和归位状态；停止、候选视角确认用各自的子路由。[巡视设计](../features/patrol/smart-patrol-design.md)
- `POST /api/storage/retention/preview` 获取按小时的统一清理预览。通过 `POST /api/storage/retention/jobs` 提交预览 ID 和确认后，后台处理数据库、本地文件和已配置对象存储。继续任务沿用原截止时间。自动清理设置使用 `GET/POST /api/storage/retention/policy`。[统一清理手册](../operations/runbook.md#统一手动和自动清理)
- `GET /api/reports/daily?date=YYYY-MM-DD` 汇总所选日期。可选的最近事件包含摄像头、发生时间和快照引用，前端用这些信息定位录像。检测统计和告警统计受各自历史保留期影响。
