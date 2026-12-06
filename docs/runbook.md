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

BFF、media、analyzer 会在各自的服务日志中输出启动诊断，适用于直接运行、Compose 和本地启动器。先记录 PID、运行时版本、工作目录及脱敏后的有效配置，注明来自环境变量、默认值还是派生值，再输出配置校验、数据库/Redis 检查及耗时。账号、口令、密钥、Token 和 URL 中的凭据隐藏；默认值也列出，便于检查漏配或配置覆盖。配置失败时同样保留这段诊断。

可单独运行 `make dev-check`，它检查监听端口并调用各服务的 `--check` 只读入口；各服务自行输出配置与依赖检查日志。注入环境变量后也可直接运行 `bin/bff --check`、`bin/media --check` 或 `PYTHONPATH=analyzer analyzer/.venv/bin/python -m analyzer.server --check`。预检不初始化表、不写管理员信息、不启动服务；SQLite 新库和尚未启动的内嵌 Redis 标记为延后检查。正式启动还会执行迁移，并记录数据库初始化耗时。启动器遇到预检或健康检查失败会退出，不会输出 `stack ready`。

若报告 `port check FAILED`，根据输出的配置项、地址与 PID 检查遗留服务，确认后在原终端停止该服务，再重新启动。启动器只回收自己启动的进程。BFF 内嵌 Redis 绑定失败不再自动切换到已有实例；使用外部 Redis 应显式设置 `BFF_EMBEDDED_REDIS=false`，并保持 BFF/analyzer 的 Redis 地址、DB 和密码一致。

若看到先 `shutting down` 再 `sql: database is closed`，这是应用内部连接池关闭后的访问，并不能据此判断 PostgreSQL 服务未启动。BFF 现会先取消请求和后台任务、等待其结束，再关闭数据库。进程异常退出会记录具体服务、PID、退出码/信号、运行时长和最近日志；连接预检失败则提供 SQLSTATE、超时、DNS、拒绝连接或 TLS 等类别。

### 1.1 运行日志与问题定位

运行日志直接输出到服务的标准输出/标准错误，`make dev` 会合并显示。需要保留现场时，可运行 `make dev 2>&1 | tee /tmp/ding-butler.log`；Compose 可用 `docker compose --env-file .env -f deploy/docker-compose.yml logs -f --tail=200 bff media analyzer` 查看。

浏览器接口失败时，在开发者工具 Console 查看 `[web.api]` 的 `request_id`，或在 Network 响应头查看 `X-Request-ID`。用 `rg '该请求编号' /tmp/ding-butler.log` 查找 BFF 的入口、内部 HTTP/gRPC 调用和下游处理日志。BFF 在入口生成编号，并将它传给 media/analyzer；定时任务没有浏览器请求编号时，按 `stream_id`、`session_id` 或事件 ID 关联。

重点看接口的 `status` / gRPC `code`、`elapsed_ms`、流程阶段及失败后的恢复记录。日志覆盖摄像头启停/重连、go2rtc 与 ffmpeg 进程、录制、分析解码/推理、Redis 消费/发布、事件归档和通知重试。正常 GET 轮询、健康检查与逐帧成功不逐次输出，BFF 会记录失败请求、修改操作以及超过 2 秒的普通读取。Analyzer 的持续故障首次输出后按 30 秒间隔汇总，并在恢复时记录次数与持续时间；BFF 的规则状态写入和流租约巡检也会限频汇总 Redis/数据库故障，并在恢复时记录。录像范围导出失败会带上处理阶段和分段数量，便于区分录像读取、视频合并、对象存储上传及下载链接签发问题。

新增诊断不记录请求/响应正文、Cookie、Token、源流 URL、签名媒体链接或未经处理的外部异常文本；传输失败使用超时、DNS、网络等安全类别，结合服务启动时的脱敏配置确定连接目标。排查时优先保留请求编号、时间和相关服务日志。

如果事件列表有数据但统计为空，且统计请求 `/api/events/stats` 返回 `event not found`，通常是新前端连接到了未更新的 BFF：旧路由把 `stats` 当作事件 ID。源码修改不会替换已运行的 Go 进程。停止原启动器后重新运行 `make dev`，前端有修改时先执行 `cd web && npm run build`，待 `stack ready` 后重新加载浏览器。只重建前端或只重启旧容器都不能更新后端接口；Compose 需重新构建相应服务镜像。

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

