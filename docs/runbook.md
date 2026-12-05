# Ding-Butler 运维与运行手册（Runbook）

本文档介绍 Ding-Butler 的本地运行、摄像头接入、容器部署、媒体存储与故障排查。环境要求与完整配置入口见 [README](../README.md)。

## 1. 本地一键运行（无需外部 Redis / 摄像头）

```bash
# 1. 准备 Python 环境与私有配置
python3 -m venv analyzer/.venv
analyzer/.venv/bin/python -m pip install -e './analyzer[dev]'
python3 scripts/init_env.py

# 2. 构建前端静态资源
make web-build

# 3. 一键拉起 bff (含嵌入式 RESP Redis) + media + analyzer
make dev
```

启动后访问：`http://127.0.0.1:8080`
- 默认体验流：`cam1`（客厅主摄 Demo），初次登录使用账号 `admin`、口令 `123456`，之后必须修改口令。
- 无摄像头时可使用 `mock://` 合成流验证预览和检测链路。当前界面没有模拟告警按钮；真实检测可在「模型管理」下载人员 / 宠物及姿态权重，其他模型按 [模型说明](../models/README.md) 手动准备。
- 启动器尊重 `.env` 的监听地址，默认仅监听本机，不会自动对局域网开放。
- 停止时按一次 `Ctrl+C`；macOS/Linux 会对构建及服务的整个进程组发送退出信号，最多等待 5 秒，再强制清理仍存活的进程组。清理期间再次按 `Ctrl+C` 不会打断回收。另开终端运行的 Vite 需要在其终端单独停止。
- 直接运行二进制需自行注入环境变量。签名密钥至少 32 字符；新管理员口令需为 12–72 字节。未配置或使用占位密钥会在数据库和中间件连接前退出。

## 2. 切换真实中间件与真实摄像头

### 2.1 接入真实 Redis 7
修改环境变量或仓库根目录 `.env`：
```env
BFF_EMBEDDED_REDIS=false
BFF_REDIS_ADDR=127.0.0.1:6379
ANALYZER_REDIS_ADDR=127.0.0.1:6379
BFF_REDIS_PASSWORD=
ANALYZER_REDIS_PASSWORD=
BFF_REDIS_DB=0
ANALYZER_REDIS_DB=0
```

### 2.2 接入真实米家/RTSP 摄像头与 go2rtc / ffmpeg
1. 安装 `ffmpeg` 并放置 `go2rtc` 可执行文件至 `PATH` 或设置 `MEDIA_GO2RTC_BIN=/path/to/go2rtc`。
2. 如有 ONVIF 桥接服务，配置 `MEDIA_ONVIF_BASE=http://127.0.0.1:8891`。
3. 在前端「添加摄像头」或调用 `POST /api/streams` 填入真实 `rtsp://...` 地址。

BFF 到 media 的管理请求使用 `BFF_MEDIA_INTERNAL_BASE`（本地默认 `http://127.0.0.1:8091`），浏览器播放链接使用 `BFF_MEDIA_PUBLIC_BASE`。两者在容器部署中分别为内部服务地址与浏览器可访问地址。media 的 `/mi/*` 和 `/discover` 要求内部 Bearer 密钥，由 BFF 自动使用 `BFF_MEDIA_SIGN_SECRET` 附加；该值必须与 `MEDIA_SIGN_SECRET` 一致。

米家登录态保存在 media 当前连接的 SQLite/PostgreSQL `mi_account_credentials` 表中，token 使用 AES-GCM 加密，不保存账号密码。`MEDIA_MI_CREDS_KEY` 可选，至少 32 字符；留空时从 `MEDIA_SIGN_SECRET` 派生。首次升级时，如果数据库无凭据，media 会导入 `MEDIA_MI_CREDS_PATH`（默认 `./data/mi_creds.json`），成功后删除 JSON；已有数据库凭据时以数据库为准。后续请通过控制台重新登录更新账号，命令行登录脚本只生成旧格式导入文件。数据库错误或密钥不匹配会阻止启动，不回退到 JSON。

备份数据库时应另行保管有效加密密钥；只恢复数据库无法保证恢复米家登录态。更换独立密钥，或默认依赖的 `MEDIA_SIGN_SECRET` 前，先在控制台退出米家账号，重启后重新登录；不要直接更换密钥后尝试读取旧密文。`go2rtc.yaml` 运行配置仍含必要 token，文件权限固定为 `0600`，应与数据库及私有 `.env` 一样保密。

