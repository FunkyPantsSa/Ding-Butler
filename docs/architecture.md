# Ding-Butler 系统架构设计（Architecture）

Ding-Butler 是面向家庭摄像头的本地看护系统，提供摄像头接入、实时预览、视觉分析、事件告警与录像回放。

## 1. 服务划分与边界

**Ding-Butler** 由 4 个独立服务进程 + 2 个基础设施组件组成：

| 服务 | 目录 | 语言/框架 | 核心职责 |
|---|---|---|---|
| `web` | `web/` | Vue 3 + Vite + TypeScript + ECharts + nginx | 实时画面、事件时间线、回放、归一化多边形标定、日报热力图、系统设置 |
| `bff` | `bff/` | Go 1.26 工作区 + chi + go-redis + database/sql | 对外 HTTP/SSE API、鉴权、流生命周期编排、规则研判引擎、Outbox 通知、日报聚合、媒体引用跳转、数据库管理 |
| `analyzer` | `analyzer/` | Python + gRPC + ONNX Runtime + OpenCV | 订阅内部 RTSP（或 mock 流）、降帧、IoU 跟踪、多模态检测（人/宠/姿态/ST-GCN/烟火/声音）并写入 Redis Stream |
| `media` | `media/` | Go 1.26 工作区 + gRPC + go2rtc + ffmpeg + ONVIF | 唯一摄像头拉流点、米家凭据管理、ONVIF 云台控制、分段录制、前后 25s 片段导出、HMAC 签名 URL |
| `redis` | — | Redis 7（本地未安装时 BFF 内置 `miniredis` RESP 占位） | 事件流 `detection.events`、租约 `stream:lease:*`、冷却/时间窗、分布式锁 |
| 数据库 | `bff/migrations/` | SQLite WAL（默认，modernc）或 PostgreSQL（lib/pq），均无 CGO | 业务真相表、事件索引、标定版本、Outbox 与录像分段索引；BFF/media 使用同一数据库 |

## 2. 数据流与故障隔离原则

1. **摄像头单点拉流**：摄像头仅由 `media` 拉取，经 `go2rtc` 转出内部 RTSP 供 `analyzer` 消费；视频帧与音频流永不经过 `bff`。
2. **事件可靠管道**：`analyzer` 仅负责感知并写入 `detection.events`；`bff` 通过消费者组 `bff` 读取，过滤旧版本标定事件后进入 `rules.Engine` 研判，将 `business_events`、`notification_outbox` 与 `event_clip_jobs` 在同一事务内保存。快照和告警先推送，后台归档任务等待事件后 25 秒录像闭片，再从环形录像导出视频并用 SSE 更新同一事件。归档任务持久化、限次重试，可在进程重启后继续，不阻塞检测消费和通知。
3. **云台与标定联动**：执行 ONVIF PTZ 后，`bff` 置位 `stream:calibration:stale:{id}` 并调用 `analyzer.ResetSession` 清空旧轨迹和缓冲，前端展示“请重新标定”提示。
4. **中间件占位与无缝切换**：
   - 本地未安装 Redis 时，设置 `BFF_EMBEDDED_REDIS=true`，`bff` 自动启动兼容 RESP2 协议的嵌入式内存服务；后续接入真实 Redis 7 时设置 `BFF_EMBEDDED_REDIS=false`，并同步修改 BFF 与 analyzer 的 Redis 地址、密码和 DB。
   - 本地无物理摄像头/`go2rtc`/`ffmpeg` 时，`media` 和 `analyzer` 启用 `MOCK_FALLBACK=true`，生成带时间戳与动态目标的合成帧、JPEG 快照及检测心跳事件，前后端全链路可直接预览与测试。

## 3. 录像与事件视频

连续录像按短分段写入本地环形目录，数据库保存实际起止时间，按 `MEDIA_RECORD_RETAIN_MIN` 回收。短分段用于及时提供回放和保护正在写入的录像；前端按时间顺序连续播放，用统一时间轴和事件标记定位，播放器在段内按秒跳转。

事件视频是独立归档：以事件的 Unix 毫秒时间定位前后各 25 秒，等待后续录像完成后用 ffmpeg 合并成一个 MP4，存入 `videos/clips/YYYY/MM/DD/HH/{stream_id}/`，可上传对象存储。摄像头刚启动时只能保留已有的前置画面；断流或合并失败会明确失败，保留快照和可用的环形录像。无 ffmpeg 时不能把多个 MP4 直接拼接，也不能用事件后新录的视频冒充历史画面。