#### Intel 核显与外部中间件

`deploy/compose-intel.sh` 在 Linux 主机上使用 Intel 渲染设备和外部 PostgreSQL、Redis。部署配置放在 `/data/ding-butler/.env`，录像缓存与快照在 `media/`，模型在 `models/`，发布源码在 `releases/`。在私有配置中填写两套 PostgreSQL 与 Redis 连接变量、`MEDIA_PUBLIC_BASE`、`MEDIA_WEBRTC_CANDIDATE`，以及可选的 S3 配置。`BUTLER_WEB_PORT` 可指定网页端口。需要选择不同的渲染节点时，运行 Compose 前导出 `BUTLER_GPU_DEVICE`。

Intel 部署的 media 使用宿主机网络接入米家摄像头，直接监听 HTTP `8091`、gRPC `9091` 与 WebRTC `8555`。内部 RTSP 绑定 Docker 网桥的 IPv4 地址，BFF 和 analyzer 通过该地址访问 media。启动器自动识别默认 Docker 网桥，也可在运行前导出 `BUTLER_MEDIA_BRIDGE_IP` 指定。直接调用 Compose 时需提供此变量。

已有部署可在源码工作区执行 `./deploy/publish-intel.sh user@host` 来更新。脚本构建镜像、在核显上逐个试跑已安装的模型、等待服务健康，再切换 `/data/ding-butler/current`。构建依赖本机的 HTTP 代理时，在命令前设置 `BUTLER_LOCAL_PROXY_PORT`。配置、媒体和模型目录在多个发布版本间复用。

```bash
# 在部署主机查看服务状态或重跑核显推理检查
/data/ding-butler/current/deploy/compose-intel.sh ps
/data/ding-butler/current/deploy/compose-intel.sh exec -T analyzer python -m analyzer.gpu_check
```

### 2.4 对象存储目录

启用 S3 后，新上传的文件按用途和北京时间（UTC+8）的年/月/日/小时归档。设置 `MEDIA_S3_PREFIX` 时，以下路径前统一加上该前缀。

| 文件用途 | 对象路径 |
|---|---|
| 标定底图 | `basemaps/YYYY/MM/DD/HH/{stream_id}/base_*.jpg` |
| 普通抓拍 | `images/snapshots/YYYY/MM/DD/HH/{stream_id}/snap_*.jpg` |
| 事件证据图片 | `images/events/YYYY/MM/DD/HH/{stream_id}/snap_*.jpg` |
| 事件视频片段 | `videos/clips/YYYY/MM/DD/HH/{stream_id}/clip_*.mp4` |
| 无视频时的片段预览图 | `images/clip-previews/YYYY/MM/DD/HH/{stream_id}/clip_*.jpg` |
| 连续录像归档 | `videos/recordings/YYYY/MM/DD/HH/{stream_id}/{原分段文件名}` |

例如北京时间 2026-12-04 21 时的事件图片存入 `images/events/2026/12/04/21/cam1/`。文件名含毫秒时间戳和唯一标识，避免并发抓拍互相覆盖。日期以本次抓拍或导出开始时间为准。

标定页保存、刷新底图以及缺图时的补拍均归入 `basemaps`。快照接口 `GET /api/streams/{id}/snapshot` 支持 `purpose=calibration` 获取底图，省略用途或传 `purpose=snapshot` 时归入普通快照；不支持的用途返回 400。

本地媒体副本的根目录为 `MEDIA_RECORD_DIR` 的父目录。图片和事件片段使用相同的相对路径；连续录像先写入本地 `segments/{stream_id}/`，启用 S3 后自动上传到 `videos/recordings/`，历史本地分段也会后台补传。云端归档日期按分段开始时间计算。本地缓存仅在上传成功后按 `MEDIA_RECORD_RETAIN_MIN` 回收，云端录像按 `MEDIA_RECORD_ARCHIVE_RETAIN_DAYS`（默认 7 天）保留。ffmpeg 拼接清单单独放入本地 `tmp/clip-concat/YYYY/MM/DD/HH/{stream_id}/` 并在使用后删除，不上传对象存储。