analyzer 与 media 分开部署时，设置 `MEDIA_ADVERTISED_RTSP_BASE=rtsp://media:8554` 或 analyzer 可访问的对应地址。`MEDIA_INTERNAL_RTSP` 仍控制 go2rtc 本地监听；本地部署无需填写 advertised 地址。

### 2.3 Docker Compose 部署
```bash
python3 scripts/init_env.py # 已有 .env 时跳过，不会覆盖
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
```
访问 `http://localhost`（nginx 反向代理 `/api/*` 至 `bff`）。

Compose 已包含 go2rtc 与 ffmpeg，并配置容器间管理 HTTP、RTSP 和 analyzer 快照地址。修改媒体鉴权或播放相关代码后，应同时更新 BFF 与 media。

Compose 使用根目录私有 `.env`，而非直接运行公开模板。Redis、gRPC 与 analyzer 端口不发布到主机；HTTP 与 WebRTC 端口默认只绑定本机。需要局域网访问时显式设置 `BUTLER_BIND_HOST=0.0.0.0`，并配置可供浏览器访问的媒体公开地址。Compose 内的 Redis 使用服务名、DB 0 和空密码；外部 Redis 需同步调整两个客户端及 Compose 覆盖项。容器间信任网络不应直接暴露到公网。

### 2.4 对象存储目录

启用 S3 后，新上传的文件按用途和北京时间（UTC+8）的年/月/日/小时归档。设置 `MEDIA_S3_PREFIX` 时，以下路径前统一加上该前缀。

| 文件用途 | 对象路径 |
|---|---|
| 标定底图 | `basemaps/YYYY/MM/DD/HH/{stream_id}/base_*.jpg` |
| 普通抓拍 | `images/snapshots/YYYY/MM/DD/HH/{stream_id}/snap_*.jpg` |
| 事件证据图片 | `images/events/YYYY/MM/DD/HH/{stream_id}/snap_*.jpg` |
| 事件视频片段 | `videos/clips/YYYY/MM/DD/HH/{stream_id}/clip_*.mp4` |
| 无视频时的片段预览图 | `images/clip-previews/YYYY/MM/DD/HH/{stream_id}/clip_*.jpg` |

例如北京时间 2026-12-04 21 时的事件图片存入 `images/events/2026/12/04/21/cam1/`。文件名含毫秒时间戳和唯一标识，避免并发抓拍互相覆盖。日期以本次抓拍或导出开始时间为准。

标定页保存、刷新底图以及缺图时的补拍均归入 `basemaps`。快照接口 `GET /api/streams/{id}/snapshot` 支持 `purpose=calibration` 获取底图，省略用途或传 `purpose=snapshot` 时归入普通快照；不支持的用途返回 400。

本地媒体副本使用相同的相对路径，根目录为 `MEDIA_RECORD_DIR` 的父目录。环形录像分段仍在本地 `segments/{stream_id}/`，按现有保留策略清理；ffmpeg 拼接清单单独放入本地 `tmp/clip-concat/YYYY/MM/DD/HH/{stream_id}/` 并在使用后删除，不上传对象存储。当前没有其他类型的对象存储上传入口。

已有数据库中的媒体路径继续按原路径签名访问，不自动搬迁历史对象。部署时需同时更新 BFF 与 media，使底图和事件用途标记生效。

### 2.5 环形录像与事件前后回放

录像采用两层保存：`MEDIA_RECORD_SEGMENT_SEC` 默认 5 秒的底层分段持续写入本地环形缓存，`MEDIA_RECORD_RETAIN_MIN` 默认保留 120 分钟；事件发生后，从缓存选取事件前 25 秒、后 25 秒的录像，按时间顺序合并为单个 MP4，存入 `videos/clips/` 并按现有配置上传对象存储。事件片段不随环形分段过期而删除。回放页按时间顺序自动衔接分段，事件点击定位到对应时间，用户无需逐个打开文件。

事件片段须等待后 25 秒及最后一个分段写完后才可生成；新录像使用 H.264、约 2 秒一个关键帧，并为 MP4 加入 faststart 以便浏览器定位。事件成片也重新编码为 H.264/AAC，从指定时刻解码裁剪，避免落在关键帧之间时丢失开头画面。断流造成窗口内大于 1 秒的空缺、取消或缺少后半段时，导出返回失败，不把短文件或模拟图片冒充完整视频。等待期限为事件窗口末尾再加 `2 × 分段秒数 + 5` 秒，单次最多等待 2 分钟，并受调用方超时约束。摄像头刚启动时，尚未录下的前置画面无法补回。

