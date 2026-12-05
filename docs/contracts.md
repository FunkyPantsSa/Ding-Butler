# Ding-Butler 契约说明（Contracts）

本文档定义 **Ding-Butler** 的内部服务通信与对外 HTTP / SSE 接口契约，覆盖分析、媒体、事件消息与浏览器访问。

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

---

## 3. 对外 HTTP / SSE 契约（`api/openapi/bff.yaml`）

- 鉴权：登录后使用 Cookie `mb_session`。管理员口令哈希保存在数据库；首次口令为 `123456`，首次登录必须修改。运行 `python3 scripts/init_env.py` 生成随机签名密钥；`BFF_AUTH_OPTIONAL=false` 启用登录，可信环境内的本地演示可显式开启免登录。
- 实时推送：`GET /api/events/stream`（`text/event-stream`），支持 `Last-Event-ID` 断线续传；消息格式见 `api/schema/business_event.json`。
- 媒体访问：`GET /api/media/{ref}` 返回 `302 Found` 跳转至带 HMAC 签名的 `media` HTTP URL（未签名或过期请求被 `media` 返回 `403`）。
- 回放：`GET /api/streams/{id}/segments?from=&to=` 的时间单位为 Unix 毫秒；非法时间或起点晚于终点返回 400。每段包含 `segment_id`、`stream_id`、`start_wall_ms`、`end_wall_ms`、`codec`、`mime_type` 与 `media_url`，前端按时间排序播放并在段内定位。`mime_type=image/jpeg` 表示图片预览，不应当作视频。
- 回放识别框：`GET /api/streams/{id}/detections?from=&to=&limit=10000` 按流和包含端点的 Unix 毫秒范围查询历史检测；`from`、`to` 必须同时提供且 `from <= to`，可用 `type` 过滤。结果按 `wall_time_ms`、`event_id` 升序，每条包含 `session_id`、`track_id`、归一化 `bbox` 与 `confidence`，并应用当前全局置信度门槛。每页默认及最多 10000 条；`has_more=true` 时以返回的 `next_cursor` 请求下一页，其他查询条件保持一致。未提供 `from/to` 时保留原有实时窗口查询。
- 事件的 `clip_status` 为 `pending`（等待或正在生成）、`ready`（已就绪）、`failed`（重试后失败）；有媒体时提供 `clip_mime_type`。事件视频异步就绪时，以相同事件 ID 推送更新；前端合并已有事件，不重复弹出告警。独立视频不依赖环形录像长期保留。
- 已验证时间范围的事件视频，在事件列表、详情和 SSE 更新中提供可选 `clip_start_wall_ms`、`clip_end_wall_ms`（Unix 毫秒），分别表示导出视频首帧和区间终点的实际时间。回放识别框以首帧时间加视频播放进度定位。旧事件视频或无法验证时间范围的片段省略这两个字段，不能用 `occurred_at - 25000` 推断首帧时间。
- 数据库管理（沿用登录鉴权）：`GET /api/database` 返回后端类型、大小、表用途及行数/时间范围；`GET /api/database/tables/{table}?page=1&page_size=25` 返回白名单表的脱敏分页数据。`POST /api/database/cleanup/preview` 接收 `{scope:"detections"|"history",retain_days:1..3650}`，返回 `before_ms` 与逐表计数；`POST /api/database/cleanup` 必须携带相同范围、天数、预览的 `before_ms` 及 `confirm:true`。边界为严格小于，预览在当前 BFF 进程 15 分钟内有效且单次使用；执行返回实际 `deleted` 数量。history 只清已处理且无待处理通知/剪辑的旧告警和关联历史，配置表和录像索引受保护，实体媒体不删除。
- 对象存储管理（沿用登录鉴权）：`GET /api/storage` 返回当前 local/S3 配置范围的对象统计，`GET /api/storage/objects?cursor=&limit=50` 返回 `objects`、`next_cursor`（空字符串结束）和 `partial`。只暴露对象元数据，不暴露密钥或签名链接。`POST /api/storage/cleanup/preview` 接收 `{retain_days:1..3650,cursor?:string}`，每批扫描最多 1000 个对象，返回五分钟单次 `preview_token`、候选数量、大小、部分候选列表与 `next_cursor`；`POST /api/storage/cleanup` 接收 `{preview_token,confirm:true}`，返回 `deleted_count`、`skipped_count`、`failed_count`、`freed_bytes`。执行重查引用和元数据；底图、环形录像、未知对象及仍引用对象受保护。`partial=true` 表示有界扫描或本批处理未覆盖全部数据，下一批以返回游标重新预览。BFF 固定代理 media 的 `/storage*` 路径并附服务端凭据，管理请求不跟随重定向。
- Redis 管理（沿用登录鉴权）：`GET /api/redis` 返回当前 DB 与项目键分布；`GET /api/redis/keys?cursor=0&limit=50&prefix=` 返回 `items` 和 `next_cursor`（`"0"` 结束）；`GET /api/redis/key?key=` 返回受限元数据和隐藏原值的预览。`POST /api/redis/cleanup/preview` 接收 `{scope:"cache",prefix?:string,cursor?:string}`，返回五分钟单次 `preview_token`、RFC3339 `expires_at`、最多 200 个缓存候选及 `next_cursor`（`"0"` 结束）。浏览游标可含页内偏移；清理续扫游标是绑定用户和前缀、五分钟有效的服务端令牌，保存未处理的 SCAN 页尾，避免删除前批后偏移漂移。两者都应原样回传，不应解析为数字或互相替代。`POST /api/redis/cleanup` 接收 `{preview_token,confirm:true}`，返回删除/跳过计数与键名。只清项目规则和近期检测缓存，执行原子比对内容/到期时间，`stream:*`、`lock:*`、事件流及其他应用键受保护。接口不提供任意 Redis 命令和整库清空。
