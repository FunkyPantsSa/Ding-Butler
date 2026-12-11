# Ding-Butler 推理模型

模型权重与训练数据不随源码上传；`.gitignore` 和 `.dockerignore` 会排除权重、下载临时文件与安装记录。本地与 Compose 默认从仓库根目录下的 `models/` 读取模型，Compose 以可写卷挂载，供 Analyzer 下载模型，不会把权重打入镜像。

## 在页面下载

登录控制台，打开「智能配置 → 模型管理」（`/models`）。页面显示 **Analyzer 服务器** 的操作系统、架构和推理后端。

| 下载预设 | 人员 / 宠物检测 | 人体姿态 |
|---|---|---|
| 自动选择 | 根据 Analyzer 系统选择以下预设 | Intel 核显部署采用 FP32，其他部署按 Analyzer 系统选择 |
| macOS | FP32 ONNX | FP32 ONNX |
| Linux / Windows | FP32 ONNX | UINT8 量化 ONNX |
| 通用 · FP32 | FP32 ONNX | FP32 ONNX |

量化姿态权重约 3.6 MiB，FP32 姿态权重约 12.9 MiB。两者输入输出均为 FP32。量化可能影响识别精度，请按实际摄像头画面验证。预设决定下载的权重文件。未知系统自动下载 FP32 权重。

## 选择推理设备

在「模型管理 → 推理设备」设置默认设备。每张模型卡可以跟随默认设备，也可以单独选择 CPU 或 Intel 核显 GPU。选择「保存并应用」会重载正在分析的摄像头。配置保存在模型目录，服务重启后继续生效。到「分析服务」查看每路实际加载的模型和推理后端。

「部署默认」沿用该服务的部署设置。Intel 核显部署使用 OpenVINO 和低轮询开销的队列设置，默认以 FP32 计算。可在部署环境设置 `ANALYZER_GPU_INFERENCE_PRECISION=f16`，重建 Analyzer 容器后以 FP16 计算。切换精度前用真实摄像头画面验证识别效果。标准部署在 macOS 优先使用 CoreML，其他系统使用 ONNX Runtime CPU。明确选择 Intel 核显后，模型须能在 OpenVINO GPU 上运行，设备不可用或加载失败会报错。CPU 选项使用 ONNX Runtime CPU。推理设备和视频解码后端分别配置。

检测器开关位于「分析服务」。人员、宠物和姿态共享人员与宠物检测模型，三项都关闭才会卸载该共享模型。火焰和烟雾共享火烟模型，两项都关闭才会卸载。姿态和音频各自控制模型及对应任务，ST-GCN 还需要姿态模型。所有视频检测器关闭时，Analyzer 会停掉对应的采集与推理线程，录像由 media 继续处理。

## 下载与校验

点击「下载缺失权重」或单个模型的「下载权重」，可查看排队、下载字节数、校验、完成或失败状态。下载在服务器后台执行，离开页面不会中断；返回页面会恢复当前服务进程中的任务展示。服务重启不会续传任务，但已安装文件与来源记录会保留。失败后可重新下载。

下载使用固定提交版本的白名单源，先写临时文件，检查文件大小、SHA-256、ONNX 输入输出与空图试运行，通过后原子替换正式文件。已有权重默认跳过，重新下载或切换版本需要在页面确认替换。下载或校验失败会保留原文件。安装记录保存在 `.downloads/`，不随源码提交。

下载完成后点击「重载分析会话」，让当前正在分析的摄像头加载新文件。分析会短暂中断，直播与录像继续运行；手动关闭分析或已禁用的摄像头不会自动开启。也可在下次开启分析或重启 Analyzer 时加载。页面「已安装」只表示文件存在，不表示所有检测器已加载成功。

内置下载来源是 Hugging Face 上的第三方 ONNX 导出：

- 人员 / 宠物：`Kalray/yolov8`，提交 `9db90102a6903f95ec4a5d6a67517d8d4300654a`，`yolov8n.onnx`。
- 姿态：`Xenova/yolov8n-pose`，提交 `da4224085e2f6ce4c9ff9b670e28765194619db2`，`onnx/model.onnx` 或 `onnx/model_uint8.onnx`。

这些权重基于 Ultralytics 模型。Kalray 托管仓库标注 Apache-2.0，YOLOv8 上游权重授权仍需另行确认；Xenova 模型卡和模型元数据标注 AGPL-3.0。使用前确认模型发布者及上游的许可条件，尤其开源及商业部署要求。来源、目标精度与 SHA-256 可在页面查看。下载要求 Analyzer 能通过 HTTPS 访问 Hugging Face 及其下载 CDN，且模型目录可写。

浏览器通过 BFF 登录鉴权后管理下载，Analyzer 的模型接口还校验内部凭据。本地启动器与 Compose 使用共享 `.env` 中的 `BFF_SESSION_SECRET` 派生专用 token，无需额外配置。将两个服务分开部署时，可显式设置同值的 `BFF_ANALYZER_MODEL_TOKEN` 与 `ANALYZER_MODEL_TOKEN`；未配置凭据时模型接口不可用，健康检查仍正常。BFF 通过 `BFF_ANALYZER_HTTP` 访问 Analyzer（本地默认 `http://127.0.0.1:8092`，Compose 为 `http://analyzer:8092`）。

## 手动准备模型

| 文件 | 用途 | 缺失时行为 |
|---|---|---|
| `yolov8n.onnx` | 人员、宠物目标检测 | 无真实目标检测结果；演示模式可降级 |
| `yolov8n-pose.onnx` | 人体姿态估计 | 无真实关键点，跌倒识别能力受限 |
| `fall_stgcn.onnx` | ST-GCN 时序跌倒分类 | 回退姿态几何规则，仍依赖有效姿态输入 |
| `fire-smoke-yolov8n.onnx` | 火焰、烟雾目标检测 | 火烟模型不可用 |
| `yamnet.onnx` + `yamnet_class_map.csv` | 声音事件分类 | 音频模型不可用 |

未提供内置下载的模型请自行从可信来源获取或导出兼容的 ONNX 文件，确认模型及训练数据的授权条件。YOLO 模型必须匹配当前预处理、输出布局与类别；文件名相同不代表任意权重均兼容。放置后重载分析会话或重启 Analyzer；通过系统状态确认真实模型是否加载成功。不要把 mock 或 degraded 状态当作真实识别验证。

配置项与入口见 [README](../../README.md) 和 `analyzer/analyzer/models/`。可使用 `ANALYZER_MODEL_DIR` 指定本地模型目录；音频、火烟、跌倒模型另支持 `AUDIO_MODEL` / `AUDIO_CLASS_MAP` / `FIRE_MODEL` / `FALL_GCN_MODEL` 覆盖路径。