已有数据库中的媒体路径继续按原路径签名访问，不自动搬迁历史对象。部署时需同时更新 BFF 与 media，使底图和事件用途标记生效。

### 2.5 环形录像与事件前后回放

录像先以 `MEDIA_RECORD_SEGMENT_SEC`（默认 5 秒）闭片，使最新画面及时进入回放。后台把同一次 FFmpeg 录制会话中连续的已闭片录像按约 10 分钟合并保存为 `recording_*.mp4`，使用 `-c copy` 转封装，不新增视频编码。断流、重连、时间缺口或有业务引用保护的录像分别保留；停止录制后超过 30 秒的小尾组也会保存为不足十分钟的一条，单独一小段直接保留。合并失败保留全部原片。最新小段继续可播，无需等待十分钟。

合并成功后，新回放查询只返回成品和未合并的最新尾部。原小段索引和文件再保留十分钟兼容已经打开的回放页；确认成品仍在本地或对应云端、且原片无新增业务引用后才回收。成品在原片回收完前受到清理保护。S3 优先上传合并成品，正在录制的短尾最多暂等约十一分钟；合并持续失败时仍按短片上传以保留云端副本。已有 S3 短片保持原样；无 FFmpeg 的 go2rtc 录制继续保存独立原片。后台每次最多顺序处理四组，不并发拉起多个合并进程。资源估算与本机实测见 [录像合并评估](recording-consolidation.md)。

`MEDIA_RECORD_RETAIN_MIN` 默认保留 120 分钟；S3 模式仍按既有本地缓存和云端保留期分别回收。事件发生后，从当前录像索引选取事件前 25 秒、后 25 秒的录像，按时间顺序合并为单个 MP4，存入 `videos/clips/` 并按现有配置上传对象存储。事件片段不随连续录像过期而删除。回放页自动衔接录像，事件点击定位到对应时间，用户无需逐个打开文件。

事件片段须等待后 25 秒及最后一个分段写完后才可生成；新录像使用 H.264、约 2 秒一个关键帧，并为 MP4 加入 faststart 以便浏览器定位。事件成片也重新编码为 H.264/AAC，从指定时刻解码裁剪，避免落在关键帧之间时丢失开头画面。断流造成窗口内大于 1 秒的空缺、取消或缺少后半段时，导出返回失败，不把短文件或模拟图片冒充完整视频。每次导出从取得文件锁时的当前时间与事件窗口末尾中较晚者起，再等待 `2 × 分段秒数 + 5` 秒，单次最多等待 2 分钟，并受调用方超时约束；重试不会沿用已经过期的等待期限。摄像头刚启动时，尚未录下的前置画面无法补回。

服务重启后可能恢复消费历史检测事件，事件仍保留原发生时间。若已完成录像的时间已经越过请求窗口，而历史后半段仍不存在，media 返回 `FailedPrecondition`，BFF 将片段标记失败并立即推送状态，不再反复超时重试；窗口内已确认的缺段或事件时刻无录像也按此处理。网络、数据库及尚在闭片的超时继续有界重试。排查时对比事件的 `occurred_at`、`created_at` 与录像的 `start_wall_ms`、`end_wall_ms`，区分迟到事件和录像写入延迟。合并期间新增事件保护属于正常竞争：放弃本组合并并保留原片，后续再尝试。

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
| `alert_rules` / `alert_rule_revisions` | 自定义/内置定义及修订审计 | 配置和历史修订受到清理保护；用户规则通过规则页归档 |
| `rule_runtime_state` | 确认、区域访问、窗口、冷却进度 | 最多 20,000 条，24 小时过期；后台每分钟清理；清空会重置进度，不应直接操作 |
| `rule_matches` | 已确认、等待生成业务告警的持久交接结果 | pending 始终保留；完成记录七天后自动清理；不得手动删除待处理结果 |
| `rule_match_failures` | 告警交付退避和隔离状态 | 临时故障独立重试。内容不合法的记录进入隔离，可在「告警交付故障」查看原因，修复后重试 |
| `segments` 与录像文件 | 每几秒生成一个环形录像分段 | media 按 `MEDIA_RECORD_RETAIN_MIN`（默认 120 分钟）回收 |

