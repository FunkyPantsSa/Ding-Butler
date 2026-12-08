# Ding-Butler 移植 RK3588 与 NPU 加速可行性评估

评估日期为 2026-12-07。评估对象为当日工作区，Git 基线为 `fd6a07e`，包含尚未提交的媒体、预置位及巡视相关改动。目标环境为 **RK3588 开发板、64 位 Linux、现有网络摄像头**。板卡型号、内存容量、系统镜像及摄像头路数待现场确认。

## 1. 决策摘要

**项目可以移植，建议先交付单路摄像头的人／猫／狗 NPU 检测。** BFF 和 media 已从当前源码成功编译出 Linux ARM64 程序。工作量主要在 Python analyzer、新的 RKNN 模型包、板端驱动与容器集成。当前 Linux 通用部署使用 ONNX Runtime CPU，现有 Intel 部署走 OpenVINO 和 VAAPI。直接在板上启用这些配置都不会获得 Rockchip NPU 推理。[现有推理选择](../../analyzer/analyzer/models/onnx_provider.py) · [Intel 部署配置](../../deploy/docker-compose.intel.yml)

| 决策事项 | 评估结果 | 交付前需要的证据 |
| --- | --- | --- |
| 部署 Web、BFF、media、数据库和消息链路 | 可行性高。Go 服务已交叉编译，静态前端可复用 | 板端容器启动、真实摄像头接入、录像回放与告警链路 |
| 实时检测用 NPU | 人宠和姿态有 RK3588 官方示例。现有后处理与示例张量合同有差异 | 本项目权重的转换、真实输出比对、整机持续性能 |
| 智能巡视 | 云台、抓图、OpenCV 变化比较可沿用既定设计。SmolVLM-256M 有厂商板端基准，值得试验 | 双图输入顺序、是否识别变化、与实时检测共用 NPU 时的延迟 |
| 生产容量 | 受实际码流、分析帧率、启用模型、内存和散热共同影响 | 以目标板的 CPU 基线和 NPU 对照测量确定可接路数 |