完整事件片段拼接需要 `ffmpeg`。未安装时，go2rtc 仅能按原始摄像头编码录制独立 MP4（可能是 HEVC），无法从当前直播请求取回事件前的历史视频，也无法直接把多个独立 MP4 当作一个文件；此时保留原始分段供时间线回放，事件视频归档会明确失败。演示流仍可生成 JPEG 预览。旧录像的编码和实际时长保持原状，部署更新无法恢复之前未录到的画面。

### 2.6 PostgreSQL 与数据库管理

SQLite 仍为默认选项。使用 PostgreSQL 时先创建专用数据库和有建表、建索引、读写权限的用户，然后在根目录私有 `.env` 中修改：

```dotenv
BFF_DB_DRIVER=postgres
MEDIA_DB_DRIVER=postgres
BFF_DATABASE_URL=postgres://your-user:your-password@HOST:5432/DBNAME?sslmode=require
MEDIA_DATABASE_URL=postgres://your-user:your-password@HOST:5432/DBNAME?sslmode=require
```

将占位符替换为实际连接信息，两个服务必须指向同一数据库和 schema。URL 内特殊字符需编码，也可使用 lib/pq 的 `host=... port=... dbname=... user=... password=... sslmode=...` 格式。按 PostgreSQL 实际 TLS 配置选择 `sslmode`；仅本机测试可使用 `disable`。Compose 不内置 PostgreSQL 服务，连接地址必须能从容器访问，本机数据库可用 Docker Desktop 的 `host.docker.internal`。

修改配置后同时重启 BFF、media；启动时自动创建表、索引并补齐兼容字段。已有 `.env` 不会被初始化脚本覆盖，需手动添加这四个变量。SQLite 模式仍使用 `BFF_DB_PATH` 和 `MEDIA_DB_PATH`。切换数据库**不会搬迁旧数据**，包括已入库的米家登录态，原 SQLite 文件保留；回切 `sqlite` 并恢复原路径即可继续使用原数据。需要保留全部历史时，先停写、备份，再单独规划迁移与校验；迁移米家凭据时同时保留原有效加密密钥。

控制台「数据库管理」（`/database`）可查看后端类型、总大小、各表条数和时间范围，并分页查看记录及详情。列表限制为应用表，配置、连接和通知载荷中的敏感字段不原样展示。PostgreSQL 大小是数据库总体占用；SQLite 大小含可复用的空闲页，删除记录后文件不一定立刻变小。

数据来源与清理方式：

| 数据 | 增长原因 | 清理方式 |
|---|---|---|
| `detection_events` | 持续推理的原始命中，用于回放叠框、统计日报 | 自动按设置中的保留天数清理，或手动预览后清理 |
| `business_events` 及关联记录 | 规则生成告警、通知和事件媒体索引 | 手动选择「历史」清理；保留未处理告警和仍需通知/剪辑的记录 |
| `notification_outbox` | 每个告警的各渠道投递记录 | 自动清理超过保留期限的已完成通知，保留待投递/失败记录 |
| 未关联告警的 `media_refs` | 普通抓拍等媒体引用 | 自动清理已过期且超过保留期限的记录 |
| `calibrations` / `settings` / `streams` 等 | 标定版本、设置、摄像头配置 | 历史清理保留这些配置表 |
| `segments` 与录像文件 | 每几秒生成一个环形录像分段 | media 按 `MEDIA_RECORD_RETAIN_MIN`（默认 120 分钟）回收 |

手动清理流程：选范围和保留天数（1～3650）→预览各表影响条数→确认执行。预览边界固定为 Unix 毫秒，在当前 BFF 进程内 15 分钟有效、单次使用；重启服务、改变范围或保留天数后重新预览。清理会影响相应历史回放检测框、日报原始统计和已处理事件查询，建议先备份。**数据库清理只删除记录，不删除图片、独立事件视频或 S3 对象，也不删除环形录像索引**；实体媒体可到「对象存储」管理。媒体引用的 `expires_at=0` 表示未设置过期时间，会继续保留；标定底图引用也会保留。

### 2.7 对象存储可视化与清理

打开控制台「对象存储」（`/storage`）。本地模式显示媒体根目录内的对象，S3/RustFS 模式显示当前 bucket 与 prefix 下的对象，不访问其他桶。文件列表提供大小、修改时间、用途及引用保护状态；数量和占用为本次扫描范围，`partial=true` 表示未覆盖全部对象，不应当作整桶容量。