手动清理流程：选范围和保留小时数（1～87600）→预览各表影响条数→确认执行。预览边界固定为 Unix 毫秒，在当前 BFF 进程内 15 分钟有效、单次使用；重启服务、改变范围或保留小时数后重新预览。清理会影响相应历史回放检测框、日报原始统计和已处理事件查询，建议先备份。**数据库清理只删除记录，不删除图片、独立事件视频或 S3 对象，也不删除环形录像索引**；实体媒体可到「对象存储」管理。媒体引用的 `expires_at=0` 表示未设置过期时间，会继续保留；标定底图引用也会保留。

旧“清空全部事件”已废弃，`POST /api/events/clear` 返回 410，事件页统一进入清理中心；数据库预览清理会保护未处理工作和标定引用。

#### 统一手动和自动清理

打开「数据与存储 → 清理中心」，在「统一数据清理」输入 1～87600 小时，默认 3 小时。预览同时列出共享数据库、本地媒体及临时文件、已配置 RustFS 前缀的候选和预计回收空间。确认后在后台执行，预览和执行共用服务端固定的截止时间。改变手动保留时长需要重新预览。

同一页可保存统一自动清理设置。初始关闭，保留时长默认为 3 小时。启用后每 5 分钟由媒体服务执行一轮，数据库、本地临时文件、RustFS 共用该轮的 `截止时间 = 执行时刻 − 保留时长`。策略与下次计划时间存入共享数据库，服务重启后继续调度。已有清理任务在运行时跳过该轮，下一轮按新时间计算。关闭或修改设置会停止尚未启动的旧计划，已经开始的任务按原截止时间完成。

启用统一自动清理时，数据库的独立历史保留任务以及录像缓存和归档的独立回收任务暂停，由统一窗口管理。关闭后恢复使用各模块的保留设置。自动任务及候选明细保留 24 小时，清理中心会显示下次计划、最近任务进度与失败项。

数据库先按候选主键分批清理。媒体阶段复查仍存的引用、文件或对象身份，再回收录像、抓拍、事件剪辑、导出和项目录制或导出流程遗留的临时文件。尚未归档且符合清理条件的本地录像也可回收。进行中的工作、仍有引用的文件、标定和横跨截止时间的录像均受保护。数据库数额以检测、告警、录像索引等主项统计，关联记录随主项处理。

RustFS 请求失败后可从「继续原任务」按原截止时间重试失败或未处理项。若当前版本移除后会使历史对象重新可见，该对象暂缓回收。桶的历史版本和已隐藏对象使用存储端生命周期管理。PostgreSQL 与 SQLite 均需由 BFF 和媒体服务连接至同一数据库。

### 2.7 对象存储可视化与清理

打开控制台「对象存储」（`/storage`）。本地模式显示媒体根目录内的项目媒体目录，S3/RustFS 模式显示当前 bucket 与 prefix 下的项目媒体目录，不访问其他桶。页面按真实路径逐层浏览；进入文件夹才读取该目录直属文件和子文件夹，面包屑可返回上级。目录大小包含其后代文件，`size_partial=true` 时只显示已统计下限；文件列表提供大小、修改时间、用途及引用保护原因。总览数量和占用为本次扫描范围，`partial=true` 表示未覆盖全部对象，不应当作整桶容量。

“未知用途”表示文件路径、名称或后缀不符合项目认可的媒体规则，不能据此判断数据库缺记录。“受保护”表示本次通用媒体清理会保留该对象，具体原因可能是标定底图、录像、数据库仍引用、无法核验引用或未知用途；这不是 RustFS 对象锁状态。录像需在独立的录像管理入口清理；“未引用”也需同时满足保留期等条件才会成为清理候选。标为“无法核验引用”才表示引用查询不可用，需要检查共享数据库或服务状态。

「对象存储」与「录像回放」两页的“录像管理与上传”使用相同接口，展示已归档、待上传、其他存储配置中的归档段数和最近错误。“上传现有录像到 RustFS / S3”每批最多处理 100 段系统已有录像，范围为全部摄像头；本地模式、状态接口错误或没有待上传录像时说明不可操作原因。清理历史录像默认展开，可按保留最近 1～87600 小时先预览再确认，默认 168 小时；对象存储页默认全部摄像头，回放页默认当前摄像头。若更新源码后仍看不到入口，本地 BFF 使用的是构建后的 `web/dist`，需运行 `make web-build`；`make dev` 只构建 Go 服务。Compose 需重新构建 web、BFF 和 media 镜像，不能仅重启旧容器。

