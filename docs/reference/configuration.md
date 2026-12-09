# 配置参考

[公开环境变量模板](../../deploy/.env.example)列出常用配置。使用 `python3 scripts/init_env.py` 生成私有 `.env` 和签名密钥，已有文件可继续使用。开发启动器从模板和私有配置读取值，当前 shell 中的值优先。Compose 的服务级 `environment` 覆盖容器的 `env_file`，遇到配置不符时同时检查 [标准 Compose](../../deploy/docker-compose.yml) 和使用中的覆盖文件。

## 连接和端口

| 用途 | 配置项和本地默认 |
| --- | --- |
| Web 和 BFF | `BFF_HTTP_ADDR=127.0.0.1:8080`，`BFF_WEB_DIST=./web/dist`。Compose 的 Web 另由 Nginx 提供，通过 `BUTLER_WEB_PORT` 设置宿主机端口 |
| BFF 调用 media | `BFF_MEDIA_GRPC=127.0.0.1:9091`，`BFF_MEDIA_INTERNAL_BASE=http://127.0.0.1:8091` |
| BFF 和 media 调用 analyzer | `BFF_ANALYZER_GRPC=127.0.0.1:9092`，`BFF_ANALYZER_HTTP` 和 `MEDIA_ANALYZER_HTTP` 默认均为 `http://127.0.0.1:8092` |
| media 监听和中转 | `MEDIA_HTTP_ADDR=127.0.0.1:8091`，`MEDIA_GRPC_ADDR=127.0.0.1:9091`，`MEDIA_GO2RTC_API=127.0.0.1:1984`，`MEDIA_INTERNAL_RTSP=127.0.0.1:8554`。跨服务访问时用 `MEDIA_ADVERTISED_RTSP_BASE` 公告可达的 RTSP 地址 |
| 浏览器媒体 | `BFF_MEDIA_PUBLIC_BASE=auto`，`MEDIA_PUBLIC_BASE` 配置用于签名或公开的媒体地址。WebRTC 使用 `MEDIA_WEBRTC_ADDR`，跨网络时配置 `MEDIA_WEBRTC_CANDIDATE` |
| 通知中的控制台链接 | 可选 `BFF_CONSOLE_PUBLIC_BASE`。填写通知收件端可访问的控制台 HTTP(S) 源，例如 `https://butler.example.com`，可带端口。 |
| 数据库 | `BFF_DB_DRIVER`、`MEDIA_DB_DRIVER` 默认 `sqlite`，两套 `*_DB_PATH` 指向同一文件。选择 `postgres` 时两套 `*_DATABASE_URL` 应使用同一个数据库和 schema |
| Redis | BFF 和 analyzer 的 `*_REDIS_ADDR`、`*_REDIS_PASSWORD`、`*_REDIS_DB` 对齐。本地默认嵌入式内存服务，外部服务设置 `BFF_EMBEDDED_REDIS=false` |

「设置与状态 → 系统设置 → 媒体访问」可切换图片、回放与 HTTP 直播是否通过 BFF 转发。代理关闭时，浏览器须能访问 media 或对象存储的签名地址。WebRTC 连通性仍需按媒体网络配置验收。

`BFF_CONSOLE_PUBLIC_BASE` 生效后，Webhook 告警载荷带可选字段 `event_url`，飞书自定义机器人以富文本发送摘要和「查看事件」。配置留空或无效时，渠道使用原有载荷和摘要格式。部署时从收件端打开控制台地址，确认登录与事件页可用，再启用该变量。QQ 延续现有文本和图片消息。 [飞书自定义机器人消息格式](https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot?lang=zh-CN)

## 凭据对应关系

| 用途 | 配置关系 |
| --- | --- |
| 管理员和会话 | `BFF_ADMIN_USER` 默认 `admin`。首次登录按页面改密。使用初始化工具生成 `BFF_SESSION_SECRET`，HTTPS 设 `BFF_COOKIE_SECURE=true` |
| 媒体文件签名 | `BFF_MEDIA_SIGN_SECRET` = `MEDIA_SIGN_SECRET` |
| 直播令牌 | `BFF_LIVE_TOKEN_SECRET` = `MEDIA_LIVE_TOKEN_SECRET` |
| BFF 调用 media | 显式设置时 `BFF_MEDIA_SERVICE_TOKEN` = `MEDIA_SERVICE_TOKEN`，否则各自从配套的媒体签名密钥派生 |
| BFF / media 调用 analyzer | 显式设置时对齐 `BFF_ANALYZER_SERVICE_TOKEN`、`MEDIA_ANALYZER_SERVICE_TOKEN` 和 `ANALYZER_SERVICE_TOKEN`。共享私有配置时默认从 `BFF_SESSION_SECRET` 派生 |
| 模型管理 | 单独的 `BFF_ANALYZER_MODEL_TOKEN` 和 `ANALYZER_MODEL_TOKEN` 必须一致，也可由共享会话密钥派生 |
| 米家登录态 | `MEDIA_MI_CREDS_KEY` 留空时由媒体签名密钥派生。备份和恢复时保留有效密钥 |

## 数据、媒体与分析

| 配置组 | 说明 |
| --- | --- |
| 录制与回收 | `MEDIA_RECORD_DIR`、`MEDIA_SNAPSHOT_DIR`、`MEDIA_CLIP_DIR` 为文件目录。首次启动的分段和本地回收默认值分别为 `MEDIA_RECORD_SEGMENT_SEC=60`、`MEDIA_RECORD_RETAIN_MIN=120` |
| 对象存储 | `MEDIA_STORAGE=s3` 搭配 `MEDIA_S3_ENDPOINT`、`MEDIA_S3_BUCKET`、`MEDIA_S3_REGION`、`MEDIA_S3_ACCESS_KEY`、`MEDIA_S3_SECRET_KEY`，按需配置 `MEDIA_S3_PREFIX` 和 TLS。默认连续录像归档保留 `MEDIA_RECORD_ARCHIVE_RETAIN_DAYS=7` |
| 摄像头工具 | `MEDIA_GO2RTC_BIN`、`MEDIA_FFMPEG_BIN` 可指定工具路径。通用云台桥使用 `MEDIA_ONVIF_BASE`，米家设备的预置位桥见[预置位文档](../features/cameras/preset-probe.md) |
| 分析输入 | `ANALYZER_TARGET_FPS=5`，`ORT_THREADS=2`。在摄像头设置中可覆盖该路的帧率和分辨率。在真实设备验收时可关闭 `MEDIA_MOCK_FALLBACK` 和 `ANALYZER_MOCK_FALLBACK` |
| 模型 | `ANALYZER_MODEL_DIR=./models`。巡视视觉复核另用 `ANALYZER_PATROL_MODEL_URL`、`ANALYZER_PATROL_MODEL_ID`，详见[运行手册](../operations/runbook.md#可选视觉模型复核) |

从界面保存的录像设置、按路分析参数、自动清理时长等写入数据库。环境变量多用于启动默认值，请同时核对界面当前值。[BFF 配置实现](../../bff/internal/config/config.go) · [media 配置实现](../../media/internal/config/config.go) · [Analyzer 配置实现](../../analyzer/analyzer/config.py)