清理流程：选择保留最近 1～3650 天 → 预览旧的未引用媒体 → 查看候选数与大小 → 勾选不可撤销确认 → 执行。`basemaps/`、`segments/`、不认可的文件及数据库仍引用的对象保留；数据库检查不可用时不放行。执行会重查文件元数据和引用，变化对象跳过，失败和跳过数量会显示。预览五分钟有效、单次使用，重启 media 后需重新预览；每次预览最多扫描 1000 个对象，可用「继续扫描下一批」继续处理后续范围。当前批次有候选时须先清理，再继续扫描；修改保留天数会从头开始。

S3 模式只操作已配置的对象存储，不自动删除本地镜像副本；版本化桶删除已确认版本后，旧版本可能重新成为当前对象，完整历史回收需存储端生命周期策略。对象锁也由存储服务管理，页面的删除字节数不等于计费空间立即释放。当前 SDK 不提供条件删除参数；无版本对象的元数据检查与删除间存在短暂间隔，清理期间应避免其他进程覆盖候选对象路径。BFF 通过 `BFF_MEDIA_INTERNAL_BASE` 访问 media，使用对应的 `BFF_MEDIA_SIGN_SECRET` / `MEDIA_SIGN_SECRET` 认证；两个服务需要同时更新。

### 2.8 Redis 可视化与缓存清理

打开「Redis 管理」（`/redis`），可查看内嵌/外部模式、当前 DB、键总数和项目键分布，按字面前缀浏览键的类型、TTL、条目数及保护状态。只展示项目命名空间，详情不返回缓存原值；DB 总数可包含同库其他应用的键。扫描不完整时会明确提示。

「预览缓存清理」只选择项目的规则窗口、规则冷却、`last_seen` 及 `recent_*` 短期缓存，最多 200 个键，五分钟单次预览。确认后执行时校验键内容与到期时间，变更键跳过；通过「继续扫描下一批」可越过无候选或过大的缓存，继续检查后续键。清理会重置相应短期规则状态，冷却结束前可能再次通知。外部 Redis 需要 Redis 7 及管理所需的读命令和脚本权限。

`detection.events`、`stream:*` 状态和 `lock:*` 均受保护，其他应用命名空间不参与清理；接口不提供 `FLUSHDB` / `FLUSHALL` 或任意命令执行。此功能不清 Redis 持久化文件，不处理事件流历史；长期实例的容量与持久化仍按 Redis 自身策略管理。

## 3. 跨平台构建产物

执行 `make build-cross`（即 `scripts/build_cross.sh`），无 CGO 依赖纯 Go 交叉编译输出至 `dist/`：
- `dist/linux_amd64/{bff,media,migrations}`
- `dist/linux_arm64/{bff,media,migrations}`
- `dist/darwin_arm64/{bff,media,migrations}`
- `dist/darwin_amd64/{bff,media,migrations}`
- `dist/windows_amd64/{bff.exe,media.exe,migrations}`
- `dist/web_dist/`（跨平台静态前端包）

## 4. 常见故障排查

| 现象 | 排查方式 |
|---|---|
| `analyzer` 报告 `degraded=true` | 核对已加载模型。ST-GCN 缺失会回退姿态几何规则；人员/姿态模型也缺失时不具备对应真实识别能力。 |
| `bff` 与 `media`/`analyzer` gRPC 不通 | 检查 `GET /api/system/status`，确认内部 `9091` / `9092` 端口监听正常；Compose 不向主机发布这两个端口。 |
| 媒体图片 403 Forbidden | 检查 `BFF_MEDIA_SIGN_SECRET` 与 `MEDIA_SIGN_SECRET` 是否一致，或签名 URL 是否已过期（TTL 300s）。 |
| 杀掉 `analyzer` 后恢复 | BFF 后台租约巡检每 10s 检查 `stream:lease:{id}`，TTL（30s）过期后自动调用 `OpenSession` 重建会话。 |

## 5. 公开发布与本地清理

运行 `make release-check` 扫描可提交文件；初始化 Git 并暂存后，再执行 `python3 scripts/check_release.py --staged` 检查实际暂存内容。扫描结果只显示文件、行号及风险类别，不输出凭据；检查器不扫描 Git 历史或被忽略的本地数据。

数据库、Redis 持久化文件、米家凭据、摄像头导出、日志、媒体文件和对象存储连接信息都不能上传。备份应放在仓库外，不要在仓库内保存压缩包或副本。`make clean` 只清理构建产物，保留数据库、录像和手动安装的媒体工具；需要迁移或清理业务数据时先停服并另行备份。