录像清理流程：选择摄像头范围和保留时长 → 预览完整候选数、大小和固定时间边界 → 勾选不可撤销确认 → 提交后台任务。在“数据与存储 → 清理中心”（`/cleanup`）、对象存储页或录像回放页查看同一份累计进度及最近结果。关闭或刷新页面、切换摄像头不会停止已确认任务；“停止清理”在当前对象完成后生效。任务只使用预览时冻结的候选与身份，执行时复查引用和对象状态；变化或新受保护录像跳过，失败项计数后前进、不自动重试。

预览五分钟有效；创建任务后服务端自主执行，不受浏览器续批令牌限制。同一个预览重复提交返回同一任务，同库只运行一个活动任务。摘要保存在共享数据库；租约按数据库时钟计时，有效期六十秒、每十秒心跳续租。正常关闭将未完成任务标为中断，异常退出后需等租约过期及维护器处理才标为中断。服务重启不会自动继续删除，剩余候选须重新预览。每个对象之间释放文件锁，单对象远程操作最多十秒，最近列表最多展示二十条；终态摘要按最近一百条和三十天两个上限裁剪，活动任务不裁剪，旧任务详情和幂等查询受此留存范围限制。取消与最后对象完成并发时可能返回已经完成的原终态，应以返回状态核对。详细删除范围、状态与后续优化见 [清理功能重设计](cleanup-redesign.md)。

旧同步 `POST /api/recordings/cleanup` 保留兼容，每块最多本地 1000 段、S3 500 段，约二十秒让出并返回续批令牌；它依赖客户端续批，不等于后台任务。旧客户端省略 `all_batches:true` 仍只预览单批。RustFS 没有给本功能设置五百条总量限制。随仓库部署的 Nginx 为 `/api/` 设置 `proxy_read_timeout 100s`，外部反向代理也应检查读取超时。

清理流程：选择保留最近 1～3650 天 → 预览旧的未引用媒体 → 查看候选数与大小 → 勾选不可撤销确认 → 执行。`basemaps/`、`segments/`、`videos/recordings/`、不认可的文件及数据库仍引用的对象保留；数据库检查不可用时不放行。执行会重查文件元数据和引用，变化对象跳过，失败和跳过数量会显示。预览五分钟有效、单次使用，重启 media 后需重新预览；每次预览最多扫描 1000 个对象，可用「继续扫描下一批」继续处理后续范围。当前批次有候选时须先清理，再继续扫描；修改保留天数会从头开始。

S3 模式只操作已配置的对象存储，不自动删除本地镜像副本；版本化桶删除已确认版本后，旧版本可能重新成为当前对象，完整历史回收需存储端生命周期策略。对象锁也由存储服务管理，页面的删除字节数不等于计费空间立即释放。当前 SDK 不提供条件删除参数；无版本对象的元数据检查与删除间存在短暂间隔，清理期间应避免其他进程覆盖候选对象路径。BFF 通过 `BFF_MEDIA_INTERNAL_BASE` 访问 media，使用从对应的 `BFF_MEDIA_SIGN_SECRET` / `MEDIA_SIGN_SECRET` 按用途派生的服务令牌认证；两个服务需要同时更新。

### 2.8 Redis 可视化与缓存清理

打开「Redis 管理」（`/redis`），可查看内嵌/外部模式、当前 DB、键总数和项目键分布，按字面前缀浏览键的类型、TTL、条目数及保护状态。只展示项目命名空间，详情不返回缓存原值；DB 总数可包含同库其他应用的键。扫描不完整时会明确提示。

「预览缓存清理」只选择项目的规则窗口、规则冷却、`last_seen` 及 `recent_*` 短期缓存，最多 200 个键，五分钟单次预览。确认后执行时校验键内容与到期时间，变更键跳过；通过「继续扫描下一批」可越过无候选或过大的缓存，继续检查后续键。清理会重置相应短期规则状态，冷却结束前可能再次通知。外部 Redis 需要 Redis 7 及管理所需的读命令和脚本权限。

