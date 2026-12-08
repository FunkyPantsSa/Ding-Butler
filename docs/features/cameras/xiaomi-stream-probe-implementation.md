# 米家摄像头拉流参数检测实现方案

本文档把 [设计说明](xiaomi-stream-probe-design.md) 拆解为代码改动、接口契约、任务状态和验证步骤。异步任务、临时源、BFF 代理和前端入口均已实现；真实米家型号/固件的连接并发能力仍需按文末步骤验收。

## 已落地的入口与运行行为

- 进入「设置与状态 → 摄像头中转」（`/settings/stream-relay`），选择已启用的米家摄像头，在拉流设置旁点击「检测可用档位」。摄像头管理的「打开中转设置」也可进入此页。
- 界面每 1.5 秒查询任务，展示逐档状态、实际规格、声明码率和平均接收速率。查询失败保留已有结果并提供「重试查询」；任务失效后允许重新检测。切换摄像头或离开页面只停止本地查询，服务端任务继续执行，取消通过显式按钮发起。
- 检测期间禁止重复检测、保存清晰度和应用候选。成功行的「应用此档」使用开始检测时捕获的 `channel` / `subdid`，保存后刷新正式流诊断及设备列表。
- media 默认单任务并发、总时限 4 分钟、单档启动时限 8 秒、采样窗口 10 秒、终态记录保留 15 分钟。FFmpeg 持续读取视频帧至 null 输出；仅有 ffprobe 时使用持续包读取并从同一临时中转流读取规格。消费者覆盖完整计数采样窗口，关闭后回收临时别名。
- 自动测试覆盖 API 鉴权与脱敏、并发和取消、清理、计数器变化，以及 Vue 创建/轮询/取消/应用和实际模板入口。自动测试没有验证真实米家云端的并发连接行为。

已完成真实 go2rtc 1.10.0 + FFmpeg 7.1 的隔离合成 RTSP 验证：持续消费者读到 H.264、320 × 240、yuv420p、15 fps，且整个采样窗口产生有效帧和非零接收速率。该检查固化为 `TestQualityProbeMeasuresSyntheticRTSPWithRealFFmpeg`；当前环境没有独立 ffprobe 二进制，其回退路径通过持续包输出/元数据 fixture 验证，尚未做真实 ffprobe 验收。

### go2rtc 1.10.0 的配置隔离

已用项目部署的 1.10.0 二进制及独立临时配置/端口验证：`PUT /api/streams` 会持久化，`PATCH /api/streams` 只注册运行时别名；`DELETE /api/streams` 即使删除运行时别名，也会重写进程启动时指定的 YAML。

因此检测使用 `PATCH` 注册，Manager 每次启动 go2rtc 时先生成权限为 `0600` 的私有运行配置副本并通过 `-c` 指向该副本。删除临时别名只会触碰运行副本，正式 YAML 仍由 Manager 管理，退出时删除副本，重启时从正式配置重新构建。真实二进制集成测试检查正式 YAML 内容及修改时间完全不变、运行副本不含检测名称。直接调用 go2rtc 配置 API 的修改不会写回 Manager 的正式 YAML，应通过应用保存正式设置。

## 实现目标和约束

- 复用当前 go2rtc/RTSP/ffprobe 诊断能力，但每个候选走独立临时 stream。
- 检测只接受已保存、已在 media 注册的米家流；不接受任意 URL，不触碰正式 source。
- 不写数据库、不改 go2rtc 正式 YAML、不调用 `EnsureStream`、不重启 Recorder 或 Analyzer。
- BFF 对浏览器提供异步任务 API；media 作为持有 go2rtc 连接的执行者，管理任务和临时连接。
- 任何任务结束路径均回收消费者和临时 source。API/日志只暴露脱敏的候选标签与规格 allowlist。

## 代码改动分层

### 1. `media/internal/go2rtc`

`Manager` 提供 `FreezeProbeSource(streamID, probeID)` / `ReleaseProbeSource(probeID)` 固定本次扫描的已登记源，以及成对的运行时操作 `RegisterProbeSource(ctx, streamID, temporaryID, subtype, options)` 和 `RemoveProbeSource(ctx, temporaryID)`：

