<p align="center">
  <img src="icon/Logo.svg" alt="Ding-Butler 标志" width="132">
</p>

<h1 align="center">Ding-Butler</h1>

<p align="center"><strong>面向家庭摄像头的本地看护系统</strong></p>
<p align="center">实时看护 · 智能巡视 · 区域与行为告警 · 录像回放 · 家庭活动日报</p>

<p align="center">
  <a href="#快速开始">快速开始</a> ·
  <a href="#控制台功能">控制台功能</a> ·
  <a href="#配置与部署">配置与部署</a> ·
  <a href="#数据保留与清理">数据保留与清理</a> ·
  <a href="#开发与排查">开发与排查</a>
</p>

Ding-Butler 把 RTSP 和兼容的米家摄像头接入同一个控制台，用于家庭安全、老人看护和宠物观察。摄像头接入后，可以查看直播，在画面上划定看护区域，按检测结果触发告警，再从快照、录像和事件时间线追查发生了什么。

默认将业务数据存到 SQLite、媒体存到本机，并在本地运行识别。也可以接入 PostgreSQL、Redis 7 和 RustFS 等 S3 兼容存储。没有摄像头时，可用内置演示流体验界面和事件链路。

## 快速开始

以下命令从仓库根目录执行。**想体验完整界面可直接用 Docker Compose**。需要修改源码或联调时，使用本地运行方式。

> **首次登录**请使用配置初始化命令显示的登录信息，并按页面提示立即修改口令。进入「实时看护」选择 `cam1`，即可查看新数据库自带的合成画面。真实识别效果需用已加载模型和实际摄像头验证。

### Docker Compose

需要 Docker Engine 或 Docker Desktop、Docker Compose，以及用于生成配置的 Python 3。已有根目录 `.env` 时跳过第一条，初始化脚本会拒绝覆盖已有文件。

```bash
python3 scripts/init_env.py
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
docker compose --env-file .env -f deploy/docker-compose.yml ps
```

