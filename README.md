<p align="center">
  <img src="icon/Logo.svg" alt="Ding-Butler logo" width="180">
</p>

<h1 align="center">Ding-Butler</h1>

Ding-Butler 是一个面向家庭摄像头的本地看护系统，适用于家庭安全、老人看护与宠物观察。项目采用 Go / Python 服务与 Vue 管理界面，串联摄像头接入、视频录制、视觉分析和告警研判，支持 RTSP、米家设备接入、事件时间线、录像回放和区域标定。

默认以 SQLite WAL 保存业务数据，也可选择 PostgreSQL，以 Redis Stream 传递检测事件。媒体默认保存在本机，也可接入 RustFS、MinIO 等兼容 S3 的对象存储。仓库中的连接配置只提供本地示例；真实账号、数据库、录像和设备凭据应保存在仓库之外或被忽略的本地配置中。

**创意来源与致谢**：Ding-Butler 的创意来源于开源项目 [JuneYaooo/caregiving-eye](https://github.com/JuneYaooo/caregiving-eye)。本项目参考其家庭视觉看护思路，对部分功能和实现进行了重写，并围绕当前的 Go / Python 服务架构、Vue 管理界面、录像回放与事件告警持续迭代。感谢原作者的开源分享。

## 已实现的功能

- **实时看护**：切换摄像头、获取直播令牌、抓拍、显示检测框，独立开启或停止分析；支持在家、无人值守、宠物和夜间模式。
- **摄像头管理**：新增、编辑、删除、重连，导入导出设备配置，局域网发现，以及米家登录和设备查询。
- **云台与标定**：通过 ONVIF 服务移动云台和管理预置位；保存归一化区域多边形、参考底图及标定版本。云台移动后使旧标定失效。
- **检测与告警**：人、猫狗、姿态和轨迹分析；跌倒、久卧、长时间静止、区域停留、入侵等规则；按规则调整级别、冷却时间和阈值。烟火和音频检测需要额外模型。
- **自定义规则**：智能配置 → 自定义规则可组合现有检测能力，按猫/狗筛选并配置区域进入、离开、连续驻留、窗口命中、姿态阈值和生效时段；显示实际能力状态、规则修订、告警证据和只读历史试运行。详见 [一期实施记录](docs/custom-alert-rules-implementation.md)。
- **事件与通知**：SSE 实时推送、事件确认与误报标记、快照、事件视频归档；支持控制台、通用 Webhook 和飞书通知，失败重试与 Outbox 持久化。
- **录像回放**：分段录像、按时间和事件定位、连续播放、历史检测框，以及事件前后各 25 秒的视频导出；支持 RustFS / S3 自动归档、历史录像批量补传，并可按摄像头和保留小时数预览、确认清理录像文件及回放索引。
- **统计与运维**：日报、活动热力图、服务状态、HTTP 健康检查和 Prometheus 文本指标。
- **模型管理**：页面识别 Analyzer 系统并选择下载预设，支持兼容权重下载、进度与失败重试、SHA-256 / ONNX 校验，以及重载当前分析会话。

演示模式可以使用 `mock://` 流生成合成画面，便于没有摄像头时检查界面和服务链路。真实识别能力取决于已加载模型、摄像头画质和区域标定。

## 架构与目录

```mermaid
flowchart LR
    Camera[摄像头] --> Media[media · go2rtc / ffmpeg]
    Media --> Analyzer[analyzer · ONNX Runtime]
    Analyzer --> Redis[(Redis Stream)]
    Redis --> BFF[bff · 规则 / API / 通知]
    BFF <--> Media
    BFF <--> Analyzer
    BFF <--> DB[(SQLite / PostgreSQL)]
    Media <--> DB
    Media --> Files[本地文件 / S3 对象存储]
    Web[web · Vue 控制台] <--> BFF
    Web --> Media
```

| 目录 | 内容 |
| --- | --- |
| `api/` | Protobuf / gRPC、OpenAPI、JSON Schema 和已生成的 Go / Python 代码 |
| `bff/` | Go HTTP / SSE API、会话鉴权、SQLite / PostgreSQL、流会话编排、规则、通知、日报、数据库管理 |
| `media/` | Go 媒体网关、go2rtc 管理、米家接入、ONVIF、录制、抓拍和签名 URL |
| `analyzer/` | Python 解码、跟踪、姿态与多模态检测，Redis 事件发布 |
| `web/` | Vue 3、TypeScript、Vite、Pinia、ECharts 控制台 |
| `deploy/` | Dockerfile、Compose 和无真实凭据的环境变量模板 |
| `models/` | 本地推理模型目录，模型文件单独准备 |
| `scripts/` | 本地启动、跨平台构建、协议生成辅助和检查脚本 |
| `docs/` | 架构、契约和运行手册 |

`data/`、`bin/`、`dist/`、`.gocache/`、虚拟环境和前端依赖均为本地生成目录，不应提交。BFF 和 media 必须使用相同数据库类型，指向同一个 SQLite 文件或 PostgreSQL 数据库。默认 Compose 使用共享数据卷保存 SQLite；选择 PostgreSQL 时需自行提供数据库服务。

## 环境要求

| 组件 | 要求 |
| --- | --- |
| Go | **1.26+**，与根目录 `go.work` 及 Docker 构建镜像保持一致 |
| Python | 3.9+，建议 3.11；使用独立虚拟环境 |
| Node.js | 建议 22 LTS；依赖使用 `web/package-lock.json` 安装 |
| Redis | 本地演示可用 BFF 内嵌内存服务；长期运行使用 Redis 7 |
| go2rtc / ffmpeg | 真实摄像头转发、录像与完整事件视频所需；Compose 镜像已包含 |
| Docker | 容器运行需 Docker Engine / Desktop 与 Compose v2 |

以下本地命令按 macOS / Linux 编写。Windows 可使用 WSL；交叉编译脚本也能生成 Windows 的 Go 二进制，但 Python、模型及媒体工具仍需单独部署。

## 本地运行

在仓库根目录执行：

```bash
# 1. 创建 Python 环境并安装服务、测试和协议生成依赖
python3 -m venv analyzer/.venv
analyzer/.venv/bin/python -m pip install --upgrade pip
analyzer/.venv/bin/python -m pip install -e './analyzer[dev]'

# 2. 从模板生成本地配置与随机签名密钥
python3 scripts/init_env.py

# 3. 安装和构建前端
cd web
npm ci
npm run build
cd ..

# 4. 启动 BFF、media、analyzer（启动器会构建 Go 服务）
make dev
```

打开 [本地控制台](http://127.0.0.1:8080)，首次使用账号 `admin` 和初始口令 `123456` 登录，然后按页面提示立即设置新口令。口令哈希存放在配置的数据库中，后续可在「设置与状态」修改。初始数据库会创建 `cam1` 演示流；按 `Ctrl+C` 停止启动器及其子进程。在 macOS/Linux 上，启动器会清理整个进程组（包括 `go2rtc`、`xiaomi-onvif`、`ffmpeg` 等后代），等待最多 5 秒后强制结束仍未退出的进程组；构建阶段中断也会执行清理。`.env` 覆盖模板中的对应项，显式导出的进程环境变量优先。

**启动诊断由服务自身输出。** BFF、media、analyzer 启动时分别在自己的日志中记录 PID、运行时版本、工作目录、解析后的有效配置及 `environment` / `default` / `derived` 来源；账号、口令、签名密钥、Token、连接串中的凭据均打码，只列出本服务使用的配置。直接运行二进制、`python -m analyzer.server`、Compose 或 `make dev` 均会输出这些日志；配置校验失败时也能看到脱敏后的配置。数据库和 Redis 检查由服务自身执行并记录目标、结果、耗时及安全的错误类别。

`make dev` 另外检查 HTTP/gRPC/内嵌 Redis 端口及服务配置是否一致，端口冲突会尽可能显示占用进程的 PID。所有新进程存活、各自配置地址的健康检查通过且 analyzer 能连接 Redis 后才输出 `stack ready`。失败时启动器输出服务名、PID、退出码/信号、运行时间与最近日志并清理本次进程。

仅检查可运行 `make dev-check`，它构建二进制并调用各服务的只读预检，不启动服务、不迁移数据库。直接运行时，注入配置后也可执行 `bin/bff --check`、`bin/media --check`、`analyzer/.venv/bin/python -m analyzer.server --check`（需设置 `PYTHONPATH=analyzer`）。PostgreSQL 检查有 5 秒连接超时，失败输出 SQLSTATE 或网络、TLS、认证类别；SQLite 新库及尚未启动的内嵌 Redis 延后到正式启动时检查。BFF 的 HTTP 监听或 Redis 检查失败会退出，内嵌 Redis 端口被占用时需修正配置或停止已有实例。

`init_env.py` 从 `deploy/.env.example` 生成权限为 `0600` 的根目录 `.env`，为服务签名密钥生成随机值，且拒绝覆盖已有配置。管理员口令首次登录后必须修改，并以哈希形式保存在数据库中。手动更换签名密钥时，可用 `openssl rand -hex 32` 生成，并保证下面两组值各自一致：

- `BFF_MEDIA_SIGN_SECRET` = `MEDIA_SIGN_SECRET`
- `BFF_LIVE_TOKEN_SECRET` = `MEDIA_LIVE_TOKEN_SECRET`

「设置与状态 → 登录安全」可设置登录有效期，默认 30 分钟，可配置为 1～1440 分钟（最长 24 小时）。按登录时间绝对计时，后台轮询、SSE 和播放不会续期；改密或保存登录有效期会重新签发当前会话。期限收紧也作用于已有会话，期限延长不会恢复已失效会话。会话以随机令牌登录，数据库仅保存令牌哈希；退出会撤销服务端记录，前端同步清理数据和关闭连接。升级前的旧版 Cookie 需要重新登录。

`BFF_SESSION_SECRET` 使用独立随机值。默认 `BFF_AUTH_OPTIONAL=false`，启用登录；设置为 `true` 会跳过登录，仅用于可信环境内的本地演示。

BFF → media / analyzer 的 gRPC 及管理 HTTP、media → analyzer 的快照调用均要求服务令牌。默认从已有随机密钥按用途派生，现有 `.env` 无需添加令牌即可使用；独立部署可配置匹配的 `BFF_MEDIA_SERVICE_TOKEN` / `MEDIA_SERVICE_TOKEN`，及 `BFF_ANALYZER_SERVICE_TOKEN` / `ANALYZER_SERVICE_TOKEN` / `MEDIA_ANALYZER_SERVICE_TOKEN`，显式令牌至少 32 字符。三个服务应同时更新重启。内部端口保持本机或容器私网访问；服务令牌不提供传输加密。直播 Token 约束新请求及 MP4/MJPEG 连接期限；已建立 WebRTC 媒体连接和已签发文件/S3 URL 仍分别遵循连接生命周期、签名有效期。

对外 HTTPS 反向代理部署应设置 `BFF_COOKIE_SECURE=true`；BFF 直连 HTTPS 自动设置 Secure。反代须保留浏览器 `Host`（含端口），写操作校验请求来源；登录连续失败每个直连来源五分钟最多 10 次，反代后的客户端共享该来源限额。

Go 服务启动前会校验配置：签名密钥至少 32 字符，不能使用 `change-me` / `replace-me` 占位值。管理员口令由数据库管理；新口令需为 12–72 字节。直接运行 Go 二进制不会自动读取 `.env`，需自行注入环境变量；推荐使用启动器或 Compose。配置不完整会在连接数据库和中间件前退出。

本地开发前端时，另开终端运行：

```bash
cd web
npm run dev
```

这个 Vite 进程需要在对应终端按 `Ctrl+C` 单独停止。

访问 [Vite 开发页面](http://127.0.0.1:5173)，其 `/api` 请求会代理至本机 BFF。前端使用 `VITE_API_BASE` 配置 API 前缀，默认 `/api`；需要覆盖时通过构建进程环境或被忽略的 `web/.env.local` 设置。仓库根目录 `.env` 不会由 Vite 自动加载；所有 `VITE_*` 值会编入浏览器资源，不能放入密钥。

## 配置说明

完整配置项见 [`deploy/.env.example`](deploy/.env.example)，实际值只写入被忽略的根目录 `.env`。

| 用途 | 关键变量 | 说明 |
| --- | --- | --- |
| 数据库类型 | `BFF_DB_DRIVER`、`MEDIA_DB_DRIVER` | 默认 `sqlite`；切换为 `postgres` 时两个服务保持一致 |
| SQLite | `BFF_DB_PATH`、`MEDIA_DB_PATH` | 两个服务指向同一个 SQLite 文件 |
| PostgreSQL | `BFF_DATABASE_URL`、`MEDIA_DATABASE_URL` | 两个服务连接同一数据库，支持 PostgreSQL URL 或 lib/pq 连接串 |
| Redis | `BFF_EMBEDDED_REDIS`、`BFF_REDIS_ADDR`、`ANALYZER_REDIS_ADDR` | 真实 Redis 设置 `BFF_EMBEDDED_REDIS=false`；两个客户端使用同一实例与 DB |
| Redis 认证 | `BFF_REDIS_PASSWORD`、`ANALYZER_REDIS_PASSWORD` | 需要认证时保持一致，仅本地保存 |
| 服务调用 | `BFF_MEDIA_GRPC`、`BFF_ANALYZER_GRPC`、`BFF_ANALYZER_HTTP`、`BFF_MEDIA_INTERNAL_BASE`、`MEDIA_ANALYZER_HTTP` | 服务之间可访问的地址；BFF 通过 Analyzer HTTP 管理权重下载 |
| 浏览器播放 | `BFF_MEDIA_PUBLIC_BASE`、`MEDIA_PUBLIC_BASE` | 浏览器能够访问的媒体服务地址；不能填写仅容器可解析的主机名 |
| 内部 RTSP | `MEDIA_INTERNAL_RTSP`、`MEDIA_ADVERTISED_RTSP_BASE` | 前者是监听地址；跨容器运行时后者使用 `rtsp://media:8554` |
| 媒体工具 | `MEDIA_GO2RTC_BIN`、`MEDIA_FFMPEG_BIN` | 安装位置对应的可执行文件路径 |
| 云台 | `MEDIA_ONVIF_BASE` | 可访问的 ONVIF 服务基址 |
| 录像分段 | `MEDIA_RECORD_DIR`、`MEDIA_RECORD_SEGMENT_SEC` | 默认 5 秒短段即时回放，后台无重编码合并为约 10 分钟一条保存 / 归档 |
| 录像本地缓存 | `MEDIA_RECORD_RETAIN_MIN` | 默认 120 分钟；本地模式为环形保留期，S3 模式只回收已成功上传的本地缓存，上传失败的录像保留 |
| 连续录像云归档 | `MEDIA_RECORD_ARCHIVE_RETAIN_DAYS` | 默认 7 天；S3 模式管理云端连续录像保留期，与本地缓存分钟数分别配置 |
| 演示降级 | `MEDIA_MOCK_FALLBACK`、`ANALYZER_MOCK_FALLBACK` | 真实部署建议均为 `false`，以便断流时暴露故障 |
| 推理 | `ANALYZER_MODEL_DIR`、`ANALYZER_TARGET_FPS`、`ORT_THREADS` | 默认模型目录 `./models`，目标采样率 5 FPS |
| 登录与签名 | `BFF_AUTH_OPTIONAL`、`BFF_ADMIN_USER`、各 `*_SECRET` | 管理员口令哈希存入数据库，首次登录强制修改 |
| 米家登录态 | `MEDIA_MI_CREDS_KEY`、`MEDIA_MI_CREDS_PATH` | token 加密存入已配置数据库；独立加密密钥可选，路径仅用于旧 JSON 导入 |

内嵌 Redis 是用于开发的内存 RESP 服务，不提供完整 Redis 的持久化和运维能力。切换外部 Redis 时，分别配置两个客户端的密码及 `BFF_REDIS_DB` / `ANALYZER_REDIS_DB`；不要把带口令的 Redis URL 写进源码。

### PostgreSQL 与数据库管理

已有 PostgreSQL 服务时，在私有 `.env` 中设置 `BFF_DB_DRIVER=postgres`、`MEDIA_DB_DRIVER=postgres`，并将 `BFF_DATABASE_URL`、`MEDIA_DATABASE_URL` 填为同一数据库的连接串，例如 `postgres://your-user:your-password@HOST:5432/DBNAME?sslmode=require`（替换占位符，URL 中的特殊字符需编码）。本机测试可按数据库实际配置使用 `sslmode=disable`。Compose 内的 `HOST` 必须能从容器访问；本机 PostgreSQL 可使用 Docker Desktop 提供的 `host.docker.internal`。

重启 BFF 和 media 后自动初始化表结构；数据库用户需要建表、建索引及读写权限。数据库连接信息仅由服务端读取，前端「数据库管理」显示实际使用的类型。切换后端会使用目标数据库，**不会自动迁移 SQLite 历史数据**；原 SQLite 文件继续保留。详细步骤见 [运行手册](docs/runbook.md#26-postgresql-与数据库管理)。

「数据库管理」提供各表用途、行数、时间范围、数据库大小、分页记录及详情；凭据字段会脱敏。可按保留小时数（1～87600）先预览、再确认清理原始检测或已处理历史。原始检测是持续推理产生的记录，用于回放叠框和日报，数量通常远高于告警。告警、通知历史、抓拍引用和标定版本是不同用途的表，表多不代表数据量大。

自动清理沿用「设置」中的保留天数，处理过期原始检测、已完成通知及过期且未关联事件的媒体引用；已处理告警需在数据库管理中手动选择历史清理。数据库清理只删除记录。连续录像按本地缓存与云端归档的独立保留期管理；独立事件视频和图片可在「对象存储」中回收。SQLite 删除记录后空间可复用，文件大小可能不立即缩小。

「对象存储」和「录像回放」两页均显示“录像管理与上传”，包含实际存储模式、已归档和待上传段数、其他存储配置中的归档段数、云端录像占用及最近上传错误。S3 模式下，新录像先以短段缓存供即时回放，后台无重编码合并为约 10 分钟一条后自动上传，历史本地录像也会由后台合并补传；可点击「上传现有录像到 RustFS / S3」立即处理一批，每次最多 100 段，有剩余时再次点击。按钮始终可见，本地模式、接口不可用或没有待上传录像时会说明禁用原因。此处上传系统已有录像，不提供外部文件导入。上传失败会保留本地录像，以便恢复后重试。

两页的「清理历史录像」均可选择当前或全部摄像头及保留小时数（1～87600，默认 168 小时），预览整个范围的候选数量、预计释放空间和保护数量后，一次确认即可自动分批清理全部候选，并显示累计进度。预览会固定时间边界和候选身份，后续新产生或变更的录像不会加入本次清理。对象存储页默认全部摄像头，回放页默认当前回放摄像头；上传始终处理全部摄像头的待上传分段，不受清理或回放筛选影响。可停止后续批次；停止、关闭页面、预览过期或重启 media 后，剩余录像需重新预览确认。每个预览或续批令牌五分钟有效、单次使用，执行后续批次时刷新有效期。本地每个内部执行块最多 1,000 段、RustFS / S3 最多 500 段，并按运行时间提前返回；这是应用内部的处理块大小，一次清理的总量不受 500 条限制。

本地模式清理本地文件，S3 模式清理对应云端对象及本地缓存，并一同清理 `segments` 索引和临时回放引用。执行时逐项复核文件、对象身份和业务引用；变化对象跳过，对象或文件删除失败时保留索引，页面汇总失败数量，检查原因后重新预览重试。正在生成事件片段所需的录像、标定引用及事件关联素材受到保护，自动录像清理也遵循这些保护。独立的事件图片和片段仍通过历史记录清理后，再到对象存储页回收。

### 对象存储与 Redis 管理

「对象存储」（`/storage`）按真实文件夹逐层展示当前本地或 S3/RustFS 的项目媒体，点击文件夹后读取直属文件和子目录，并显示文件夹递归占用、文件大小、修改时间和引用保护原因；S3 只查看配置的 bucket 与 prefix。目录大小未统计完整时显示已统计下限。选择保留天数（1～3650）后，先预览，再确认清理旧的未引用媒体。标定底图、环形录像、连续录像归档、未知文件和仍被数据库引用的媒体受到保护；连续录像通过录像管理单独清理。“未知用途”指路径或命名未匹配媒体规则，不代表数据库缺记录；“受保护”指本次通用清理保留，具体原因显示在文件行。数据库引用检查失败时停止清理。预览五分钟有效、单次使用，执行时重新检查文件是否被修改或引用。大目录采用有界扫描，页面会注明统计是否完整；可用「继续扫描下一批」越过受保护文件，分批处理后续对象。S3 模式只清理对象存储，不同时删除本地媒体副本；版本化桶只删除已确认版本，旧版本可能重新出现，完整回收历史版本仍需存储端生命周期策略。

「Redis 管理」（`/redis`）显示当前 DB 的键总数及项目命名空间分布，支持按键名前缀分页查看类型、TTL 和条目数，值预览隐藏原始内容。清理只针对规则时间窗、冷却和近期检测缓存，先预览再确认，单批最多 200 个键；预览后发生变化的键会跳过。可用「继续扫描下一批」越过无候选或过大的缓存。租约、分析开关、会话、运行锁和 `detection.events` 全部保留，不执行清空数据库或全实例操作。内嵌与外部 Redis 7 均支持；清理缓存会重置相应规则的短期判断窗口，可能提前再次触发通知。

两个管理页沿用控制台登录鉴权，连接凭据只由服务端读取；管理页删除操作须预览确认。连续录像的后台归档与保留期回收按媒体服务配置自动运行。BFF 与 media 需同时更新后重启。

### 接入摄像头

1. 安装 go2rtc、ffmpeg，在 `.env` 中填写其路径，重启服务。
2. 在「摄像头管理」中新增 RTSP 源；米家设备通过「设置与状态」登录后查询并添加。设备兼容性取决于具体型号和固件，不保证所有米家摄像头均可接入。
3. 在「区域标定」中保存底图及需要的区域，确认分析已开启，再检查事件时间线与系统状态。
4. 云台移动后重新标定。设备导出文件可能含 RTSP 认证信息，不可上传。

米家登录态由 media 使用 AES-GCM 加密，保存到当前 SQLite/PostgreSQL 的 `mi_account_credentials` 表；包含续期和设备访问所需的 token，不保存小米账号密码。该表不在控制台数据库浏览或清理范围内。已有 `data/mi_creds.json`（可用 `MEDIA_MI_CREDS_PATH` 指定）会在数据库尚无凭据时于启动导入，成功后删除旧文件，后续登录和续期只更新数据库。数据库已有凭据时以数据库为准，更新账号请在控制台登录。

「摄像头管理」页会展开显示各摄像头的流与分析设置。小米摄像头通过「打开中转设置」进入「设置与状态 → go2rtc 与米家」，可选设备默认、HD、SD、自动和数字 `subtype=0–5`，设置双镜头 `channel` 与 Hub 子设备 `subdid`，并查看设备型号、实际注册 subtype、源/输出轨道、内部 RTSP 的实测分辨率、编码、像素格式和帧率。清晰度数字因型号而异，应以实测参数为准；切换会重连该摄像头的录制和正在运行的分析，已停止的分析保持停止。每台摄像头还可独立设置送分析画质（原始、1080p、720p、480p、360p 上限）和帧率；缩放只应用于分析输入与 JPEG 分析预览，不改变直播和录像源画质。MP4 直播只做转封装，不缩放视频。实测内部 RTSP 参数需要 `ffprobe` 或 `ffmpeg`，不可用或探测超时会显示原因，不会虚报分辨率。

在中转设置中点击「检测可用档位」，会串行实测十个 subtype 候选，显示进度、实际分辨率/编码/帧率、声明码率和包含音频及传输开销的平均接收速率，支持取消和查询重试。检测约需 2–4 分钟，不保存候选或主动重连正式流；只有点击成功行的「应用此档」才保存该档与检测时固定的通道设置。检测会增加设备连接，单会话型号可能拒绝附加连接或影响当前画面；超时/连接失败只代表本次未能验证。需要已启用且在 media 注册的真实米家流，不生成演示检测结果。详见[检测设计](docs/xiaomi-stream-probe-design.md)与[实现及验收步骤](docs/xiaomi-stream-probe-implementation.md)。更新后需重新构建前端并重启 BFF、media。

`MEDIA_MI_CREDS_KEY` 可设置至少 32 字符的独立密钥；留空时从 `MEDIA_SIGN_SECRET` 派生。备份与恢复时必须保留当时有效的密钥；更换独立密钥或默认所依赖的签名密钥，会使现有登录态无法解密。应在改密钥前通过控制台退出米家账号，重启后重新登录。go2rtc 运行仍需使用 token，其运行配置 `go2rtc.yaml` 会保存必要凭据，权限限制为 `0600`，也不可上传。

### RustFS / S3 对象存储

默认使用本地存储。需要 RustFS、MinIO 或其他兼容服务时，在本地 `.env` 中设置：

```dotenv
MEDIA_STORAGE=s3
MEDIA_S3_ENDPOINT=
MEDIA_S3_BUCKET=
MEDIA_S3_REGION=us-east-1
MEDIA_S3_ACCESS_KEY=
MEDIA_S3_SECRET_KEY=
MEDIA_S3_PREFIX=
MEDIA_S3_SECURE=true
MEDIA_RECORD_ARCHIVE_RETAIN_DAYS=7
MEDIA_RECORD_RETAIN_MIN=120
```

自行填写对象存储的访问地址、桶名和凭据；RustFS 不包含在当前 Compose 中，需要单独准备。Endpoint 支持主机与端口或带 `http://` / `https://` 的地址，有协议时以协议决定是否使用 TLS。浏览器必须能访问预签名 URL 中的对象存储地址。

快照、标定底图和事件视频可上传对象存储，目录按用途和北京时间的年 / 月 / 日 / 小时分层。连续录像使用短段缓存供即时回放，后台以 `ffmpeg -c copy` 合并为约 10 分钟一条，再自动上传 RustFS / S3；断流后的不足 10 分钟尾段单独保存，已有本地录像会后台合并补传，也可在回放页按每批 100 段手动补传。归档成功后，`MEDIA_RECORD_RETAIN_MIN` 仅控制本地缓存，超过缓存窗口的录像仍可通过对象存储回放；上传失败的本地录像不会因缓存到期而删除。云端连续录像使用 `MEDIA_RECORD_ARCHIVE_RETAIN_DAYS`，默认保留 7 天；云端保留期不会套用到独立告警图片或事件片段。切换桶或前缀不会自动搬迁旧桶中的对象，请保留原存储配置直到完成迁移。

## 模型与检测能力

模型放在 `models/`，或通过 `ANALYZER_MODEL_DIR` 指定目录。权重不随源码提交。登录后打开「模型管理」，可按 Analyzer 服务器系统下载兼容的人员 / 宠物与姿态权重，查看进度、重试失败任务，并重载当前分析会话。macOS 默认下载 FP32 姿态权重，Linux / Windows 默认下载 UINT8 量化姿态权重，也可选择「通用 · FP32」。量化可能影响识别精度，请验证实际画面效果；下载预设不会更改推理后端。烟火、声音与时序跌倒模型仍需手动准备。详细来源、校验与许可说明见 [`models/README.md`](models/README.md)。项目不会在启动时自动下载权重。

| 文件 | 能力 | 未提供时 |
| --- | --- | --- |
| `yolov8n.onnx` | 人、猫、狗检测与目标跟踪 | 对应真实目标检测不可用 |
| `yolov8n-pose.onnx` | 人体关键点、姿态几何分析 | 对应姿态分析不可用 |
| `fall_stgcn.onnx` | 时序骨架跌倒分类 | 回退至可用的姿态几何规则，状态显示降级 |
| `fire-smoke-yolov8n.onnx` | 烟雾、火焰 | 不启用真实烟火检测 |
| `yamnet.onnx` + `yamnet_class_map.csv` | 哭声、尖叫、报警声、玻璃破碎等 | 不启用真实音频检测 |

可选模型路径还可通过 `FALL_GCN_MODEL`、`FIRE_MODEL`、`AUDIO_MODEL`、`AUDIO_CLASS_MAP` 指定。音频分析同时需要源包含音轨且系统可找到 `ffmpeg`。macOS 上可用时优先 CoreML CPU / GPU，macOS 12 及以上使用 MLProgram 格式；初始化失败后回退 CPU，其他平台默认 CPU。模型来源、许可证、校验值及本地验证记录可保存在被忽略的 `models/.local/` 中；音频类别表 `models/yamnet_class_map.csv` 同样不会提交或打入镜像。

## Docker Compose 部署

先运行 `python3 scripts/init_env.py` 创建根目录 `.env`，按需填写外部连接，保持 `BFF_AUTH_OPTIONAL=false`。然后执行：

```bash
docker compose --env-file .env -f deploy/docker-compose.yml up -d --build
docker compose --env-file .env -f deploy/docker-compose.yml ps
```

打开 [容器控制台](http://localhost)。Compose 启动 nginx、BFF、media、analyzer 和 Redis，SQLite 与媒体文件保存在 `butler_data` 命名卷中，模型从主机 `models/` 可写挂载，以便在「模型管理」页面下载安装权重。

默认发布的端口绑定 `127.0.0.1`，Redis、gRPC 和 analyzer 仅供容器内部访问。容器之间使用服务名通信，例如 `media:9091`、`analyzer:9092`、`redis:6379`；播放地址则必须能从浏览器访问。需要局域网访问时，在 `.env` 中显式设置 `BUTLER_BIND_HOST=0.0.0.0`，并将公开媒体地址配置为浏览器可访问的入口。远程访问同时需要 HTTPS 和网络访问控制。跨服务 gRPC 当前使用明文传输，不适合直接暴露公网。

```bash
# 查看运行日志（日志可能包含设备信息，不要直接贴入公开 Issue）
docker compose --env-file .env -f deploy/docker-compose.yml logs --tail=100 bff media analyzer

# 停止服务，保留数据卷
docker compose --env-file .env -f deploy/docker-compose.yml down
```

`down -v` 会删除数据卷；备份 SQLite 时应停服或使用 SQLite 的一致性备份方法，同时保存仍需保留的录像与对象存储数据。恢复米家登录态还需单独保管原有效 `MEDIA_MI_CREDS_KEY`，或未配置独立密钥时的原 `MEDIA_SIGN_SECRET`。

## 验证与构建

```bash
# 公开发布前检查不应提交的文件及敏感配置
make release-check

# 发布配置与敏感信息检查器测试
python3 -m unittest discover -s scripts/tests

# Go、Python、前端与发布脚本测试（需先安装开发依赖）
make test

# 前端回归测试与生产构建
cd web
npm test
npm run build
cd ..

# Go 服务构建
make build

# 跨平台 Go 二进制与已有前端构建产物
make build-cross
```

交叉编译支持 Linux amd64 / arm64、macOS amd64 / arm64 和 Windows amd64，输出在 `dist/`。这些产物不包含 Python 运行时、模型和摄像头工具。

仓库已包含生成后的协议代码。修改 `.proto` 后，先安装 `protoc-gen-go`、`protoc-gen-go-grpc` 和 Python 开发依赖，再运行 `make proto`。

## 排查常见问题

| 现象 | 检查方向 |
| --- | --- |
| 页面停在获取直播令牌，网络报 `ERR_CONNECTION_REFUSED` / `NS_ERROR_CONNECTION_REFUSED` | 先确认 BFF 进程与端口可达，再查看 `/healthz`；确认没有遗留指向旧主机的 `VITE_API_BASE`，代理配置与访问入口一致。连接拒绝表示目标端口没有可用服务。 |
| SSE 一直重连 | 检查 BFF、登录状态、代理 `/api/events/stream` 与长连接设置；登录过期后重新登录。 |
| API 正常但画面不显示 | 检查浏览器能否访问公开媒体地址、go2rtc / ffmpeg 是否就绪、RTSP 源是否有效，以及签名密钥是否一致。 |
| 图片或媒体返回 403 | 检查签名是否过期、BFF / media 对应密钥是否相同、服务时间是否一致。 |
| 分析显示降级或没有某类检测 | 检查模型表、analyzer 日志及健康信息中的已加载检测器。可选 ST-GCN 缺失会显示降级。 |
| 事件刚产生时没有视频 | 视频须等待后 25 秒及最后一个分段闭片；断流、缺少 ffmpeg 或录像窗口不完整会导致归档失败，仍保留可用快照。 |
| 老录像在浏览器无法播放 | 检查实际编码；新录像使用 ffmpeg 转为 H.264，历史 HEVC 文件不会自动转换。 |

服务默认健康入口为 BFF `http://127.0.0.1:8080/healthz`、media `http://127.0.0.1:8091/healthz`、analyzer `http://127.0.0.1:8092/healthz`。登录后通过 `/api/system/status` 查看依赖状态；单个服务的 `/healthz` 成功不代表所有依赖和摄像头均可用。

## 公开发布约定

只提交源码、依赖锁文件、协议、迁移和脱敏示例。不要上传 `.env`、SQLite / Redis 数据、摄像头和米家凭据、含密码的 RTSP 链接、Webhook、RustFS / S3 访问密钥、实际录像、快照、运行日志或设备导出。

本地 `make dev` 使用的 `.env`、`data/`（含数据库、录像和 `go2rtc.yaml`）、模型与缓存继续保留，由 `.gitignore` 排除；`.dockerignore` 同时阻止这些内容进入镜像构建上下文。示例配置仅使用空值或明显占位符，测试凭据使用 `test-` 前缀，不填写实际账号、设备号或服务密钥。

每次克隆仓库后，先启用本仓库的 Git 检查钩子（需要 Python 3.9+）：

```bash
make install-hooks
make release-check
# 添加源码变更后，复核完整暂存快照
python3 scripts/check_release.py --staged
# 复核当前分支全部可达历史，包括后续已删除的文件版本
python3 scripts/check_release.py --history HEAD
```

`pre-commit` 检查完整暂存快照，阻止强制添加的本地配置、运行数据和缓存；`pre-push` 检查每个待推送引用中的新增历史提交，创建新分支时检查其全部可达历史。检查失败会阻止相应操作，只报告文件、行号和类别，不回显匹配值；不会读取或修改被忽略的本地运行文件。不要使用 `--no-verify` 绕过这些保护。钩子只在启用它的本地克隆中生效，启发式扫描也不能保证识别所有秘密，提交前仍需人工检查差异。

`.gitignore` 不会取消已跟踪文件。若发现真实凭据已经提交，推送前必须清理相关历史；如果已经推送，先在对应服务撤销或轮换，再处理 Git 历史。模型与其他第三方文件还需核对各自许可证。

进一步说明见 [架构设计](docs/architecture.md)、[接口契约](docs/contracts.md)、[运维手册](docs/runbook.md)。接口行为以当前实现为准。

### 回放与十分钟连续录像

回放时间线从左到右按最近到更早显示，折叠无录像的空白时间，并支持放大、缩小和事件定位；视频自身按正常时间向前播放。回放只保留顶部时间线，切段预加载下一段并保留上一帧，独立播放控件避免原生播放按钮闪现。

后台保留最新短段供即时回放，再以无重编码转封装合并为约 10 分钟一条，保留画质；断流、编码会话变化和缺失录像不会硬拼为连续视频。合并失败保留原片。按 3 Mbps 计算每条约 225 MB，总录像容量基本不变；当前机器的热缓存样本合并约 0.8 秒、峰值内存约 32 MiB，实际开销取决于磁盘与码率。为兼容已打开页面，原短段另保留约 10 分钟后安全回收，临时占用可增加约一条录像大小。已上传 S3 的历史短段保持兼容。详见[合并方案与资源评估](docs/recording-consolidation.md)。

## 许可证

本项目原创源码采用 [MIT License](LICENSE)，版权声明为 `Copyright (c) 2026 Ding-Butler contributors`。

第三方代码、依赖、工具、模型权重及训练数据继续遵循各自的许可证，不因本项目采用 MIT 协议而改变。模型来源与许可说明见 [`models/README.md`](models/README.md)。