- `probeID` 使用应用生成的随机/唯一标识，只允许字母、数字、下划线和连字符，不能从客户端原样接受。
- 调用 go2rtc 运行时 API 新建/移除别名，不更新 `m.streams`，不调用 `writeConfigLocked`，不改动正式配置文件。运行副本用于隔离 go2rtc 自身的配置重写。
- 只允许内部调用；源地址只在 media 内存中短暂存在。HTTP 请求使用 query 参数编码，日志不打印完整 URL。
- go2rtc 1.10.0 实测后选择 `PATCH` 注册临时别名、`DELETE` 清理，并使用独立运行配置副本；禁止使用会持久化临时源的 `PUT`。已有 `reloadStreamAPI` 继续用于正式命名流，不复用其生命周期。
- 用任务开始时冻结的正式流规格派生候选 source，仅替换 subtype；对请求中可选的 `channel`、`subdid` 应用长度限制并用 `url.Values` 编码。来源及两项值在整个扫描中固定，其他客户端修改正式摄像头也不会导致同一扫描混用不同来源。候选 source 不得覆盖真实名称。
- 为 RTSP 探测 URL 增加构造函数，避免依赖 `InternalRTSPURL` 对正式 `m.streams` 的查找。`InternalRTSPURL` 仍只用于正式 stream。

把现有诊断中的 go2rtc metadata 读取逻辑抽成接受临时 stream 名称的内部 helper，或提供等价的 probe 专用诊断函数。不要把临时 stream 写进正式 `m.streams`，也不要让现有 `Diagnostics` 误把临时流当成生产流。临时 source 必须由 RTSP consumer 实际请求后才算开始拉流。注册 API 返回 2xx 只代表别名已建立，不代表候选可用。

### 2. `media/internal/httpserver`

新增受管理鉴权保护的内部探测任务入口，例如：

- `POST /streams/probes`：创建任务，body 仅接收 `stream_id` 和可选 `channel`、`subdid`；候选由服务端固定，body 不开放源 URL 或 subtype 列表。
- `GET /streams/probes/{probe_id}`：获取任务状态和结果。
- `DELETE /streams/probes/{probe_id}`：取消任务。

内部调用继续使用 media service bearer token；路由必须纳入 `Server.requireManagementAuth`。创建任务前确认 `rtc.Diagnostics(streamID)` 对应 source 是 Xiaomi、go2rtc 正在运行且非 mock。流未注册/停用、go2rtc 不可用、同摄像头已有活动任务时分别返回清晰的 404/503/409，不自动注册正式流。

实现内存任务注册表，至少保存创建时间、状态、上下文取消函数、当前候选索引、候选结果、完成时间和安全错误类别。不要持有 HTTP `ResponseWriter` 或依赖客户端连接生命周期。建议：

- 同一 stream 最多一个活动任务。
- 首版全局最多一个任务，后续根据设备和资源测试决定是否增加小并发。
- 状态记录在完成/失败/取消后保留 15 分钟，再清理；活动任务不因 UI 断开而自动取消，取消必须通过 DELETE。
- 服务退出时取消全部活动任务并清理临时流；服务重启后内存任务会丢失，客户端重新查询可收到 404 并重新发起。
- 总任务时限约 4 分钟；每档启动上限 8 秒、稳定/采样窗口固定（建议 10 秒）。数值应可通过内部常量调整，并在真实设备上校准。
- 在任务 defer/finally 清理临时 stream；清理可限次重试，仍失败时记录内部错误日志中的 probe ID 和清理状态，不记录 source URL，并在任务 warning 中标注临时流回收失败。

单候选探测顺序：

1. 生成 probe ID，构造候选 Xiaomi source 并注册临时 source。
2. 通过临时 RTSP URL 启动 ffprobe/ffmpeg 读取视频流，作为消费者触发 producer。
3. 等待可解码视频参数与视频包。每个命令使用 `exec.CommandContext`，限定时长、输出大小及 stderr 处理；不得把命令错误/原始 stderr 返回给调用者。
4. 在整个固定采样窗口内保持同一个 RTSP consumer 存活，从同一 producer 的 `bytes_recv` 计数取得采样起点和终点。计数清零、producer 变更或时间间隔无效则废弃样本。当前的单帧 `probeRelay` 超时/退出策略不适合直接作为码率采样器；实现独立的限时探测过程。
5. 归一化结果，断开消费者并删除临时 source；再开始下一个候选。

当前实现优先使用 FFmpeg 持续解码与进度计数，同时解析视频规格；只安装 ffprobe 时，持续读取视频包，并通过同一临时中转流的短读取取得规格。两种路径均使用 go2rtc `bytes_recv` 采样，结果名为 `average_receive_bitrate_bps`，包含音轨/网络/封装开销，不称作视频 `bit_rate`。RTSP 输入超时使用 demuxer 支持的 `-timeout 4000000`，进程总时限仍由 `exec.CommandContext` 控制。

### 3. `bff/internal/httpapi`

在现有 `registerStreamDiagnosticRoutes` 旁增加浏览器任务路由，继续由受登录保护的 `priv` router 注册：