打开 [容器控制台](http://localhost)。默认绑定本机，网页使用 80 端口，可通过 `BUTLER_WEB_PORT` 修改。Compose 启动 Web、BFF、media、analyzer 和 Redis 7，镜像已包含 go2rtc 和 ffmpeg。SQLite 与媒体写到共享卷 `butler_data`，模型目录从宿主机可写挂载到容器。

停止服务可执行 `docker compose --env-file .env -f deploy/docker-compose.yml down`，数据卷会保留。带 `-v` 会删除命名卷里的 SQLite 与媒体。

### 本地运行

命令适用于 macOS 和 Linux，Windows 可使用 WSL。准备 **Go 1.26+、Python 3.11、Node.js 22 和 Make**。演示环境使用 SQLite 和 BFF 内嵌的内存 Redis，无需另起服务，也可以先不安装摄像头工具。

```bash
python3 -m venv analyzer/.venv
analyzer/.venv/bin/python -m pip install -e './analyzer[dev]'

# 已有 .env 时跳过
python3 scripts/init_env.py

make web-build
make dev
```

等待终端输出 `stack ready`，打开 [本地控制台](http://127.0.0.1:8080)。`make dev` 会构建并启动三个后端服务，按 `Ctrl+C` 停止。需要前端热更新时，另开终端执行 `npm --prefix web run dev`，访问 [Vite 开发页面](http://127.0.0.1:5173)，其 `/api` 默认代理到本机 BFF。

## 控制台功能

| 页面 | 可以做什么 |
| --- | --- |
| **实时看护** · `/` | 切换摄像头，查看直播、抓拍和实时检测框，独立开启或停止分析，切换在家、无人值守、宠物或夜间模式。 |
| **智能巡视** · `/patrol` | 按预置位手动或定时巡视，查看每轮的参考图、实拍照片、变化框与归位结果。 |
| **摄像头管理** · `/cameras` | 添加和重连设备、局域网发现、导入导出配置，按路设置分析采样率与分辨率。 |
| **事件时间线** · `/events` | 通过 SSE 接收新告警，查看快照、录像、规则版本与触发证据，确认告警或标记误报。 |
| **录像回放** · `/playback` | 按摄像头、时段和告警定位录像，跨分段连续播放、显示历史检测框，选取时段拼接导出 MP4。 |
| **看护日报** · `/report` | 按日期查看告警概况、活动分布和热力图，并从最近事件定位录像。 |
| **智能配置** · `/intelligence` | 管理自定义规则、内置告警、区域标定和模型权重。 |
| **数据与存储** · `/data` | 使用清理中心，浏览数据库、媒体对象和 Redis，查看归档、上传与回收进度。 |
| **设置与状态** · `/settings` | 配置通知和登录安全，查看分析会话状态，管理米家接入、摄像头中转和实测档位。 |

### 接入摄像头与区域标定

1. **接入画面。** 本地运行需安装 go2rtc 和 ffmpeg，可用 `MEDIA_GO2RTC_BIN`、`MEDIA_FFMPEG_BIN` 指定路径。海康设备在「摄像头管理 → 手动添加」填写相机 IP、用户名和密码，系统会生成 RTSP 地址并尝试获取画面。高级设置可调整 RTSP 端口、通道和主／子码流。已有视频源地址可选择「自定义视频源」。米家设备在「设置与状态 → 系统设置 → 米家接入」登录并添加，也可在「摄像头管理」批量导入。米家兼容性取决于型号和固件。
2. **确认流参数。** 米家中转支持设备默认档、HD、SD、自动及数字 `subtype=0–5`，也可设置双镜头 `channel` 与 Hub 子设备 `subdid`。「检测可用档位」会尝试候选档并显示实测分辨率、帧率、编码和接收速率，点击「应用此档」才会修改正式配置。每路摄像头的分析画质和帧率单独设置，直播与录像沿用接入画质。[档位实测与验收说明](docs/features/cameras/xiaomi-stream-probe-implementation.md)
3. **标定看护区域。** 到「智能配置 → 区域标定」保存参考底图、预置位和区域多边形。云台控制需要可达的 ONVIF 服务（`MEDIA_ONVIF_BASE`），移动后按提示更新标定。标定历史支持预览、与当前配置对比、将旧版发布为新版本，以及清理历史版本。页面会区分已生效与已保存、待自动重试的标定。

米家登录态加密写入共享数据库。备份和恢复时需一并保管有效的 `MEDIA_MI_CREDS_KEY`，未配置独立密钥时需保管用于派生的 `MEDIA_SIGN_SECRET`。数据库中尚无米家凭据时，服务启动会尝试导入旧 JSON 登录态。摄像头导出及运行时 `go2rtc.yaml` 可能含设备凭据。[米家接入与凭据迁移](docs/operations/runbook.md#22-接入真实米家rtsp-摄像头与-go2rtc--ffmpeg)

### 智能巡视

1. 打开侧栏「智能巡视」，选择支持预置位转动的摄像头，设置巡视点位、停稳时间和看护位。
2. 点击「立即巡视」，在记录里核对并确认首次拍到的视角。后续巡视按计划使用固定标准图或该点位最近一张有效照片做对比，可筛选有变化的轮次并并排查看照片和变化框。
3. 确认点位、归位和对比结果后，可按需启用定时巡视。看护位需通过视角核验，取景与旧标定底图不匹配时，区域规则会暂停应用。

基础巡视使用 CPU 和 OpenCV 完成画面对齐与差分。可选视觉模型复核默认关闭，可在确实需要判断新增物品等情况时单独配置。[巡视配置与模型复核](docs/operations/runbook.md#智能巡视)

### 检测与告警

- **内置告警**覆盖跌倒、久卧、长时间静止、区域入侵等场景，可调告警级别、阈值和冷却时间。启用相应模型后可使用烟火、声音等检测能力。
- **自定义规则**支持按人或猫狗、姿态属性、区域进入／离开／连续驻留、时间窗口内命中次数及生效时段配置。规则页呈现依赖能力、暂停原因和版本，支持用已保存的历史检测只读试运行。试运行的结果取决于查询区间内可用的检测记录。[规则语义与实现](docs/features/alerts/custom-alert-rules-implementation.md)
- **通知投递**支持控制台日志、通用 Webhook、飞书和 QQ 官方机器人。外部通知可发送测试消息、查看投递记录，告警通知通过数据库队列投递并重试。

#### 配置 QQ 机器人

1. 在 QQ 开放平台创建机器人，获取 AppID 与 AppSecret，开启 WebSocket 事件订阅，以及群 @ 机器人消息或单聊消息事件。
2. 打开「设置与状态 → 系统设置 → 通知渠道」，启用「QQ 官方机器人」，填入 AppID 与 AppSecret，再选择群聊或私聊。通过「绑定 QQ 接收对象」按提示发送绑定消息，也可直接填写目标 OpenID。
3. 保存后在「测试与投递记录」发送测试通知或测试图片，查看投递结果。

启用 QQ 群聊后，同一群还会收到服务启动、正常下线和发布健康检查通过的通知。运维消息不受告警静默时段和等待抓拍设置影响。正常下线由 BFF 在处理停止信号时发出，断电或强制终止时服务无法自行发送。

可随告警发送摄像头抓拍。新告警的详情页与 QQ 使用同一张图片。启用「抓拍图上标注检测框」后，若触发告警的分析帧仍在内存，就用该帧的实际检测坐标标注。原帧已经过期时，可使用无框抓拍。普通抓拍模式下，缺图或图片上传失败时可投递文本。开启「等待抓拍就绪再发送 QQ 告警」后，等待上限为 15 分钟，超时会标记投递失败，图片可用后可重试。[QQ 开放平台机器人文档](https://bot.q.qq.com/wiki/develop/api-v2/)

### 模型与推理后端

打开「智能配置 → 模型管理」，可按 **Analyzer 所在机器**的系统下载人员／宠物和姿态权重，查看进度和校验结果。下载后「重载分析会话」即可让正在运行的分析使用新权重。源码和镜像均不包含模型权重，启动时需使用已有权重或在页面下载。

| 模型文件 | 能力 | 准备方式 |
| --- | --- | --- |
| `yolov8n.onnx` | 人、猫、狗检测及目标跟踪 | 页面下载或手动放入模型目录 |
| `yolov8n-pose.onnx` | 人体关键点、姿态与跌倒几何判断 | 页面下载，可选全精度或量化预设 |
| `fall_stgcn.onnx` | 时序骨架跌倒分类 | 手动准备，缺失时回退到可用的姿态几何判断 |
| `fire-smoke-yolov8n.onnx` | 火焰、烟雾 | 手动准备 |
| `yamnet.onnx` 与 `yamnet_class_map.csv` | 哭声、尖叫、报警声、玻璃破碎等声音 | 手动准备，同时需要音轨和 ffmpeg |

本地默认模型目录为 `./models`，可用 `ANALYZER_MODEL_DIR` 覆盖。默认使用 ONNX Runtime，macOS 在可用时优先 CoreML，其他平台默认用 CPU。Linux Intel 核显可用下文的 OpenVINO 部署。模型加载状态见「设置与状态 → 分析服务」。[模型来源、兼容性与许可证](docs/reference/models.md)

## 配置与部署

配置从 [公开模板](deploy/.env.example) 生成到私有 `.env`，初始化脚本会写入随机签名密钥。

分享配置时使用公开模板和占位值。真实部署地址、账号口令、机器人凭据、摄像头导出和媒体文件保存在私有环境。

| 用途 | 配置要点 |
| --- | --- |
| **数据库** | 默认 SQLite WAL，`BFF_DB_PATH` 和 `MEDIA_DB_PATH` 必须指向同一文件。改用 PostgreSQL 时，将两端的 `*_DB_DRIVER` 设为 `postgres`，两端的 `*_DATABASE_URL` 指向同一数据库。目标库会自动建表，已有 SQLite 数据需另行迁移。 |
| **Redis** | 本地使用 BFF 内嵌内存服务，标准 Compose 使用容器内的 Redis 7。本地改用外部 Redis 时关闭 `BFF_EMBEDDED_REDIS`，为 BFF 与 analyzer 配置同一实例和 DB；Compose 接入外部 Redis 需同步覆盖服务环境。 |
| **本地与 S3 存储** | 默认 `MEDIA_STORAGE=local`。切到 `s3` 后填写 `MEDIA_S3_*` 的 Endpoint、Bucket、区域、访问密钥及可选前缀，存储服务需单独提供。浏览器需要能访问预签名 URL 中的地址。 |
| **浏览器播放** | `BFF_MEDIA_PUBLIC_BASE` 和 `MEDIA_PUBLIC_BASE` 用于配置公开媒体地址，填写浏览器可达的入口。局域网部署还可设置 `MEDIA_WEBRTC_CANDIDATE` 为宿主机可达地址与端口。 |
| **分析输入** | `ANALYZER_TARGET_FPS` 默认 5 FPS，可按路配置分析帧率和分辨率。摄像头上线验收时可将 `MEDIA_MOCK_FALLBACK`、`ANALYZER_MOCK_FALLBACK` 设为 `false`，便于区分实际断流与演示画面。 |
| **登录与服务认证** | 登录默认有效 30 分钟，可在「登录安全」设为 1～1440 分钟。内部服务令牌默认从密钥派生，拆分部署时也可显式配置。BFF 与 media 的媒体签名密钥、直播令牌密钥两组分别要一致。 |

标准 Compose 默认将网页、BFF HTTP（8080）、media HTTP（8091）和 WebRTC（8555 TCP/UDP）绑定到 `127.0.0.1`。需要局域网访问时设置 `BUTLER_BIND_HOST`，同步检查浏览器可达的媒体地址。HTTPS 终止反代部署设置 `BFF_COOKIE_SECURE=true`、保留请求 Host，并为 SSE 关闭缓冲。内部 gRPC 使用明文，部署在受信任网络内。[网络、凭据和部署说明](docs/operations/runbook.md)

### Linux Intel 核显

Intel 部署使用独立的 Compose 覆盖文件，以 OpenVINO 在核显上推理，并连接外部 PostgreSQL 和带密码的 Redis。准备 Linux Intel 渲染节点（默认 `/dev/dri/renderD128`）与支持 `!reset`、`!override` 的 Docker Compose。可通过 `BUTLER_GPU_DEVICE` 指定其他渲染节点。

配置默认放在 `/data/ding-butler/.env`，媒体与模型分别持久化在同目录的 `media/`、`models/` 中。首次部署在主机创建这些目录，用 `python3 scripts/init_env.py --output /data/ding-butler/.env` 生成配置，再填写 `BFF_DATABASE_URL`、`MEDIA_DATABASE_URL`，以及 BFF 和 analyzer 的 Redis 地址、密码与 DB。

media 使用宿主机网络接入米家摄像头，内部 RTSP 绑定 Docker 网桥地址。启动器自动识别网桥，也可在运行前导出 `BUTLER_MEDIA_BRIDGE_IP` 指定。`BUTLER_BIND_HOST` 控制 Web、BFF 和 analyzer 的端口发布地址。

```bash
./deploy/compose-intel.sh up -d --build
./deploy/compose-intel.sh ps
./deploy/compose-intel.sh exec -T analyzer python -m analyzer.gpu_check
```

核显检查会打印 GPU 设备名并试跑已安装的模型，缺少的模型会逐项提示。已有远端部署可从源码目录执行 `./deploy/publish-intel.sh user@host`。发布按服务复用本地镜像，缺少基础镜像时才通过加速器或原仓库拉取，服务就绪后切换发布目录。[Intel 部署与更新说明](docs/operations/runbook.md#intel-核显与外部中间件)

## 数据保留与清理

### 连续录像与事件视频

- **连续录像**默认保留视频原码，分段目标为 60 秒。可在「设置与状态 → 媒体处理」改为 H.264 兼容模式，或设置 5–120 秒的分段时长。保存值优先于 `MEDIA_RECORD_SEGMENT_SEC` 和 `MEDIA_RECORD_REQUIRE_H264`，在线录制会重新连接以使用新设置。RustFS / S3 按已闭合分段归档，上传失败的本地文件留待重试。
- **事件回放**按告警保存的摄像头与发生时间定位连续录像。需要单独的视频文件时，可在回放页选取时间范围导出。HEVC 播放需设备支持，手动导出生成 H.264。
- **每日静默**在「告警规则」中设置，按北京时间执行。选择暂停分析可释放推理资源，也可仅暂停告警并保留检测记录。两种方式均继续录像。
- **独立保留期**默认本地 120 分钟（`MEDIA_RECORD_RETAIN_MIN`），S3 连续录像归档 7 天（`MEDIA_RECORD_ARCHIVE_RETAIN_DAYS`）。可在「录像管理与上传」调整本地时间，保存值优先。S3 模式的独立本地缓存回收只处理已确认归档的副本，上传失败的录像留待重试。

[录像合并与资源评估](docs/features/storage/recording-consolidation.md)

### 清理中心

从「数据与存储 → 清理中心」进入。旧版事件页的「清空全部事件」已由清理中心取代。

| 入口 | 影响范围与操作方式 |
| --- | --- |
| **统一数据清理** | 用同一截止时间预览数据库、本地媒体及临时文件、已配置的 RustFS / S3 对象。保留期为 1～87600 小时，默认 3 小时。确认后在后台执行，失败或中断时可在任务仍可用时沿用原截止时间继续。 |
| **连续录像清理** | 选当前或全部摄像头，以小时或天设置保留期，预览后创建后台任务。范围包括候选录像、归档及相应回放索引。关闭页面后任务继续，可手动停止。任务中断后需重新预览剩余范围。 |
| **数据库** | 按范围预览并删除原始检测或已完成历史。删除记录会影响历史叠框和日报数据，图片和视频实体可到「对象存储」清理。 |
| **对象存储** | 按目录浏览对象、占用及保护原因，预览后回收过期且无引用的项目媒体。连续录像通过专门入口处理，版本化对象的历史版本由存储端管理。 |
| **Redis** | 查看键空间、类型和 TTL，按批预览清理规则时间窗、冷却与近期检测缓存。租约、运行锁和检测 Stream 受保护。 |

**统一自动清理默认关闭。** 启用后由 media 每 5 分钟按统一保留期运行，并接管数据库历史、录像缓存和连续归档的独立回收。进行中的通知与剪辑、仍有引用的媒体、标定底图等受保护。统一策略按同一窗口回收符合条件的本地媒体，因此未归档的过期录像也可能进入清理范围。关闭后恢复各模块的独立保留设置。[数据保留与统一清理手册](docs/operations/runbook.md#统一手动和自动清理) · [录像后台任务说明](docs/features/storage/cleanup-redesign.md)

## 架构与目录

```mermaid
flowchart LR
    Camera["RTSP / 米家摄像头"] --> Media["media · 中转 / 录制"]
    Media --> Analyzer["analyzer · 解码 / 推理"]
    Analyzer --> Redis[("Redis Stream")]
    Redis --> BFF["bff · 规则 / 事件 / 通知"]
    Web["web · Vue 控制台"] <-->|"HTTP / SSE"| BFF
    Web -->|"直播 / 回放"| Media
    BFF -->|"会话编排"| Media
    BFF -->|"会话编排"| Analyzer
    BFF --> DB[("SQLite / PostgreSQL")]
    Media --> DB
    Media --> Storage[("本地文件 / S3")]
```

| 目录 | 内容 |
| --- | --- |
| [`web/`](web/) | Vue 3、TypeScript、Vite、Pinia 和 ECharts 控制台 |
| [`bff/`](bff/) | Go API、鉴权、流会话、规则、事件与通知、数据库迁移 |
| [`media/`](media/) | Go 媒体网关、go2rtc、米家与 ONVIF、录像、抓拍、签名与存储 |
| [`analyzer/`](analyzer/) | Python 解码与检测、跟踪、模型管理和 Redis 发布；含生成的 Python 协议代码 |
| [`api/`](api/) | Protobuf / gRPC、生成的 Go 协议代码、OpenAPI 和 JSON Schema |
| [`deploy/`](deploy/) · [`scripts/`](scripts/) | 镜像与 Compose 配置、环境初始化、启动、构建和发布脚本 |

## 开发与排查

### 检查与构建

| 命令 | 用途 |
| --- | --- |
| `make dev-check` | 构建 Go 服务，预检配置、端口与依赖，随后退出。 |
| `make test` | 运行 media、BFF、analyzer、Web 和脚本测试。 |
| `make web-build` / `make build` | 分别构建前端到 `web/dist/`、Go 二进制到 `bin/`。 |
| `make build-cross` | 把 Linux / macOS 的 amd64、arm64 和 Windows amd64 Go 二进制输出到 `dist/`。已有前端构建产物会一并复制，Python、模型与媒体工具另行部署。 |
| `make proto` | 重新生成 Go 和 Python 协议。需先安装 `protoc-gen-go`、`protoc-gen-go-grpc` 及 Analyzer 开发依赖。 |

### 常见问题

| 现象 | 先检查什么 |
| --- | --- |
| 控制台打不开或 SSE 一直重连 | 检查 BFF 是否启动、登录是否过期，以及反代是否允许 `/api/events/stream` 长连接。 |
| API 正常但直播、图片或录像打不开 | 检查浏览器到 media 或对象存储的连通性、公开地址、签名有效期和 BFF／media 的配对密钥。 |
| 新录像可播，部分老录像无法播放 | 检查文件编码与浏览器的 HEVC 支持。默认沿用源编码，可在「媒体处理」设置新录像的兼容模式，或把指定时间段导出为 H.264。 |
| 分析显示降级或没有检测框 | 到「分析服务」确认对应检测器已加载、当前会话正在运行，并检查摄像头画质、音轨和标定状态。 |
| 刚发生的告警暂时无法定位录像 | 等待当前分段闭片后刷新。历史告警请检查对应摄像头的录像覆盖范围和保留期。 |
| 部署启动失败 | 本地执行 `make dev-check`。标准 Compose 可用 `docker compose --env-file .env -f deploy/docker-compose.yml logs --tail=100 bff media analyzer` 查看各服务的启动日志。 |

本地三个后端的 `/healthz` 和 `/metrics` 默认可从 BFF（8080）、media（8091）、analyzer（8092）端口访问。登录后也可用 `/api/system/status` 查看依赖状态。各服务启动日志会显示脱敏后的有效配置与依赖检查结果。

### 提交前

源码仓库存放公开模板与脱敏示例。私有 `.env`、摄像头导出、媒体、数据库、模型和运行日志应保存在本机或私有存储。提交前可用以下命令检查源码与暂存内容，检查器仅报告命中的文件位置和类别。

```bash
make install-hooks
make release-check
python3 scripts/check_release.py --staged
```

需要审计历史时运行 `python3 scripts/check_release.py --history HEAD`。

## 文档与许可

从[文档索引](docs/README.md)进入开发、运维、配置、功能与历史资料。浏览器 API 见 [BFF OpenAPI](api/openapi/bff.yaml) 和[控制台接口索引](docs/reference/frontend-api-coverage.md)。

项目源码采用 [MIT License](LICENSE)。第三方依赖、工具、模型与训练数据适用各自的许可证。

本项目的家庭视觉看护构想来自 [JuneYaooo/caregiving-eye](https://github.com/JuneYaooo/caregiving-eye)，感谢原作者的开源分享。