`detection.events`、`stream:*` 状态和 `lock:*` 均受保护，其他应用命名空间不参与清理；接口不提供 `FLUSHDB` / `FLUSHALL` 或任意命令执行。此功能不清 Redis 持久化文件，不处理事件流历史；长期实例的容量与持久化仍按 Redis 自身策略管理。

### 2.9 自定义告警规则

入口为「智能配置 → 自定义规则」（`/alert-rules`），既有告警参数仍在「内置告警」。从“猫进入区域”“猫离开与计时”“区域连续驻留”等模板开始，绑定摄像头和区域后预览摘要并保存。模型或画面不可用时允许保存，列表明确显示暂停原因；恢复有效观测后按当前修订运行。

首次区内观测只建立基线。默认进出各确认两次，短遮挡宽限和确认最大间隔均为 1.5 秒。宽限内的遮挡只有在同一跟踪轨迹恢复时计入估算停留；Analyzer 可能在宽限结束前丢失轨迹。离开事件的停留时长以离开确认组的第一条区外观测为终点。驻留达到阈值后遇到冷却时，在冷却结束后用下一次有效区内观测重新判断。

删除/停用被启用规则引用的区域会返回冲突，应先停用或重新绑定规则。区域名称可修改，关联以稳定 ID 为准；旧区域读取时生成确定性 ID，编辑保存继续沿用。历史试运行只读现存正向观测，无法恢复缺帧、已清理检测或历史视角/模式；最多 24 小时，不用于计算真实误报率。

新建窗口规则可以分别配置「窗口触发方式」「窗口计数范围」和通知冷却。默认首次达标提醒一次，已有规则保留原行为。在编辑器选择「试运行当前草稿」即可先用历史观测验证草稿。试运行只读，已停用的自定义规则也可按启用时的条件评估。

检测消费先按 Redis 消息顺序处理待确认记录。同一路摄像头出现临时错误时，之后的观测保持待确认，其他摄像头继续。规则状态保存在 SQL，Redis 缓存清理与区域访问状态独立。PTZ 标定失效或无法核验其状态时暂停空间规则并重新建立基线。`/metrics` 可查看 `rule_matches_pending`、`rule_matches_failed`、`rule_runtime_states` 和 `alert_rules_enabled`。积压持续增长时检查 SQL、Outbox 和 BFF 日志。退避和隔离记录可到「数据库管理 → 告警交付故障」查看及重试。

部署、备份、回滚及验证边界见 [一期实施记录](custom-alert-rules-implementation.md)。当前 SQL 方案已有本地基准，实际并发容量仍需按摄像头/规则数量压测。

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


### 登录安全与服务认证升级

同时更新并重启 BFF、media、analyzer，然后重新登录。数据库迁移自动新增 `auth_sessions`，其中只保存令牌哈希；管理员凭据与历史业务数据不变。设置页可调整 1～1440 分钟登录有效期，默认 30 分钟；按绝对期限退出，轮询不续期。退出、改密和已有 SSE 会话撤销均由服务端复核。

默认沿用 `.env` 中已有密钥按用途派生内部服务令牌。若拆分部署，需向对应服务提供相同显式令牌：BFF/media 使用 `BFF_MEDIA_SERVICE_TOKEN` 与 `MEDIA_SERVICE_TOKEN`；BFF/analyzer/media快照使用 `BFF_ANALYZER_SERVICE_TOKEN`、`ANALYZER_SERVICE_TOKEN` 与 `MEDIA_ANALYZER_SERVICE_TOKEN`。否则 Analyzer 和 Media 的内部请求会被拒绝。内部 gRPC 及 Analyzer HTTP、go2rtc API/RTSP 只开放给本机或受信任容器网络。

HTTPS 终止代理设置 `BFF_COOKIE_SECURE=true`，保留浏览器原始 Host（含端口）；本机 HTTP 开发保持 false。收到跨源写请求 403 时检查代理 Host 与 CookieSecure 对应协议。登录失败限速基于直接连接来源，代理后的浏览器共用限额；遇 429 按 Retry-After 等待。