- `POST /streams/{id}/quality-probes`
- `GET /streams/{id}/quality-probes/{probe_id}`
- `DELETE /streams/{id}/quality-probes/{probe_id}`

BFF 先用 `GetStream` 确认 ID 存在，解析 `InternalRTSPURL` 并确认 scheme 为 `xiaomi`；创建探测再确认 stream 已启用。内部 media 请求通过固定的 MediaInternalBase、media bearer token 和受限路径调用。不能将浏览器提供的 URL/host/path 拼到内部请求，也不能把 BFF 数据库中的原始 Xiaomi URL 转发给浏览器。轮询或取消时也须验证 media job 所属的 stream ID 与路径 `{id}` 一致；不一致按 404 处理。

BFF 代理读取与创建响应时限定大小、拒绝重定向、校验 JSON，并返回安全错误消息。外部 DELETE 只允许取消同一 `id` 下由服务端认可的 `probe_id`。若媒体服务重启导致任务不存在，映射为 `404` 和“任务已失效，请重新检测”。

### 4. OpenAPI

更新 `api/openapi/bff.yaml`，新增三个外部操作和 schemas：

- `POST /streams/{id}/quality-probes` 返回 `202 Accepted`，响应包含 `probe_id`、`state`、`candidate_count`、`created_at`。
- `GET .../{probe_id}` 返回任务和截至当前的逐候选结果。
- `DELETE .../{probe_id}`：活动任务返回 `202` 和 `{ok:true,state:"cancelling"}`；已结束任务返回 `200` 和当前终态（幂等 no-op）；未知任务或 stream 不匹配返回 `404`。
- 响应不得包含 source URL、用户名、passToken、设备 DID、原始 go2rtc JSON 或 ffmpeg stderr。
- 写明仅允许登录用户调用，检测要求 Xiaomi 流已启用/注册；任务超时和媒体不可用为可辨识错误。

外部路由在 OpenAPI 中沿用现有不含 `/api` 的 path 书写方式；前端 `requestJSON` 使用 `/streams/...` 相对路径，由 web/nginx 的 `/api` 代理约定完成转发。

## HTTP 数据契约建议

创建请求体接收当前质量表单的 `channel`、`subdid`，两项可为空字符串但都应用现有质量接口的长度/字符校验；候选由服务端固定选择：默认档、`hd`、`sd`、`auto`、`0`–`5`。若后续允许自选候选，仍须严格去重、限制数量并对每项应用同一个 allowlist。Media 从已登记 stream source 派生临时 URL；客户端不能传 source URL。

```json
{
  "channel": "2",
  "subdid": ""
}
```

`POST` 示例响应：

```json
{
  "probe_id": "qp_7d6f...",
  "stream_id": "cam_living",
  "state": "queued",
  "candidate_count": 10,
  "created_at": "2026-12-05T09:00:00Z"
}
```

`GET` 示例响应：

```json
{
  "probe_id": "qp_7d6f...",
  "stream_id": "cam_living",
  "state": "running",
  "current_candidate": "hd",
  "completed_candidates": 1,
  "candidate_count": 10,
  "started_at": "2026-12-05T09:00:01Z",
  "finished_at": null,
  "results": [
    {
      "subtype": "",
      "status": "success",
      "probe_status": "视频流已实测",
      "video": {
        "codec_name": "hevc",
        "profile": "Main",
        "width": 2560,
        "height": 1440,
        "pix_fmt": "yuv420p",
        "avg_frame_rate": "15/1",
        "declared_bit_rate_bps": null
      },
      "average_receive_bitrate_bps": 1840000,
      "measurement_window_seconds": 12.0,
      "audio_tracks": ["AAC"]
    }
  ],
  "warnings": []
}
```

建议任务状态：

- `queued`：已受理，等待全局执行槽。
- `running`：正在逐档检测。
- `completed`：所有候选已检测，部分档位可以失败。
- `failed`：任务自身无法继续，例如 media/go2rtc 中断；逐档拉流失败仍是 `completed`。
- `cancelling`：已收到取消，正在回收临时 source。
- `cancelled`：清理流程完成后的最终状态。

建议候选状态：

- `queued`、`running`、`success`、`connect_failed`、`timeout`、`no_video`、`probe_unavailable`、`cancelled`、`internal_error`。
- 不设置 `unsupported` 状态。连接失败、超时或设备拒绝连接不足以证明 subtype 不支持。
- `video`、实测码率、窗口等字段在失败或能力不可用时为 `null`，不能默认成 0。

## 前端实现