RK3588 集成四个 Cortex-A76、四个 Cortex-A55、三核 NPU 和独立的视频编解码硬件。厂商标称的 6 TOPS 是 INT8 峰值。对于本项目，能否稳定处理指定路数的视频并按时产生正确事件，比峰值算力更有决策价值。[瑞芯微规格](https://www.rock-chips.com/a/en/products/RK35_Series/2022/0926/1660.html) · [芯片数据手册](https://www.rock-chips.com/uploads/pdf/2022.8.26/191/Rockchip%20RK3588%20Brief%20Datasheet.pdf)

## 2. 本次实际验证

在 Darwin ARM64 主机上使用 Go 1.26.0、只读模块模式和临时输出目录构建。两条构建命令均成功，`file` 将两个产物识别为静态链接的 `ELF 64-bit … ARM aarch64`。下面的命令可从仓库根目录复现。[仓库交叉构建脚本](../../scripts/build_cross.sh)

~~~sh
out_dir=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -mod=readonly -o "$out_dir/bff" ./bff/cmd/bff
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -mod=readonly -o "$out_dir/media" ./media/cmd/media
file "$out_dir/bff" "$out_dir/media"
~~~

通过远程镜像索引检查了 media 使用的 `ghcr.io/alexxit/go2rtc:1.10.0`，其 Linux ARM64 子清单为 `sha256:29f446f5329c957443a41c83212e1e9ebf60da24515a728b6d49f3cc2b7a0094`。另核对了当前构建或运行使用的 python:3.11-slim-bookworm、golang:1.26-alpine、alpine:3.21、node:22-alpine、nginx:1.27-alpine 和 redis:7-alpine，六个远程标签均含 Linux ARM64 子清单。本机 Docker daemon 未运行，本次未启动 Compose。也未连接 RK3588，未生成或执行项目专用 RKNN 模型。[媒体镜像构建](../../deploy/Dockerfile.media) · [仓库基础镜像清单](../../deploy/base-image-digests.txt)

用工作区现有 ONNX Runtime 1.32.0 的 CPU 后端读取了四份本地模型。三个 YOLO 模型分别用一张全零输入完成前向计算，记录实际返回张量。该检查用于确定转换接口，精度仍需带标注的真实图像验证。哈希列为本地 SHA-256 前 12 位，便于后续区分同名的不同导出。

| 本地模型 | 哈希前缀 | 本次核对结果 |
| --- | --- | --- |
| yolov8n.onnx | `76e6985fc8e6` | 输入 1×3×640×640，单输出 1×84×8400 |
| yolov8n-pose.onnx | `c6bcd7581bfa` | 同尺寸输入，单输出 1×56×8400 |
| fire-smoke-yolov8n.onnx | `ddc50b04bfe3` | 同尺寸输入，单输出 1×6×8400 |
| yamnet.onnx | `1510041dce24` | 输入为动态长度 waveform。读取到三个输出，末维依次为 521、1024、64 |
| fall_stgcn.onnx | — | 本次模型目录缺少该权重，仅评估了代码路径 |

## 3. 服务与视频链路如何移植

| 组件 | 建议的 RK3588 路径 | 联调重点 |
| --- | --- | --- |
| Web／BFF | Web 可在构建机生成静态文件，用 ARM64 Nginx 提供服务。BFF 使用已验证的 Go 构建目标 | 登录、SSE、模型状态、预置位操作、ARM64 上 SQLite 迁移与重启恢复。[Web 镜像](../../deploy/Dockerfile.web) · [BFF 镜像](../../deploy/Dockerfile.bff) |
| Redis／存储 | 标准 Compose 的 Redis 与 SQLite 足以建立单板基线。已有外部 PostgreSQL 或对象存储部署也可沿用 | BFF 与 media 指向同一业务库，验证媒体权限、索引、写入带宽和磁盘保留策略。[标准 Compose](../../deploy/docker-compose.yml) |
| media／go2rtc | 沿用 RTSP、鉴权和预置位控制。录像优先沿用可直接复制原码流的路径 | 实测 H.264、H.265、断线重连、抓图与导出。记录何时退回软件转码。小米 P2P 另测宿主网络、UDP 回程和容器内中继地址。[录像策略](../../media/internal/recorder/recorder.go) · [预置位实现](../../media/internal/httpserver/xiaomi_presets.go) |
| analyzer | 从 Dockerfile 的 Python 3.11／Debian 标准阶段建立 ARM64 CPU 基线，再增加专用 Rockchip 构建目标 | 在目标系统解析并锁定 grpcio、OpenCV、NumPy、ONNX Runtime、Lite2 的 ARM64 wheel 和 ABI 组合。用正式入口加载模型并处理一帧。[analyzer 镜像](../../deploy/Dockerfile.analyzer) · [依赖声明](../../analyzer/pyproject.toml) |

**解码和推理要独立测量。** 当前 analyzer 通过 OpenCV／FFmpeg 读取 RTSP，Intel 专用分支走 VAAPI。第一轮保留软件解码，只改变 YOLO 的执行后端，就能测清 NPU 的净收益。如果解码、色彩转换或送帧占满 CPU，下一轮再引入 BSP 提供的 MPP 解码，必要时用 RGA 做缩放和颜色转换。应在实际容器内解码目标摄像头片段并核对输出像素、时间戳、重连和负载。宿主机支持硬解不代表 Python wheel 内的 OpenCV 已接入同一 FFmpeg。若引入依赖 glibc 的 MPP 库，还要处理 media 当前 Alpine/musl 与 analyzer Debian/glibc 的运行库差异。[现有采集循环](../../analyzer/analyzer/session.py) · [Intel 采集器](../../analyzer/analyzer/intel_capture.py) · [Rockchip MPP](https://github.com/rockchip-linux/mpp) · [Rockchip RGA](https://github.com/airockchip/librga)

## 4. 哪些任务值得交给 NPU

| 任务 | 建议顺序 | 迁移要点 |
| --- | --- | --- |
| YOLOv8n 人、猫、狗 | 第一优先 | 固定 640 输入，已有 CPU 对照权重和板端示例。保持 COCO 人／猫／狗索引 0／15／16、置信阈值、按类 NMS 和原图坐标。[当前检测器](../../analyzer/analyzer/models/person_pet.py) · [官方 RK3588 示例](https://github.com/airockchip/rknn_model_zoo/tree/main/examples/yolov8) |
| YOLOv8n-pose | 第二优先 | 复核 17 个关键点的顺序、坐标和置信度，再验跌倒、躺卧与区域规则。官方示例说明了两步混合量化流程。现有姿态几何和轨迹状态机保留 CPU 执行。[姿态状态机](../../analyzer/analyzer/models/pose.py) · [官方姿态示例](https://github.com/airockchip/rknn_model_zoo/tree/main/examples/yolov8_pose) |
| 火焰／烟雾 | 跟随目标检测适配 | 项目是自定义两分类权重，核对 smoke／fire 顺序、低光烟雾和小区域阈值。分别验证逐帧检出与时间窗口告警。[当前烟火检测](../../analyzer/analyzer/models/fire_smoke.py) |
| YAMNet 音频 | 起步用 CPU，再按负载评估 | 项目每次输入 1 秒、16 kHz 音频。官方示例使用 3 秒版本。若转换，应逐项比对采样、特征提取、类别映射、滑动窗口与告警时刻。[当前音频实现](../../analyzer/analyzer/models/audio.py) · [官方示例](https://github.com/airockchip/rknn_model_zoo/tree/main/examples/yamnet) |
| ST-GCN 跌倒分类 | 保留 CPU 可选路径 | 取得实际权重后再检查算子、固定骨架序列形状、缺点插值与覆盖率。时间窗口重采样和每人轨迹缓存继续使用现有实现。[当前时序分类](../../analyzer/analyzer/models/stgcn.py) |
| 巡视差分、跟踪、事件规则 | CPU | OpenCV 对齐、局部差分和状态判断都可按点位或采样帧执行。先量负载，再决定是否需要优化缩放和图像复制。[检测管线](../../analyzer/analyzer/detectors/pipeline.py) · [巡视设计](../features/patrol/smart-patrol-design.md) |

官方 Model Zoo 在 RK3588 **单 NPU 核、最高频率、INT8、640×640** 条件下，列出 YOLOv8n **76.3 FPS**、YOLOv8n-pose **58.3 FPS**。这组数值覆盖官方模型的推理阶段，通常不含前后处理。实际系统还有 RTSP 解码、可能连续运行的多个模型、跟踪、录像、数据库写入，以及多路之间的资源竞争。不能按上述 FPS 除以目标帧率承诺摄像头路数。[官方性能表及测量口径](https://github.com/airockchip/rknn_model_zoo#model-performance-benchmarkfps)

## 5. RKNN 检测后端的具体改动

1. **转换和运行分开。** 在与所选 SDK 匹配的 Linux 构建环境使用 RKNN-Toolkit2，加载项目浮点 ONNX，设置目标 `rk3588`，先导出可比对的浮点版本，再做 INT8 标定。板上 analyzer 用 RKNN-Toolkit-Lite2 的 Python API，或在确有收益时接 C Runtime。Linux ARM64 ONNX Runtime 的现有配置继续承担 CPU 基线。[Rockchip RKNN 工具链](https://github.com/airockchip/rknn-toolkit2)
2. **优先保留原权重。** 先尝试转换本地 ONNX，检查转换日志、板端张量布局和输出数值。官方优化 YOLOv8 示例把检测头拆成多尺度多输出，项目现有代码则取第一个输出后转置并解析。若采用官方优化图，在检测器边界新增对应的框解码、分布回归和类别分数处理，向上层统一返回 bbox、score、cls、kpts。替换图或权重时写入独立模型版本。[官方对输出差异的说明](https://github.com/airockchip/rknn_model_zoo/tree/main/examples/yolov8#3-pretrained-model) · [项目后处理](../../analyzer/analyzer/models/person_pet.py)
3. **锁定预处理。** 为每个模型包记录 RGB/BGR、NHWC/NCHW、输入类型、缩放与填充、归一化归属、输出反量化及关键点坐标系。当前项目按原比例补边、BGR 转 RGB、除以 255。转换器或 runtime 接管其中一步时，适配层只执行一次。用原始帧、送入模型的像素和解码后框逐级定位偏差。
4. **逐模型选择后端。** 建议增加拟议配置 `ANALYZER_BACKEND=rknn` 和按模型的后端映射。现有调用处依赖 ONNX 会话元数据、文件名和 Intel 分支，模型管理、安装校验、状态页面、会话释放也要同步修改。模型包记录目标芯片、SDK 版本、输入输出合同、后处理版本和哈希，保留可回滚的 ONNX。启动自检应在真设备完成一次推理，明确展示实际后端、失败原因和是否降级。[会话工厂](../../analyzer/analyzer/models/onnx_provider.py) · [模型管理器](../../analyzer/analyzer/model_manager.py) · [模型目录说明](../reference/models.md)
5. **隔离实时和后台负载。** 先以有界队列和单个串行 NPU worker 跑通单路，再测多上下文、核分配与跨摄像头公平性。保留原帧时间戳、会话身份、跟踪器顺序和现有丢旧帧策略。模型重载、摄像头删除、断流都要释放 RKNN context。后台巡视任务限并发并让实时推理优先。

## 6. SmolVLM-256M 的板端判断

对资源有限的部署，优先保留已讨论的「CPU 找变化、模型解释局部」流程。RK3588 上还有一条可验证的加速路径。视觉编码器和投影层导出为 `.rknn`，语言部分导出为 `.rkllm`。Rockchip 多模态示例提供 SmolVLM 导出说明。之前选的 GGUF Q8 可用于 CPU 对照。切换板端 NPU 需另行准备匹配的模型、处理器和 tokenizer。[巡视设计](../features/patrol/smart-patrol-design.md) · [官方多模态示例](https://github.com/airockchip/rknn-llm/tree/main/examples/multimodal_model_demo)

厂商在 RK3588 的 SmolVLM-256M 测试中，512×512 图像编码耗时 **842 ms**，长度 128 的 prefill 为 **77.3 ms**，解码 **78 token/s**。视觉编码使用 FP16 RKNN 并占用全部 NPU 核，表中语言部分为 W8A8。这是厂商分阶段测量，没有包含本项目两张局部图、排队、中文展示和实时检测抢占。厂商表使用模型家族名称，落地时还需核对 checkpoint 是否与选定的 SmolVLM-256M-Instruct 完全一致。[Rockchip 多模态基准](https://github.com/airockchip/rknn-llm/blob/main/benchmark.md)

**验证双图是独立里程碑。** 先跑单图验证驱动与模型配套，再分别编码 A、B 两张图，将两组视觉嵌入按约定位置、顺序和长度传给语言模型。用「空地垫→新增物品」「反向移除」「同图→同图」做对照，并抽查只替换 B 时回答是否随之改变。官方演示的一张图片问答不足以验收这项能力。如果当前接口只稳定支持单图，可把同尺度的前后区域拼为有明确 A/B 标识的一张图单列试验，测量细节损失。也可以保留 CPU 复核或仅展示变化框。三种实现的结果分开记录。

## 7. 板端部署和回滚

- **先确定板卡软件组合。** 记录板型、RAM、BSP 镜像、内核、RKNPU 驱动、用户态 runtime、Lite2 wheel、编译器和模型版本。Python 3.11 与项目标准镜像一致，仍须确认所选发布包提供匹配的 aarch64 wheel 与 glibc。先在宿主机运行厂商样例，再在容器中重复，能把驱动问题与打包问题区分开。[RKNN SDK](https://github.com/airockchip/rknn-toolkit2) · [Model Zoo 版本配套表](https://github.com/airockchip/rknn_model_zoo#environment-dependencies)
- **新增独立部署覆盖。** 拟增加 Rockchip 专用 analyzer 构建目标、Compose 覆盖和发布前自检。沿用标准服务发现和持久卷，用板端实际绑定到 RKNPU 的设备节点及对应组权限启动分析容器。节点路径随 BSP 变化，按 sysfs、驱动日志与实际推理确认映射。MPP/RGA 若启用，再单独映射对应节点。已有 Intel 发布器调用 Intel 专用 Compose 和 GPU 自检，需要另设入口。[现有发布器](../../deploy/publish-intel.sh)
- **内存与存储预算。** 固定 RAM 开销包括系统、数据库、Redis 和各容器。随负载增长的部分包括各路解码缓冲、模型上下文、视觉嵌入和语言模型 KV cache。以用户手头的板先测单路、关闭 VLM，再逐个开启模型，记录 RSS、系统可用内存、交换活动和板端可观测的 DMA/CMA 使用情况。录像另算磁盘，单路平均 4 Mbit/s 连续录像一天约 43.2 GB，另留封装、快照及保留期余量。具体 RAM 下限由峰值与剩余余量确定。
- **故障和降级。** 每个模型分别上报实际 CPU／NPU 后端及最近一次成功推理时间。NPU 初始化失败或不兼容时，可按部署策略显式回退到已验证的 CPU 权重，或停用该模型并标注降级。设备复位、服务重启后重新自检。回滚时切回标准 analyzer 与配套 ONNX、关闭可选的 MPP/RKLLM，对同一段参考录像重新核对检测与告警。

板端可先用以下只读命令记录环境。视频编解码器列表需在实际执行 FFmpeg 的容器内也检查一次，再喂入真实码流。NPU 的验收凭据包括 runtime 初始化与返回值、成功完成真实推理、输出对照及板端可用的负载计数。

~~~sh
uname -m
uname -r
cat /etc/os-release
tr -d '\000' </proc/device-tree/model
free -h
docker info --format '{{.OSType}}/{{.Architecture}}'
ffmpeg -hide_banner -decoders | grep -Ei 'rkmpp|v4l2|h264|hevc'
~~~

## 8. 验证顺序与放行条件

| 阶段 | 实验与记录 | 进入下一步的条件 |
| --- | --- | --- |
| A · ARM64 CPU 基线 | 构建标准镜像，实机接一路真实摄像头，录像、直播、抓图、回放和产生可追溯事件。取同段录像离线回放作对照 | 板端服务重启后能恢复，推理使用真实帧。关闭模拟回退，记录 CPU、内存和录像完整性 |
| B · 单模型 NPU | 厂商样例跑通后，用同一批标注画面对比项目 ONNX CPU、RKNN 浮点与 INT8。包含昼夜、遮挡、小目标及无目标图 | 人／猫／狗类别、原图坐标、区域命中正确。记录每类精确率、召回率和漏检样本，按业务可接受差异决定是否发布 INT8 |
| C · 实时组合负载 | 同帧率下分别开人宠、姿态、烟火，然后递增真实摄像头路数。单独切换软件／MPP 解码 | 目标分析 FPS、采集到事件的 P95 延迟、丢帧率和录像缺段达到现场约定。断网重连、模型重载、服务重启均不遗留设备上下文 |
| D · 低算力巡视 | 选同一摄像头两个明显不同点位，测 CPU 差分、CPU 模型复核、RKLLM 双图复核，并同时开启实时检测与录像 | 区分新增、移除、无变化、仅光照变化和无法判断。记录每对图片 P50/P95、峰值内存、复核积压、归位结果和实时检测受影响程度 |
| E · 持续运行 | 建议以现场码率和保留期运行 24 小时，覆盖热稳态和昼夜切换，期间模拟一次流中断 | 持续吞吐满足目标，温度／频率、剩余内存及队列没有持续恶化。对照 CPU 基线汇总准确率、性能和存储成本 |

建议首轮以 **一路摄像头、5 个分析帧／秒、人宠检测、同时录像**作为验证负载，再按现场目标提高。5 FPS 给每次采样约 200 ms 的平均间隔。要分别记录取帧、预处理、NPU 推理、后处理和事件发布耗时。验收记录必须写明板卡、软件版本、核数配置、分辨率、输入码率和并发模型，才能复现测量结果。该负载是测试起点，可支持的最大路数和小模型双图收益仍待上板确定。
