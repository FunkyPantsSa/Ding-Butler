# Ding-Butler 系统架构设计（Architecture）

Ding-Butler 是面向家庭摄像头的本地看护系统，提供摄像头接入、实时预览、视觉分析、事件告警与录像回放。

## 1. 服务划分与边界

**Ding-Butler** 由 4 个独立服务进程 + 2 个基础设施组件组成：

| 服务 | 目录 | 语言/框架 | 核心职责 |
|---|---|---|---|
| `web` | `web/` | Vue 3 + Vite + TypeScript + ECharts + nginx | 实时画面、事件时间线、回放、归一化多边形标定、日报与活动热力图、系统设置 |
| `bff` | `bff/` | Go 1.26 工作区 + chi + go-redis + database/sql | 对外 HTTP/SSE API、鉴权、流生命周期编排、规则研判引擎、Outbox 通知、日报聚合、媒体引用跳转、数据库管理 |
| `analyzer` | `analyzer/` | Python + gRPC + ONNX Runtime + OpenCV | 订阅内部 RTSP（或 mock 流）、降帧、IoU 跟踪、多模态检测（人/宠/姿态/ST-GCN/烟火/声音）并写入 Redis Stream |
| `media` | `media/` | Go 1.26 工作区 + gRPC + go2rtc + ffmpeg + ONVIF | 唯一摄像头拉流点、米家凭据管理、ONVIF 云台控制、分段录制、按时段导出、HMAC 签名 URL |
| `redis` | — | Redis 7（本地未安装时 BFF 内置 `miniredis` RESP 占位） | 事件流 `detection.events`、租约 `stream:lease:*`、冷却/时间窗、分布式锁 |
| 数据库 | `bff/migrations/` | SQLite WAL（默认，modernc）或 PostgreSQL（lib/pq），均无 CGO | 业务真相表、事件索引、标定版本、Outbox 与录像分段索引；BFF/media 使用同一数据库 |

## 2. 数据流与故障隔离原则

1. **摄像头接入**。media 通过 go2rtc 维护摄像头源，Analyzer 消费内部 RTSP。浏览器可以直接访问签名媒体，也可以经 BFF 转发图片、录制文件、HTTP 直播。WebRTC 使用 media 的信令与数据链路。
2. **检测与告警**。Analyzer 向 Redis 的 `detection.events` 发布检测。BFF 消费消息，检查全局置信度和标定版本后进行规则研判。自定义规则先将状态和命中事务提交到数据库，再物化为业务告警和通知队列。SSE 负责控制台更新，Outbox 独立重试外部投递。
3. **云台与标定联动**：执行 ONVIF PTZ 后，`bff` 置位 `stream:calibration:stale:{id}` 并调用 `analyzer.ResetSession` 清空旧轨迹和缓冲，前端展示“请重新标定”提示。
4. **中间件占位与无缝切换**：
   - 本地未安装 Redis 时，设置 `BFF_EMBEDDED_REDIS=true`，`bff` 自动启动兼容 RESP2 协议的嵌入式内存服务；后续接入真实 Redis 7 时设置 `BFF_EMBEDDED_REDIS=false`，并同步修改 BFF 与 analyzer 的 Redis 地址、密码和 DB。
   - 本地无物理摄像头/`go2rtc`/`ffmpeg` 时，`media` 和 `analyzer` 启用 `MOCK_FALLBACK=true`，生成带时间戳与动态目标的合成帧、JPEG 快照及检测心跳事件，前后端全链路可直接预览与测试。

## 3. 录像与事件视频

连续录像按短分段写入本地环形目录，数据库保存实际起止时间，按 `MEDIA_RECORD_RETAIN_MIN` 回收。短分段用于及时提供回放和保护正在写入的录像；前端按时间顺序连续播放，用统一时间轴和事件标记定位，播放器在段内按秒跳转。

S3 模式下，media 将闭合分段独立归档。上传失败的文件可留在本地重试，回放使用记录的实际时间范围。手动导出会读取所选范围的连续录像，使用 ffmpeg 生成独立的 MP4 并上传对象存储。

新告警保存发生时间、摄像头和可用快照，从事件页跳转至该时刻的连续录像。旧版独立事件片段与已存在的剪辑任务仍可读取或处理。快照和告警历史可以在录像到期后继续保留。[录像运维说明](../operations/runbook.md#25-环形录像与事件前后回放)