在 [XiaomiStreamDiagnostics.vue](../../../web/src/components/XiaomiStreamDiagnostics.vue) 增加检测按钮和任务结果区域；在 [web/src/api/streamDiagnostics.ts](../../../web/src/api/streamDiagnostics.ts) 添加 `startProbe`、`getProbe`、`cancelProbe` 类型化方法。

- 启动后每 1–2 秒轮询当前 `probe_id`，以服务器状态为准；使用组件卸载/切换摄像头序号避免旧响应覆盖新状态。
- 轮询错误时保留最后一次已读结果，并给“重试查询”入口；任务 404 提示重新发起。
- 显示整体进度和当前候选，结果追加后无需等全量完成。
- 点击检测时捕获 channel/subdid 草稿并发送到 probe API；成功行提供“应用此档”，调用现有 `setQuality`，使用捕获的检测参数，而不是之后可能更改的表单值。确认应用后刷新流列表和当前正式流诊断。
- 候选检测期间禁用另一次检测和质量应用，但不要禁用结果查看或取消操作。
- 页面文字说明额外连接可能受设备并发限制；对 timeout/connect_failed 显示“本次未能验证”，不要显示“该档位不支持”。
- 如果没有真实设备/媒体服务，保留既有 mock 页面行为，不伪造候选检测成功数据。

## 错误与安全处理

| 场景 | 建议 HTTP/任务行为 |
|---|---|
| 摄像头不存在 | BFF `404` |
| 摄像头不是 Xiaomi URL | BFF `400` |
| 摄像头未启用或 media 无正式注册 | `409`，提示先启用/连接 |
| media 未配置或不可达 | BFF `503` / `502` |
| 同摄像头存在活动任务 | `409`，返回不含敏感信息的冲突原因 |
| 超出全局任务上限 | `429` 或 `503`，给出有限重试提示 |
| 单档拉流超时 | 候选 `timeout`，继续下一档 |
| 工具缺失 | 候选或任务 `probe_unavailable`；不能返回成功规格 |
| 用户取消 | 停止当前命令、回收 consumer/source，最终 `cancelled` |
| 临时 source 删除失败 | 重试并添加清理 warning；错误日志仅含 probe ID |

必须确保 BFF 和 media 的错误封装不会输出底层 URL、go2rtc body、ffprobe stderr。媒体日志可使用 probe ID、stream ID、subtype、耗时、结果类别和清理状态；不允许记录 source 字符串。

## 测试与验收步骤

### 单元/组件测试

- subtype 候选列表固定、排序稳定，无重复且不接受未知值。
- 源 URL 派生只改 subtype；保留 model/DID/channel/subdid/其他必要参数，但序列化/日志响应均脱敏。
- 临时注册 API 不调用正式 `UpsertStream` / 配置写盘；DELETE 清理使用生成的临时 ID。
- 成功、连接失败、无视频、工具缺失、超时、任务取消、manager shutdown 均验证删除临时源。
- 计数器归零、producer identity 变化、采样时间为 0 时不产出虚假码率。
- 同摄像头互斥、全局并发限制、TTL 过期和未知任务 ID。
- BFF auth、米家 source 校验、媒体 service token、固定代理目标、拒绝任意 URL、响应 allowlist。
- Vue 测试创建/轮询/取消/逐项展示/应用档位；验证没有把 timeout 显示为 unsupported。

### 集成验收（真实设备）

1. 用当前已启用的米家摄像头执行完整候选扫描，观察每档建立消费者、取得规格、完成采样和清理的状态。
2. 扫描过程中查看正式预览、录像与分析会话。因设备的单连接限制，可能出现摄像头侧暂时拒绝附加连接；必须记录设备型号/固件与现象，不将它归因为 subtype 不支持。
3. 检查 go2rtc `/api/streams` 不残留检测用 stream；检查正式 stream 的 URL/subtype 未变化，配置文件没有临时名称。
4. 对照 ffprobe 输出检查 codec、分辨率、帧率；核对平均接收速率的窗口与字节增量公式，注明音频/协议开销。
5. 选择一个成功候选点击“应用此档”，验证这时才更新数据库正式 subtype，并按当前行为重连正式媒体和活动分析；停止状态仍保持停止。
6. 使用 API 日志、任务响应及浏览器 DevTools 检查没有 source URL、账号、token、DID 或 stderr 泄露。

实现完成后运行：

```sh
cd media && go test ./internal/go2rtc ./internal/httpserver
cd ../bff && go test ./internal/httpapi ./internal/stream
cd ../web && npm test
```

并运行仓库规定的完整检查/构建。真实米家设备验证需要另外执行，自动化 mock 测试不能证明云端同一设备允许并行附加拉流。
