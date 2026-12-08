# Ding-Butler 开发设计与迭代记录（Go / Python 服务 + Web）

本文记录 Ding-Butler 的开发设计、阶段规划与迭代变更。早期方案中的选型和任务安排保留供开发参考；当前功能、环境要求与运行方式见 [README](../../README.md)、[架构设计](../architecture/overview.md) 和 [运行手册](../operations/runbook.md)。

Ding-Butler 的创意来源于开源项目 [JuneYaooo/caregiving-eye](https://github.com/JuneYaooo/caregiving-eye)。项目参考其家庭视觉看护思路，对部分功能和实现进行了重写；下文围绕 Ding-Butler 自身的架构、功能和迭代展开。

## 0. 目标与边界

**目标**：围绕家庭摄像头的本地看护需求，对部分功能和实现进行重写，构建由 Go / Python 服务与 Vue 前端组成的 Ding-Butler，提供摄像头管理、视觉分析、事件告警与录像回放，保持本地优先、单机可部署。

**进程划分**：

| 进程 | 技术 | 职责 | 状态 |
|---|---|---|---|
| `web` | Vue 3 + Vite + nginx | 直播、事件时间线、回放、标定、日报、设置 | 无状态 |
| `bff` | Go 1.22+ | 对外 API、鉴权、研判编排、通知、日报、媒体引用签名 | 无状态，状态外置 |
| `analyzer` | Python 3.11 + ONNX Runtime | 视觉/音频/姿态推理，按流分片 | 会话可重建 |
| `media` | Go 薄层 + go2rtc | 唯一拉流点、米家凭据、ONVIF 云台、分段录制、片段导出、签名 URL | 有设备连接状态，单例 |
| `redis` | Redis 7 | 事件流、租约、锁、缓存 | 有状态 |
| `sqlite` | SQLite（WAL） | 业务真相、索引、outbox | 有状态 |

**明确不做**：K8s、Kafka、NATS、MinIO、自研 WebRTC/HLS 栈、BFF 转发视频帧、按模态拆 Python 服务。

**部署形态**：单机 Docker Compose（Windows 用 WSL2 或进程 + NSSM）。

---

## 1. 总体架构

```text
                         ┌─────────────────────────────┐
  浏览器 ──HTTP/SSE──────▶│  web (nginx + Vue SPA)      │
     │                   └──────────────┬──────────────┘
     │  /api/* 反代                       │
     ▼                                   ▼
┌─────────────────┐   gRPC    ┌──────────────────┐
│  bff (Go)       │──────────▶│ analyzer (Python)│
│  控制面编排      │◀──Redis──▶│ 按流分片推理      │
└───────┬─────────┘  Stream   └────────▲─────────┘
        │ gRPC                          │ 内部 RTSP 订阅
        ▼                               │
┌─────────────────┐   go2rtc   ┌────────┴─────────┐
│ media (Go薄层)  │───────────▶│ 摄像头（局域网）  │
│ + go2rtc        │◀──ONVIF────└──────────────────┘
└───────┬─────────┘
        │ 分段录制 / 签名 URL
        ▼
  本地磁盘 segments/  +  SQLite 索引

浏览器直播：WebRTC 直连 media（BFF 只发短期 token）
浏览器回放：HLS/MP4 签名 URL 直连 media
```

**数据流原则**：

- 摄像头只被 `media` 拉一次；`analyzer` 订阅 `media` 的内部 RTSP。
- `analyzer` 只产出 `DetectionEvent`，写 Redis Stream。
- `bff` 消费 `DetectionEvent`，研判成 `BusinessEvent`，落库，写通知 outbox，SSE 推送前端。
- 视频帧/音频流永不经过 `bff`。

---

## 2. 技术栈

| 层 | 选型 |
|---|---|
| BFF | Go 1.22、chi/gin、sqlc + SQLite、redis-go、grpc-go、protobuf、zap、prometheus client |
| 媒体网关薄层 | Go 1.22、go2rtc 作为子进程或库、ffmpeg 分段、ONVIF 库、HMAC 签名 |
| 分析服务 | Python 3.11、ONNX Runtime、OpenCV、PyAV/ffmpeg 解码、grpcio、redis-py、numpy、pydantic |
| 前端 | Vue 3、Vite、TypeScript、Pinia、Vue Router、ECharts（热力图）、原生 WebRTC、SSE |
| 契约 | protobuf（内部 gRPC）、OpenAPI 3（BFF 对外）、JSON Schema（事件） |
| 基础设施 | Redis 7、SQLite WAL |
| 部署 | Docker Compose、nginx、健康检查 |

---

## 3. 代码仓库结构

```text
Ding-Butler/
├── api/
│   ├── proto/                     # 内部 gRPC 契约
│   │   ├── analyzer/v1/analyzer.proto
│   │   ├── media/v1/media.proto
│   │   └── common/v1/types.proto
│   ├── openapi/bff.yaml           # BFF 对外 OpenAPI
│   └── schema/
│       ├── detection_event.json   # JSON Schema
│       ├── business_event.json
│       └── media_ref.json
├── bff/
│   ├── cmd/bff/main.go
│   ├── internal/
│   │   ├── httpapi/               # 路由、handler、中间件
│   │   ├── auth/                  # 会话、token
│   │   ├── stream/                # 流管理、租约
│   │   ├── calibration/           # 标定版本
│   │   ├── rules/                 # 研判引擎（接口 + 实现）
│   │   ├── events/                # 消费 DetectionEvent、生成 BusinessEvent
│   │   ├── notify/                # outbox、渠道适配器
│   │   ├── report/                # 日报
│   │   ├── media/                 # 媒体引用签名、gRPC 客户端
│   │   ├── analyzerclient/        # gRPC 客户端
│   │   ├── store/                 # sqlc 生成 + 迁移
│   │   └── config/
│   ├── migrations/
│   └── sqlc.yaml
├── analyzer/
│   ├── pyproject.toml
│   ├── analyzer/
│   │   ├── server.py              # gRPC server
│   │   ├── session.py             # 流会话、解码、环形缓冲、跟踪
│   │   ├── models/
│   │   │   ├── person_pet.py
│   │   │   ├── pose.py
│   │   │   ├── fire_smoke.py
│   │   │   ├── audio.py
│   │   │   └── stgcn.py
│   │   ├── detectors/             # 各模态检测器封装
│   │   ├── publisher.py           # 写 Redis Stream
│   │   ├── config.py
│   │   └── health.py
│   └── tests/fixtures/            # 录制回放测试素材
├── media/
│   ├── cmd/media/main.go
│   ├── internal/
│   │   ├── go2rtc/                # 进程管理、配置生成
│   │   ├── miaccount/             # 米家换密钥、缓存
│   │   ├── onvif/                 # 云台控制
│   │   ├── recorder/              # ffmpeg 分段、索引
│   │   ├── clip/                  # 按 PTS 导出前后片段
│   │   ├── signer/                # HMAC 签名 URL
│   │   ├── grpcserver/
│   │   └── config/
│   └── go2rtc.yaml.tmpl
├── web/
│   ├── src/
│   │   ├── views/                 # Live, Events, Playback, Calibration, Report, Settings
│   │   ├── components/
│   │   ├── stores/
│   │   ├── api/
│   │   └── router/
│   ├── vite.config.ts
│   └── nginx.conf
├── deploy/
│   ├── docker-compose.yml
│   ├── .env.example
│   └── models/                    # 只读挂载
├── docs/
│   ├── architecture.md
│   ├── contracts.md
│   └── runbook.md
└── Makefile
```

---

## 4. 核心契约（必须先实现）

### 4.1 公共类型 `common/v1/types.proto`

```proto
syntax = "proto3";
package common.v1;

message BBox { float x = 1; float y = 2; float w = 3; float h = 4; } // 归一化 0-1

message Pts { int64 value = 1; string timebase = 2; } // 统一媒体时间戳

enum DetectionType {
  DETECTION_TYPE_UNSPECIFIED = 0;
  PERSON = 1;
  PET = 2;
  POSE = 3;
  FIRE = 4;
  SMOKE = 5;
  AUDIO_ALARM = 6;
  GLASS_BREAK = 7;
  CRY = 8;
  SCREAM = 9;
  PET_VOCAL = 10;
}

message DetectionEvent {
  string event_id = 1;             // uuid
  string session_id = 2;
  string stream_id = 3;
  DetectionType type = 4;
  float confidence = 5;
  BBox bbox = 6;
  string track_id = 7;
  Pts pts = 8;
  int64 wall_time_ms = 9;
  int32 calibration_version = 10;
  string model_version = 11;
  bytes payload_json = 12;         // 模型特定字段
  string snapshot_ref = 13;        // 可选，media 生成
}
```

### 4.2 分析服务 `analyzer/v1/analyzer.proto`

```proto
service AnalyzerService {
  rpc OpenSession(OpenSessionRequest) returns (SessionAck);
  rpc CloseSession(CloseSessionRequest) returns (Empty);
  rpc ResetSession(ResetSessionRequest) returns (Empty);
  rpc Heartbeat(HeartbeatRequest) returns (HeartbeatAck);
  rpc StreamDetections(StreamDetectionsRequest) returns (stream common.v1.DetectionEvent);
  rpc Health(Empty) returns (HealthAck);
}

message OpenSessionRequest {
  string session_id = 1;
  string stream_id = 2;
  string internal_rtsp_url = 3;
  int32 calibration_version = 4;
  int32 target_fps = 5;
  repeated string enabled_detectors = 6;   // person,pet,pose,fire,smoke,audio,stgcn
  bytes detector_config_json = 7;
}

message SessionAck {
  string session_id = 1;
  string analyzer_instance = 2;
  repeated string loaded_detectors = 3;
  string model_version = 4;
}
```

**说明**：`StreamDetections` 用服务端流，worker 主动推事件；同时 worker 也写 Redis Stream（双通道，gRPC 流用于低延迟前端预览，Redis 用于可靠消费）。若只选一个，选 Redis Stream 更简单，gRPC 流可后置。**本方案推荐：事件只走 Redis Stream，gRPC 只做控制面**，减少一致性复杂度。

### 4.3 媒体网关 `media/v1/media.proto`

```proto
service MediaService {
  rpc EnsureStream(EnsureStreamRequest) returns (StreamInfo);
  rpc PTZ(PTZRequest) returns (PTZAck);
  rpc GetSnapshot(GetSnapshotRequest) returns (SnapshotAck);
  rpc ExportClip(ExportClipRequest) returns (ClipAck);
  rpc QuerySegments(QuerySegmentsRequest) returns (SegmentList);
  rpc SignMediaURL(SignMediaURLRequest) returns (SignedURL);
  rpc Health(Empty) returns (HealthAck);
}

message PTZRequest { string stream_id = 1; string command = 2; /* up/down/left/right/home/preset */ int32 preset_id = 3; }
message ExportClipRequest { string stream_id = 1; int64 start_pts = 2; int64 end_pts = 3; int64 pre_ms = 4; int64 post_ms = 5; }
message ClipAck { string clip_id = 1; string path = 2; int64 ready_at_ms = 3; }
message SignMediaURLRequest { string path = 1; int64 ttl_seconds = 2; }
message SignedURL { string url = 1; int64 expires_at_ms = 2; }
```

### 4.4 对外 OpenAPI（BFF）关键端点

```text
GET    /api/health
POST   /api/auth/login
POST   /api/auth/logout

GET    /api/streams
POST   /api/streams
GET    /api/streams/{id}
POST   /api/streams/{id}/ptz
POST   /api/streams/{id}/mode          # 无人/在家/宠物
GET    /api/streams/{id}/live-token    # WebRTC 短期 token

GET    /api/streams/{id}/calibration
PUT    /api/streams/{id}/calibration   # 归一化多边形 + preset 版本

GET    /api/events?stream_id=&type=&from=&to=&cursor=
GET    /api/events/{id}
GET    /api/events/stream              # SSE

GET    /api/media/{ref}                # 302 到签名 URL
GET    /api/reports/daily?date=YYYY-MM-DD

GET    /api/settings/notifications
PUT    /api/settings/notifications
GET    /api/system/status
```

**事件 SSE 消息格式**（JSON）：

```json
{
  "type": "business_event",
  "id": "be_...",
  "event_type": "fall",
  "severity": "high",
  "stream_id": "cam1",
  "occurred_at": "2026-12-04T10:00:00Z",
  "snapshot_url": "/api/media/ref_...",
  "clip_url": "/api/media/ref_...",
  "summary": "客厅检测到跌倒"
}
```

---

## 5. 数据模型（SQLite）

```sql
-- 流
CREATE TABLE streams (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  mi_device_id TEXT,
  internal_rtsp_url TEXT NOT NULL,
  mode TEXT NOT NULL DEFAULT 'away',      -- away/home/pet
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

-- 标定（版本化）
CREATE TABLE calibrations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  preset_id INTEGER,
  resolution_w INTEGER NOT NULL,
  resolution_h INTEGER NOT NULL,
  polygons_json TEXT NOT NULL,            -- 区域/禁区/桌面等
  created_at INTEGER NOT NULL,
  UNIQUE(stream_id, version)
);

-- 检测事件（原始）
CREATE TABLE detection_events (
  event_id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  stream_id TEXT NOT NULL,
  type TEXT NOT NULL,
  confidence REAL NOT NULL,
  bbox_json TEXT,
  track_id TEXT,
  pts INTEGER NOT NULL,
  wall_time_ms INTEGER NOT NULL,
  calibration_version INTEGER NOT NULL,
  model_version TEXT,
  payload_json TEXT,
  created_at INTEGER NOT NULL
);
CREATE INDEX idx_det_stream_time ON detection_events(stream_id, wall_time_ms);

-- 业务事件（研判后）
CREATE TABLE business_events (
  id TEXT PRIMARY KEY,
  stream_id TEXT NOT NULL,
  event_type TEXT NOT NULL,               -- fall/intrusion/fire/cry/...
  severity TEXT NOT NULL,
  dedup_key TEXT NOT NULL,
  detection_event_ids_json TEXT NOT NULL,
  summary TEXT,
  status TEXT NOT NULL DEFAULT 'open',    -- open/notified/acked
  occurred_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_be_dedup ON business_events(dedup_key);

-- 媒体引用
CREATE TABLE media_refs (
  ref_id TEXT PRIMARY KEY,
  business_event_id TEXT,
  stream_id TEXT NOT NULL,
  kind TEXT NOT NULL,                     -- snapshot/clip
  path TEXT NOT NULL,
  start_pts INTEGER,
  end_pts INTEGER,
  expires_at INTEGER,
  created_at INTEGER NOT NULL
);

-- 分段索引
CREATE TABLE segments (
  segment_id TEXT PRIMARY KEY,
  stream_id TEXT NOT NULL,
  path TEXT NOT NULL,
  start_pts INTEGER NOT NULL,
  end_pts INTEGER NOT NULL,
  start_wall_ms INTEGER NOT NULL,
  end_wall_ms INTEGER NOT NULL,
  codec TEXT,
  created_at INTEGER NOT NULL
);
CREATE INDEX idx_seg_stream_time ON segments(stream_id, start_pts);

-- 通知 outbox
CREATE TABLE notification_outbox (
  id TEXT PRIMARY KEY,
  business_event_id TEXT NOT NULL,
  channel TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending', -- pending/sent/failed
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER,
  last_error TEXT,
  created_at INTEGER NOT NULL
);

-- 设置
CREATE TABLE settings (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

-- 模型版本
CREATE TABLE model_versions (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  path TEXT NOT NULL,
  loaded_by TEXT,
  created_at INTEGER NOT NULL
);
```

**Redis 键设计**：

```text
stream:lease:{stream_id}        -> worker_instance (TTL 30s, 心跳续)
stream:session:{stream_id}      -> session_id
rules:window:{rule}:{stream}    -> zset 时间窗
rules:cooldown:{rule}:{stream}  -> string TTL
lock:report:{date}              -> 单例锁
cache:stream_status:{stream_id} -> json
```

**Redis Streams**：

```text
detection.events     # analyzer -> bff，消费者组 bff
segment.ready        # media -> bff（可选）
```

---

## 6. 各服务详细设计

### 6.1 media（媒体网关薄层）

**职责**：
1. 管理 go2rtc 进程，按 `streams` 表生成配置，热重载。
2. 米家凭据：单例刷新流密钥，缓存，失败重试；不暴露给其他服务。
3. 对外提供内部 RTSP（给 analyzer）和 WebRTC/HLS（给浏览器）。
4. ONVIF 云台命令。
5. 持续分段录制（ffmpeg `-f segment -segment_time 5`），写 `segments` 表。
6. 按 PTS 区间导出片段（事件前后 25s），写 `media_refs`。
7. HMAC 签名 URL，TTL 可配。

**关键实现点**：
- go2rtc 作为子进程，`exec.Command` 管理，崩溃重启；配置从 DB 读，生成 `go2rtc.yaml`。
- 内部 RTSP 地址：`rtsp://media:8554/{stream_id}`，只在内网。
- 分段环形保留最近 `RECORD_RETAIN_MINUTES` 分钟，后台清理。
- `ExportClip`：查 `segments` 找到覆盖区间的段，用 ffmpeg `concat` + `-ss/-t` 精确裁剪，输出 MP4。
- 签名：`HMAC(secret, path + expires)`，BFF 调 `SignMediaURL` 拿 URL，前端直接访问 media。

**不做**：不转发视频帧给 BFF，不自己实现 WebRTC。

### 6.2 analyzer（分析服务）

**职责**：
- gRPC 控制面：`OpenSession/CloseSession/ResetSession/Heartbeat`。
- 每路流一个 `StreamSession`：解码、降帧、跟踪、环形缓冲（最近 N 秒，供快照/短片段，可选）。
- 检测器按 `enabled_detectors` 加载：person/pet、pose、fire/smoke、audio、stgcn。
- 事件写 Redis Stream `detection.events`，带 `calibration_version`。
- 上报 `model_version` 和健康。

**关键实现点**：
- 解码用 PyAV 或 ffmpeg 子进程读内部 RTSP，目标 5fps 分析。
- 跟踪用 ByteTrack/轻量 IoU 跟踪，`track_id` 稳定。
- 音频单独低采样率（16kHz）队列，不与视频混。
- 有界队列，满时丢旧帧。
- ST-GCN 未训练时自动降级为纯姿态规则，记录 `degraded=true`。
- `ResetSession`：清跟踪器、缓冲、重新打开解码器（云台转动后调用）。
- 心跳：每 10s 写 `stream:lease:{stream_id}`，TTL 30s。

**事件发布**：

```python
redis.xadd("detection.events", {"data": json.dumps(evt)}, maxlen=100000, approximate=True)
```

### 6.3 bff（Go BFF）

**分层**：

```text
httpapi (router, handler, middleware: auth, trace, ratelimit)
  → service (stream, calibration, events, report, notify, media)
    → store (sqlc) / redis / grpc clients
```

**核心模块**：

1. **流管理**：CRUD、模式切换、租约分配。启动时调 media `EnsureStream`，调 analyzer `OpenSession`；后台心跳检查，租约过期重新分配。
2. **标定**：版本递增，云台转动后标记 stale，事件按版本过滤。
3. **事件消费**：Redis Stream 消费者组，读 `detection.events`，按 `stream_id + calibration_version` 过滤，写 `detection_events`，进研判。
4. **研判引擎**（`rules.Engine` 接口）：
   - 输入：最近窗口检测事件 + 流模式 + 标定 + 设置。
   - 输出：`BusinessEvent`（可为空）。
   - 规则示例：跌倒（pose + 持续 N 秒 + ST-GCN 复核）、入侵（person + 无人模式 + 禁区）、火焰（fire/smoke + 置信度 + 持续帧）、哭声（cry + 婴儿模式）、久卧（pose 静止 + 时长）。
   - 去重：`dedup_key = hash(rule, stream, track_id, 时间桶)`，唯一索引防重。
   - 冷却：Redis `rules:cooldown:*`。
   - 状态：窗口用 Redis zset，BFF 无状态。
5. **通知**：outbox 表 + 后台 worker，渠道适配器（飞书/微信/QQ/Webhook），幂等键，失败退避。
6. **日报**：cron + Redis 锁，聚合当日 `business_events`，生成 markdown/JSON，存 `settings` 或文件。
7. **媒体引用**：调 media `SignMediaURL`，返回短期 URL；`/api/media/{ref}` 302。
8. **SSE**：事件落库后广播到内存 hub（单实例）或 Redis Pub/Sub（多实例）。

**启动顺序**：
1. 连 DB/Redis，跑迁移。
2. 连 media/analyzer gRPC，健康检查。
3. 启动 Redis Stream 消费者。
4. 启动租约巡检、outbox worker、日报 cron。
5. 起 HTTP。

**优雅关闭**：停止消费、关闭 gRPC、释放租约（或等 TTL）。

### 6.4 web（前端）

**页面**：

1. **Live**：WebRTC 播放器（向 BFF 拿 token，直连 media），PTZ 控制盘，模式切换，当前事件 toast（SSE）。
2. **Events**：时间线虚拟列表，筛选（流/类型/时间），点击展开快照 + 片段播放，跳转回放。
3. **Playback**：HLS 或按时间段拉片段，时间轴标记事件点。
4. **Calibration**：截帧画布，画多边形（区域/禁区/桌面），提交归一化坐标，显示版本和 stale 提示。
5. **Report**：日报日历，图表（ECharts 热力图/事件统计）。
6. **Settings**：通知渠道、保留时长、模型开关、系统状态页。

**实现要点**：
- SSE 用 `EventSource`，断线重连，按 `Last-Event-ID` 续。
- 直播 token 短期（60s），过期前刷新。
- 媒体 URL 用 BFF 的 `/api/media/{ref}`，不直接拼 media 地址。
- 标定画布用归一化坐标，与分辨率解耦。

---

## 7. 关键时序

### 7.1 启动与开流

```text
bff 启动 → 读 streams → media.EnsureStream(stream_id)
  → media 拉米家密钥、生成 go2rtc 配置、启动流
  → 返回 internal_rtsp_url
bff → analyzer.OpenSession(session_id, internal_rtsp_url, calibration_version, detectors)
  → analyzer 打开解码、加载模型、返回 ack
bff 记录 stream:session、启动心跳
```

### 7.2 事件到通知

```text
analyzer 检测 → 写 detection.events（Redis Stream）
bff 消费 → 按 calibration_version 过滤 → 写 detection_events
  → rules.Engine.Evaluate(window, mode, calibration)
  → 命中 → 写 business_events（dedup 唯一索引）
  → 调 media.ExportClip(前后25s) + GetSnapshot → 写 media_refs
  → 写 notification_outbox
  → SSE 广播
outbox worker → 发通知 → 更新状态
```

### 7.3 云台转动

```text
web → bff.POST /streams/{id}/ptz
bff → media.PTZ
media → ONVIF 执行 → 返回
bff → 递增 calibration stale 标记
  → analyzer.ResetSession（清跟踪/缓冲）
  → 写 Redis stream:calibration:stale:{id}
事件带旧 calibration_version → bff 过滤
web 显示“请重新标定”
```

### 7.4 直播

```text
web → bff.GET /streams/{id}/live-token
bff → 生成短期 token（含 stream_id, exp, HMAC）
web → WebRTC 直连 media（携带 token）
media 校验 token → 返回 SDP
```

---

## 8. 配置

`.env.example`：

```env
# 通用
TZ=Asia/Shanghai
LOG_LEVEL=info

# BFF
BFF_HTTP_ADDR=:8080
BFF_DB_PATH=/data/mibutler.db
BFF_REDIS_ADDR=redis:6379
BFF_MEDIA_GRPC=media:9091
BFF_ANALYZER_GRPC=analyzer:9092
BFF_MEDIA_SIGN_SECRET=change-me
BFF_LIVE_TOKEN_SECRET=change-me
BFF_SESSION_SECRET=change-me

# media
MEDIA_GRPC_ADDR=:9091
MEDIA_GO2RTC_BIN=/usr/local/bin/go2rtc
MEDIA_GO2RTC_API=:1984
MEDIA_INTERNAL_RTSP=:8554
MEDIA_WEBRTC_ADDR=:8555
MEDIA_RECORD_DIR=/data/segments
MEDIA_RECORD_SEGMENT_SEC=5
MEDIA_RECORD_RETAIN_MIN=120
MEDIA_SIGN_SECRET=change-me

# analyzer
ANALYZER_GRPC_ADDR=:9092
ANALYZER_REDIS_ADDR=redis:6379
ANALYZER_MODEL_DIR=/models
ANALYZER_TARGET_FPS=5
ANALYZER_INSTANCE_ID=analyzer-1

# web
WEB_API_BASE=/api
```

---

## 9. 可观测性

- **指标**（Prometheus）：
  - `stream_up{stream_id}`、`decode_fps`、`infer_latency_ms{detector}`、`queue_depth{service}`、`detection_events_total{type}`、`business_events_total{type}`、`notify_success_total{channel}`、`outbox_pending`。
- **日志**：JSON 结构化，字段 `trace_id, service, stream_id, session_id, event_id`。
- **健康**：每服务 `/healthz`，BFF 聚合 `system/status` 给前端。
- **追踪**：`trace_id` 从 BFF 生成，透传 gRPC metadata 和 Redis 消息字段。

---

## 10. 安全与隐私

- 默认只监听局域网；BFF 登录用 session cookie + CSRF。
- 媒体 URL 全部 HMAC 签名 + TTL；直播 token 短期。
- 米家凭据只存 media，加密存储（至少文件权限 600 + 环境变量密钥）。
- 外部通知默认只发文字和摘要，不发画面；可配置。
- 日志脱敏：不打印 RTSP 凭据、token。
- 数据保留策略：`segments` 环形清理，`detection_events` 可配保留天数。

---

## 11. 开发阶段与任务分解

### M0 脚手架与契约（1-2 天）

- 建仓库结构、Makefile、Docker Compose 骨架。
- 写 `common/v1/types.proto`、`analyzer.proto`、`media.proto`，生成 Go/Python 代码。
- 写 `bff.yaml` OpenAPI、三个 JSON Schema。
- 写 `docs/reference/contracts.md`。
- **验收**：`make proto` 成功；OpenAPI 通过 lint；Schema 校验示例事件通过。

### M1 media 媒体网关（3-5 天）

- go2rtc 进程管理与配置生成。
- 米家凭据刷新单例（可先用 mock，后续接原项目逻辑）。
- 内部 RTSP + WebRTC 输出。
- ONVIF PTZ。
- ffmpeg 分段录制 + `segments` 索引 + 清理。
- `ExportClip`、`GetSnapshot`、`SignMediaURL`。
- gRPC server + 健康。
- **验收**：给定 mock 摄像头（可用本地 RTSP 文件循环推流），能拉流、录段、导出 25s 片段、签名 URL 可访问、PTZ 调 mock ONVIF。

### M2 analyzer 分析服务（5-7 天）

- gRPC server + Session 管理 + 心跳。
- 解码、降帧、跟踪、有界队列。
- person/pet、pose、fire/smoke、audio 检测器封装（可先用轻量模型或 mock）。
- ST-GCN 可选加载 + 降级。
- 写 Redis Stream。
- 录制回放测试框架：fixtures 视频 → 断言事件。
- **验收**：对 fixture 视频产出稳定 `DetectionEvent`；worker 被杀后 BFF 能重建；ST-GCN 缺失时降级不崩。

### M3 BFF 核心（5-7 天）

- HTTP 骨架、鉴权、中间件、健康。
- sqlc + 迁移 + 所有表。
- 流 CRUD、启动编排、租约巡检。
- 标定版本化。
- Redis Stream 消费 + `detection_events` 落库。
- 媒体引用签名 + `/api/media/{ref}`。
- SSE。
- **验收**：端到端 mock 事件 → 落库 → SSE 推送；租约过期重建；标定 stale 过滤。

### M4 Web 前端（5-7 天）

- 脚手架、路由、API client、SSE client。
- Live（WebRTC + PTZ + 模式）。
- Events 时间线 + 快照/片段。
- Playback 基础。
- Calibration 画布。
- Settings + 系统状态。
- **验收**：能看直播、收事件、看回放、提交标定、切模式。

### M5 研判/通知/日报（3-5 天）

- `rules.Engine` 接口 + 首批规则（跌倒、入侵、火焰、哭声、久卧）。
- 去重 + 冷却（Redis）。
- outbox + 一个渠道（Webhook/飞书）。
- 日报 cron + 锁 + 页面。
- **验收**：构造事件序列命中规则；重复事件不重复通知；日报生成。

### M6 加固与测试（3-5 天）

- 背压、DLQ、重连、优雅关闭。
- 混沌测试：杀 worker、断 Redis、断摄像头。
- 指标 + 日志 + 健康页。
- 安全：签名、token、日志脱敏。
- `docs/operations/runbook.md`。
- **验收**：故障场景可恢复；指标可见；runbook 可执行。

---

## 12. 验收标准（整体）

1. `docker compose up` 一键起四服务 + Redis，健康页全绿。
2. 接入一路 RTSP（真摄像头或 mock），直播可看，分析事件可出。
3. 事件带快照和前后 25s 片段，前端可播放。
4. 云台转动后提示重新标定，旧版本事件被过滤。
5. 杀 analyzer，BFF 在 30s 内重建 session，事件恢复。
6. 重复事件不重复通知；通知失败可重试。
7. 日报可生成并在前端展示。
8. 媒体 URL 未签名/过期不可访问。
9. 所有服务有 `/healthz` 和核心指标。
10. 录制回放测试通过，覆盖率覆盖主要检测器。

---

## 13. 给大模型的开发约束（直接复制）

```text
你在实现 Ding-Butler 项目。严格遵守：

1. 先读 api/ 下所有契约和 docs/contracts.md，任何实现不得偏离契约；需要改契约先改 proto/openapi 并说明。
2. 四个进程边界不可混：
   - bff 不做视频帧中转、不做解码、不做推理、不持有长时视频缓冲。
   - analyzer 只保留可重建会话状态，业务真相写 DB。
   - media 是唯一拉流点，analyzer 只订阅 media 内部 RTSP。
   - web 不直连摄像头，直播走 media WebRTC，API 走 BFF。
3. 事件流：analyzer -> Redis Stream detection.events -> bff 消费 -> 研判 -> business_events -> outbox -> 通知。事件必须带 calibration_version，BFF 过滤旧版本。
4. 所有定时任务（日报、清理、租约巡检）必须用 Redis 锁或 DB 锁保证单例。
5. 所有外部媒体 URL 必须 HMAC 签名 + TTL；直播 token 短期。
6. 有界队列，满时丢旧保新；gRPC 和 HTTP 都要有超时和重试上限。
7. 每完成一个里程碑，输出：变更文件清单、如何运行、如何测试、验收结果。
8. 不引入 K8s/Kafka/NATS/MinIO；不自己实现 WebRTC/HLS；不按模态拆 Python 服务。
9. 测试优先：analyzer 用 fixtures 回放断言；bff 用 httptest + 内存 Redis/SQLite；media 用 mock ONVIF + 本地 RTSP 文件。
10. 代码风格：Go 用 gofmt + golangci-lint；Python 用 ruff + mypy（可选）；前端用 eslint + prettier。
```

---

## 14. 建议的投喂顺序

给大模型开发时，不要一次丢全部。建议：

1. **第一次**：本文档 + `api/` 契约 + `docs/reference/contracts.md`，让它先产出 M0 脚手架和契约代码。
2. **第二次**：M1 media，附 mock 摄像头方案和原项目 go2rtc/米家逻辑片段。
3. **第三次**：M2 analyzer，附模型清单和 fixtures 说明。
4. **第四次**：M3 BFF，附表结构和 OpenAPI。
5. **第五次**：M4 web，附页面原型和 SSE 格式。
6. **第六次**：M5/M6，附规则清单和故障场景。

每次要求输出“变更清单 + 运行方式 + 测试结果”，便于你验收和回滚。


---

## 15. 迭代变更记录（2026-12-04）

### 15.1 停止/恢复智能分析
- 新增 BFF 接口 `POST /api/streams/{id}/analysis`，body `{"enabled": bool}`。
- 停止分析：关闭 analyzer 会话（不再拉流/推理），删除 Redis `stream:session:*` / `stream:lease:*`，写 `stream:analysis:off:*` 标记；租约巡逻跳过已停止分析的流，不会误重建。
- 恢复分析：重新 OpenSession 并清除标记。直播（media/go2rtc）不受影响。
- `GET /api/streams` 每项新增 `analysis_active`；前端「实时看护」页新增智能分析开关卡。

### 15.2 宠物识别画框
- analyzer 的 PET 事件本就携带归一化 bbox（`bbox: {x,y,w,h}`，0-1），经 Redis → BFF 落库。
- 新增 BFF 接口 `GET /api/streams/{id}/detections?type=&window_ms=&limit=` 返回最近检测事件及 bbox。
- 前端「实时看护」页每秒轮询，把最近 5s 的 PET/PERSON 检测框叠加绘制在直播画面上（宠物=琥珀色，人员=天蓝）。

### 15.3 已保存区域查看页
- 新增 BFF 接口 `GET /api/calibrations`（各流最新标定）与 `GET /api/streams/{id}/calibrations`（单流历史版本）。
- 新增前端页面 `/regions`（🗺️ 已保存区域）：只读展示每路摄像头的标定多边形（叠加在快照底图上）、区域类型计数、标定版本与历史版本切换。

### 15.4 回放问题修复与存储评估
- **问题根因**：开发机未安装 ffmpeg，recorder 对所有流退化为"合成 JPEG 分段"（codec=mjpeg-mock），真实画面从未落盘，回放只有静态合成图。
- **修复**：media 新增无 ffmpeg 时的 go2rtc 内置 MP4 录制路径（`GET /api/stream.mp4?src=&duration=`），真实流按 5s 分段写入 MP4 并索引（codec=h264）；`ExportClip` 无 ffmpeg 时直接拷贝覆盖分段；快照/片段目录与录制目录不同根时自动创建父目录（加固）。前端回放页新增：默认 24h 时间窗、mjpeg-mock 帧图片"顺序播放"、编码不支持提示、ffmpeg 缺失提示横幅。
- **rustfs 评估结论**：**不引入**。rustfs 是 S3 兼容的分布式对象存储（Rust 实现，面向多节点/数据湖/纠删码场景），本项目为单机本地部署（SQLite 索引 + 本地磁盘 + 环形保留），引入它徒增一个外部服务与运维面，收益为负。更合适的路径是保持本地磁盘 + SQLite 分段索引，并让录制真正产出视频（安装 ffmpeg，或使用本次新增的 go2rtc MP4 录制）。

### 15.5 移除端到端演练触发
- 前端「实时看护」页的"端到端演练触发"卡片（模拟跌倒/入侵/火情/哭声）已删除，`simulateEvent` 客户端方法一并移除。
- BFF 的 `POST /api/events/simulate` 调试端点保留（供 `scripts/e2e_smoke.py` 等自动化测试使用），如不需要可后续删除。

---

## 16. 迭代变更记录 2（2026-12-04，第二轮）

### 16.1 标定底图存档 + 标定页实时预览
- 提交标定（`PUT /api/streams/{id}/calibration`）时自动从 media 抓一张快照作为该版本底图，落 `media_refs(kind=calibration)`，calibrations 表新增 `snapshot_ref` 列（旧库自动幂等 ALTER 迁移）。
- 所有标定查询（`GET calibration`、`GET /calibrations`、`GET /streams/{id}/calibrations`）新增 `snapshot_url`；区域标定页与"已保存区域"展示均优先使用保存的底图，缺失时才实时抓拍兜底。
- 区域标定页新增「🖥 实时预览」：把已画多边形/草稿叠加在实时 MJPEG 视频流上（30s 刷新一次 token），绘制以实时画面为准。

### 16.2 媒体文件存储支持 S3（配置即用，否则本地）
- 新增 `media/internal/storage`：`LocalStorage`（本地文件夹 + HMAC /files/ URL）与 `S3Storage`（minio-go，预签名 GET URL）。
- 环境变量控制（见 deploy/.env.example）：`MEDIA_STORAGE=local|s3`（留空自动判定：`MEDIA_S3_BUCKET` 非空即 s3）、`MEDIA_S3_ENDPOINT/BUCKET/REGION/ACCESS_KEY/SECRET_KEY/PREFIX/SECURE`。
- 快照与片段：S3 模式上传对象并返回预签名 URL（BFF 识别 `X-Amz-*` 直接 302 不重写 host）；未配置 S3 时保持本地文件夹 + 原签名 URL。录像分段始终本地（量大且走分段索引）。
- 依赖新增 `github.com/minio/minio-go/v7 v7.0.98`（保 Go 1.24 基线）。

### 16.3 事件时间线清空（二次确认）
- 新增 `POST /api/events/clear`：清空 business_events / detection_events / media_refs / notification_outbox / false_positive_feedback，返回各表删除数。
- 事件时间线页新增「🗑 清空全部事件」：第一次点击进入确认态（按钮变"再次点击确认清空"，5s 自动复位），第二次点击真正清空并重载。

### 16.4 切流黑屏"画面连接中"修复
- 根因：反复切换摄像头时 video/img 元素复用旧的 multipart MJPEG / 直播 MP4 长连接，浏览器与服务端连接堆积导致新连接卡死。
- 修复（LiveView）：video/img 按 key 强制重建以中断旧连接；img 增加 onerror 自动重试（≤3 次）；8s watchdog 在画面未就绪时自动重建 mjpeg 元素重试（≤3 轮）。

### 16.5 已保存区域合并进标定页
- 删除独立 `/regions` 页面、路由与左侧导航入口（web/src/views/RegionsView.vue 已删）。
- 区域标定页底部新增「已保存的区域（全部流）」折叠区块：每流展示保存的底图 + 多边形 + 区域计数 + 版本/时间，保存标定后自动刷新。

### 16.6 说明
- 15.3 节关于独立 `/regions` 页的描述已被 16.5 取代。

### 16.7 切流黑屏（第二轮补充）：MJPEG 长连接泄漏根治
- 实测定位：反复切换摄像头时，浏览器（Firefox/Chrome）对 multipart/x-mixed-replace MJPEG `<img>` 的连接**不会随元素销毁而中断**，每次切换都残留一条长连接（现场实测 Firefox 堆积 24+ 条到 media:8091 的 ESTABLISHED 连接）；每条连接每 200ms 向 analyzer 拉快照，最终打满 analyzer CPU，新画面卡在"画面连接中"。
- 根治方案：**直播兜底从长连接 MJPEG 改为短连接单帧轮询**。
  - media 新增 `GET /live/frame?stream_id=&token=`：一次请求返回一帧 JPEG（analyzer 快照或合成帧），连接即取即断。
  - BFF `GET /streams/{id}/live-token` 响应新增 `frame_url`。
  - LiveView / CalibrationView 实时预览改为每 ~0.9s 轮询一帧（`&_t=` 防缓存），失败下一轮自动重试，**不再有长连接可泄漏**。
- 验证：无头 Chrome 连续快速切换 12 次，全程 `loading=null`、每帧正常（864×480 / 2304×1296），连接数不再堆积；`/live/frame` 延迟 ~1ms。
- 16.4 节的 watchdog/key 方案已由本方案取代（仍保留 video 元素 key 重建）。

### 16.8 实时看护"播放一会冻结"根因与修复
- **现象**：实时看护播放一段时间后画面冻结（不再更新）。
- **根因（实测）**：小米摄像头 H265 经 go2rtc remux 后，OpenCV 4.10 软解码不稳定（日志大量 `Could not find ref with POC` / `cap_images.cpp: Assertion failed`）。解码器周期性卡在 `cap.read()` 上（一次实测连续 28 秒不出一帧），`latest_jpeg` 不再更新 → `/live/frame` 一直返回同一帧 → 前端画面冻结。go2rtc 自身崩溃（曾 exit status 2）也会造成断流冻结。
- **修复（analyzer/analyzer/session.py，三层）**：
  1. **解码看门狗线程**：每 3s 检查 `_last_frame_ts`，超过 10s 无新帧（且已出过首帧）→ 强制 `cap.release()` + 触发重建。
  2. **READ/OPEN 超时**：打开 VideoCapture 时设置 `CAP_PROP_OPEN_TIMEOUT_MSEC/READ_TIMEOUT_MSEC=8000`，后端支持时 read() 超时返回 False 走重建，不再无限阻塞。
  3. **decode 循环 try/except 包裹**：任何解码异常不会杀死线程，自动释放重建。
- **修复（前端 LiveView）**：video 播放进度停滞检测（2s 检查，6s 无推进自动重拉 token 重载 mp4），覆盖 Safari 播放 mp4 时 go2rtc 断流的场景；frame 轮询路径因 analyzer 自愈而不再冻结。
- **验证**：analyzer 重启后两路 H265 摄像头（864×480 / 2304×1296）稳定 4.2~4.5fps；`/live/frame` 60 秒逐秒采样全部变化、最大连续相同窗口 1 秒（修复前出现过 28 秒冻结）；事件流、检测画框接口正常。

---

## 17. 迭代变更记录 3（2026-12-04，第三轮）

### 17.1 告警图片标注宠物/人员位置
- `GET /api/events` 与 `GET /api/events/{id}` 的业务事件新增 `bbox`（归一化 x/y/w/h）与 `bbox_type`（PET/PERSON），取该事件关联的第一个检测事件的 bbox（store.attachDetectionBBox）。
- 前端事件时间线：快照缩略图与放大弹窗都在图片上叠加检测框（宠物琥珀色/人员天蓝，带类型标签）。

### 17.2 录像回放改进（"只有 2 秒"根因）
- 根因：分段为 go2rtc 生成的 5 秒 MP4，从最近关键帧开始，小米摄像头 GOP 约 2 秒，单个分段的有效可播画面仅约 2 秒。
- 修复：
  - 事件片段（ExportClip）无 ffmpeg 时直接用 go2rtc 生成 `pre+post`（默认前后 25s = 50s）长片段，实测产物约 410KB/50s。
  - 回放页：mp4 分段自动连播（video @ended 顺序切段）+「▶ 连续播放」开关 + 事件跳转自动连播；增加分段时长说明。

### 17.3 分析帧率可配置
- settings 新增 `analysis_fps`（1-15，默认 5）；bff `openAnalyzerSession` 读取传入 analyzer（原硬编码 5）。
- 前端设置页新增"分析帧率"输入框；保存后自动重载会话生效。
- 实测：设为 3 后 decode_fps 从 4.3 → 2.8；设为 5 恢复 4.3。说明：双路 H265 解码+推理已吃满 CPU，降低帧率可明显减负。

### 17.4 云台移动后花屏修复
- 根因：PTZ 后 H265 流未从新关键帧开始，解码器拿到错乱帧花屏。
- 修复：media 的 PTZ 成功后异步 `go2rtc.ReloadStream`（PUT /api/streams 重拉该路源，拿新关键帧）+ bff 原有 analyzer ResetSession（重建解码器）。
- 实测：PTZ 后 go2rtc producer 重建（id 5734→5920、新连接）、analyzer 会话重置，画面从干净关键帧恢复。

### 17.5 分段"只有 2 秒"根因与修复（ffmpeg H.264 转码）
- **根因**：摄像头为 H.265，go2rtc 生成的 5 秒 MP4 分段是 H.265 + fragmented MP4：
  - Chrome 不支持 H.265 → 直接 `MEDIA_ERR_SRC_NOT_SUPPORTED`（黑屏/无法回放）；
  - Safari 可播但 fMP4 时长元数据不全 → 播放条显示约 2 秒。
- **修复**：引入静态 ffmpeg（macOS arm64，已安装到 `bin/ffmpeg`，支持 VideoToolbox 硬件编码）：
  - `MEDIA_FFMPEG_BIN` 指定路径（已写入 .env 与 deploy/.env.example）；
  - recorder 检测 ffmpeg 并探测 `h264_videotoolbox`（有则用硬件编码，否则 libx264）；
  - 分段录制从 `-c copy`（H.265 直封装）改为 **H.265→H.264 转码**（`-c:v h264_videotoolbox -b:v 3M` + AAC 音频）；
  - ExportClip concat 对 H.264 分段 `-c copy` 直接可用。
- **验证（真实摄像头）**：新分段 `Duration: 00:00:05.16, H264 864x480 3027kb/s`，Chrome 完整播放 5.16s（ended、无错误）。

### 17.6 服务监听确认
- 全部服务监听 `0.0.0.0`（局域网可达）：bff `*:8080`、media `*:8091/*:9091`、analyzer `*:8092/*:9092`、go2rtc `*:1984/*:8554/*:8555`。
- 唯一例外：xiaomi-onvif 桥接 `localhost:8891`（内部接口，设计上只本机使用）。

### 17.7 make dev 局域网模式
- `scripts/dev_up.py` 增加 LAN mode：强制 BFF/MEDIA/ANALYZER 的 HTTP 与 gRPC 监听地址为 `0.0.0.0`（端口取自 .env/默认值），确保局域网设备可直接访问 `http://<局域网IP>:8080`。
- 改进局域网 IP 探测：优先 `192.168./10./172.` 网段（en0/en1），避免 VPN 接口误报。
- 已实测：`make dev` 后全部服务监听 `0.0.0.0`，局域网访问页面与 API 均 200。

### 17.8 宠物检测灵敏度与帧率说明
- **帧率含义**：telemetry 的 decode_fps 是每路摄像头每秒送分析服务的帧数（target_fps 默认 5，实测 4.0-4.4，受 H265 解码与 CPU 限制）；"已处理帧"是累计推理计数。可经设置页 analysis_fps（1-15）调整；双路 H265 解码+推理已占 CPU 较高，调低可减负。
- **宠物检测**：实测 PET 事件持续产生、cat_zone 告警正常；猫小/暗/快速移动时 yolov8n 置信度仅 0.4-0.6。
  - analyzer：PET(猫/狗) 检测阈值 0.35 → 0.30（提高检出，PERSON 仍 0.35）；无猫画面实测不引入误检。
  - rules：cat_zone 告警要求 PET 置信度 ≥0.4（防低置信度误报；画框仍显示所有 PET）。

### 17.9 对象存储按用途与小时归档
- 新图片、视频及本地副本按北京时间 `YYYY/MM/DD/HH/{stream_id}/` 归档，分类为 `basemaps`（标定底图）、`images/snapshots`（普通快照）、`images/events`（事件证据）、`videos/clips`（视频片段）、`images/clip-previews`（JPEG 片段预览）。配置的 `MEDIA_S3_PREFIX` 仍加在所有对象路径前。
- `GetSnapshotRequest` 兼容新增 `purpose` 枚举，由 BFF 显式区分标定与事件，默认值仍为普通快照；文件名增加唯一标识，防止并发覆盖。
- 复查补齐标定页“刷新底图”和已保存区域缺图补拍的用途传递：HTTP 快照接口支持 `purpose=calibration`，相关底图统一进入 `basemaps`；非法用途返回 400，普通抓拍保持默认分类。
- 修复 go2rtc 长片段导出漏上传对象存储；ffmpeg 拼接清单移至独立的本地 `tmp/clip-concat` 小时目录，分段引用使用绝对路径并转义单引号，使用后删除。
- 历史媒体路径继续原样签名访问，无需数据库结构变更；部署需同时更新 BFF 与 media。完整目录规则见 `docs/operations/runbook.md`。
